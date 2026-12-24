package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/verify"
)

func (h *Handler) submitAddressVerification(w http.ResponseWriter, r *http.Request) {
	if h.verificationSubmitter == nil || h.verificationTargets == nil {
		writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "contract verification submission is unavailable", nil)
		return
	}
	if !h.requireAPIKey(w, r, auth.ScopeVerification) {
		return
	}
	h.submitAddressVerificationAuthorized(w, r)
}

func (h *Handler) submitProxyVerification(w http.ResponseWriter, r *http.Request) {
	if h.verificationSubmitter == nil || h.verificationTargets == nil || h.verificationReader == nil {
		writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "proxy verification is unavailable", nil)
		return
	}
	if !h.requireAPIKey(w, r, auth.ScopeVerification) {
		return
	}
	const invalid = "invalid_verification_request"
	address, err := ethrpc.ParseAddress(r.PathValue("address"))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, invalid, "invalid proxy address", nil)
		return
	}
	// Only the expected implementation comes from the caller. Everything
	// identifying the observation and the code comes from the writer.
	var body *struct {
		Expected json.RawMessage `json:"expected_implementation"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if !h.decodeBoundedJSON(w, r, &body, invalid, "invalid proxy verification request") {
		return
	}
	if body == nil {
		writeError(w, r, http.StatusBadRequest, invalid, "invalid proxy verification request", nil)
		return
	}
	var expected *common.Address
	if body.Expected != nil {
		if err := json.Unmarshal(body.Expected, &expected); err != nil || expected == nil {
			writeError(w, r, http.StatusBadRequest, invalid, "invalid expected implementation", nil)
			return
		}
	}
	target, err := h.verificationTargets.ResolveProxyVerificationTarget(verificationPrincipal(r), address, expected)
	switch {
	case errors.Is(err, verify.ErrProxyExpectedImplementationMismatch):
		writeError(w, r, http.StatusConflict, "proxy_implementation_mismatch", "expected implementation does not match the current proxy", nil)
	case errors.Is(err, verify.ErrProxySourceUnverified):
		writeError(w, r, http.StatusConflict, "proxy_source_unverified", "proxy source is unverified", nil)
	case errors.Is(err, verify.ErrProxyImplementationUnverified):
		writeError(w, r, http.StatusConflict, "proxy_implementation_unverified", "implementation source is unverified", nil)
	case errors.Is(err, verify.ErrProxyVerificationTargetUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "proxy_verification_target_unavailable", "canonical proxy mapping is unavailable", nil)
	case err != nil:
		h.handleVerificationTargetError(w, r, err)
	case target.BindingJobID != "":
		h.readVerificationJob(w, r, target.BindingJobID)
	default:
		h.submitV2(w, r, target.Request)
	}
}

type addressVerificationSubmission struct {
	verifierSubmission
	CreationTransactionHash json.RawMessage `json:"creation_transaction_hash"`
}

func (h *Handler) submitAddressVerificationAuthorized(w http.ResponseWriter, r *http.Request) {
	if h.verificationSubmitter == nil || h.verificationTargets == nil {
		writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "contract verification submission is unavailable", nil)
		return
	}

	address := strings.ToLower(r.PathValue("address"))
	if !addressPattern.MatchString(address) {
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "address verification request is invalid", nil)
		return
	}
	var submission addressVerificationSubmission
	if !h.decodeBoundedJSON(w, r, &submission, "invalid_verification_request", "address verification request is invalid") {
		return
	}
	h.submitAddressVerificationInput(w, r, address, submission)
}

func (h *Handler) submitAddressVerificationInput(w http.ResponseWriter, r *http.Request, address string, submission addressVerificationSubmission) {
	if submission.Bytecodes != nil || submission.Contracts != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "address verification request is invalid", nil)
		return
	}
	var creationTx *common.Hash
	if submission.CreationTransactionHash != nil {
		var hash string
		if err := json.Unmarshal(submission.CreationTransactionHash, &hash); err != nil || !hashPattern.MatchString(hash) {
			writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "creation transaction hash is invalid", nil)
			return
		}
		creationTx = new(common.HexToHash(hash))
	}
	target, err := h.verificationTargets.ResolveVerificationTarget(r.Context(), address, creationTx)
	if err != nil || target.ChainID != h.cfg.Chain.ID || !strings.EqualFold(target.Address, address) {
		h.handleVerificationTargetError(w, r, err)
		return
	}
	request := verify.SubmissionV2{
		Kind: verify.JobAddress, Language: submission.Language,
		CompilerVersion: submission.CompilerVersion, ContractNameHint: submission.ContractNameHint,
		TargetFile: submission.TargetFile,
		Target:     &target, Bytecodes: []verify.BytecodePair{{
			Creation: target.CreationBytecode, Runtime: target.RuntimeBytecode,
		}},
	}
	if err := validateVyperTransport(submission.verifierSubmission, submission.Language == verify.LanguageVyper); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "Vyper verification request is invalid", nil)
		return
	}
	switch submission.InputKind {
	case "standard_json":
		if submission.Language == verify.LanguageGeas || len(submission.Sources) != 0 ||
			submission.RuntimeEntrypoint != "" || submission.CreationEntrypoint != "" {
			writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "address verification request is invalid", nil)
			return
		}
		request.StandardJSON = submission.Input
	case "multipart":
		if submission.Language == verify.LanguageGeas || len(submission.Input) != 0 ||
			submission.RuntimeEntrypoint != "" || submission.CreationEntrypoint != "" {
			writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "address verification request is invalid", nil)
			return
		}
		request.Multipart = &verify.MultipartRequest{
			Language: submission.Language, Sources: submission.Sources,
			EVMVersion: submission.EVMVersion, OptimizationRuns: submission.OptimizationRuns,
			Libraries: submission.Libraries,
		}
		if submission.Language == verify.LanguageVyper {
			request.Multipart = nil
			request.VyperMultipart = vyperMultipartSubmission(submission.verifierSubmission)
		}
	case "geas_sources":
		if submission.Language != verify.LanguageGeas || len(submission.Input) != 0 ||
			submission.EVMVersion != "" || submission.OptimizationRuns != nil ||
			len(submission.Libraries) != 0 {
			writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "address verification request is invalid", nil)
			return
		}
		request.Geas = &verify.GeasRequest{
			Sources: submission.Sources, RuntimeEntrypoint: submission.RuntimeEntrypoint,
			CreationEntrypoint: submission.CreationEntrypoint,
		}
	default:
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "input_kind must be multipart, standard_json, or geas_sources", nil)
		return
	}
	h.submitV2(w, r, request)
}

func (h *Handler) submitVerifier(w http.ResponseWriter, r *http.Request) {
	if h.verificationSubmitter == nil {
		writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "contract verification submission is unavailable", nil)
		return
	}
	if !h.requireAPIKey(w, r, auth.ScopeVerification) {
		return
	}
	h.submitVerifierAuthorized(w, r)
}

func (h *Handler) submitVerifierAuthorized(w http.ResponseWriter, r *http.Request) {
	if h.verificationSubmitter == nil {
		writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "contract verification submission is unavailable", nil)
		return
	}

	if r.Pattern == "POST /api/v1/verifier/sourcify" || r.Pattern == "POST /api/v1/verification-jobs/sourcify" {
		var submission struct {
			ChainID string            `json:"chain_id"`
			Address string            `json:"address"`
			Files   map[string]string `json:"files"`
		}
		if !h.decodeBoundedJSON(w, r, &submission, "invalid_verification_request", "Sourcify request is invalid") {
			return
		}
		encoded, _ := json.Marshal(submission)
		h.submitV2(w, r, verify.SubmissionV2{
			Kind: verify.JobSourcify, SourcifyRequest: encoded,
		})
		return
	}
	if r.Pattern == "POST /api/v1/verifier/sourcify/from-etherscan" || r.Pattern == "POST /api/v1/verification-jobs/sourcify-from-etherscan" {
		var submission gen.SourcifyFromEtherscanSubmission
		if !h.decodeBoundedJSON(w, r, &submission, "invalid_verification_request", "Sourcify Etherscan request is invalid") {
			return
		}
		encoded, _ := json.Marshal(submission)
		h.submitV2(w, r, verify.SubmissionV2{
			Kind: verify.JobSourcifyFromEtherscan, SourcifyRequest: encoded,
		})
		return
	}
	var submission verifierSubmission
	if !h.decodeBoundedJSON(w, r, &submission, "invalid_verification_request", "verifier request is invalid") {
		return
	}
	request := verify.SubmissionV2{
		CompilerVersion:  submission.CompilerVersion,
		ContractNameHint: submission.ContractNameHint,
	}
	var bytecodes verify.BytecodePair
	if submission.Bytecodes != nil {
		bytecodes = *submission.Bytecodes
	}
	isVyper := strings.HasPrefix(r.Pattern, "POST /api/v1/verifier/vyper/")
	if err := validateVyperTransport(submission, isVyper); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", "Vyper verification request is invalid", nil)
		return
	}
	request.TargetFile = submission.TargetFile
	switch r.Pattern {
	case "POST /api/v1/verifier/vyper/standard-json":
		request.Kind, request.Language = verify.JobVyperStandardJSON, verify.LanguageVyper
		request.StandardJSON = submission.Input
		request.Bytecodes = []verify.BytecodePair{bytecodes}
	case "POST /api/v1/verifier/vyper/multipart":
		request.Kind, request.Language = verify.JobVyperMultipart, verify.LanguageVyper
		request.VyperMultipart = vyperMultipartSubmission(submission)
		request.Bytecodes = []verify.BytecodePair{bytecodes}
	case "POST /api/v1/verifier/solidity/multipart":
		request.Kind, request.Language = verify.JobSolidityMultipart, submission.Language
		if request.Language == "" {
			request.Language = verify.LanguageSolidity
		}
		request.Multipart = multipartSubmission(request.Language, submission)
		request.Bytecodes = []verify.BytecodePair{bytecodes}
	case "POST /api/v1/verifier/solidity/standard-json":
		request.Kind, request.Language = verify.JobSolidityStandardJSON, submission.Language
		if request.Language == "" {
			request.Language = verify.LanguageSolidity
		}
		request.StandardJSON = submission.Input
		request.Bytecodes = []verify.BytecodePair{bytecodes}
	case "POST /api/v1/verifier/solidity/batch/multipart":
		request.Kind, request.Language = verify.JobSolidityBatchMultipart, submission.Language
		if request.Language == "" {
			request.Language = verify.LanguageSolidity
		}
		request.Multipart = multipartSubmission(request.Language, submission)
		request.Bytecodes = submission.Contracts
	case "POST /api/v1/verifier/solidity/batch/standard-json":
		request.Kind, request.Language = verify.JobSolidityBatchStandardJSON, submission.Language
		if request.Language == "" {
			request.Language = verify.LanguageSolidity
		}
		request.StandardJSON = submission.Input
		request.Bytecodes = submission.Contracts
	default:
		writeError(w, r, http.StatusNotFound, "not_found", "verifier route not found", nil)
		return
	}
	h.submitV2(w, r, request)
}

func multipartSubmission(language verify.Language, submission verifierSubmission) *verify.MultipartRequest {
	return &verify.MultipartRequest{
		Language: language, Sources: submission.Sources, EVMVersion: submission.EVMVersion,
		OptimizationRuns: submission.OptimizationRuns, Libraries: submission.Libraries,
	}
}

func (h *Handler) submitV2(w http.ResponseWriter, r *http.Request, request verify.SubmissionV2) {
	ctx := verificationPrincipal(r)
	job, _, err := h.verificationSubmitter.SubmitV2(ctx, request)
	if err != nil {
		h.handleVerificationError(w, r, err)
		return
	}
	h.writeVerificationJob(w, r, http.StatusAccepted, job)
}

func (h *Handler) verifierCompilers(w http.ResponseWriter, r *http.Request) {
	language := verify.Language(r.URL.Query().Get("language"))
	if language != verify.LanguageSolidity && language != verify.LanguageYul &&
		language != verify.LanguageGeas && language != verify.LanguageVyper {
		writeError(w, r, http.StatusBadRequest, "invalid_language", "language must be solidity, yul, geas, or vyper", nil)
		return
	}
	if language == verify.LanguageGeas {
		writeJSON(w, http.StatusOK, gen.CompilerCatalogResponse{
			Data: gen.CompilerCatalog{
				Language: gen.VerifierLanguage(language),
				Versions: []string{verify.GeasCompilerVersion},
			},
			Meta: h.meta(r),
		})
		return
	}
	if h.compilerCatalog == nil {
		writeError(w, r, http.StatusServiceUnavailable, "compiler_catalog_unavailable", "compiler catalog is unavailable", nil)
		return
	}
	versions, err := h.compilerCatalog.Versions(r.Context(), language)
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "compiler_catalog_unavailable", "compiler catalog is unavailable", nil)
		return
	}
	data := gen.CompilerCatalog{Language: gen.VerifierLanguage(language), Versions: versions}
	if language == verify.LanguageVyper {
		capabilities := map[string]gen.VyperCompilerCapabilities{}
		for _, version := range versions {
			if profile, ok := verify.VyperVersionCapabilities(version); ok {
				modes := make([]gen.VyperCompilerCapabilitiesOptimizationModes, 0, len(profile.OptimizationModes))
				for _, mode := range profile.OptimizationModes {
					modes = append(modes, gen.VyperCompilerCapabilitiesOptimizationModes(mode))
				}
				capabilities[version] = gen.VyperCompilerCapabilities{OptimizationModes: modes, EvmVersions: profile.EVMVersions, DefaultEvmVersion: profile.DefaultEVMVersion, BytecodeMetadata: profile.BytecodeMetadata, EnableDecimals: profile.EnableDecimals}
			}
		}
		data.Capabilities = &capabilities
	}
	writeJSON(w, http.StatusOK, gen.CompilerCatalogResponse{
		Data: data,
		Meta: h.meta(r),
	})
}

func (h *Handler) lookupVerifierMethods(w http.ResponseWriter, r *http.Request) {
	var request verify.MethodLookupRequest
	if !h.decodeBoundedJSON(w, r, &request, "invalid_method_lookup", "method lookup request is invalid") {
		return
	}
	methods, err := verify.LookupMethods(request)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_method_lookup", "method lookup request is invalid", nil)
		return
	}
	models := make([]gen.MethodSource, 0, len(methods))
	for _, method := range methods {
		models = append(models, gen.MethodSource{
			Selector: method.Selector, Signature: method.Signature, FileName: method.FileName,
			Offset: method.Offset, Length: method.Length,
		})
	}
	writeJSON(w, http.StatusOK, gen.LookupMethodsResponse{
		Data: gen.LookupMethods{Methods: models}, Meta: h.meta(r),
	})
}

func (h *Handler) verificationJob(w http.ResponseWriter, r *http.Request) {
	if !h.verificationReadAvailable(w, r) {
		return
	}
	if !h.requireAPIKey(w, r, auth.ScopeVerification) {
		return
	}
	h.verificationJobAuthorized(w, r)
}

func (h *Handler) verificationJobAuthorized(w http.ResponseWriter, r *http.Request) {
	if !h.verificationReadAvailable(w, r) {
		return
	}

	h.readVerificationJob(w, r, r.PathValue("id"))
}

func (h *Handler) readVerificationJob(w http.ResponseWriter, r *http.Request, id string) {
	readJob := h.verificationReader.Job
	if r.Context().Value(browserVerificationResponseKey{}) != true {
		if reader, ok := h.verificationReader.(interface {
			JobWithOutcome(context.Context, string) (verify.VerificationJob, bool, error)
		}); ok {
			readJob = reader.JobWithOutcome
		}
	}
	job, found, err := readJob(verificationPrincipal(r), id)
	if err != nil {
		h.handleVerificationError(w, r, err)
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "not_found", "verification job not found", nil)
		return
	}
	h.writeVerificationJob(w, r, http.StatusOK, job)
}

func (h *Handler) verifiedContract(w http.ResponseWriter, r *http.Request) {
	if _, ok := parseExactQuery(w, r); !ok {
		return
	}
	if !h.verificationReadAvailable(w, r) {
		return
	}
	address := strings.ToLower(r.PathValue("address"))
	if !addressPattern.MatchString(address) {
		writeError(w, r, http.StatusBadRequest, "invalid_contract_identity", "address must be a fixed-size hexadecimal value", nil)
		return
	}
	contract, found, err := h.verificationReader.VerifiedContract(
		r.Context(), h.cfg.Chain.ID, address,
	)
	if err != nil {
		h.handleVerificationError(w, r, err)
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "not_found", "verified contract not found", nil)
		return
	}
	model, err := verifiedContractModel(contract)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "decode verified contract", "request_id", requestIDFrom(r.Context()), "error_type", fmt.Sprintf("%T", err))
		writeError(w, r, http.StatusInternalServerError, "query_failed", "verified contract is invalid", nil)
		return
	}
	writeJSON(w, http.StatusOK, gen.VerifiedContractResponse{Data: model, Meta: h.meta(r)})
}

func (h *Handler) contractProxy(w http.ResponseWriter, r *http.Request) {
	address, ok := parseAddressPath(w, r)
	if !ok {
		return
	}
	if _, ok := parseExactQuery(w, r); !ok {
		return
	}
	if h.proxyReader == nil {
		writeError(w, r, http.StatusServiceUnavailable, "proxy_unavailable", "proxy details are unavailable", nil)
		return
	}
	detail, err := h.proxyReader.Proxy(r.Context(), address)
	if err != nil {
		h.handleReaderError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, gen.ProxyDetailsResponse{Data: detail, Meta: h.meta(r)})
}

func (h *Handler) contractProxyUpgrades(w http.ResponseWriter, r *http.Request) {
	h.contractProxyHistory(w, r, true)
}

func (h *Handler) contractProxyInitializations(w http.ResponseWriter, r *http.Request) {
	h.contractProxyHistory(w, r, false)
}

func (h *Handler) contractDiamondCuts(w http.ResponseWriter, r *http.Request) {
	address, ok := parseAddressPath(w, r)
	if !ok {
		return
	}
	values, ok := parseExactQuery(w, r, "cursor", "limit")
	if !ok {
		return
	}
	cursor, ok := h.pageToken(w, r, values, "cursor")
	if !ok {
		return
	}
	limit, ok := parseExactLimit(w, r, values, 20)
	if !ok {
		return
	}
	if h.proxyReader == nil {
		writeError(w, r, http.StatusServiceUnavailable, "proxy_unavailable", "Diamond history is unavailable", nil)
		return
	}
	page, next, err := h.proxyReader.DiamondCuts(r.Context(), address, cursor, limit)
	if err != nil {
		h.handleReaderError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, gen.DiamondCutHistoryResponse{
		Data: page, Meta: h.pageMeta(r, next),
	})
}

func (h *Handler) contractProxyHistory(w http.ResponseWriter, r *http.Request, upgrades bool) {
	address, ok := parseAddressPath(w, r)
	if !ok {
		return
	}
	values, ok := parseExactQuery(w, r, "cursor", "limit")
	if !ok {
		return
	}
	cursor, ok := h.pageToken(w, r, values, "cursor")
	if !ok {
		return
	}
	limit, ok := parseExactLimit(w, r, values, 20)
	if !ok {
		return
	}
	if h.proxyReader == nil {
		writeError(w, r, http.StatusServiceUnavailable, "proxy_unavailable", "proxy history is unavailable", nil)
		return
	}
	if upgrades {
		page, next, err := h.proxyReader.ProxyUpgrades(r.Context(), address, cursor, limit)
		if err != nil {
			h.handleReaderError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.ProxyUpgradeHistoryResponse{
			Data: page, Meta: h.pageMeta(r, next),
		})
		return
	}
	page, next, err := h.proxyReader.ProxyInitializations(r.Context(), address, cursor, limit)
	if err != nil {
		h.handleReaderError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, gen.ProxyInitializationHistoryResponse{
		Data: page, Meta: h.pageMeta(r, next),
	})
}

func parseExactQuery(w http.ResponseWriter, r *http.Request, allowed ...string) (url.Values, bool) {
	if len(r.URL.RawQuery) > maximumNativeQueryBytes {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "query parameters are invalid", nil)
		return nil, false
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "query parameters are invalid", nil)
		return nil, false
	}
	allowlist := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		allowlist[name] = struct{}{}
	}
	for name, items := range values {
		if _, exists := allowlist[name]; !exists || name == "" || len(items) != 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "query parameters are invalid", nil)
			return nil, false
		}
	}
	return values, true
}

func parseExactLimit(w http.ResponseWriter, r *http.Request, values url.Values, defaultValue int) (int, bool) {
	items, present := values["limit"]
	if !present {
		return defaultValue, true
	}
	raw := items[0]
	value, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(value) != raw || value < 1 || value > maximumPageSize {
		writeError(w, r, http.StatusBadRequest, "invalid_limit", fmt.Sprintf("limit must be between 1 and %d", maximumPageSize), nil)
		return 0, false
	}
	return value, true
}

func (h *Handler) verificationReadAvailable(w http.ResponseWriter, r *http.Request) bool {
	if h.verificationReader != nil {
		return true
	}
	writeError(w, r, http.StatusServiceUnavailable, "verification_unavailable", "contract verification is unavailable", nil)
	return false
}

func (h *Handler) decodeBoundedJSON(w http.ResponseWriter, r *http.Request, destination any, code, message string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, h.maxVerificationBody)
	body, err := io.ReadAll(r.Body)
	if err != nil || verify.ValidateUniqueJSON(body) != nil {
		writeError(w, r, http.StatusBadRequest, code, message, nil)
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		writeError(w, r, http.StatusBadRequest, code, message, nil)
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, code, message, nil)
		return false
	}
	return true
}

func (h *Handler) handleVerificationTargetError(w http.ResponseWriter, r *http.Request, err error) {
	h.logger.ErrorContext(r.Context(), "resolve verification target", "request_id", requestIDFrom(r.Context()), "error_type", fmt.Sprintf("%T", err))
	writeError(w, r, http.StatusServiceUnavailable, "verification_target_unavailable", "canonical contract code or creation facts are unavailable", nil)
}

func (h *Handler) requireAPIKey(w http.ResponseWriter, r *http.Request, scope auth.Scope) bool {
	identity := auth.IdentityFrom(r.Context())
	if identity.Authenticated {
		if identity.HasScope(scope) {
			return true
		}
		writeError(w, r, http.StatusForbidden, "api_key_scope_required", "API key scope does not authorize this operation", nil)
		return false
	}
	writeError(w, r, http.StatusUnauthorized, "api_key_required", "an API key is required", nil)
	return false
}

func requiredAPIScope(operation string) auth.Scope {
	switch operation {
	case "getVerifierJob", "getVerifiedContract", "submitAddressVerification", "submitProxyVerification",
		"verifySolidityMultipart", "verifySolidityStandardJson",
		"batchVerifySolidityMultipart", "batchVerifySolidityStandardJson",
		"verifyVyperMultipart", "verifyVyperStandardJson",
		"listVerifierCompilers", "lookupVerifierMethods",
		"submitSourcifyVerification", "submitSourcifyFromEtherscan", "importSourcifyContract":
		return auth.ScopeVerification
	default:
		return auth.ScopeRead
	}
}

func operationUsesAPIKeyScope(operation string) bool {
	switch operation {
	case "getStatus", "submitBrowserAddressVerification", "importBrowserSourcifyContract",
		"submitBrowserSourcifyVerification", "submitBrowserSourcifyFromEtherscan", "getBrowserVerifierJob",
		"listCurrentUserWatches", "createCurrentUserWatch", "updateCurrentUserWatch", "deleteCurrentUserWatch", "listCurrentUserPushSubscriptions", "saveCurrentUserPushSubscription", "deleteCurrentUserPushSubscription", "exportCurrentUserAddressActivity",
		"createAuthChallenge", "verifyAuthChallenge", "getAuthSession",
		"logoutAuthSession", "getAdminOverview", "listCurrentUserAPIKeys",
		"createCurrentUserAPIKey", "rotateCurrentUserAPIKey",
		"revokeCurrentUserAPIKey", "deleteCurrentUserAPIKey", "listAdminUsers", "updateAdminUser",
		"revokeAdminUserSessions", "getBillingConfig",
		"listCurrentUserBillingPayments", "listAdminBillingPayments",
		"getAdminBillingSummary":
		return false
	default:
		return true
	}
}

func (h *Handler) handleVerificationError(w http.ResponseWriter, r *http.Request, err error) {
	var serviceError verify.ServiceError
	if errors.As(err, &serviceError) && (serviceError.Code == verify.ServiceUserCapacity || serviceError.Code == verify.ServiceGlobalCapacity) {
		status := http.StatusTooManyRequests
		if serviceError.Code == verify.ServiceGlobalCapacity {
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Retry-After", "30")
		writeError(w, r, status, string(serviceError.Code), serviceError.Error(), nil)
		return
	}
	if errors.As(err, &serviceError) && serviceError.Code == verify.ServiceInvalidRequest {
		writeError(w, r, http.StatusBadRequest, "invalid_verification_request", serviceError.Error(), nil)
		return
	}
	h.logger.ErrorContext(r.Context(), "verification request failed", "request_id", requestIDFrom(r.Context()), "error_type", fmt.Sprintf("%T", err))
	writeError(w, r, http.StatusInternalServerError, "verification_failed", "verification service failed", nil)
}

func verificationJobModel(job verify.VerificationJob) gen.VerificationJob {
	id, _ := uuid.Parse(job.ID)
	kind := gen.VerificationJobKind(job.Kind)
	if job.Kind == "" {
		kind = gen.VerificationJobKindAddress
	}
	model := gen.VerificationJob{
		Id: id, Kind: kind, Status: gen.VerificationJobStatus(job.Status),
		CreatedAt: job.CreatedAt.UTC(), UpdatedAt: job.UpdatedAt.UTC(),
	}
	if job.ErrorCode != "" {
		value := string(job.ErrorCode)
		model.ErrorCode = &value
	}
	return model
}

func verifiedContractModel(contract verify.VerifiedContract) (gen.VerifiedContract, error) {
	var abi []map[string]any
	var sources, settings, compilation, creationArtifacts, runtimeArtifacts map[string]any
	targetAddress, err := ethrpc.ChecksumAddress(contract.Target.Address)
	if err != nil {
		return gen.VerifiedContract{}, fmt.Errorf("checksum artifact target address: %w", err)
	}
	sourceAddress, err := ethrpc.ChecksumAddress(contract.Source.Address)
	if err != nil {
		return gen.VerifiedContract{}, fmt.Errorf("checksum artifact source address: %w", err)
	}
	if err := json.Unmarshal(contract.ABI, &abi); err != nil {
		return gen.VerifiedContract{}, err
	}
	if err := json.Unmarshal(contract.Sources, &sources); err != nil {
		return gen.VerifiedContract{}, err
	}
	if err := json.Unmarshal(contract.Settings, &settings); err != nil {
		return gen.VerifiedContract{}, err
	}
	if len(contract.CompilationArtifacts) == 0 {
		contract.CompilationArtifacts = json.RawMessage(`{}`)
	}
	if len(contract.CreationCodeArtifacts) == 0 {
		contract.CreationCodeArtifacts = json.RawMessage(`{}`)
	}
	if len(contract.RuntimeCodeArtifacts) == 0 {
		contract.RuntimeCodeArtifacts = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(contract.CompilationArtifacts, &compilation); err != nil {
		return gen.VerifiedContract{}, err
	}
	if err := json.Unmarshal(contract.CreationCodeArtifacts, &creationArtifacts); err != nil {
		return gen.VerifiedContract{}, err
	}
	if err := json.Unmarshal(contract.RuntimeCodeArtifacts, &runtimeArtifacts); err != nil {
		return gen.VerifiedContract{}, err
	}
	fileName := contract.FileName
	if fileName == "" {
		fileName = "unknown"
	}
	model := gen.VerifiedContract{
		Resolution: gen.ContractArtifactResolution(contract.Resolution),
		Target: gen.ContractArtifactTarget{
			ChainId: strconv.FormatUint(contract.Target.ChainID, 10),
			Address: targetAddress, CodeHash: contract.Target.CodeHash,
			BlockNumber: strconv.FormatUint(contract.Target.BlockNumber, 10),
			BlockHash:   contract.Target.BlockHash,
		},
		Source: gen.ContractArtifactSource{
			Address: sourceAddress, CodeHash: contract.Source.CodeHash,
			ValidFromBlock: strconv.FormatUint(contract.Source.ValidFromBlock, 10),
			CreatedAt:      contract.Source.CreatedAt.UTC(),
		},
		Kind: gen.VerifiedContractKindVerificationSuccess, Language: gen.VerifierLanguage(contract.Language),
		CompilerVersion: contract.CompilerVersion, FileName: fileName,
		ContractName: contract.ContractName, Abi: &abi, Sources: sources, Settings: settings,
		CompilationArtifacts: compilation, CreationCodeArtifacts: creationArtifacts,
		RuntimeCodeArtifacts: runtimeArtifacts, CreationMatch: matchDetailsModel(contract.CreationMatch),
		RuntimeMatch: matchDetailsModel(contract.RuntimeMatch), Libraries: contract.Libraries,
		IsBlueprint:        contract.IsBlueprint,
		VerificationOrigin: gen.VerificationOrigin(contract.VerificationOrigin),
		DerivedChildren:    make([]gen.DerivedContract, 0, len(contract.DerivedChildren)),
	}
	if model.Libraries == nil {
		model.Libraries = map[string]string{}
	}
	if contract.ConstructorArguments != "" {
		value := contract.ConstructorArguments
		model.ConstructorArguments = &value
	}
	if contract.Source.ValidToBlock != nil {
		value := strconv.FormatUint(*contract.Source.ValidToBlock, 10)
		model.Source.ValidToBlock = &value
	}
	if contract.DerivedFrom != nil {
		creator, err := ethrpc.ChecksumAddress(contract.DerivedFrom.CreatorAddress)
		if err != nil {
			return gen.VerifiedContract{}, err
		}
		created, err := ethrpc.ChecksumAddress(contract.DerivedFrom.CreatedAddress)
		if err != nil {
			return gen.VerifiedContract{}, err
		}
		model.DerivedFrom = &gen.DerivedVerificationProvenance{
			CreatorAddress: creator, CreatedAddress: created,
			TransactionHash:    contract.DerivedFrom.TransactionHash,
			TracePath:          contract.DerivedFrom.TracePath,
			CallType:           gen.DerivedVerificationProvenanceCallType(contract.DerivedFrom.CallType),
			BlockNumber:        strconv.FormatUint(contract.DerivedFrom.BlockNumber, 10),
			BlockHash:          contract.DerivedFrom.BlockHash,
			ParentFileName:     contract.DerivedFrom.ParentFileName,
			ParentContractName: contract.DerivedFrom.ParentContractName,
		}
	}
	for _, child := range contract.DerivedChildren {
		address, err := ethrpc.ChecksumAddress(child.Address)
		if err != nil {
			return gen.VerifiedContract{}, err
		}
		item := gen.DerivedContract{
			Address: address, TransactionHash: child.TransactionHash,
			TracePath: child.TracePath, CallType: gen.DerivedContractCallType(child.CallType),
			BlockNumber: strconv.FormatUint(child.BlockNumber, 10), BlockHash: child.BlockHash,
			Status: gen.DerivedContractStatus(child.Status), AutoVerified: child.AutoVerified,
		}
		if child.FileName != "" {
			item.FileName = &child.FileName
		}
		if child.ContractName != "" {
			item.ContractName = &child.ContractName
		}
		model.DerivedChildren = append(model.DerivedChildren, item)
	}
	return model, nil
}

func matchDetailsModel(details *verify.VerificationMatchDetails) *gen.VerificationMatchDetails {
	if details == nil {
		return nil
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return nil
	}
	var model gen.VerificationMatchDetails
	if json.Unmarshal(encoded, &model) != nil {
		return nil
	}
	if model.Transformations == nil {
		model.Transformations = make([]gen.VerificationTransformation, 0)
	}
	return &model
}

func verificationPrincipal(r *http.Request) context.Context {
	ctx := r.Context()
	if ctx.Value(browserVerificationResponseKey{}) != true {
		identity := auth.IdentityFrom(ctx)
		principal := "key:" + identity.Prefix
		if identity.OwnerUserID != nil {
			principal = "user:" + *identity.OwnerUserID
		}
		ctx = verify.WithAdmissionPrincipal(ctx, principal)
	}
	return ctx
}
