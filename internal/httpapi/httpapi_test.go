package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/etherscan"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/userauth"
	webui "github.com/islishude/etherview/web"
)

type fakeReader struct {
	status       StatusSnapshot
	transaction  gen.Transaction
	transactions []gen.Transaction
	err          error
}

type fakeGenesisReader struct {
	items []gen.GenesisAccount
	next  string
	err   error
}

func (reader fakeGenesisReader) GenesisAccounts(
	context.Context,
	string,
	int,
) ([]gen.GenesisAccount, string, error) {
	return reader.items, reader.next, reader.err
}

type readinessOverrideReader struct {
	fakeReader
	readiness StatusSnapshot
	calls     int
}

func (reader *readinessOverrideReader) ReadinessStatus(context.Context) (StatusSnapshot, error) {
	reader.calls++
	return reader.readiness, nil
}

type panicReader struct{ fakeReader }

func (panicReader) Status(context.Context) (StatusSnapshot, error) {
	panic("rpc https://user:secret@example.invalid and api-key-secret")
}

type panicValueReader struct {
	fakeReader
	value any
}

type compatibilityBackendStub struct{}

func (compatibilityBackendStub) Execute(context.Context, etherscan.Request) (any, error) {
	return "unused", nil
}

func (reader panicValueReader) Status(context.Context) (StatusSnapshot, error) {
	panic(reader.value)
}

func (f fakeReader) Status(context.Context) (StatusSnapshot, error) { return f.status, f.err }
func (f fakeReader) Blocks(context.Context, string, int) ([]gen.Block, publicquery.PageInfo, error) {
	return []gen.Block{}, publicquery.PageInfo{NextCursor: "next"}, f.err
}
func (f fakeReader) Block(context.Context, string) (gen.Block, error) {
	return gen.Block{}, f.err
}
func (f fakeReader) BlockTransactions(context.Context, string, string, int) ([]gen.Transaction, string, error) {
	return []gen.Transaction{}, "next", f.err
}
func (f fakeReader) Transactions(context.Context, string, int) ([]gen.Transaction, publicquery.PageInfo, error) {
	if f.transactions == nil {
		return []gen.Transaction{}, publicquery.PageInfo{NextCursor: "next"}, f.err
	}
	return f.transactions, publicquery.PageInfo{NextCursor: "next"}, f.err
}
func (f fakeReader) Transaction(context.Context, string) (gen.Transaction, error) {
	return f.transaction, f.err
}
func (f fakeReader) Address(context.Context, string) (gen.AddressSummary, error) {
	return gen.AddressSummary{}, f.err
}
func (f fakeReader) Search(context.Context, string, int) ([]gen.SearchResult, error) {
	return []gen.SearchResult{}, f.err
}

func testHandler(t *testing.T, reader Reader) http.Handler {
	t.Helper()
	cfg := config.Default()
	cfg.Chain.ID = 11155111
	cfg.Security.AllowedOrigins = []string{"https://explorer.example"}
	handler, err := New(Options{Config: cfg, Reader: reader, RequestID: func() string { return "request-1" }, Now: func() time.Time { return time.Unix(1, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestPublicConfigMainnetTokenIconsRequireBoundIdentity(t *testing.T) {
	for _, tc := range []struct {
		chainID uint64
		genesis common.Hash
		want    bool
	}{
		{1, params.MainnetGenesisHash, true},
		{1, common.HexToHash("0x1234"), false},
		{1, common.Hash{}, false},
		{77777, params.MainnetGenesisHash, false},
	} {
		cfg := config.Default()
		cfg.Chain.ID = tc.chainID
		cfg.Chain.GenesisHash = ""
		h, err := New(Options{Config: cfg, BoundGenesisHash: tc.genesis, Reader: fakeReader{}})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
		var result gen.PublicConfigResponse
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
			t.Fatal(response.Code, response.Body.String())
		}
		if got := result.Data.Features["ethereum_mainnet_token_icons"]; got != tc.want {
			t.Errorf("chain %d genesis %s: mainnet token icons = %t, want %t", tc.chainID, tc.genesis, got, tc.want)
		}
	}
}

func TestPublicConfigExposesOnlyExplicitWalletRPC(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Chain.ID = 11155111
	cfg.Chain.Name = "Public Testnet"
	cfg.Chain.NativeName = "Test Coin"
	cfg.Chain.NativeSymbol = "TST"
	cfg.RPC.Endpoints = []config.RPCEndpoint{{
		Name: "private", URL: "https://private-rpc.internal.example",
	}}
	cfg.Wallet.AddChain.RPCURLs = []string{"https://public-rpc.example"}
	cfg.Wallet.AddChain.BlockExplorerURLs = []string{"https://explorer.example"}
	handler, err := New(Options{
		Config: cfg, Reader: fakeReader{},
		RequestID: func() string { return "request-wallet-config" },
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, want := range []string{
		`"chain_id":"11155111"`,
		`"chain_name":"Public Testnet"`,
		`"native_currency":{"decimals":18,"name":"Test Coin","symbol":"TST"}`,
		`"rpc_urls":["https://public-rpc.example"]`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "private-rpc.internal.example") {
		t.Fatalf("private server RPC leaked into public config: %s", body)
	}
}

func TestStatusUsesStringQuantitiesAndCompleteness(t *testing.T) {
	t.Parallel()
	complete := gen.Completeness{Core: gen.StageStateComplete, Trace: gen.StageStateUnavailable, Metadata: gen.StageStatePending, State: gen.StageStateComplete}
	handler := testHandler(t, fakeReader{status: StatusSnapshot{LatestBlock: 100, IndexedBlock: 98, CoverageStart: 0, CoverageEnd: 98, CoreReady: true, Completeness: complete}})
	recorder := httptest.NewRecorder()
	request := adminStatusRequest(handler.(*Handler))
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("native API cache policy = %q", recorder.Header().Get("Cache-Control"))
	}
	var response gen.StatusResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data.ChainId != "11155111" || response.Data.Lag != "2" || response.Meta.RequestId != "request-1" {
		t.Fatalf("unexpected response: %#v", response)
	}
}

func TestTransactionsPreserveMethodProjection(t *testing.T) {
	t.Parallel()
	method, signature := "transfer", "transfer(address,uint256)"
	handler := testHandler(t, fakeReader{transactions: []gen.Transaction{{
		Hash: "0x" + strings.Repeat("11", 32), Method: &method, MethodSignature: &signature,
		Input: "0xa9059cbb", Canonical: true, Finality: gen.FinalitySafe,
		Completeness: gen.Completeness{}, From: "0x" + strings.Repeat("22", 20),
		Nonce: "0", Value: "0", Gas: "21000",
	}}})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/transactions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response gen.TransactionListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || response.Data[0].Method == nil || *response.Data[0].Method != method ||
		response.Data[0].MethodSignature == nil || *response.Data[0].MethodSignature != signature {
		t.Fatalf("transaction method response = %+v", response.Data)
	}
}

func TestNativeAPIScopesRejectWithoutFallback(t *testing.T) {
	t.Parallel()
	manager := auth.Manager{
		Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{9}, 32),
	}
	reader, err := manager.CreateScoped(
		context.Background(), "reader", 100, 100, []auth.Scope{auth.ScopeRead},
	)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := manager.CreateScoped(
		context.Background(), "verifier", 100, 100,
		[]auth.Scope{auth.ScopeVerification},
	)
	if err != nil {
		t.Fatal(err)
	}
	handler := manager.Middleware(false, testHandler(t, fakeReader{}))

	for _, test := range []struct {
		name   string
		path   string
		token  string
		status int
	}{
		{"read scope reads", "/api/v1/blocks", reader.Token, http.StatusOK},
		{"verification scope cannot read", "/api/v1/blocks", verifier.Token, http.StatusForbidden},
		{"read scope cannot probe compilers", "/api/v1/verifier/compilers?language=solidity", reader.Token, http.StatusForbidden},
		{"verification scope reaches compiler boundary", "/api/v1/verifier/compilers?language=solidity", verifier.Token, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("X-API-Key", test.token)
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if test.status == http.StatusForbidden &&
				!strings.Contains(recorder.Body.String(), "api_key_scope_required") {
				t.Fatalf("wrong-scope response = %s", recorder.Body.String())
			}
		})
	}
}

func TestGenesisAccountsExposeTypedPageAndUnavailableBoundary(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Chain.ID = 777
	account := gen.GenesisAccount{
		Address: "0x2000000000000000000000000000000000000002",
		Type:    gen.GenesisAccountTypeContract, Balance: "1000000000000000000", Nonce: "3",
		CodeHash:    "0x1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
		StorageRoot: "0xabcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
		BlockHash:   "0x01ea13d00d2698ff2d67208c43b4f0bfd2051a1b5af8566c395831a57b47a414",
	}
	handler, err := New(Options{
		Config: cfg, Reader: fakeReader{},
		Genesis:   fakeGenesisReader{items: []gen.GenesisAccount{account}, next: "next"},
		RequestID: func() string { return "genesis-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/genesis/accounts?limit=1", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response gen.GenesisAccountListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || response.Data[0] != account ||
		response.Meta.NextCursor == nil || *response.Meta.NextCursor != "next" {
		t.Fatalf("response=%+v", response)
	}

	unavailable := testHandler(t, fakeReader{})
	recorder = httptest.NewRecorder()
	unavailable.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/genesis/accounts", nil))
	if recorder.Code != http.StatusServiceUnavailable ||
		!strings.Contains(recorder.Body.String(), "genesis_state_not_configured") {
		t.Fatalf("unavailable status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestReadyRequiresRuntimeLifecycleAndDurableCoreReadiness(t *testing.T) {
	t.Parallel()
	runtimeReady := false
	handler, err := New(Options{
		Config: config.Default(), Reader: fakeReader{status: StatusSnapshot{CoreReady: true}},
		RuntimeReady: func() bool { return runtimeReady },
		RequestID:    func() string { return "ready-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		return recorder
	}
	if recorder := request(); recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "not_ready") {
		t.Fatalf("starting status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	runtimeReady = true
	if recorder := request(); recorder.Code != http.StatusOK {
		t.Fatalf("ready status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestReadyUsesUncachedReadinessStatusWhenProvided(t *testing.T) {
	t.Parallel()
	reader := &readinessOverrideReader{
		status:    StatusSnapshot{CoreReady: true},
		readiness: StatusSnapshot{CoreReady: false},
	}
	handler, err := New(Options{
		Config: config.Default(), Reader: reader,
		ReadinessStatus: reader.ReadinessStatus,
		RequestID:       func() string { return "ready-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if recorder.Code != http.StatusServiceUnavailable || reader.calls != 1 {
		t.Fatalf("status=%d readiness calls=%d body=%s", recorder.Code, reader.calls, recorder.Body.String())
	}
}

func TestInputValidationStopsReader(t *testing.T) {
	t.Parallel()
	handler := testHandler(t, fakeReader{err: errors.New("reader should not be called")})
	for _, path := range []string{
		"/api/v1/blocks/not-a-block",
		"/api/v1/transactions/0x12",
		"/api/v1/addresses/0x12",
		"/api/v1/search?q=",
		"/api/v1/search?q=alice&cursor=expired",
		"/api/v1/search?q=alice&limit=21",
		"/api/v1/search?q=a%00b",
		"/api/v1/blocks?limit=101",
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("path=%s status=%d body=%s", path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestReaderErrorsMapToMachineStates(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		err  error
		code int
		body string
	}{
		{ErrNotFound, 404, "not_found"},
		{ErrUnavailable, 503, "capability_unavailable"},
		{ErrNotReady, 503, "not_ready"},
		{ErrInvalidCursor, 400, "invalid_cursor"},
		{errors.New("db"), 500, "query_failed"},
	} {
		handler := testHandler(t, fakeReader{err: test.err})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/blocks/1", nil))
		if recorder.Code != test.code || !strings.Contains(recorder.Body.String(), test.body) {
			t.Fatalf("err=%v status=%d body=%s", test.err, recorder.Code, recorder.Body.String())
		}
	}
}

func TestReaderCapabilityErrorIncludesOnlyStableDetails(t *testing.T) {
	t.Parallel()
	err := NewCapabilityUnavailableError("name", "failed", "resolver_failure")
	handler := testHandler(t, fakeReader{err: err})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/search?q=alice.eth", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error.Code != "capability_unavailable" ||
		response.Error.Details["capability"] != "name" ||
		response.Error.Details["state"] != "failed" ||
		response.Error.Details["code"] != "resolver_failure" {
		t.Fatalf("response=%+v", response)
	}
	secret := "https://operator:secret@example.invalid/private"
	if invalid := NewCapabilityUnavailableError("name", "failed", secret); invalid != ErrUnavailable {
		t.Fatalf("unsafe capability detail was retained: %#v", invalid)
	}
}

func TestCORSIsExactAllowlistAndRequestIDIsBounded(t *testing.T) {
	t.Parallel()
	handler := testHandler(t, fakeReader{status: StatusSnapshot{CoreReady: true}})
	for _, origin := range []string{"https://explorer.example", "https://evil.example"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/health/live", nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("X-Request-ID", strings.Repeat("x", 129))
		handler.ServeHTTP(recorder, request)
		if origin == "https://explorer.example" && recorder.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatal("allowed origin missing")
		}
		if origin != "https://explorer.example" && recorder.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("unallowed origin reflected")
		}
		if recorder.Header().Get("X-Request-ID") != "request-1" {
			t.Fatal("oversized request ID was trusted")
		}
	}
}

func TestCORSPreflightUsesExactAllowlist(t *testing.T) {
	t.Parallel()
	handler := testHandler(t, fakeReader{})
	request := httptest.NewRequest(http.MethodOptions, "/api/v1/blocks", nil)
	request.Header.Set("Origin", "https://explorer.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || recorder.Header().Get("Access-Control-Allow-Origin") != "https://explorer.example" {
		t.Fatalf("status=%d headers=%v body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
	request = httptest.NewRequest(http.MethodOptions, "/api/v1/blocks", nil)
	request.Header.Set("Origin", "https://evil.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestRecoveredPanicDoesNotLogSensitiveValue(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler, err := New(Options{
		Config: config.Default(), Reader: panicReader{},
		Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
		RequestID: func() string { return "panic-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, adminStatusRequest(handler))
	const expected = "{\"error\":{\"code\":\"internal_error\",\"message\":\"internal server error\",\"request_id\":\"panic-request\"}}\n"
	if recorder.Code != http.StatusInternalServerError || recorder.Body.String() != expected {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("X-Request-ID") != "panic-request" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("panic response headers=%v", recorder.Header())
	}
	if strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "example.invalid") {
		t.Fatalf("panic value leaked into logs: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "error_type=string") {
		t.Fatalf("sanitized panic type missing: %s", logs.String())
	}
}

func TestRecoveredPanicPreservesEtherscanEnvelope(t *testing.T) {
	var logs bytes.Buffer
	handler, err := New(Options{
		Config: config.Default(), Reader: fakeReader{},
		Etherscan: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("etherscan-panic-secret")
		}),
		Logger: slog.New(slog.NewTextHandler(&logs, nil)), RequestID: func() string { return "etherscan-panic-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v2/api", nil))
	const expected = "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"query failed\"}\n"
	if recorder.Code != http.StatusInternalServerError || recorder.Body.String() != expected {
		t.Fatalf("status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(logs.String(), "etherscan-panic-secret") {
		t.Fatalf("compatibility panic leaked: %s", logs.String())
	}
}

func TestCompatibilityRouteCoexistsWithOuterPreflightAndOwnsUnsupportedMethods(t *testing.T) {
	cfg := config.Default()
	cfg.Chain.ID = 1
	cfg.Security.AllowedOrigins = []string{"https://explorer.example"}
	handler, err := New(Options{
		Config: cfg, Reader: fakeReader{},
		Etherscan: etherscan.Handler{ChainID: 1, Backend: compatibilityBackendStub{}},
		RequestID: func() string { return "compatibility-route-request" },
	})
	if err != nil {
		t.Fatalf("construct handler with compatibility route: %v", err)
	}
	for _, method := range []string{http.MethodPut, http.MethodHead} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, "/v2/api", nil))
		const expected = "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"unsupported HTTP method\"}\n"
		if response.Code != http.StatusMethodNotAllowed || response.Body.String() != expected {
			t.Errorf("%s status=%d body=%q", method, response.Code, response.Body.String())
		}
	}
	request := httptest.NewRequest(http.MethodOptions, "/v2/api", nil)
	request.Header.Set("Origin", "https://explorer.example")
	request.Header.Set("Access-Control-Request-Method", http.MethodGet)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Origin") != "https://explorer.example" {
		t.Fatalf("preflight status=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
}

func TestHandlerRecoveryHandlesUncomparableValuesAndPassesAbortSentinel(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "slice", value: []byte("native-slice-panic-secret")},
		{name: "map", value: map[string]string{"secret": "native-map-panic-secret"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			handler, err := New(Options{
				Config: config.Default(), Reader: panicValueReader{value: test.value},
				Logger: slog.New(slog.NewTextHandler(&logs, nil)), RequestID: func() string { return "uncomparable-request" },
			})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, adminStatusRequest(handler))
			if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"request_id":"uncomparable-request"`) {
				t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
			}
			if strings.Contains(logs.String(), "panic-secret") {
				t.Fatalf("uncomparable panic leaked: %s", logs.String())
			}
		})
	}

	handler, err := New(Options{
		Config: config.Default(), Reader: fakeReader{},
		Etherscan: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }),
	})
	if err != nil {
		t.Fatal(err)
	}
	var recovered any
	response := httptest.NewRecorder()
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v2/api", nil))
	}()
	if recovered != http.ErrAbortHandler || response.Body.Len() != 0 {
		t.Fatalf("abort sentinel=%#v status=%d body=%q", recovered, response.Code, response.Body.String())
	}
}

func TestCommittedInnerPanicKeepsWireResponseAndCountsOnce(t *testing.T) {
	var logs bytes.Buffer
	logger := observability.NewLogger(observability.LoggerOptions{Writer: &logs})
	handler, err := New(Options{
		Config: config.Default(), Reader: fakeReader{}, Logger: logger,
		Etherscan: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusAccepted)
			_, _ = response.Write([]byte("compatibility-partial"))
			response.(http.Flusher).Flush()
			panic("inner-committed-panic-secret")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	registry := observability.NewRegistry("test", "api")
	wrapped := observability.HTTPMiddleware(handler, observability.HTTPOptions{
		Registry: registry, Logger: logger, Route: handler.RoutePattern,
		PanicResponse: WriteRecoveredPanicResponse,
	})
	response := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		wrapped.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v2/api", nil))
	}()
	if recovered != http.ErrAbortHandler || response.Code != http.StatusAccepted || response.Body.String() != "compatibility-partial" {
		t.Fatalf("recovered=%#v status=%d body=%q", recovered, response.Code, response.Body.String())
	}
	metric := `etherview_http_panics_total{method="GET",route="/v2/api"} 1`
	if !strings.Contains(registry.Gather(), metric) || strings.Contains(logs.String(), "inner-committed-panic-secret") {
		t.Fatalf("panic signal/log mismatch:\n%s\n%s", registry.Gather(), logs.String())
	}
}

func TestPublicHTTPServerUsesStableErrorLogger(t *testing.T) {
	var logs bytes.Buffer
	logger := observability.NewLogger(observability.LoggerOptions{Writer: &logs})
	service := NewService(config.Default(), http.NotFoundHandler(), logger)
	if service.server.ErrorLog == nil {
		t.Fatal("public server has no internal error logger")
	}
	service.server.ErrorLog.Print("public panic secret and stack text")
	if strings.Contains(logs.String(), "public panic secret") || !strings.Contains(logs.String(), `"error_code":"http_server_error"`) {
		t.Fatalf("public server logger was not stable: %s", logs.String())
	}
}

func TestRoutePatternUsesRegisteredMuxPatternsAndBoundsCatchAll(t *testing.T) {
	webHandler := webui.NewHandler()
	handler, err := New(Options{
		Config: config.Default(), Reader: fakeReader{}, Catalog: &fakeCatalog{},
		Web: webHandler, WebRoutePattern: webHandler.RoutePattern,
		Etherscan: http.NotFoundHandler(), Metrics: http.NotFoundHandler(),
		Events: events.NewBroker(8),
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		method string
		path   string
		accept string
		want   string
	}{
		{http.MethodOptions, "/api/v1/blocks", "", "/{path...}"},
		{http.MethodGet, "/health/live", "", "/health/live"},
		{http.MethodGet, "/health/ready", "", "/health/ready"},
		{http.MethodGet, "/metrics", "", "/metrics"},
		{http.MethodGet, "/api/v1/status", "", "/api/v1/status"},
		{http.MethodGet, "/api/v1/config", "", "/api/v1/config"},
		{http.MethodGet, "/api/v1/blocks", "", "/api/v1/blocks"},
		{http.MethodGet, "/api/v1/blocks/123456", "", "/api/v1/blocks/{id}"},
		{http.MethodGet, "/api/v1/blocks/123456/transactions", "", "/api/v1/blocks/{id}/transactions"},
		{http.MethodGet, "/api/v1/transactions", "", "/api/v1/transactions"},
		{http.MethodGet, "/api/v1/transactions/0xsecret", "", "/api/v1/transactions/{hash}"},
		{http.MethodGet, "/api/v1/pending", "", "/api/v1/pending"},
		{http.MethodGet, "/api/v1/transactions/0xsecret/trace", "", "/api/v1/transactions/{hash}/trace"},
		{http.MethodGet, "/api/v1/addresses/0xsecret", "", "/api/v1/addresses/{address}"},
		{http.MethodGet, "/api/v1/addresses/0xsecret/nfts", "", "/api/v1/addresses/{address}/nfts"},
		{http.MethodGet, "/api/v1/tokens", "", "/api/v1/tokens"},
		{http.MethodGet, "/api/v1/tokens/0xsecret", "", "/api/v1/tokens/{address}"},
		{http.MethodGet, "/api/v1/tokens/0xsecret/transfers", "", "/api/v1/tokens/{address}/transfers"},
		{http.MethodGet, "/api/v1/nfts/0xsecret/42", "", "/api/v1/nfts/{address}/{token_id}"},
		{http.MethodGet, "/api/v1/nfts/0xsecret/42/media", "", "/api/v1/nfts/{address}/{token_id}/media"},
		{http.MethodGet, "/api/v1/stats/blocks", "", "/api/v1/stats/blocks"},
		{http.MethodGet, "/api/v1/stats/summary", "", "/api/v1/stats/summary"},
		{http.MethodGet, "/api/v1/search", "", "/api/v1/search"},
		{http.MethodPost, "/api/v1/contracts/0xsecret/verification", "", "/api/v1/contracts/{address}/verification"},
		{http.MethodGet, "/api/v1/verifier/jobs/job-secret", "", "/api/v1/verifier/jobs/{id}"},
		{http.MethodGet, "/api/v1/contracts/0xsecret/verification", "", "/api/v1/contracts/{address}/verification"},
		{http.MethodGet, "/api/v1/contracts/0xsecret/proxy", "", "/api/v1/contracts/{address}/proxy"},
		{http.MethodGet, "/api/v1/contracts/0xsecret/proxy/upgrades", "", "/api/v1/contracts/{address}/proxy/upgrades"},
		{http.MethodGet, "/api/v1/contracts/0xsecret/proxy/initializations", "", "/api/v1/contracts/{address}/proxy/initializations"},
		{http.MethodGet, "/api/v1/contracts/0xsecret/proxy/diamond-cuts", "", "/api/v1/contracts/{address}/proxy/diamond-cuts"},
		{http.MethodPost, "/api/v1/verifier/solidity/multipart", "", "/api/v1/verifier/solidity/multipart"},
		{http.MethodPost, "/api/v1/verifier/solidity/batch/standard-json", "", "/api/v1/verifier/solidity/batch/standard-json"},
		{http.MethodGet, "/api/v1/verifier/compilers", "", "/api/v1/verifier/compilers"},
		{http.MethodPost, "/api/v1/verifier/lookup-methods", "", "/api/v1/verifier/lookup-methods"},
		{http.MethodPost, "/api/v1/verifier/sourcify", "", "/api/v1/verifier/sourcify"},
		{http.MethodGet, "/api/v1/events", "", "/api/v1/events"},
		{http.MethodGet, "/v2/api", "", "/v2/api"},
		{http.MethodGet, "/", "text/html", "/"},
		{http.MethodGet, "/blocks/123456", "text/html", "/{spa...}"},
		{http.MethodGet, "/assets/user-secret.js", "*/*", "/assets/*"},
		{http.MethodGet, "/api/v1/not-registered/user-secret", "text/html", "unmatched"},
		{http.MethodGet, "/blocks/123456", "application/json", "unmatched"},
		{http.MethodDelete, "/api/v1/blocks/123456", "", "method_not_allowed"},
		{http.MethodGet, "/api/v1/verifier/lookup-methods", "", "method_not_allowed"},
		{http.MethodPost, "/blocks/123456", "text/html", "method_not_allowed"},
	}
	for _, test := range tests {
		request := httptest.NewRequest(test.method, test.path, nil)
		if test.accept != "" {
			request.Header.Set("Accept", test.accept)
		}
		if got := handler.RoutePattern(request); got != test.want {
			t.Errorf("RoutePattern(%s %s) = %q, want %q", test.method, test.path, got, test.want)
		} else if strings.Contains(got, "123456") || strings.Contains(got, "secret") {
			t.Errorf("RoutePattern(%s %s) leaked an identifier: %q", test.method, test.path, got)
		}
	}
}

func TestCursorRoundTripAndRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	type cursor struct {
		Number uint64 `json:"number"`
		Hash   string `json:"hash"`
	}
	encoded, err := EncodeCursor(cursor{Number: 7, Hash: "0xabc"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded cursor
	if err := DecodeCursor(encoded, &decoded); err != nil || decoded.Number != 7 {
		t.Fatalf("decoded=%#v err=%v", decoded, err)
	}
	if err := DecodeCursor("%%%", &decoded); err == nil {
		t.Fatal("expected malformed cursor rejection")
	}
	unknownValue, err := EncodeCursor(struct {
		Number uint64 `json:"number"`
		Extra  bool   `json:"extra"`
	}{Number: 7, Extra: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := DecodeCursor(unknownValue, &decoded); err == nil {
		t.Fatal("expected unknown cursor value field rejection")
	}
	unknownEnvelope := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"value":{"number":7,"hash":"0xabc"},"extra":true}`))
	if err := DecodeCursor(unknownEnvelope, &decoded); err == nil {
		t.Fatal("expected unknown cursor envelope field rejection")
	}
	trailingEnvelope := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"value":{"number":7,"hash":"0xabc"}} true`))
	if err := DecodeCursor(trailingEnvelope, &decoded); err == nil {
		t.Fatal("expected trailing cursor payload rejection")
	}
	nullValue := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"value":null}`))
	if err := DecodeCursor(nullValue, &decoded); err == nil {
		t.Fatal("expected null cursor value rejection")
	}
	if _, err := EncodeCursor(struct {
		Value string `json:"value"`
	}{Value: strings.Repeat("x", maximumOpaqueCursorLength)}); err == nil {
		t.Fatal("expected oversized encoded cursor rejection")
	}
	if err := DecodeCursor(strings.Repeat("x", maximumOpaqueCursorLength+1), &decoded); err == nil {
		t.Fatal("expected oversized cursor input rejection")
	}
}

// Existing status projection and panic tests run through the real session gate.
func adminStatusRequest(handler *Handler) *http.Request {
	handler.cfg.Features.UserAuth = true
	handler.userAdministration = &fakeUserAdministration{}
	handler.userAuth = &fakeUserAuthenticator{authentication: SessionAuthentication{Session: userauth.Session{User: authTestUser(time.Now(), userauth.RoleAdmin)}}}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
	return request
}
