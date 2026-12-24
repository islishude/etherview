//go:build runtimee2e

package x402locale2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/billing/x402wire"
)

const localFacilitatorAuth = "Bearer preview-only-facilitator-token-0000000000000000"

// Changing access must never rewrite the payer or key on past usage.
// The fixture has two keys, six settled deposits and no open reservations.
func assertStatement(t *testing.T, client *http.Client, origin, csrf, firstKey string, owner common.Address, account gen.BillingAccount) {
	t.Helper()
	root := origin + "/api/v1"
	keys := root + "/users/me/api-keys"
	var listed gen.UserAPIKeyPageResponse
	doJSON(t, client, http.MethodGet, keys, origin, "", nil, http.StatusOK, &listed)
	prefixes := map[string]string{}
	for _, k := range listed.Data.Items {
		prefixes[k.Name] = k.Prefix
	}
	old, other := prefixes["runtime-one"], prefixes["runtime-two"]
	if old == "" || other == "" || old == other {
		t.Fatal("expected two distinct user keys")
	}
	var rotated gen.UserAPIKeyIssuedResponse
	doJSON(t, client, http.MethodPost, keys+"/"+old+"/rotate", origin, csrf, nil, http.StatusCreated, &rotated)
	if rotated.Data.Key.Prefix == old || rotated.Data.Token == "" {
		t.Fatal("rotation did not replace the key")
	}
	// A retired action must not dispatch a read, return a placeholder
	// or debit the new key, even with a valid paid account.
	for _, action := range []string{
		"stats&action=ethprice", "stats&action=ethsupply",
		"account&action=getminedblocks&blocktype=uncles&address=" + owner.Hex(),
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/v2/api?chainid=31337&module="+action, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-API-Key", rotated.Data.Token)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var result struct{ Status, Message, Result string }
		err = json.NewDecoder(response.Body).Decode(&result)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || result.Status != "0" || result.Message != "NOTOK" || (result.Result != "unsupported module" && result.Result != "unsupported action") {
			t.Fatalf("retired %s status=%d result=%+v err=%v", action, response.StatusCode, result, err)
		}
	}
	doJSON(t, client, http.MethodPost, keys+"/"+rotated.Data.Key.Prefix+"/revoke", origin, csrf, nil, http.StatusNoContent, nil)
	doJSON(t, client, http.MethodDelete, keys+"/"+old, origin, csrf, nil, http.StatusNoContent, nil)
	for _, key := range []string{firstKey, rotated.Data.Token} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, root+"/developer/addresses/"+owner.Hex()+"/balance", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-API-Key", key)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("inactive key status=%d", res.StatusCode)
		}
	}

	assertLedgerPages(t, client, origin, old, other, csrf, account)
	doJSON(t, client, http.MethodPost, root+"/auth/logout", origin, csrf, nil, http.StatusNoContent, nil)
	var session gen.AuthSessionResponse
	doJSON(t, client, http.MethodGet, root+"/auth/session", origin, "", nil, http.StatusOK, &session)
	if session.Data.Authenticated {
		t.Fatal("session still active after logout")
	}
	doJSON(t, client, http.MethodGet, root+"/billing/account", origin, "", nil, http.StatusUnauthorized, nil)
}

func assertLedgerPages(t *testing.T, client *http.Client, origin, old, other, csrf string, account gen.BillingAccount) {
	t.Helper()
	root := origin + "/api/v1"
	// The second key paid for nine single reads at two units each.
	charges := map[string]uint64{}
	var debits, credits uint64
	seen := map[string]bool{}
	for path := root + "/billing/usage?limit=7"; path != ""; {
		var page gen.BillingUsageListResponse
		doJSON(t, client, http.MethodGet, path, origin, "", nil, http.StatusOK, &page)
		for _, u := range page.Data {
			if seen[u.Id.String()] || (u.ApiKeyPrefix != old && u.ApiKeyPrefix != other) {
				t.Fatal("duplicate or misattributed usage")
			}
			seen[u.Id.String()] = true
			if u.State == "committed" {
				amount, err := strconv.ParseUint(u.AmountAtomic, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				charges[u.ApiKeyPrefix] += amount
				debits += amount
			}
		}
		path = ""
		if page.Meta.NextCursor != nil {
			path = root + "/billing/usage?limit=7&cursor=" + url.QueryEscape(*page.Meta.NextCursor)
		}
	}
	settled := map[string]bool{}
	for path := root + "/billing/payments?limit=2"; path != ""; {
		var page gen.BillingPaymentListResponse
		doJSON(t, client, http.MethodGet, path, origin, "", nil, http.StatusOK, &page)
		for _, p := range page.Data {
			if p.State != "settled" {
				continue
			}
			if settled[p.Id.String()] || p.AmountAtomic != "100" {
				t.Fatal("duplicate or unexpected deposit")
			}
			settled[p.Id.String()] = true
			credits += 100
		}
		path = ""
		if page.Meta.NextCursor != nil {
			path = root + "/billing/payments?limit=2&cursor=" + url.QueryEscape(*page.Meta.NextCursor)
		}
	}
	after := billingAccount(t, client, origin)
	if charges[old] != 179 || charges[other] != 18 || strconv.FormatUint(debits, 10) != account.TotalDebitAtomic || strconv.FormatUint(credits, 10) != account.TotalCreditAtomic || after.TotalDebitAtomic != account.TotalDebitAtomic || after.AvailableAtomic != account.AvailableAtomic || after.ReservedAtomic != "0" {
		t.Fatalf("statement totals credit=%d debit=%d available=%s reserved=%s", credits, debits, after.AvailableAtomic, after.ReservedAtomic)
	}
	var filtered gen.BillingPaymentListResponse
	doJSON(t, client, http.MethodGet, root+"/admin/billing/payments?state=settled&network=eip155%3A31337", origin, "", nil, http.StatusOK, &filtered)
	for _, payment := range filtered.Data {
		if !settled[payment.Id.String()] || payment.State != "settled" || payment.Network != "eip155:31337" || payment.AmountAtomic != "100" {
			t.Fatal("admin filter disagrees with user payment history")
		}
		delete(settled, payment.Id.String())
	}
	if len(settled) != 0 || filtered.Meta.NextCursor != nil {
		t.Fatal("incomplete filtered administrator history")
	}
	// Retry the same adjustment, then try to reuse its identity for a different amount.
	for i, amount := range []string{"7", "7", "8"} {
		body, err := json.Marshal(gen.BillingAdjustmentRequest{Direction: gen.Credit, AmountAtomic: amount, Reason: "local reconciliation"})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, root+"/admin/billing/accounts/"+account.UserId.String()+"/adjustments", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("X-Request-ID", "local-adjustment-retry")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != []int{200, 200, 409}[i] {
			t.Fatalf("adjustment %d status=%d", i, res.StatusCode)
		}
	}
	after = billingAccount(t, client, origin)
	if after.AvailableAtomic != "410" || after.TotalCreditAtomic != "607" || after.TotalDebitAtomic != "197" || after.ReservedAtomic != "0" {
		t.Fatalf("adjustment after retries: %+v", after)
	}
	t.Log("six filtered payments, one seven-unit adjustment after retry and conflict")
}

// The API performed /verify and /settle. The isolated service must expose
// the same settlement through both lookup contracts without a second debit.
func assertFacilitatorReads(t *testing.T, client *http.Client, origin string, codec *x402wire.Codec, payment topupPayment) {
	t.Helper()
	for _, path := range []string{"/healthz", "/readyz"} {
		doJSON(t, client, http.MethodGet, origin+path, "", "", nil, http.StatusNoContent, nil)
	}
	facilitator, err := x402wire.NewClient(x402wire.ClientOptions{
		BaseURL: origin, UnsafeAllowHTTP: true, AllowedCIDRs: []string{"127.0.0.1/32"},
		Timeout: 5 * time.Second, MaxResponseBytes: 64 << 10, Headers: map[string]string{"Authorization": localFacilitatorAuth},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := facilitator.CheckSupported(t.Context(), "eip155:31337"); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", localFacilitatorAuth)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := io.ReadAll(io.LimitReader(res.Body, 128<<10))
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Contains(metrics, []byte(`etherview_facilitator_chain_healthy{network="eip155:31337"} 1`)) {
		t.Fatalf("chain health metric status=%d err=%v", res.StatusCode, err)
	}

	header := make(http.Header)
	header.Set(x402wire.PaymentSignatureHeader, payment.header)
	signed, err := codec.DecodePaymentSignature(header)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := x402wire.ResultReference(signed, payment.requirement)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := facilitator.PaymentProgress(t.Context(), signed, payment.requirement)
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	result, err := facilitator.PaymentResult(t.Context(), ref)
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if progress.Stage != "confirming" || progress.Transaction == "" || result.Reference != ref || result.State != "succeeded" || result.Evidence == nil || result.Evidence.Transaction != progress.Transaction || result.Evidence.Amount != "100" {
		t.Fatalf("inconsistent settlement progress=%s result=%s", progress.Stage, result.State)
	}
}

func assertOperatorLimits(t *testing.T, client *http.Client, origin string, owner common.Address, limited, verify, independent string) {
	t.Helper()
	for _, probe := range []struct {
		key  string
		want int
	}{{verify, 403}, {limited, 200}, {limited, 429}, {independent, 200}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/api/v1/developer/addresses/"+owner.Hex()+"/balance", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-API-Key", probe.key)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != probe.want {
			t.Fatalf("operator balance status=%d want=%d", res.StatusCode, probe.want)
		}
	}
}
