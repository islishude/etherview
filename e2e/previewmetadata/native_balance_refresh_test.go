//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"context"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
)

type balanceRefresh struct {
	hash             common.Hash
	request, release chan struct{}
}

func (b *balanceRefresh) hold(ctx context.Context) {
	select {
	case b.request <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
	}
}

// Hold a real BAL request open across the reads, then watch the effective
// generation while a replacement commits or both new sources are unavailable.
func (h *harness) verifyBalanceRefresh(ctx context.Context, proxy *balanceRPCProxy, sweep balanceoracle.Oracle, prune bool) int {
	h.t.Helper()
	last := sweep.Samples[len(sweep.Samples)-1]
	hash := common.HexToHash(last.BlockHash)
	reads := 0
	check := func() int64 {
		h.t.Helper()
		r, err := sweep.Compare(func(path string, out any) error { return h.getJSON(ctx, h.apiURL+path, out) })
		if err != nil {
			h.t.Fatal(err)
		}
		reads += r.Matched
		var gen int64
		if err := h.db.QueryRow(ctx, `SELECT b.job_generation FROM effective_native_balances b
   JOIN native_balance_coverage c USING (chain_id) WHERE b.chain_id=48815 AND b.block_hash=$1
   AND b.details->>'source'='bal' AND NULLIF(c.indexed_through,'')::numeric >= b.block_number`, hash.Bytes()).Scan(&gen); err != nil {
			h.t.Fatalf("balance refresh interrupted coverage at %s: %v", last.BlockNumber, err)
		}
		return gen
	}
	before := check()
	wantStatus, wantCode, wantGen := "succeeded", "", before+1
	if prune {
		wantStatus, wantCode, wantGen = "failed", "native_balance_state_diff_unavailable", before
	}
	barrier := &balanceRefresh{hash: hash, request: make(chan struct{}, 1), release: make(chan struct{})}
	proxy.refresh.Store(barrier)
	proxy.prune.Store(prune)
	defer func() {
		proxy.prune.Store(false)
		if proxy.refresh.Swap(nil) != nil {
			close(barrier.release)
		}
	}()
	if _, err := h.project.Run(ctx, "exec", "-T", "api", "/etherview", "reindex", "--config=/etc/etherview/config.yaml",
		"--stage", "native_balance", "--from", last.BlockNumber, "--to", last.BlockNumber, "--allow-finalized",
		"--reason", fmt.Sprintf("Preview BAL refresh %s pruned=%t", last.BlockHash, prune)); err != nil {
		h.t.Fatal(err)
	}
	select {
	case <-barrier.request:
		if gen := check(); gen != before {
			h.t.Fatalf("changed serving generation from %d to %d with BAL pending", before, gen)
		}
		proxy.refresh.Store(nil)
		close(barrier.release)
	case <-ctx.Done():
		h.t.Fatal(ctx.Err())
	case <-time.After(waitTimeout):
		h.t.Fatal("missing BAL request on explicit reindex")
	}
	waitFor(h.t, ctx, "balance refresh "+wantStatus, func() (bool, string, error) {
		if gen := check(); gen != before && gen != wantGen {
			return false, "", fmt.Errorf("unexpected effective generation %d", gen)
		}
		var status, code string
		err := h.db.QueryRow(ctx, `SELECT status, COALESCE(last_error,'') FROM durable_jobs
    WHERE chain_id=48815 AND stage='native_balance' AND stage_version=2 AND payload->>'block_hash'=$1`, last.BlockHash).Scan(&status, &code)
		if status == "succeeded" || status == "failed" {
			if status != wantStatus || code != wantCode {
				return false, status, fmt.Errorf("unexpected refresh result %q", code)
			}
			return true, status, err
		}
		return false, status, err
	})
	if gen := check(); gen != wantGen {
		h.t.Fatalf("after %s refresh effective generation %d, want %d", wantStatus, gen, wantGen)
	}
	return reads
}
