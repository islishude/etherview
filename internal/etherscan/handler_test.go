package etherscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/billing"
)

type fakeBackend struct {
	request Request
	result  any
	err     error
	calls   int
}

type fakeUsageLedger struct {
	reserves []billing.ReserveUsageInput
	commits  []billing.CommitUsageInput
	releases []string
}

func (ledger *fakeUsageLedger) ReserveUsage(
	_ context.Context,
	input billing.ReserveUsageInput,
) (billing.UsageReservation, error) {
	ledger.reserves = append(ledger.reserves, input)
	return billing.UsageReservation{
		Owner:  "00000000-0000-4000-8000-000000000002",
		Charge: billing.UsageCharge{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", len(ledger.reserves))},
	}, nil
}

func (ledger *fakeUsageLedger) CommitUsage(
	_ context.Context,
	input billing.CommitUsageInput,
) (billing.UsageCharge, error) {
	ledger.commits = append(ledger.commits, input)
	return billing.UsageCharge{ID: input.ChargeID, State: billing.UsageCommitted}, nil
}

func (ledger *fakeUsageLedger) ReleaseUsage(
	_ context.Context,
	chargeID, _, code string,
	_ time.Time,
) (billing.UsageCharge, error) {
	ledger.releases = append(ledger.releases, chargeID+":"+code)
	return billing.UsageCharge{ID: chargeID, State: billing.UsageReleased}, nil
}

func (b *fakeBackend) Execute(_ context.Context, request Request) (any, error) {
	b.calls++
	b.request = request
	return b.result, b.err
}

func TestVerificationActionRejectsReadOnlyAPIKeyWithForbidden(t *testing.T) {
	t.Parallel()
	manager := auth.Manager{
		Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{5}, 32),
	}
	issued, err := manager.CreateScoped(
		context.Background(), "reader", 100, 100, []auth.Scope{auth.ScopeRead},
	)
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{result: "unexpected"}
	handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend})
	request := httptest.NewRequest(
		http.MethodGet,
		"/v2/api?chainid=1&module=contract&action=checkverifystatus&guid=123e4567-e89b-42d3-a456-426614174000",
		nil,
	)
	request.Header.Set("X-API-Key", issued.Token)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden ||
		!strings.Contains(recorder.Body.String(), "scope does not authorize") || backend.calls != 0 {
		t.Fatalf("status=%d calls=%d body=%s", recorder.Code, backend.calls, recorder.Body.String())
	}
}

func TestRetiredActionsCannotDispatchOrCharge(t *testing.T) {
	// Include the two earlier removals and both historical Token aliases.
	retired := []string{
		"blob.getblob",
		"account.balance",
		"account.balancemulti",
		"account.txlist",
		"account.txlistinternal",
		"account.tokentx",
		"account.tokennfttx",
		"account.token1155tx",
		"account.tokenbalance",
		"account.getminedblocks",
		"account.txsBeaconWithdrawal",
		"account.addresstokenbalance",
		"account.addresstokennftbalance",
		"account.addresstokennftinventory",
		"account.fundedby",
		"contract.getcontractcreation",
		"contract.verifyproxycontract",
		"contract.checkproxyverification",
		"transaction.getstatus",
		"transaction.gettxreceiptstatus",
		"logs.getLogs",
		"block.getblocknobytime",
		"block.getblockcountdown",
		"block.getblocktxnscount",
		"stats.ethsupply",
		"stats.ethprice",
		"stats.tokensupply",
		"token.tokensupply",
		"token.tokenbalance",
		"token.tokeninfo",
		"token.tokenholderlist",
		"token.tokenholdercount",
	}
	manager := auth.Manager{Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{4}, 32)}
	key, err := manager.CreateForUser(t.Context(), "74e5f6a2-30ef-4d7f-93b8-e430f1fdfac4", "developer", []auth.Scope{auth.ScopeRead, auth.ScopeVerification}, 100, 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Even a stale price schedule must never make a removed action routable.
	prices := map[string]string{}
	for _, id := range retired {
		prices["etherview."+id] = "1"
	}
	ledger := &fakeUsageLedger{}
	usage, err := billing.NewUsageDispatcher(billing.UsageDispatcherOptions{Ledger: ledger, Prices: prices, MaxBodyBytes: 1 << 20, MaxHeaderBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{result: "unused"}
	handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend, Usage: usage, APIBilling: true, PublicOrigin: "https://explorer.example"})
	for _, id := range retired {
		module, action, _ := strings.Cut(id, ".")
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			req := verificationHandlerRequest(method, "module="+module+"&action="+action+"&address="+testContract)
			req.Header.Set("X-API-Key", key.Token)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			var envelope struct{ Status, Message, Result string }
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || rec.Code != http.StatusOK || envelope.Status != "0" || envelope.Message != "NOTOK" ||
				(envelope.Result != "unsupported module" && envelope.Result != "unsupported action") || backend.calls != 0 || len(ledger.reserves) != 0 {
				t.Fatalf("%s %s: response %d %s, calls=%d reserves=%d", method, id, rec.Code, rec.Body, backend.calls, len(ledger.reserves))
			}
		}
	}
}

func TestOnlySourcePreflightsChargeAfterCanonicalValidation(t *testing.T) {
	t.Parallel()
	repository := auth.NewMemoryRepository()
	manager := auth.Manager{
		Repository: repository, Pepper: bytes.Repeat([]byte{0x61}, 32),
	}
	const userID = "74e5f6a2-30ef-4d7f-93b8-e430f1fdfac4"
	userKey, err := manager.CreateForUser(
		context.Background(), userID, "user reader", []auth.Scope{auth.ScopeRead},
		100, 100, 5,
	)
	if err != nil {
		t.Fatal(err)
	}
	operatorKey, err := manager.CreateScoped(
		context.Background(), "operator reader", 100, 100, []auth.Scope{auth.ScopeRead},
	)
	if err != nil {
		t.Fatal(err)
	}
	verifyOnly, err := manager.CreateForUser(
		context.Background(), userID, "verifier", []auth.Scope{auth.ScopeVerification},
		100, 100, 5,
	)
	if err != nil {
		t.Fatal(err)
	}
	usageLedger := &fakeUsageLedger{}
	usage, err := billing.NewUsageDispatcher(billing.UsageDispatcherOptions{
		Ledger: usageLedger,
		Prices: map[string]string{
			"etherview.contract.getabi": "1", "etherview.contract.getsourcecode": "5",
			// A stale price must not turn a verification job into a paid read.
			"etherview.contract.verifysourcecode": "1", "etherview.contract.checkverifystatus": "1",
		},
		MaxBodyBytes: 1 << 20, MaxHeaderBytes: 4096,
		Now: func() time.Time { return time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{result: "123"}
	handler := manager.Middleware(false, Handler{
		ChainID: 1, Backend: backend, Usage: usage,
		PublicOrigin: "https://explorer.example",
	})

	serve := func(method, token, encoded string) *httptest.ResponseRecorder {
		var request *http.Request
		if method == http.MethodGet {
			request = httptest.NewRequest(method, "/v2/api?"+encoded, nil)
		} else {
			request = httptest.NewRequest(method, "/v2/api", strings.NewReader(encoded))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if token != "" {
			request.Header.Set("X-API-Key", token)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	for _, test := range []struct{ action, price string }{{"getabi", "1"}, {"getsourcecode", "5"}} {
		base := "chainid=1&module=contract&action=" + test.action + "&address="
		query := base + "0xAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		before := len(usageLedger.reserves)
		calls := backend.calls
		for _, bad := range []struct {
			token, query string
			code         int
		}{
			{"", query, http.StatusUnauthorized}, {verifyOnly.Token, query, http.StatusForbidden},
			{userKey.Token, query + "&tag=latest", http.StatusBadRequest}, {userKey.Token, query + "&address=" + testContract, http.StatusBadRequest},
			{userKey.Token, strings.Replace(query, "chainid=1", "chainid=01", 1), http.StatusBadRequest},
		} {
			if r := serve(http.MethodGet, bad.token, bad.query); r.Code != bad.code || backend.calls != calls || len(usageLedger.reserves) != before {
				t.Fatalf("invalid %s: %d %s calls=%d reserves=%d", test.action, r.Code, r.Body, backend.calls, len(usageLedger.reserves))
			}
		}
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			r := serve(method, userKey.Token, query)
			if r.Code != http.StatusOK || len(usageLedger.reserves) != before+1 || !strings.Contains(r.Body.String(), `"status":"1"`) {
				t.Fatalf("%s %s: %d %s", test.action, method, r.Code, r.Body)
			}
			input := usageLedger.reserves[before]
			if input.UserID != userID || input.APIKeyPrefix != userKey.Record.Prefix || input.Method != method || input.Operation != "etherview.contract."+test.action ||
				input.AmountAtomic != test.price || backend.request.Values.Get("address") != "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
				t.Fatalf("%s %s reserve=%+v backend=%+v", test.action, method, input, backend.request)
			}
			before++
		}
		if usageLedger.reserves[before-1].Resource == usageLedger.reserves[before-2].Resource {
			t.Fatal("GET and POST shared the same digest")
		}
		if r := serve(http.MethodGet, operatorKey.Token, query); r.Code != http.StatusOK || len(usageLedger.reserves) != before {
			t.Fatalf("operator: %d %s", r.Code, r.Body)
		}
		backend.err = ErrContractUnverified
		releases := len(usageLedger.releases)
		if r := serve(http.MethodGet, userKey.Token, query); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "Contract source code not verified") || len(usageLedger.releases) != releases+1 {
			t.Fatalf("unverified %s: %d %s releases=%v", test.action, r.Code, r.Body, usageLedger.releases)
		}
		backend.err = nil
	}
	for _, form := range []string{
		"chainid=1&module=contract&action=verifysourcecode&contractaddress=" + testContract + "&sourceCode=x&codeformat=solidity-single-file&contractname=A&compilerversion=v0.8.30",
		"chainid=1&module=contract&action=checkverifystatus&guid=123e4567-e89b-42d3-a456-426614174000",
	} {
		if r := serve(http.MethodPost, verifyOnly.Token, form); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"status":"1"`) {
			t.Fatalf("verification: %d %s", r.Code, r.Body)
		}
	}
	if len(usageLedger.reserves) != 6 || len(usageLedger.commits) != 4 || len(usageLedger.releases) != 2 {
		t.Fatalf("reserves=%d commits=%d releases=%d", len(usageLedger.reserves), len(usageLedger.commits), len(usageLedger.releases))
	}
}

func TestVerificationRequiresPostAndBodyBound(t *testing.T) {
	t.Parallel()
	query := "chainid=1&module=contract&action=verifysourcecode&contractaddress=0x0000000000000000000000000000000000000001&sourceCode=x&codeformat=solidity-standard-json-input&contractname=A.sol:A&compilerversion=v1"
	handler := Handler{ChainID: 1, Backend: &fakeBackend{}, MaxBody: 8}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v2/api?"+query, nil))
	if !strings.Contains(recorder.Body.String(), "requires POST") {
		t.Fatalf("body=%s", recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v2/api", strings.NewReader(query+strings.Repeat("x", 20)))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestVerificationMethodMatrixAndAPIKeyBoundary(t *testing.T) {
	t.Parallel()
	manager := auth.Manager{Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{7}, 32)}
	issued, err := manager.Create(context.Background(), "verification-test", 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	const guid = "123e4567-e89b-42d3-a456-426614174000"
	tests := []struct {
		name        string
		method      string
		values      string
		bothMethods bool
	}{
		{name: "submit source post", method: http.MethodPost, values: "module=contract&action=verifysourcecode&contractaddress=" + testContract + "&sourceCode=contract+A%7B%7D&codeformat=solidity-single-file&contractname=A&compilerversion=v0.8.30"},
		{name: "source status get", method: http.MethodGet, values: "module=contract&action=checkverifystatus&guid=" + guid, bothMethods: true},
		{name: "source status post", method: http.MethodPost, values: "module=contract&action=checkverifystatus&guid=" + guid, bothMethods: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend := &fakeBackend{result: "ok"}
			handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend})
			request := verificationHandlerRequest(test.method, test.values)
			request.Header.Set("X-API-Key", issued.Token)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if backend.request.Action == "" || recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"result":"ok"`) {
				t.Fatalf("method=%s request=%#v status=%d body=%s", test.method, backend.request, recorder.Code, recorder.Body.String())
			}
			if test.bothMethods {
				return
			}

			wrongMethod := http.MethodPost
			if test.method == http.MethodPost {
				wrongMethod = http.MethodGet
			}
			backend = &fakeBackend{result: "should-not-dispatch"}
			handler = manager.Middleware(false, Handler{ChainID: 1, Backend: backend})
			request = verificationHandlerRequest(wrongMethod, test.values)
			request.Header.Set("X-API-Key", issued.Token)
			recorder = httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if backend.request.Action != "" || !strings.Contains(recorder.Body.String(), "action requires "+test.method) {
				t.Fatalf("wrong method=%s request=%#v body=%s", wrongMethod, backend.request, recorder.Body.String())
			}
		})
	}

	backend := &fakeBackend{result: "should-not-dispatch"}
	handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, verificationHandlerRequest(http.MethodPost, "module=contract&action=checkverifystatus&guid="+guid))
	if backend.request.Action != "" || !strings.Contains(recorder.Body.String(), "API Key required") {
		t.Fatalf("request=%#v body=%s", backend.request, recorder.Body.String())
	}

	backend = &fakeBackend{result: "should-not-dispatch"}
	recorder = httptest.NewRecorder()
	Handler{ChainID: 1, Backend: backend}.ServeHTTP(recorder,
		httptest.NewRequest(http.MethodPut, "/v2/api?chainid=1&module=contract&action=checkverifystatus&guid="+guid, nil))
	if recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != "GET, POST" || backend.calls != 0 {
		t.Fatalf("status=%d allow=%q calls=%d body=%s", recorder.Code, recorder.Header().Get("Allow"), backend.calls, recorder.Body.String())
	}
}

func TestHardhat3VerificationStatusGETBoundary(t *testing.T) {
	t.Parallel()
	manager := auth.Manager{Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{8}, 32)}
	issued, err := manager.Create(context.Background(), "hardhat-3-status", 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	const guid = "123e4567-e89b-42d3-a456-426614174000"

	for _, test := range []struct {
		name       string
		query      string
		wantAction string
	}{
		{
			name:       "query API key",
			query:      "chainid=1&module=contract&action=checkverifystatus&guid=" + guid + "&apikey=" + url.QueryEscape(issued.Token),
			wantAction: "checkverifystatus",
		},
		{name: "missing API key", query: "chainid=1&module=contract&action=checkverifystatus&guid=" + guid},
		{name: "invalid API key", query: "chainid=1&module=contract&action=checkverifystatus&guid=" + guid + "&apikey=invalid"},
		{name: "wrong chain", query: "chainid=2&module=contract&action=checkverifystatus&guid=" + guid + "&apikey=" + url.QueryEscape(issued.Token)},
		{name: "missing guid", query: "chainid=1&module=contract&action=checkverifystatus&apikey=" + url.QueryEscape(issued.Token)},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &fakeBackend{result: "Pass - Verified"}
			handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend})
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v2/api?"+test.query, nil))

			if test.wantAction == "" {
				if backend.calls != 0 || !strings.Contains(recorder.Body.String(), `"status":"0"`) {
					t.Fatalf("calls=%d request=%#v status=%d body=%s", backend.calls, backend.request, recorder.Code, recorder.Body.String())
				}
				return
			}
			if recorder.Code != http.StatusOK || backend.calls != 1 || backend.request.Action != test.wantAction ||
				backend.request.Values.Get("guid") != guid || backend.request.Values.Get("apikey") != "" ||
				!strings.Contains(recorder.Body.String(), `"result":"Pass - Verified"`) {
				t.Fatalf("calls=%d request=%#v status=%d body=%s", backend.calls, backend.request, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestVerificationPOSTAuthenticatesAPIKeyFromFormAndPreservesPayload(t *testing.T) {
	t.Parallel()
	manager := auth.Manager{
		Repository: auth.NewMemoryRepository(), Pepper: bytes.Repeat([]byte{9}, 32),
		MaxCompatibilityFormBodyBytes: 1 << 20,
	}
	issued, err := manager.Create(context.Background(), "form-verification", 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{result: "guid"}
	handler := manager.Middleware(false, Handler{ChainID: 1, Backend: backend, MaxBody: 1 << 20})
	source := "contract A { string constant value = 'body-preserved'; }"
	values := "module=contract&action=verifysourcecode&contractaddress=" + testContract +
		"&sourceCode=" + url.QueryEscape(source) +
		"&codeformat=solidity-single-file&contractname=A&compilerversion=v0.8.30&apikey=" + url.QueryEscape(issued.Token)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, verificationHandlerRequest(http.MethodPost, values))
	if recorder.Code != http.StatusOK || backend.request.Action != "verifysourcecode" || backend.request.Values.Get("sourceCode") != source ||
		backend.request.Values.Get("apikey") != "" || !strings.Contains(recorder.Body.String(), `"result":"guid"`) {
		t.Fatalf("request=%#v status=%d body=%s", backend.request, recorder.Code, recorder.Body.String())
	}
}

func verificationHandlerRequest(method, values string) *http.Request {
	values = "chainid=1&" + values
	if method == http.MethodGet {
		return httptest.NewRequest(method, "/v2/api?"+values, nil)
	}
	request := httptest.NewRequest(method, "/v2/api", strings.NewReader(values))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestCompatibilityBoundaryGoldenFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		chainID          uint64
		backendAvailable bool
		method           string
		values           url.Values
		rawBody          string
		maxBody          int64
		wantStatus       int
		wantBody         string
		wantAllow        string
	}{
		{
			name: "backend unavailable", chainID: 1, method: http.MethodGet,
			values:     url.Values{"chainid": {"1"}, "module": {"contract"}, "action": {"getabi"}, "address": {testContract}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"compatibility backend is unavailable\"}\n",
		},
		{
			name: "chain unconfigured", backendAvailable: true, method: http.MethodGet,
			values:     url.Values{"chainid": {"1"}, "module": {"contract"}, "action": {"getabi"}, "address": {testContract}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"compatibility backend is unavailable\"}\n",
		},
		{
			name: "unsupported HTTP method", chainID: 1, backendAvailable: true, method: http.MethodPut,
			values:     url.Values{"chainid": {"1"}, "module": {"contract"}, "action": {"getabi"}, "address": {testContract}},
			wantStatus: http.StatusMethodNotAllowed, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"unsupported HTTP method\"}\n",
			wantAllow: "GET, POST",
		},
		{
			name: "malformed form", chainID: 1, backendAvailable: true, method: http.MethodPost, rawBody: "%zz", maxBody: 1024,
			wantStatus: http.StatusBadRequest, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"invalid form or request too large\"}\n",
		},
		{
			name: "oversized form", chainID: 1, backendAvailable: true, method: http.MethodPost,
			rawBody: "chainid=1&module=contract&action=getabi", maxBody: 8,
			wantStatus: http.StatusBadRequest, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"invalid form or request too large\"}\n",
		},
		{
			name: "missing chain", chainID: 1, backendAvailable: true, method: http.MethodGet,
			values:     url.Values{"module": {"contract"}, "action": {"getabi"}, "address": {testContract}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"missing or unsupported chainid\"}\n",
		},
		{
			name: "unsupported chain", chainID: 1, backendAvailable: true, method: http.MethodGet,
			values:     url.Values{"chainid": {"2"}, "module": {"contract"}, "action": {"getabi"}, "address": {testContract}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"missing or unsupported chainid\"}\n",
		},
		{
			name: "unsupported module", chainID: 1, backendAvailable: true, method: http.MethodGet,
			values:     url.Values{"chainid": {"1"}, "module": {"proxy"}, "action": {"eth_blockNumber"}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"unsupported module\"}\n",
		},
		{
			name: "unsupported action", chainID: 1, backendAvailable: true, method: http.MethodGet,
			values:     url.Values{"chainid": {"1"}, "module": {"contract"}, "action": {"unknown"}},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"unsupported action\"}\n",
		},
		{
			name: "invalid action parameter", chainID: 1, backendAvailable: true, method: http.MethodGet,
			values: url.Values{
				"chainid": {"1"}, "module": {"contract"}, "action": {"getabi"},
				"address": {"bad"},
			},
			wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"invalid address parameter address\"}\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend := &fakeBackend{result: "must not dispatch"}
			var configured Backend
			if test.backendAvailable {
				configured = backend
			}
			handler := Handler{ChainID: test.chainID, Backend: configured, MaxBody: test.maxBody}
			var request *http.Request
			if test.rawBody != "" {
				request = httptest.NewRequest(test.method, "/v2/api", strings.NewReader(test.rawBody))
				request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			} else {
				request = compatibilityValuesRequest(test.method, test.values)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			assertCompatibilityGolden(t, recorder, test.wantStatus, test.wantBody)
			if got := recorder.Header().Get("Allow"); got != test.wantAllow {
				t.Fatalf("Allow=%q, want %q", got, test.wantAllow)
			}
			if backend.calls != 0 {
				t.Fatalf("invalid boundary request dispatched %#v", backend.request)
			}
		})
	}
}

func TestCompatibilityBackendErrorGoldenEnvelopes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
		wrap       bool
	}{
		{name: "state", err: ErrStateUnavailable, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"state capability unavailable\"}\n", wrap: true},
		{name: "verification target", err: ErrVerificationTargetUnavailable, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"verification target state unavailable\"}\n", wrap: true},
		{name: "verification", err: ErrVerificationUnavailable, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"verification workflow unavailable\"}\n", wrap: true},
		{name: "verification job missing", err: ErrVerificationJobNotFound, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"Unable to locate verification request\"}\n", wrap: true},
		{name: "verification failed", err: ErrVerificationFailed, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"Fail - Unable to verify\"}\n", wrap: true},
		{name: "unverified contract", err: ErrContractUnverified, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"Contract source code not verified\"}\n", wrap: true},
		{name: "invalid parameter", err: invalidParameter("bad compiler"), wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"invalid parameter: bad compiler\"}\n"},
		{name: "pending", err: ErrPending, wantStatus: http.StatusOK, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"Pending in queue\"}\n", wrap: true},
		{name: "internal", err: errors.New("database credential detail"), wantStatus: http.StatusInternalServerError, wantBody: "{\"status\":\"0\",\"message\":\"NOTOK\",\"result\":\"query failed\"}\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			backendErr := test.err
			if test.wrap {
				backendErr = fmt.Errorf("sensitive nested backend detail: %w", backendErr)
			}
			backend := &fakeBackend{err: backendErr}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v2/api?chainid=1&module=contract&action=getabi&address="+testContract, nil)
			Handler{ChainID: 1, Backend: backend}.ServeHTTP(recorder, request)
			assertCompatibilityGolden(t, recorder, test.wantStatus, test.wantBody)
			if backend.calls != 1 {
				t.Fatalf("backend calls=%d, want 1", backend.calls)
			}
		})
	}
}

func compatibilityValuesRequest(method string, values url.Values) *http.Request {
	encoded := values.Encode()
	if method == http.MethodGet {
		return httptest.NewRequest(method, "/v2/api?"+encoded, nil)
	}
	request := httptest.NewRequest(method, "/v2/api", strings.NewReader(encoded))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func assertCompatibilityGolden(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantBody string) {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status=%d, want %d; body=%s", recorder.Code, wantStatus, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type=%q", got)
	}
	if got := recorder.Body.String(); got != wantBody {
		t.Fatalf("body mismatch\n got: %q\nwant: %q", got, wantBody)
	}
}

// Every public action must make an explicit billing decision when introduced.
func TestMissingQueryPriceFailsClosed(t *testing.T) {
	usage, err := billing.NewUsageDispatcher(billing.UsageDispatcherOptions{
		Ledger: &fakeUsageLedger{}, Prices: map[string]string{}, MaxBodyBytes: 1 << 20, MaxHeaderBytes: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, dispatcher := range []*billing.UsageDispatcher{usage, nil} {
		backend := &fakeBackend{result: "123"}
		handler := Handler{ChainID: 1, Backend: backend, Usage: dispatcher, APIBilling: true}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v2/api?chainid=1&module=contract&action=getabi&address="+testContract, nil))
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "API billing is unavailable") || backend.calls != 0 {
			t.Fatalf("missing price response=%d backend calls=%d body=%s", recorder.Code, backend.calls, recorder.Body.String())
		}
	}

}
