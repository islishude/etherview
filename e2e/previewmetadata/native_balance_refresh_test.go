//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
)

// Keep the published fallback block, then index a new transfer solely from
// BAL. Its ordinary reindex will have neither a body nor a retained State Diff.
func (h *harness) disableNewDiff(ctx context.Context, layout string) {
	h.t.Helper()
	roles := []string{"api"}
	if layout == "distributed" {
		roles = append(roles, "sync", "enrich", "trace")
	}
	config := "services:\n"
	for _, service := range roles {
		config += "  " + service + ":\n    environment:\n      ETHERVIEW_FEATURE_STATE_DIFF: \"false\"\n"
	}
	path := filepath.Join(h.artifacts, layout+"-no-diff.yaml")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		h.t.Fatal(err)
	}
	files := h.project.Files
	h.project.Files = append(files, path)
	defer func() { h.project.Files = files }()
	args := []string{"up", "-d", "--no-build", "--no-deps", "--wait", "--wait-timeout", "180"}
	if _, err := h.project.Run(ctx, append(args, roles...)...); err != nil {
		h.t.Fatal(err)
	}
}

type balanceRefresh struct {
	hash             common.Hash
	request, release chan struct{}
}

// Hold the real BAL request open across a pair of reads. Check again as the
// worker processes the unavailable response and commits a failed attempt.
func (h *harness) verifyBalanceRefresh(ctx context.Context, proxy *balanceRPCProxy, oracle balanceoracle.Oracle, recipient common.Address) int {
	h.t.Helper()
	last := oracle.Samples[len(oracle.Samples)-1]
	sweep := balanceoracle.Oracle{}
	for _, sample := range oracle.Samples {
		if sample.BlockHash == last.BlockHash && sample.Address == recipient.Hex() {
			sweep.Samples = append(sweep.Samples, sample)
		}
	}
	if len(sweep.Samples) != 1 {
		h.t.Fatal("missing independent refresh sample")
	}
	hash := common.HexToHash(last.BlockHash)
	var gen int64
	if err := h.db.QueryRow(ctx, `SELECT job_generation FROM effective_native_balances
		WHERE chain_id=48815 AND block_hash=$1 AND details->>'source'='bal'`, hash.Bytes()).Scan(&gen); err != nil {
		h.t.Fatal(err)
	}
	reads := 0
	check := func() {
		h.t.Helper()
		r, err := sweep.Compare(func(path string, out any) error { return h.getJSON(ctx, h.apiURL+path, out) })
		if err != nil {
			h.t.Fatal(err)
		}
		reads += r.Matched
		var ok bool
		if err := h.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM effective_native_balances b
			JOIN native_balance_coverage c USING (chain_id) WHERE b.chain_id=48815 AND b.block_hash=$1
			AND b.job_generation=$2 AND NULLIF(c.indexed_through,'')::numeric >= b.block_number)`, hash.Bytes(), gen).Scan(&ok); err != nil || !ok {
			h.t.Fatalf("balance refresh interrupted coverage at %s: %v", last.BlockNumber, err)
		}
	}
	check()
	barrier := &balanceRefresh{hash: hash, request: make(chan struct{}, 1), release: make(chan struct{})}
	proxy.refresh.Store(barrier)
	proxy.prune.Store(true)
	defer func() {
		proxy.prune.Store(false)
		if proxy.refresh.Swap(nil) != nil {
			close(barrier.release)
		}
	}()
	if _, err := h.project.Run(ctx, "exec", "-T", "api", "/etherview", "reindex", "--config=/etc/etherview/config.yaml",
		"--stage", "native_balance", "--from", last.BlockNumber, "--to", last.BlockNumber, "--allow-finalized",
		"--reason", "Preview balance refresh "+last.BlockHash); err != nil {
		h.t.Fatal(err)
	}
	select {
	case <-barrier.request:
		check()
		proxy.refresh.Store(nil)
		close(barrier.release)
	case <-ctx.Done():
		h.t.Fatal(ctx.Err())
	case <-time.After(waitTimeout):
		h.t.Fatal("missing BAL request on explicit reindex")
	}
	waitFor(h.t, ctx, "failed refresh with prior BAL still effective", func() (bool, string, error) {
		check()
		var status, code string
		err := h.db.QueryRow(ctx, `SELECT status, COALESCE(last_error,'') FROM durable_jobs
			WHERE chain_id=48815 AND stage='native_balance' AND stage_version=2 AND payload->>'block_hash'=$1`, last.BlockHash).Scan(&status, &code)
		if status == "succeeded" || status == "failed" && code != "native_balance_state_diff_unavailable" {
			return false, status, fmt.Errorf("unexpected refresh result %q", code)
		}
		return status == "failed", status, err
	})
	check()
	return reads
}
