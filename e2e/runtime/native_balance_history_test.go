//go:build runtimee2e

package runtimee2e

import (
	"context"
	"net/http"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
)

// Anvil mutates accounts after Genesis setup. The first committed transaction
// block is the independent per-address baseline in this fixture. Preview covers
// authenticated Genesis allocation and absence.
func (h *harness) historyOracle(ctx context.Context) balanceoracle.Oracle {
	h.t.Helper()
	oracle, err := balanceoracle.Capture(ctx, h.rpc, h.project.Env["ETHERVIEW_IMAGE"], 1, h.fixture.finalHeight,
		[]common.Address{common.HexToAddress(nativeTransferTarget), common.HexToAddress(h.fixture.accounts[0])})
	if err != nil {
		h.t.Fatal(err)
	}
	h.writeJSONArtifact(h.mode+"-balance-oracle.json", oracle)
	return oracle
}

func (h *harness) assertOfflineHistory(ctx context.Context, oracle balanceoracle.Oracle) {
	h.t.Helper()
	var sources string
	if err := h.db.QueryRow(ctx, `SELECT string_agg(details->>'source',',' ORDER BY block_number)
		FROM effective_native_balances WHERE chain_id=1`).Scan(&sources); err != nil {
		h.t.Fatal(err)
	}
	var covered bool
	if err := h.db.QueryRow(ctx, `SELECT first_gap='' AND highest_indexed_block=$1 FROM native_balance_coverage WHERE chain_id=1`, oracle.Samples[len(oracle.Samples)-1].BlockNumber).Scan(&covered); err != nil || !covered {
		h.t.Fatalf("ordinary balance coverage incomplete, sources=%s err=%v", sources, err)
	}
	counts := func() [4]int64 {
		var n [4]int64
		if err := h.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM native_balance_observations),
			(SELECT count(*) FROM balance_acquisitions),(SELECT count(*) FROM bal_acquisitions),
			(SELECT count(*) FROM account_inputs)`).Scan(&n[0], &n[1], &n[2], &n[3]); err != nil {
			h.t.Fatal(err)
		}
		return n
	}
	// A normal READ COMMITTED query releases its snapshot at statement
	// end but keeps the relation lock until the transaction ends. Both
	// monitor boundaries must work while other processes read coverage.
	reader, err := h.db.Begin(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `SELECT 1 FROM native_balance_publications LIMIT 1`); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.db.Exec(ctx, balanceoracle.InstallWriteMonitor(1, 1, h.fixture.finalHeight)); err != nil {
		h.t.Fatal(err)
	}
	before := counts()
	attempts := h.rpcProxy.balanceRequests.Load()
	allRequests := h.rpcProxy.executionRequests.Load()
	result, err := oracle.Compare(func(path string, response any) error { return h.getJSON(ctx, path, response) })
	response := h.requireHTTPStatus(ctx, "/api/v1/addresses/"+nativeTransferTarget+"/balance?block_hash="+h.fixture.orphanHash, http.StatusNotFound)
	_ = response.Body.Close()
	after := counts()
	var writes map[string]int64
	if err := h.db.QueryRow(ctx, `SELECT balance_monitor.stop()`).Scan(&writes); err != nil {
		h.t.Fatal(err)
	}
	delta := h.rpcProxy.balanceRequests.Load() - attempts
	h.writeJSONArtifact(h.mode+"-balance-offline.json", map[string]any{
		"queries": result, "sources_by_height": sources, "before": before, "after": after, "committed_writes": writes,
		"execution_requests_including_background": h.rpcProxy.executionRequests.Load() - allRequests,
		"balance_rpc_attempts":                    delta, "orphan_status": response.StatusCode,
	})
	if err != nil || before != after || len(writes) != 0 || delta != 0 {
		h.t.Fatalf("offline history failed: %v, counts %v -> %v, writes %v, balance RPC attempts %d", err, before, after, writes, delta)
	}
}
