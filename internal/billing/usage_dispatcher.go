package billing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/islishude/etherview/internal/apiops"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/decimal"
)

const usagePersistenceTimeout = 5 * time.Second

type UsageLedger interface {
	ReserveUsage(context.Context, ReserveUsageInput) (UsageReservation, error)
	CommitUsage(context.Context, CommitUsageInput) (UsageCharge, error)
	ReleaseUsage(context.Context, string, string, string, time.Time) (UsageCharge, error)
}

type UsageErrorWriter func(http.ResponseWriter, int, string, string)

type UsageDispatcherOptions struct {
	Ledger         UsageLedger
	Prices         map[string]string
	MaxBodyBytes   int64
	MaxHeaderBytes int
	Now            func() time.Time
	Logger         *slog.Logger
	Observer       PrepaidObserver
}

type UsageDispatcher struct {
	ledger         UsageLedger
	prices         map[string]string
	maxBodyBytes   int64
	maxHeaderBytes int
	now            func() time.Time
	logger         *slog.Logger
	observer       PrepaidObserver
}

func NewUsageDispatcher(options UsageDispatcherOptions) (*UsageDispatcher, error) {
	if options.Ledger == nil || options.MaxBodyBytes <= 0 || options.MaxBodyBytes > 8<<20 ||
		options.MaxHeaderBytes < 1024 || options.MaxHeaderBytes > 64<<10 {
		return nil, ErrInvalidInput
	}
	prices := make(map[string]string, len(options.Prices))
	for operation, amount := range options.Prices {
		if !validUsageOperation(operation) {
			return nil, ErrInvalidInput
		}
		if _, ok := decimal.ParsePositiveUint256(amount); !ok {
			return nil, ErrInvalidInput
		}
		prices[operation] = amount
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &UsageDispatcher{
		ledger: options.Ledger, prices: prices,
		maxBodyBytes: options.MaxBodyBytes, maxHeaderBytes: options.MaxHeaderBytes,
		now: now, logger: logger, observer: options.Observer,
	}, nil
}

func (dispatcher *UsageDispatcher) Price(operation string) (string, bool) {
	if dispatcher == nil {
		return "", false
	}
	amount, ok := dispatcher.prices[operation]
	return amount, ok
}

// UsageResourceDigest preserves the ledger encoding across API changes.
// The historical path is a digest domain. No request is sent to that path.
func UsageResourceDigest(origin, method string, values url.Values) (Digest, error) {
	if origin == "" || len(values) == 0 {
		return Digest{}, errors.New("billing resource is unavailable")
	}
	canonical := make(url.Values, len(values))
	for name, items := range values {
		if name == "apikey" || name == "" || len(items) != 1 || items[0] == "" {
			return Digest{}, errors.New("billing resource is ambiguous")
		}
		canonical.Set(name, items[0])
	}
	resource := method + "\n" + strings.TrimSuffix(origin, "/") + "/v2/api?" + canonical.Encode()
	if len(resource) > 4096 {
		return Digest{}, errors.New("billing resource is oversized")
	}
	return sha256.Sum256([]byte(resource)), nil
}

type UsageRequest struct {
	UserID       string
	APIKeyPrefix string
	Operation    string
	Resource     Digest
	MaxBodyBytes int64
	Chargeable   func(int, http.Header, []byte) bool
	WriteError   UsageErrorWriter
}

func (dispatcher *UsageDispatcher) Serve(
	writer http.ResponseWriter,
	request *http.Request,
	usage UsageRequest,
	handler http.Handler,
) {
	writeError := usage.WriteError
	if writeError == nil {
		writeError = writeUsageError
	}
	amount, priced := dispatcher.Price(usage.Operation)
	if !priced || request == nil || handler == nil ||
		usage.UserID == "" || !auth.ValidAPIKeyPrefix(usage.APIKeyPrefix) ||
		usage.Chargeable == nil ||
		(request.Method != http.MethodGet && request.Method != http.MethodPost) {
		writeError(writer, http.StatusServiceUnavailable, "billing_unavailable", "API billing is unavailable")
		return
	}
	requestID := writer.Header().Get("X-Request-ID")
	if len(request.Header.Values("X-Request-ID")) > 1 || (request.Header.Get("X-Request-ID") != "" && !billingRequestID.MatchString(request.Header.Get("X-Request-ID"))) {
		writeError(writer, http.StatusBadRequest, "billing_request_invalid", "invalid billing request ID")
		return
	}
	price, _ := apiops.LookupUsage(usage.Operation)
	reservation, err := dispatcher.ledger.ReserveUsage(request.Context(), ReserveUsageInput{
		RequestID: requestID, PriceWeight: int64(price.ComplexityWeight),
		UserID: usage.UserID, APIKeyPrefix: usage.APIKeyPrefix,
		Method: request.Method, Operation: usage.Operation, Resource: usage.Resource,
		AmountAtomic: amount, ObservedAt: dispatcher.now().UTC(),
	})
	if err != nil {
		if errors.Is(err, ErrStateConflict) {
			writeError(writer, http.StatusConflict, "billing_request_conflict", "request ID already used for different input")
			return
		}
		if errors.Is(err, ErrInsufficientCredit) {
			dispatcher.observe(usage.Operation, "credit_required")
			writeError(writer, http.StatusPaymentRequired, "billing_credit_required", "prepaid API credit is required")
			return
		}
		dispatcher.log("usage_reservation_failed", err)
		dispatcher.observe(usage.Operation, "ledger_unavailable")
		writeError(writer, http.StatusServiceUnavailable, "billing_ledger_unavailable", "API billing is unavailable")
		return
	}
	if reservation.Replayed {
		// A fresh query might return different data. Return the durable
		// accounting outcome, never rerun it under the original debit.
		writer.Header().Set("X-Usage-Charge", reservation.Charge.ID)
		writer.Header().Set("X-Usage-State", string(reservation.Charge.State))
		writer.Header().Set("X-Usage-Amount", reservation.Charge.AmountAtomic)
		writeError(writer, http.StatusConflict, "billing_request_replayed", "request already recorded in the usage ledger")
		return
	}
	chargeID, owner := reservation.Charge.ID, reservation.Owner
	maximum := min(dispatcher.maxBodyBytes, usage.MaxBodyBytes)
	if maximum <= 0 {
		maximum = dispatcher.maxBodyBytes
	}
	capture := newCapturedResponse(maximum, dispatcher.maxHeaderBytes)
	panicked := invokeCapturedHandler(capture, request, handler)
	if panicked {
		if dispatcher.releaseDetached(request.Context(), chargeID, owner, "handler_panic") != nil {
			writeError(writer, http.StatusServiceUnavailable, "billing_ledger_unavailable", "API billing is unavailable")
			return
		}
		writeError(writer, http.StatusInternalServerError, "query_failed", "query failed")
		dispatcher.observe(usage.Operation, "released")
		return
	}
	if request.Context().Err() != nil {
		_ = dispatcher.releaseDetached(request.Context(), chargeID, owner, "request_canceled")
		writeError(writer, http.StatusServiceUnavailable, "request_canceled", "request was canceled")
		dispatcher.observe(usage.Operation, "released")
		return
	}
	if finishErr := capture.finish(); finishErr != nil {
		code := "handler_capture_invalid"
		if errors.Is(finishErr, errCapturedBodyLimit) {
			code = "handler_body_too_large"
		} else if errors.Is(finishErr, errCapturedHeaderLimit) {
			code = "handler_headers_too_large"
		} else if errors.Is(finishErr, errCapturedStreaming) {
			code = "handler_streaming_unsupported"
		}
		if dispatcher.releaseDetached(request.Context(), chargeID, owner, code) != nil {
			writeError(writer, http.StatusServiceUnavailable, "billing_ledger_unavailable", "API billing is unavailable")
			return
		}
		writeError(writer, http.StatusBadGateway, "billing_response_invalid", "priced response cannot be delivered")
		dispatcher.observe(usage.Operation, "released")
		return
	}
	if !usage.Chargeable(capture.status, capture.snapshot, capture.body.Bytes()) {
		if dispatcher.releaseDetached(request.Context(), chargeID, owner, "response_not_chargeable") != nil {
			writeError(writer, http.StatusServiceUnavailable, "billing_ledger_unavailable", "API billing is unavailable")
			return
		}
		releaseCapturedResponse(writer, capture)
		dispatcher.observe(usage.Operation, "released")
		return
	}
	digest := sha256.Sum256(capture.body.Bytes())
	if _, err := dispatcher.ledger.CommitUsage(request.Context(), CommitUsageInput{
		ChargeID: chargeID, Owner: owner, Response: Digest(digest),
		ResponseBytes: int64(capture.body.Len()), ObservedAt: dispatcher.now().UTC(),
	}); err != nil {
		dispatcher.log("usage_commit_unknown", err)
		dispatcher.observe(usage.Operation, "commit_unknown")
		writeError(writer, http.StatusServiceUnavailable, "billing_commit_unknown", "API usage outcome requires inspection")
		return
	}
	releaseCapturedResponse(writer, capture)
	dispatcher.observe(usage.Operation, "committed")
}

func (dispatcher *UsageDispatcher) observe(operation, result string) {
	if dispatcher.observer != nil {
		dispatcher.observer.ObserveBillingUsage(operation, result)
	}
}

func (dispatcher *UsageDispatcher) releaseDetached(
	parent context.Context,
	chargeID, owner, code string,
) error {
	ctx, cancel := context.WithTimeout(
		context.WithoutCancel(parent), usagePersistenceTimeout,
	)
	defer cancel()
	_, err := dispatcher.ledger.ReleaseUsage(ctx, chargeID, owner, code, dispatcher.now().UTC())
	if err != nil {
		dispatcher.log("usage_release_failed", err)
	}
	return err
}

func (dispatcher *UsageDispatcher) log(code string, err error) {
	dispatcher.logger.Error("prepaid API billing failure", "error_code", code, "error_type", fmt.Sprintf("%T", err))
}

func writeUsageError(writer http.ResponseWriter, status int, code, message string) {
	response := struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}{}
	response.Error.Code = code
	response.Error.Message = message
	response.Error.RequestID = writer.Header().Get("X-Request-ID")
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(response)
}
