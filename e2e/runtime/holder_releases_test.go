//go:build runtimee2e

package runtimee2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/testcompose"
	"gopkg.in/yaml.v3"
)

// Anvil exposes a finalized block behind the live head. This fixed allocation
// has no Transfer logs, so the roster must use the configured initial accounts.
func TestProductionReviewedHolder(t *testing.T) {
	for _, mode := range []string{"monolith", "distributed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			h := newAllocationHarness(t, mode, uint64(time.Now().Unix()))
			project := h.project
			token := common.HexToAddress("0x1111111111111111111111111111111111111111")
			owner := common.HexToAddress("0x2222222222222222222222222222222222222222")
			// totalSupply() = 1. balanceOf(a) = (a == owner). All other
			// selectors return zero. There is no mutable storage or delegate.
			code := common.FromHex("0x5f3560e01c806318160ddd14906370a082311460043573" + strings.TrimPrefix(owner.Hex(), "0x") + "1416175f5260205ff3")
			project.Env["ETHERVIEW_CONFIG_FILE"] = holderRuntimeConfig(t, project.Env["ETHERVIEW_CONFIG_FILE"], config.HolderRule{
				ChainID: 1, Token: token, RuntimeCodeHash: crypto.Keccak256Hash(code), Review: "runtime-fixed-allocation", InitialHolders: []common.Address{owner, token},
			})
			maintenance := "etherview"
			if mode == "distributed" {
				maintenance = "maintenance"
			}
			h.enableDeveloperReads()
			h.enterPhase("fixed allocation and finalized prefix")
			h.startAllocationNode()
			var accepted any
			h.rpcCall(ctx, &accepted, "anvil_setCode", token, fmt.Sprintf("0x%x", code))
			h.rpcCall(ctx, &accepted, "anvil_mine", "0x4")
			var target rpcBlock
			h.rpcCall(ctx, &target, "eth_getBlockByNumber", "finalized", false)
			if target.Number != "0x2" {
				t.Fatalf("expected finalized prefix at block 2, got %+v", target)
			}
			h.startTopology(ctx)
			h.connectDatabase(ctx)
			h.resolveAPI(ctx)
			h.waitReady(ctx)

			h.enterPhase("confirmed roster and audited refresh")
			path := "/api/v1/tokens/" + token.Hex() + "/holders"
			awaitRelease := func(previous string) string {
				t.Helper()
				var count gen.TokenHolderCountResponse
				waitFor(t, ctx, "confirmed count", func() (bool, string, error) {
					err := h.getJSON(ctx, path+"/count", &count)
					return err == nil && count.Meta.ReleaseId != previous, fmt.Sprintf("id=%s error=%v", count.Meta.ReleaseId, err), nil
				})
				if count.Data.HolderCount != "1" || count.Meta.TotalSupply != "1" || count.Meta.SnapshotBlockHash != target.Hash || count.Meta.SnapshotBlockNumber != "2" {
					t.Fatalf("wrong confirmed count %+v", count)
				}
				return count.Meta.ReleaseId
			}
			first := awaitRelease("")
			h.compose(ctx, "exec", "-T", maintenance, "/etherview", "reindex", "--config=/etc/etherview/config.yaml", "--stage", "holder", "--from", "0", "--to", "2", "--allow-finalized", "--reason", "review initial distribution")
			second := awaitRelease(first)
			for _, id := range []string{first, second} {
				for _, path := range []string{path, "/api/v1/developer/tokens/" + token.Hex() + "/holders"} {
					var page gen.TokenHolderListResponse
					var count gen.TokenHolderCountResponse
					h.mustGetJSON(ctx, path+"/count?release_id="+id, &count)
					if count.Meta.ReleaseId != id || count.Data.HolderCount != "1" || count.Meta.TotalSupply != "1" {
						t.Fatalf("release %s count=%+v", id, count)
					}
					h.mustGetJSON(ctx, path+"?release_id="+id, &page)
					if page.Meta.ReleaseId != id || page.Meta.SnapshotBlockHash != target.Hash || len(page.Data) != 1 || page.Data[0].HolderAddress != owner.Hex() || page.Data[0].Balance != "1" {
						t.Fatalf("release %s returned %+v", id, page)
					}
				}
			}
		})
	}
}

func holderRuntimeConfig(t *testing.T, path string, rule config.HolderRule) string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(src, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["holders"] = []config.HolderRule{rule}
	content, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(dst, content, 0o444); err != nil {
		t.Fatal(err)
	}
	return dst
}

func newAllocationHarness(t *testing.T, mode string, timestamp uint64) *harness {
	t.Helper()
	root := repositoryRoot(t)
	project := testcompose.NewQuiet(root, testcompose.UniqueProjectName("etherview-allocated-"+mode), "deploy/compose.yaml", "e2e/runtime/compose.yaml")
	project.Profiles = []string{mode}
	project.Env = runtimeEnvironment(root, timestamp, false)
	project.Env["ETHERVIEW_RUNTIME_FEATURE_ENS"] = "false"
	project.Env["ANVIL_ARGS"] += " --slots-in-an-epoch 1"
	artifacts, err := os.MkdirTemp("", "etherview-allocated-"+mode+"-")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, root: root, mode: mode, project: project, apiService: "etherview", http: &http.Client{Timeout: 5 * time.Second}, artifacts: artifacts}
	t.Cleanup(func() {
		if !h.cleanup() {
			t.Fail()
		}
	})

	if mode == "distributed" {
		h.apiService = "api"
	}
	return h
}

func (h *harness) startAllocationNode() {
	t, project := h.t, h.project
	t.Helper()
	ctx := t.Context()
	if err := project.Up(ctx, "runtime-fixture"); err != nil {
		t.Fatal(err)
	}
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
	h.fixture.genesisHash = h.latestBlock(ctx).Hash
	project.Env["ETHERVIEW_CHAIN_GENESIS_HASH"] = h.fixture.genesisHash
}
