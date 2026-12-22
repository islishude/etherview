//go:build runtimee2e && rustacke2e

package x402locale2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/billing/x402wire"
	"github.com/jackc/pgx/v5/pgxpool"
	x402 "github.com/x402-foundation/x402/go/v2"
	"github.com/x402-foundation/x402/go/v2/mechanisms/evm"
	"gopkg.in/yaml.v3"
)

// Only the facilitator uses this proxy; independent chain evidence bypasses it.
// An armed proxy broadcasts the exact bytes, then loses the response.
func (h *rustackHarness) installProxy(t *testing.T, artifacts string) {
	t.Helper()
	binding, err := h.project.Port(t.Context(), "anvil", 8545)
	if err != nil {
		t.Fatal(err)
	}
	upstream := "http://" + binding
	client := &http.Client{Timeout: 15 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if e != nil {
			http.Error(w, "request", http.StatusBadRequest)
			return
		}
		var request struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &request) != nil {
			http.Error(w, "request", http.StatusBadRequest)
			return
		}
		req, e := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream, bytes.NewReader(body))
		if e != nil {
			http.Error(w, "request", http.StatusBadRequest)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		response, e := client.Do(req)
		if e != nil {
			http.Error(w, "upstream", http.StatusServiceUnavailable)
			return
		}
		defer func() { _ = response.Body.Close() }()
		data, e := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		if e != nil {
			http.Error(w, "upstream", http.StatusServiceUnavailable)
			return
		}
		if request.Method == "eth_sendRawTransaction" && h.dropBroadcast.Load() {
			http.Error(w, "lost broadcast response", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(data)
	}))
	_ = server.Listener.Close()
	server.Listener, err = net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(server.Close)
	endpoint := fmt.Sprintf("http://host.docker.internal:%d", server.Listener.Addr().(*net.TCPAddr).Port)
	path := filepath.Join(artifacts, "facilitator.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	config["chains"].([]any)[0].(map[string]any)["rpc"] = map[string]any{"url": endpoint, "allow_insecure_http": true}
	data, err = yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
}

func rustackDB(t *testing.T, h *rustackHarness, database string) *pgxpool.Pool {
	t.Helper()
	binding, err := h.project.Port(t.Context(), "postgres", 5432)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig("postgres://etherview:etherview-x402-local@" + binding + "/etherview?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = database
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	db, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// Only the disposable Postgres service sees the dumps. No API, worker or
// facilitator connects to either restored database.
func restoreRustackLedger(t *testing.T, h *rustackHarness, name string) *pgxpool.Pool {
	t.Helper()
	h.run(t, "exec", "-T", "postgres", "createdb", "-U", "etherview", name)
	h.run(t, "exec", "-T", "postgres", "pg_restore", "-U", "etherview", "--exit-on-error", "-d", name, "/tmp/"+name+".dump")
	return rustackDB(t, h, name)
}

func assertRustackRecovery(t *testing.T, h *rustackHarness, codec *x402wire.Codec, owner common.Address) {
	t.Helper()
	chain := h.chains[0]
	pending := authorizeTopup(t, h.client, chain, codec, h.origin, h.csrf, owner, "eip3009", "100")
	if err := chain.Client().CallContext(t.Context(), nil, "evm_setAutomine", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = chain.Client().CallContext(ctx, nil, "evm_setAutomine", true)
	})
	h.dropBroadcast.Store(true)
	response := postTopupPayment(t, h.client, h.origin, h.csrf, pending.intentID, pending.header)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatal("uncertain broadcast reported settled")
	}
	db := rustackDB(t, h, "etherview")
	var id, broadcast string
	var hash, raw []byte
	var nonce uint64
	if err := db.QueryRow(t.Context(), `SELECT authorization_id, transaction_hash, raw_transaction, nonce::text::bigint, broadcast_status FROM facilitator_settlements WHERE state='signed'`).Scan(&id, &hash, &raw, &nonce, &broadcast); err != nil {
		t.Fatal(err)
	}
	if broadcast != "unknown" || len(hash) != 32 || len(raw) == 0 {
		t.Fatalf("missing unknown broadcast evidence: %s", broadcast)
	}
	tx, pendingOnChain, err := chain.TransactionByHash(t.Context(), common.BytesToHash(hash))
	if err != nil || !pendingOnChain || tx.Nonce() != nonce {
		t.Fatalf("broadcast never reached Anvil: pending=%v err=%v", pendingOnChain, err)
	}
	if account := billingAccount(t, h.client, h.origin); account.TotalCreditAtomic != "700" {
		t.Fatalf("unknown transaction credited: %+v", account)
	}
	h.run(t, "stop", "x402-facilitator")
	h.run(t, "exec", "-T", "postgres", "pg_dump", "-U", "etherview", "-Fc", "-f", "/tmp/pending.dump", "etherview")
	h.dropBroadcast.Store(false)
	if err = chain.Client().CallContext(t.Context(), nil, "evm_mine"); err != nil {
		t.Fatal(err)
	}
	if err = chain.Client().CallContext(t.Context(), nil, "evm_setAutomine", true); err != nil {
		t.Fatal(err)
	}
	h.run(t, "up", "-d", "--no-build", "--no-deps", "--wait", "x402-facilitator")
	deadline := time.Now().Add(30 * time.Second)
	for {
		var state string
		if err = db.QueryRow(t.Context(), `SELECT state FROM facilitator_settlements WHERE authorization_id=$1`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal recovery state=%s", state)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var afterRaw, afterHash []byte
	var afterNonce uint64
	if err = db.QueryRow(t.Context(), `SELECT raw_transaction,transaction_hash,nonce::text::bigint FROM facilitator_settlements WHERE authorization_id=$1`, id).Scan(&afterRaw, &afterHash, &afterNonce); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, afterRaw) || !bytes.Equal(hash, afterHash) || nonce != afterNonce {
		t.Fatal("restart replaced immutable transaction")
	}
	var intent gen.BillingTopupIntentResponse
	doJSON(t, h.client, http.MethodGet, h.origin+"/api/v1/billing/topup-intents/"+pending.intentID, h.origin, "", nil, http.StatusOK, &intent)
	if intent.Data.PaymentId == nil || intent.Data.TransactionHash == nil || *intent.Data.TransactionHash != common.BytesToHash(hash).Hex() {
		t.Fatalf("intent lost exact transaction: %+v", intent.Data)
	}
	waitTopupCredit(t, h.client, h.origin, h.csrf, pending.intentID)
	assertRustackReplay(t, h, pending)
	// A backup behind the payment chain must retain the unresolved obligation,
	// even though the original service has already credited the receipt.
	copyDB := restoreRustackLedger(t, h, "pending")
	var unresolved int
	err = copyDB.QueryRow(t.Context(), `SELECT count(*)
		FROM billing_topup_intents i
		JOIN billing_payments p ON p.id=i.active_payment_id AND p.topup_intent_id=i.id
		JOIN facilitator_settlements s ON s.authorization_id=p.authorization_id AND s.network=p.network
		JOIN billing_accounts a ON a.user_id=i.user_id AND a.chain_id=i.chain_id
		WHERE i.id=$1 AND i.state='settling' AND p.state='settling'
		  AND s.state='signed' AND s.broadcast_status='unknown'
		  AND s.transaction_hash=$2 AND s.raw_transaction=$3 AND s.nonce=$4
		  AND a.total_credit_atomic=700 AND a.total_debit_atomic=2
		  AND NOT EXISTS (SELECT FROM billing_account_entries WHERE source_id=p.id)`,
		pending.intentID, hash, raw, nonce).Scan(&unresolved)
	if err != nil || unresolved != 1 {
		t.Fatalf("restored pending obligation: count=%d err=%v", unresolved, err)
	}
	t.Logf("uncertain broadcast recovered unchanged hash=%s nonce=%d; one-shot credit and replay passed", common.BytesToHash(hash), nonce)
}

func reconcileRustack(t *testing.T, h *rustackHarness) {
	t.Helper()
	h.run(t, "exec", "-T", "postgres", "pg_dump", "-U", "etherview", "-Fc", "-f", "/tmp/credited.dump", "etherview")
	db := restoreRustackLedger(t, h, "credited")
	rows, err := db.Query(t.Context(), `SELECT s.network,s.raw_transaction,s.transaction_hash,s.nonce::text::bigint
		FROM facilitator_settlements s
		JOIN billing_payments p ON p.authorization_id=s.authorization_id AND p.network=s.network
		  AND p.transaction_hash=s.transaction_hash AND p.request_digest=s.request_digest
		JOIN billing_topup_intents i ON i.id=p.topup_intent_id AND i.active_payment_id=p.id
		  AND i.network=p.network AND i.transaction_hash=p.transaction_hash
		  AND i.user_id=p.user_id AND i.chain_id=p.chain_id AND i.amount_atomic=p.amount_atomic
		JOIN billing_account_entries e ON e.source_id=p.id AND e.user_id=i.user_id AND e.chain_id=i.chain_id
		  AND e.kind='topup' AND e.direction='credit' AND e.amount_atomic=i.credit_amount_atomic
		WHERE s.state='succeeded' AND p.state='settled' AND i.state='credited'
		ORDER BY s.network,s.nonce`)
	if err != nil {
		t.Fatal(err)
	}
	type record struct {
		network   string
		raw, hash []byte
		nonce     uint64
	}
	var records []record
	for rows.Next() {
		var r record
		if err = rows.Scan(&r.network, &r.raw, &r.hash, &r.nonce); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		records = append(records, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	var failedUnsigned, outstanding int
	if err = db.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE state='failed' AND raw_transaction IS NULL), count(*) FILTER (WHERE state IN ('reserved','signed','reconciling') OR (state='failed' AND raw_transaction IS NOT NULL)) FROM facilitator_settlements`).Scan(&failedUnsigned, &outstanding); err != nil {
		t.Fatal(err)
	}
	if failedUnsigned != 1 || outstanding != 0 {
		t.Fatalf("KMS failure/recovery journal: unsigned failures=%d outstanding=%d", failedUnsigned, outstanding)
	}
	// The database cursor is closed before independent RPC calls.
	counts := map[string]uint64{}
	for _, r := range records {
		i := 0
		if r.network == "eip155:31338" {
			i = 1
		} else if r.network != "eip155:31337" {
			t.Fatal("unexpected network")
		}
		var tx types.Transaction
		if err = tx.UnmarshalBinary(r.raw); err != nil {
			t.Fatal(err)
		}
		hash := common.BytesToHash(r.hash)
		sender, e := types.Sender(types.LatestSignerForChainID(tx.ChainId()), &tx)
		if e != nil || sender != h.signer || tx.Hash() != hash || tx.Nonce() != r.nonce || r.nonce != counts[r.network] {
			t.Fatalf("journal signer/hash/nonce mismatch: %v", e)
		}
		receipt, e := h.chains[i].TransactionReceipt(t.Context(), hash)
		if e != nil || receipt.Status != types.ReceiptStatusSuccessful {
			t.Fatalf("receipt mismatch: %v", e)
		}
		transfers := 0
		for _, log := range receipt.Logs {
			if log.Address == common.HexToAddress(tokenAddress) && len(log.Topics) == 3 && log.Topics[0] == crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)")) && common.BytesToAddress(log.Topics[2].Bytes()) == common.HexToAddress(recipientAddress) {
				if common.BytesToHash(log.Data).Big().Uint64() != 100 {
					t.Fatal("transfer amount mismatch")
				}
				transfers++
			}
		}
		if transfers != 1 {
			t.Fatalf("expected one transfer, got %d", transfers)
		}
		counts[r.network]++
	}
	if len(records) != 8 || counts["eip155:31337"] != 6 || counts["eip155:31338"] != 2 {
		t.Fatalf("journal counts=%v", counts)
	}
	for i, chain := range h.chains {
		expected := []string{"600", "200"}[i]
		if tokenUint(t, chain, "balanceOf", common.HexToAddress(recipientAddress)).String() != expected {
			t.Fatal("token balance mismatch")
		}
		nonce, e := chain.NonceAt(t.Context(), h.signer, nil)
		if e != nil || nonce != counts[fmt.Sprintf("eip155:%d", 31337+i)] {
			t.Fatal("chain nonce mismatch", e)
		}
	}
	var credit, debit, reserved string
	if err = db.QueryRow(t.Context(), `SELECT total_credit_atomic::text,total_debit_atomic::text,reserved_atomic::text FROM billing_accounts`).Scan(&credit, &debit, &reserved); err != nil {
		t.Fatal(err)
	}
	var entries, unique int
	var sum string
	if err = db.QueryRow(t.Context(), `SELECT count(*),count(DISTINCT source_id),sum(amount_atomic)::text FROM billing_account_entries WHERE kind='topup' AND direction='credit'`).Scan(&entries, &unique, &sum); err != nil {
		t.Fatal(err)
	}
	var debitEntries int
	var debitSum string
	if err = db.QueryRow(t.Context(), `SELECT count(*),sum(amount_atomic)::text FROM billing_account_entries WHERE kind='usage' AND direction='debit'`).Scan(&debitEntries, &debitSum); err != nil {
		t.Fatal(err)
	}
	if debitEntries != 1 || debitSum != "2" {
		t.Fatalf("priced usage ledger mismatch: entries=%d sum=%s", debitEntries, debitSum)
	}
	account := billingAccount(t, h.client, h.origin)
	if credit != "800" || debit != "2" || reserved != "0" || entries != 8 || unique != 8 || sum != "800" || account.TotalCreditAtomic != credit || account.TotalDebitAtomic != debit || account.AvailableAtomic != "798" {
		t.Fatalf("writer/API/ledger mismatch: credit=%s debit=%s reserved=%s entries=%d unique=%d sum=%s account=%+v", credit, debit, reserved, entries, unique, sum, account)
	}
	t.Log("pending and credited backups restored offline, independent receipts, transfer logs, journal bytes/sender/nonces, 8 unique credits=800 and priced debit=2 reconciled")
}

// A KMS outage after entering settlement leaves a valid authorization unresolved.
// It may fail only after a canonical block proves expiry with the nonce unused.
func waitUnsignedAuthorizationExpiry(t *testing.T, h *rustackHarness, payment topupPayment) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(payment.header)
	if err != nil {
		t.Fatal(err)
	}
	var payload x402.PaymentPayload
	if err = json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	authorization, err := evm.PayloadFromMap(payload.Payload)
	if err != nil {
		t.Fatal(err)
	}
	expiry, err := strconv.ParseInt(authorization.Authorization.ValidBefore, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(75 * time.Second)
	mined := false
	for time.Now().Before(deadline) {
		if !mined && time.Now().Unix() > expiry {
			if err = h.chains[0].Client().CallContext(t.Context(), nil, "evm_mine"); err != nil {
				t.Fatal(err)
			}
			mined = true
		}
		var intent gen.BillingTopupIntentResponse
		doJSON(t, h.client, http.MethodGet, h.origin+"/api/v1/billing/topup-intents/"+payment.intentID, h.origin, "", nil, http.StatusOK, &intent)
		if intent.Data.TransactionHash != nil || intent.Data.State == "credited" {
			t.Fatal("KMS outage submitted or credited a payment", intent.Data)
		}
		if intent.Data.State == "failed" {
			if !mined {
				t.Fatal("unexpired authorization was rejected")
			}
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("expired unused authorization not reconciled")
}
