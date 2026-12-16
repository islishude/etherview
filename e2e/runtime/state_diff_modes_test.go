//go:build runtimee2e

package runtimee2e

import (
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
			if mode == "distributed" {
				h.apiService = "api"
				services = []string{"api", "sync", "enrich", "trace"}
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
			for i, flags := range []struct{ trace, diff bool }{
				{false, true}, {false, false}, {true, false}, {true, true},
			} {
				h.enterPhase(fmt.Sprintf("trace=%v diff=%v", flags.trace, flags.diff))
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
					var trace, diff, balance, retained, traceInput, diffInput, terminal bool
					err := h.db.QueryRow(ctx, `
                        SELECT
                          EXISTS(SELECT 1 FROM published_block_stage_results WHERE block_hash=$1 AND stage='trace' AND state='complete'),
                          EXISTS(SELECT 1 FROM published_block_stage_results WHERE block_hash=$1 AND stage='state_diff' AND state='complete'),
                          EXISTS(SELECT 1 FROM effective_native_balances WHERE block_hash=$1 AND details->>'source'='state_diff'),
                          EXISTS(SELECT 1 FROM effective_native_balances WHERE block_number=1 AND details->>'source'='state_diff'),
                          EXISTS(SELECT 1 FROM block_inputs WHERE block_hash=$1 AND kind='trace@4'),
                          EXISTS(SELECT 1 FROM block_inputs WHERE block_hash=$1 AND kind IN ('state_diff@3','full_prestate@1')),
                          EXISTS(SELECT 1 FROM durable_jobs WHERE payload->>'block_hash'='0x'||encode($1,'hex')
                            AND stage='native_balance' AND status IN ('succeeded','failed'))`, hash.Bytes()).Scan(&trace, &diff, &balance, &retained, &traceInput, &diffInput, &terminal)
					return err == nil && terminal && trace == flags.trace && diff == flags.diff && balance == flags.diff && retained && traceInput == flags.trace && diffInput == flags.diff,
						fmt.Sprintf("trace=%v diff=%v balance=%v retained=%v inputs=%v,%v", trace, diff, balance, retained, traceInput, diffInput), err
				})
				if _, err := jobs.NextMsg(5 * time.Second); err != nil {
					t.Fatalf("%s missing jobs wake: %v", h.phase, err)
				}
				if err := jobs.Unsubscribe(); err != nil {
					t.Fatal(err)
				}
				h.compose(ctx, append([]string{"stop", "--timeout", "20"}, services...)...)
				status, err := project.Run(ctx, append([]string{"ps", "--all", "--format", "{{.State}}:{{.ExitCode}}"}, services...)...)
				if err != nil || strings.Count(string(status), "exited:0") != len(services) {
					t.Fatalf("%s shutdown: %s %v", h.phase, status, err)
				}
			}
		})
	}
}
