package verify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const sourcifyEtherscanTestRequest = `{"chain_id":"1","address":"0x1111111111111111111111111111111111111111"}`

func TestSourcifyKeylessRequestRejectsCredentialsAndRedactsFailures(t *testing.T) {
	const upstreamError = "private-upstream-diagnostics"
	var requests int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, upstreamError, http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, err := newSourcifyClient(SourcifyOptions{BaseURL: server.URL, Attempts: 1}, server.Client(), nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(strings.TrimSuffix(sourcifyEtherscanTestRequest, "}") + `,"credential":{"ciphertext":"retired"}}`)
	if _, err = client.runV2(t.Context(), JobSourcifyFromEtherscan, raw, "", func(string) error { return nil }); err == nil || requests != 0 {
		t.Fatal("credential-bearing request reached upstream")
	}
	if _, err = client.runV2(t.Context(), JobSourcifyFromEtherscan, json.RawMessage(sourcifyEtherscanTestRequest), "", func(string) error { return nil }); err == nil || strings.Contains(err.Error(), upstreamError) || requests != 1 {
		t.Fatal("upstream error was not redacted")
	}
}
