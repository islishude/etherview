// Package etherscan adapts the Etherscan V2 source verification workflow
// used by Forge and Hardhat to the native verifier.
package etherscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/islishude/etherview/internal/apiops"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/billing"
	"github.com/islishude/etherview/internal/verify"
)

var (
	ErrStateUnavailable = errors.New("state unavailable")

	ErrVerificationUnavailable       = errors.New("verification workflow unavailable")
	ErrVerificationTargetUnavailable = fmt.Errorf("%w: canonical code or creation facts unavailable", ErrVerificationUnavailable)

	ErrVerificationJobNotFound = errors.New("verification job not found")
	ErrVerificationFailed      = errors.New("verification failed")
	ErrContractUnverified      = errors.New("contract source code not verified")
	ErrPending                 = errors.New("result pending")
)

var addressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

type Request struct {
	Module string
	Action string
	Values url.Values
}

type Backend interface {
	Execute(context.Context, Request) (any, error)
}

type Handler struct {
	ChainID      uint64
	Backend      Backend
	MaxBody      int64
	PublicOrigin string
	Usage        *billing.UsageDispatcher
	APIBilling   bool
	Quota        func(http.Handler) http.Handler
}

type response struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Result  any    `json:"result"`
}

const (
	getABI       = "getabi"
	getSource    = "getsourcecode"
	submitSource = "verifysourcecode"
	checkSource  = "checkverifystatus"
)

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Backend == nil || h.ChainID == 0 {
		h.writeError(w, "compatibility backend is unavailable")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		h.writeErrorStatus(w, http.StatusMethodNotAllowed, "unsupported HTTP method")
		return
	}
	if billing.PaymentHeaderPresent(r.Header) {
		h.writeErrorStatus(w, http.StatusBadRequest, "payment authorization is accepted only for account top-ups")
		return
	}
	maxBody := h.MaxBody
	if maxBody <= 0 {
		maxBody = 6 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		h.writeErrorStatus(w, http.StatusBadRequest, "invalid form or request too large")
		return
	}
	// Authentication has already consumed the key. The verifier and
	// credit ledger must only receive credential-free parameters.
	values := maps.Clone(r.Form)
	for name, items := range values {
		if name == "" || len(items) != 1 {
			h.writeErrorStatus(w, http.StatusBadRequest, "duplicate parameters are not allowed")
			return
		}
	}
	values.Del("apikey")
	chainID, err := strconv.ParseUint(values.Get("chainid"), 10, 64)
	if err != nil || chainID != h.ChainID {
		h.writeError(w, "missing or unsupported chainid")
		return
	}
	module, action := values.Get("module"), values.Get("action")
	if module != "contract" {
		h.writeError(w, "unsupported module")
		return
	}
	identity := auth.IdentityFrom(r.Context())
	var operation string
	switch action {
	case getABI, getSource:
		if identity.Authenticated && !identity.HasScope(auth.ScopeRead) && !identity.HasScope(auth.ScopeVerification) {
			h.writeErrorStatus(w, http.StatusForbidden, "API key scope does not authorize this action")
			return
		}
		if !addressPattern.MatchString(values.Get("address")) {
			h.writeError(w, "invalid address parameter address")
			return
		}
		if h.APIBilling || h.Usage != nil {
			operation = "etherview.contract." + action
			if _, priced := h.Usage.Price(operation); !priced {
				h.writeUsageError(w, http.StatusServiceUnavailable, "billing_unavailable", "API billing is unavailable")
				return
			}
			// Priced preflight has exactly four resource parameters:
			// chainid, module, action and address. Do not drop extra inputs.
			address, err := parseAddressParameter(values.Get("address"), "address")
			if err != nil || len(values) != 4 || values.Get("chainid") != strconv.FormatUint(chainID, 10) {
				h.writeErrorStatus(w, http.StatusBadRequest, "invalid billing resource")
				return
			}
			values.Set("address", strings.ToLower(address.Hex()))
		}
	case submitSource, checkSource:
		if action == submitSource && r.Method != http.MethodPost {
			h.writeError(w, "action requires POST")
			return
		}
		if !identity.Authenticated {
			h.writeError(w, "API Key required")
			return
		}
		if !identity.HasScope(auth.ScopeVerification) {
			h.writeErrorStatus(w, http.StatusForbidden, "API key scope does not authorize this action")
			return
		}
		required := []string{"guid"}
		if action == submitSource {
			required = []string{"sourceCode", "codeformat", "contractname", "compilerversion"}
			if !addressPattern.MatchString(values.Get("contractaddress")) {
				h.writeError(w, "invalid address parameter contractaddress")
				return
			}
		}
		for _, name := range required {
			if strings.TrimSpace(values.Get(name)) == "" {
				h.writeError(w, "missing required parameter "+name)
				return
			}
		}
	default:
		h.writeError(w, "unsupported action")
		return
	}
	request := Request{Module: module, Action: action, Values: values}
	execute := http.HandlerFunc(func(destination http.ResponseWriter, requestHTTP *http.Request) {
		result, executeErr := h.Backend.Execute(requestHTTP.Context(), request)
		if executeErr != nil {
			h.writeBackendError(destination, executeErr)
			return
		}
		h.write(destination, http.StatusOK, response{Status: "1", Message: "OK", Result: result})
	})
	if operation == "" {
		h.serveQuota(execute, w, r)
		return
	}
	if !identity.Authenticated {
		h.writeErrorStatus(w, http.StatusUnauthorized, "API Key required")
		return
	}
	if !identity.HasScope(auth.ScopeRead) {
		h.writeErrorStatus(w, http.StatusForbidden, "API key scope does not authorize this action")
		return
	}
	if identity.OwnerUserID == nil {
		h.serveQuota(execute, w, r)
		return
	}
	resourceDigest, canonicalErr := billing.UsageResourceDigest(h.PublicOrigin, r.Method, values)
	if canonicalErr != nil {
		h.writeErrorStatus(w, http.StatusBadRequest, "invalid billing resource")
		return
	}
	billed := http.HandlerFunc(func(destination http.ResponseWriter, requestHTTP *http.Request) {
		h.Usage.Serve(destination, requestHTTP, billing.UsageRequest{
			UserID: *identity.OwnerUserID, APIKeyPrefix: identity.Prefix,
			Operation: operation, Resource: resourceDigest,
			MaxBodyBytes: apiops.DefaultBillableResponseBytes,
			Chargeable:   etherscanChargeable,
			WriteError:   h.writeUsageError,
		}, execute)
	})
	h.serveQuota(billed, w, r)
}

func (h Handler) serveQuota(handler http.Handler, w http.ResponseWriter, r *http.Request) {
	if h.Quota == nil {
		handler.ServeHTTP(w, r)
		return
	}
	wrapped := h.Quota(handler)
	if wrapped == nil {
		h.writeErrorStatus(w, http.StatusServiceUnavailable, "rate limiter is unavailable")
		return
	}
	wrapped.ServeHTTP(w, r)
}

func etherscanChargeable(status int, _ http.Header, body []byte) bool {
	if status != http.StatusOK || len(body) == 0 || int64(len(body)) > apiops.DefaultBillableResponseBytes {
		return false
	}
	var envelope response
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	return envelope.Status == "1" && envelope.Message == "OK"
}

func (h Handler) writeUsageError(w http.ResponseWriter, status int, _ string, message string) {
	h.writeErrorStatus(w, status, message)
}

func (h Handler) writeBackendError(w http.ResponseWriter, err error) {
	var capacity verify.ServiceError
	if errors.As(err, &capacity) && (capacity.Code == verify.ServiceUserCapacity || capacity.Code == verify.ServiceGlobalCapacity) {
		status := http.StatusTooManyRequests
		if capacity.Code == verify.ServiceGlobalCapacity {
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Retry-After", "30")
		h.writeErrorStatus(w, status, string(capacity.Code))
		return
	}
	switch {
	case errors.Is(err, ErrStateUnavailable):
		h.writeError(w, "state capability unavailable")
	case errors.Is(err, ErrVerificationTargetUnavailable):
		h.writeError(w, "verification target state unavailable")
	case errors.Is(err, ErrVerificationUnavailable):
		h.writeError(w, "verification workflow unavailable")
	case errors.Is(err, ErrVerificationJobNotFound):
		h.writeError(w, "Unable to locate verification request")
	case errors.Is(err, ErrVerificationFailed):
		h.writeError(w, "Fail - Unable to verify")
	case errors.Is(err, ErrContractUnverified):
		h.writeError(w, "Contract source code not verified")
	case errors.Is(err, ErrInvalidParameter):
		h.writeError(w, err.Error())
	case errors.Is(err, ErrPending):
		h.write(w, http.StatusOK, response{Status: "0", Message: "NOTOK", Result: "Pending in queue"})
	default:
		h.writeErrorStatus(w, http.StatusInternalServerError, "query failed")
	}
}

func (h Handler) writeError(w http.ResponseWriter, message string) {
	h.write(w, http.StatusOK, response{Status: "0", Message: "NOTOK", Result: message})
}

func (h Handler) writeErrorStatus(w http.ResponseWriter, status int, message string) {
	h.write(w, status, response{Status: "0", Message: "NOTOK", Result: message})
}

func (Handler) write(w http.ResponseWriter, status int, payload response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
