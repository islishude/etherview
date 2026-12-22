//go:build runtimee2e

package runtimee2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/testcompose"
	"github.com/nats-io/nats.go"
)

// Restart against the same database so disabled workers cannot silently
// erase previously published history. Each new block contains one transfer.
func TestProductionTraceAndStateDiffModes(t *testing.T) {
	root := repositoryRoot(t)
	base := uint64(time.Now().UTC().Truncate(time.Hour).Unix())
	for _, mode := range []string{"monolith", "distributed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			project := testcompose.NewQuiet(root, testcompose.UniqueProjectName("etherview-trace-"+mode), "deploy/compose.yaml", "e2e/runtime/compose.yaml", "e2e/runtime/state_diff_modes.compose.yaml")
			project.Profiles = []string{mode}
			project.Env = runtimeEnvironment(root, base, false)
			project.Env["ETHERVIEW_RUNTIME_FEATURE_ENS"] = "false"
			artifacts, err := os.MkdirTemp("", "etherview-trace-"+mode+"-")
			if err != nil {
				t.Fatal(err)
			}
			h := &harness{t: t, root: root, mode: mode, project: project, apiService: "etherview", http: &http.Client{Timeout: 5 * time.Second}, artifacts: artifacts}
			t.Cleanup(func() {
				if !h.cleanup() {
					t.Fail()
				}
			})
			services := []string{"etherview"}
			maintenance := "etherview"
			if mode == "distributed" {
				h.apiService = "api"
				maintenance = "maintenance"
				services = []string{"api", "sync", "enrich", "trace", maintenance}
			}
			if err := project.Up(ctx, "runtime-fixture", "nats"); err != nil {
				t.Fatal(err)
			}
			broker, err := project.Port(ctx, "nats", 4222)
			if err != nil {
				t.Fatal(err)
			}
			var observer *nats.Conn
			waitFor(t, ctx, "jobs wake observer", func() (bool, string, error) {
				observer, err = nats.Connect("nats://"+broker, nats.Timeout(time.Second))
				return err == nil, fmt.Sprint(err), nil
			})
			t.Cleanup(observer.Close)
			binding, err := project.Port(ctx, "runtime-fixture", 8545)
			if err != nil {
				t.Fatal(err)
			}
			h.rpc, err = rpc.DialContext(ctx, "http://"+binding)
			if err != nil {
				t.Fatal(err)
			}
			h.rpcProxy = startReceiptProxy(t, "http://"+binding)
			project.Env["ETHERVIEW_RUNTIME_RPC_URL"] = h.rpcProxy.containerURL()
			project.Env["ETHERVIEW_CHAIN_GENESIS_HASH"] = h.latestBlock(ctx).Hash
			var accounts []string
			h.rpcCall(ctx, &accounts, "eth_accounts")
			h.startDeadlockGuard(ctx)
			var missing uint64
			profiles := []struct{ trace, diff, rejected bool }{
				{false, true, false}, {false, false, false}, {true, false, false},
				{true, true, true}, {true, true, false},
			}
			for i, flags := range profiles {
				h.rpcProxy.rejectStateDiff.Store(flags.rejected)
				supported := flags.diff && !flags.rejected
				h.enterPhase(fmt.Sprintf("trace=%v diff=%v rejected=%v", flags.trace, flags.diff, flags.rejected))
				project.Env["ETHERVIEW_RUNTIME_FEATURE_TRACE"] = strconv.FormatBool(flags.trace)
				project.Env["ETHERVIEW_RUNTIME_FEATURE_STATE_DIFF"] = strconv.FormatBool(flags.diff)
				args := []string{"up", "-d", "--wait", "--wait-timeout", "90"}
				if i > 0 {
					args = append(args, "--no-deps")
				}
				h.compose(ctx, append(args, services...)...)
				h.connectDatabase(ctx)
				h.resolveAPI(ctx)
				h.waitReady(ctx)
				// Observe a fresh job hint from the production dispatcher in
				// every mode, including when the Trace role is idle.
				jobs, err := observer.SubscribeSync(project.Env["ETHERVIEW_ADAPTER_NAMESPACE"] + ".1.wake.jobs")
				if err != nil {
					t.Fatal(err)
				}
				if err := observer.Flush(); err != nil {
					t.Fatal(err)
				}
				h.sendTransaction(ctx, map[string]any{"from": accounts[0], "to": nativeTransferTarget, "value": "0xb", "gas": "0x5208", "gasPrice": "0x3b9aca00"})
				h.mine(ctx, base+uint64(i)+1)
				hash := common.HexToHash(h.latestBlock(ctx).Hash)
				waitFor(t, ctx, h.phase, func() (bool, string, error) {
					var trace, diff, balance, retained, traceInput, diffInput, traceJob, diffJob, terminal bool
					err := h.db.QueryRow(ctx, `
                        SELECT
                          EXISTS(SELECT 1 FROM published_block_stage_results WHERE block_hash=$1 AND stage='trace' AND state='complete'),
                          EXISTS(SELECT 1 FROM published_block_stage_results WHERE block_hash=$1 AND stage='state_diff' AND state='complete'),
                          EXISTS(SELECT 1 FROM effective_native_balances WHERE block_hash=$1 AND details->>'source'='state_diff'),
                          EXISTS(SELECT 1 FROM effective_native_balances WHERE block_number=1 AND details->>'source'='state_diff'),
                          EXISTS(SELECT 1 FROM block_inputs WHERE block_hash=$1 AND kind='trace@4'),
                          EXISTS(SELECT 1 FROM block_inputs WHERE block_hash=$1 AND kind IN ('state_diff@3','full_prestate@1')),
                          EXISTS(SELECT 1 FROM durable_jobs WHERE payload->>'block_hash'='0x'||encode($1,'hex') AND stage='trace'),
                          EXISTS(SELECT 1 FROM durable_jobs WHERE payload->>'block_hash'='0x'||encode($1,'hex') AND stage='state_diff'),
                          EXISTS(SELECT 1 FROM durable_jobs WHERE payload->>'block_hash'='0x'||encode($1,'hex')
                            AND stage='native_balance' AND status IN ('succeeded','failed'))`, hash.Bytes()).Scan(&trace, &diff, &balance, &retained, &traceInput, &diffInput, &traceJob, &diffJob, &terminal)
					return err == nil && terminal && trace == flags.trace && diff == supported && balance == supported && retained &&
							traceInput == flags.trace && diffInput == flags.diff && traceJob == flags.trace && diffJob == flags.diff,
						fmt.Sprintf("trace=%v diff=%v balance=%v retained=%v inputs=%v,%v jobs=%v,%v", trace, diff, balance, retained, traceInput, diffInput, traceJob, diffJob), err
				})
				if _, err := jobs.NextMsg(5 * time.Second); err != nil {
					t.Fatalf("%s missing jobs wake: %v", h.phase, err)
				}
				if err := jobs.Unsubscribe(); err != nil {
					t.Fatal(err)
				}
				if flags.rejected {
					missing = uint64(i) + 1
					h.checkStateDiffCapability(ctx, missing, "unavailable")
				} else if missing != 0 {
					h.checkStateDiffCapability(ctx, missing, "complete")
					number := strconv.FormatUint(missing, 10)
					h.compose(ctx, "exec", "-T", maintenance, "/etherview", "reindex", "--config=/etc/etherview/config.yaml", "--stage", "state_diff", "--from", number, "--to", number, "--allow-finalized", "--reason", "recover unavailable prestate")
					waitFor(t, ctx, "balance wake after restored provider", func() (bool, string, error) {
						var recovered bool
						err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM effective_native_balances WHERE chain_id=1 AND block_number=$1 AND details->>'source'='state_diff' AND details->>'state_diff_generation'='2')`, missing).Scan(&recovered)
						return recovered, number, err
					})
					if mode == "distributed" {
						h.checkTraceWake(ctx, base+uint64(len(profiles)))
					}
				}
				h.compose(ctx, append([]string{"stop", "--timeout", "20"}, services...)...)
				status, err := project.Run(ctx, append([]string{"ps", "--all", "--format", "{{.State}}:{{.ExitCode}}"}, services...)...)
				if err != nil || strings.Count(string(status), "exited:0") != len(services) {
					t.Fatalf("%s shutdown: %s %v", h.phase, status, err)
				}
			}
			// All roles are stopped. Make the next startup disagree with the
			// database and leave a capability value the enabled role would replace.
			if _, err := h.db.Exec(ctx, `UPDATE chain_fork_schedules SET amsterdam_time=1 WHERE chain_id=1;
                                     UPDATE sync_capabilities SET trace='unavailable' WHERE chain_id=1`); err != nil {
				t.Fatal(err)
			}
			role := "etherview"
			if mode == "distributed" {
				role = "sync"
			}
			startup, cancel := context.WithTimeout(ctx, 30*time.Second)
			output, startErr := project.Run(startup, "run", "--rm", "--no-deps", role)
			cancel()
			if startErr == nil || !strings.Contains(string(output), "inconsistent chain fork schedule") {
				t.Fatalf("expected Amsterdam activation conflict, got %s", output)
			}
			var capability string
			if err := h.db.QueryRow(ctx, `SELECT trace FROM sync_capabilities WHERE chain_id=1`).Scan(&capability); err != nil || capability != "unavailable" {
				t.Fatalf("rejected startup changed capability to %q: %v", capability, err)
			}

		})
	}
}

func (h *harness) checkStateDiffCapability(ctx context.Context, number uint64, want string) {
	h.t.Helper()
	var capability, code string
	err := h.db.QueryRow(ctx, `SELECT s.state_diff,i.error_code FROM sync_capabilities s
 JOIN canonical_blocks c USING(chain_id)
 JOIN block_inputs i ON i.chain_id=c.chain_id AND i.block_hash=c.block_hash AND i.block_number=c.number
 WHERE s.chain_id=1 AND c.number=$1 AND i.kind='state_diff@3'`, number).Scan(&capability, &code)
	if err != nil || capability != want || code != "trace_input_unavailable" {
		h.t.Fatalf("startup capability=%q want %q, previous input=%q: %v", capability, want, code, err)
	}
}

// Isolate the Trace service from local fan-out and make its fallback poll
// longer than the test deadline. Empty blocks need no input retry. Observe
// two successive publications so the startup claim cannot satisfy the test.
func (h *harness) checkTraceWake(ctx context.Context, base uint64) {
	h.t.Helper()
	h.enterPhase("distributed NATS State Diff wake")
	h.project.Env["ETHERVIEW_RUNTIME_TRACE_POLL"] = "1h"
	h.compose(ctx, "up", "-d", "--no-deps", "--wait", "trace")
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for i := uint64(1); i <= 2; i++ {
		h.mine(ctx, base+i)
		hash := common.HexToHash(h.latestBlock(ctx).Hash)
		waitFor(h.t, ctx, h.phase, func() (bool, string, error) {
			var published bool
			err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM effective_balance_state_diffs WHERE chain_id=1 AND block_hash=$1)`, hash.Bytes()).Scan(&published)
			return published, hash.Hex(), err
		})
	}
}
