//go:build runtimee2e && producte2e

package runtimee2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/defi"
	"github.com/islishude/etherview/internal/deficontract"
	"gopkg.in/yaml.v3"
)

func TestProductionMixedRepair(t *testing.T) {
	compiled, err := exec.CommandContext(t.Context(), "node", "-e", `
 const solc=require("../../preview/contracts/node_modules/solc");
 const input={language:"Solidity",sources:{"Pool.sol":{content:require("node:fs").readFileSync("product/Pool.sol","utf8")}},settings:{outputSelection:{"*":{"*":["evm.deployedBytecode"]}}}};
 const {Pool,PoolFactory}=JSON.parse(solc.compile(JSON.stringify(input))).contracts["Pool.sol"];
 console.log(JSON.stringify([Pool,PoolFactory].map(c=>"0x"+c.evm.deployedBytecode.object)));
 `).Output()
	if err != nil {
		t.Fatal(err)
	}
	var code [2]string
	if err := json.Unmarshal(compiled, &code); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"monolith", "distributed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			const start = 1789948800
			h := newAllocationHarness(t, mode, start)
			h.startAllocationNode()
			token, factory, owner := common.HexToAddress("0x2222"), common.HexToAddress("0x1111"), common.HexToAddress("0x5555")
			var accepted any
			h.rpcCall(ctx, &accepted, "anvil_setCode", token, code[0])
			h.rpcCall(ctx, &accepted, "anvil_setCode", factory, code[1])
			h.rpcCall(ctx, &h.fixture.accounts, "eth_accounts")
			var funding string
			mint := func(n int) {
				if n >= 4 {
					funding = h.sendTransaction(ctx, map[string]any{"from": h.fixture.accounts[0], "to": nativeTransferTarget,
						"value": fmt.Sprintf("0x%x", n), "gas": "0x5208"})
				}
				hash := h.sendTransaction(ctx, map[string]any{"from": h.fixture.accounts[0], "to": token, "data": fmt.Sprintf("0x%x%064x", crypto.Keccak256([]byte("update(uint112)"))[:4], n), "gas": "0x100000"})
				h.mine(ctx, start+uint64(n))
				if r := h.waitReceipt(ctx, hash); r.Status != "0x1" {
					t.Fatalf("update %d failed", n)
				}
			}
			mint(1)
			deployment := defi.Deployment{ID: "fixture", Protocol: deficontract.UniswapV2, Start: 1, StartHash: common.HexToHash(h.latestBlock(ctx).Hash), Contracts: []defi.Contract{{Role: "factory", Address: factory, CodeHash: crypto.Keccak256Hash(common.FromHex(code[1]))}}}
			manifest := defi.Manifest{Version: 1, Revision: 1, ChainID: "1", Genesis: common.HexToHash(h.fixture.genesisHash), Deployments: []defi.Deployment{deployment}}
			if err := manifest.Validate(); err != nil {
				t.Fatal(err)
			}
			directory := t.TempDir()
			data, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "pool.json"), data, 0644); err != nil {
				t.Fatal(err)
			}
			env := h.project.Env
			env["ETHERVIEW_DEFI_MANIFEST_DIR"] = directory
			rule := config.HolderRule{ChainID: 1, Token: token, RuntimeCodeHash: crypto.Keccak256Hash(common.FromHex(code[0])), Review: "fixed-pool", InitialHolders: []common.Address{owner}}
			raw, err := os.ReadFile(env["ETHERVIEW_CONFIG_FILE"])
			if err != nil {
				t.Fatal(err)
			}
			cfg := map[string]any{}
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				t.Fatal(err)
			}
			cfg["holders"] = []config.HolderRule{rule}
			cfg["defi"] = config.DeFiConfig{Enabled: true, Manifest: "/etc/etherview/defi/pool.json"}
			raw, err = yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			env["ETHERVIEW_CONFIG_FILE"] = filepath.Join(t.TempDir(), "pool.yaml")
			if err := os.WriteFile(env["ETHERVIEW_CONFIG_FILE"], raw, 0644); err != nil {
				t.Fatal(err)
			}
			h.mine(ctx, start+2)
			fixed := h.latestBlock(ctx).Hash
			h.mine(ctx, start+3)
			snapshot := func() string { var id string; h.rpcCall(ctx, &id, "evm_snapshot"); return id }
			branch := snapshot()
			mint(4)
			h.startTopology(ctx)
			h.connectDatabase(ctx)
			h.resolveAPI(ctx)
			h.waitReady(ctx)
			release := func(previous string) string {
				var count gen.TokenHolderCountResponse
				waitFor(t, ctx, "finalized holder", func() (bool, string, error) {
					err := h.getJSON(ctx, "/api/v1/tokens/"+token.Hex()+"/holders/count", &count)
					return err == nil && count.Meta.SnapshotBlockHash == fixed && count.Meta.ReleaseId != previous, fmt.Sprintf("%+v %v", count, err), nil
				})
				if count.Data.HolderCount != "1" || count.Meta.TotalSupply != "1" {
					t.Fatalf("holder %+v", count)
				}
				return count.Meta.ReleaseId
			}
			position := func(amount int) string {
				tip := h.latestBlock(ctx).Hash
				waitFor(t, ctx, "canonical reserve", func() (bool, string, error) {
					var page gen.DeFiPositionsResponse
					err := h.getJSON(ctx, "/api/v1/addresses/"+owner.Hex()+"/defi-positions", &page)
					entries := page.Data.Positions
					return err == nil && len(entries) == 1 && entries[0].BlockHash == tip && len(entries[0].Assets) == 2 && entries[0].Assets[0].Amount == fmt.Sprint(amount), fmt.Sprintf("%+v %v", page.Data, err), nil
				})
				var id string
				if err := h.db.QueryRow(ctx, `SELECT id FROM defi_runs WHERE state='complete' AND block_hash=$1 ORDER BY published_at DESC LIMIT 1`, common.HexToHash(tip).Bytes()).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			h.enterPhase("published holder and pool")
			first := release("")
			last := position(4)
			// Leave a healthy reader on branch 4 and the original revision of
			// block 2. Both databases share the dataset and Genesis identity.
			h.enterPhase("hold reader at the original publication")
			h.compose(ctx, "exec", "-T", "postgres", "createdb", "-U", "etherview", "frozen")
			h.compose(ctx, "exec", "-T", "postgres", "pg_dump", "-U", "etherview", "-Fc", "-f", "/tmp/frozen.dump", "etherview")
			h.compose(ctx, "exec", "-T", "postgres", "pg_restore", "-U", "etherview", "--exit-on-error", "-d", "frozen", "/tmp/frozen.dump")
			env["ETHERVIEW_DATABASE_READ_URL"] = "postgres://etherview:" + env["POSTGRES_PASSWORD"] + "@postgres:5432/frozen?sslmode=disable"
			args := []string{"up", "-d", "--no-deps", "--force-recreate", "--wait", "--wait-timeout", "90"}
			if mode == "distributed" {
				args = append(args, "--scale", "api=2")
			}
			h.compose(ctx, append(args, h.apiService)...)
			h.resolveAPI(ctx)
			h.waitReady(ctx)
			var connected bool
			if err := h.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname='frozen')").Scan(&connected); err != nil || !connected {
				t.Fatalf("reader connected=%t: %v", connected, err)
			}
			checkCatalog := func(releaseID string) {
				t.Helper()
				tip := h.latestBlock(ctx).Hash
				var holders gen.TokenHolderListResponse
				h.mustGetJSON(ctx, "/api/v1/tokens/"+token.Hex()+"/holders", &holders)
				if holders.Meta.ReleaseId != releaseID || len(holders.Data) != 1 || holders.Data[0].HolderAddress != owner.Hex() {
					t.Fatalf("expected holder release %s, got %+v", releaseID, holders)
				}
				var logs gen.AddressLogListResponse
				h.mustGetJSON(ctx, "/api/v1/addresses/"+token.Hex()+"/logs", &logs)
				if logs.Meta.Browsing == nil || logs.Meta.Browsing.Snapshot.BlockHash != tip || len(logs.Data) != 1 {
					t.Fatalf("log page disagrees with writer %s: %+v", tip, logs)
				}
				waitFor(t, ctx, "asset page on writer", func() (bool, string, error) {
					var assets gen.ERC20BalanceListResponse
					err := h.getJSON(ctx, "/api/v1/addresses/"+owner.Hex()+"/erc20-balances", &assets)
					ok := assets.Meta.Browsing != nil && assets.Meta.Browsing.Snapshot.BlockHash == tip &&
						len(assets.Data) == 1 && assets.Data[0].TokenAddress == token.Hex() && assets.Data[0].Balance == "1"
					return err == nil && ok, fmt.Sprintf("%+v %v", assets, err), nil
				})
			}
			invalid := func(id string) {
				var state string
				if err := h.db.QueryRow(ctx, "SELECT state FROM defi_runs WHERE id=$1", id).Scan(&state); err != nil || state != "invalid" {
					t.Fatalf("old pool %s state=%s err=%v", id, state, err)
				}
			}
			for _, amount := range []int{5, 6} {
				h.enterPhase("replace unfinalized pool observation")
				var reverted bool
				h.rpcCall(ctx, &reverted, "evm_revert", branch)
				if !reverted {
					t.Fatal("snapshot revert failed")
				}
				branch = snapshot()
				mint(amount)
				next := position(amount)
				tip := h.latestBlock(ctx).Hash
				var blocks gen.BlockListResponse
				var detail gen.BlockResponse
				var tx gen.TransactionResponse
				var address gen.AddressResponse
				h.mustGetJSON(ctx, "/api/v1/blocks?limit=1", &blocks)
				h.mustGetJSON(ctx, "/api/v1/blocks/4", &detail)
				h.mustGetJSON(ctx, "/api/v1/transactions/"+funding, &tx)
				h.mustGetJSON(ctx, "/api/v1/addresses/"+nativeTransferTarget, &address)
				included, err := tx.Data.AsIncludedTransactionDetail()
				if err != nil || len(blocks.Data) != 1 || blocks.Data[0].Hash != tip || detail.Data.Hash != tip ||
					included.Transaction.BlockHash == nil || *included.Transaction.BlockHash != tip ||
					address.Data.Origin == nil || address.Data.Origin.TransactionHash == nil || *address.Data.Origin.TransactionHash != funding {
					t.Fatalf("reader disagrees with replacement %s, origin=%+v, tx=%v", tip, address.Data.Origin, err)
				}
				checkCatalog(first)
				invalid(last)
				last = next
				if release("") != first {
					t.Fatal("fork above finality withdrew finalized holder")
				}
			}
			h.enterPhase("same-hash repair inside both coverage ranges")
			service := "etherview"
			if mode == "distributed" {
				service = "maintenance"
			}
			h.compose(ctx, "exec", "-T", service, "/etherview", "repair", "--config=/etc/etherview/config.yaml", "--from", "2", "--to", "2", "--stage", "core", "--allow-finalized", "--reason", "review shared pool inputs")
			waitFor(t, ctx, "both publications withdrawn", func() (bool, string, error) {
				var holder, pool string
				err := h.db.QueryRow(ctx, `SELECT h.state,r.state FROM erc20_holder_snapshots h,defi_runs r WHERE h.id=$1 AND r.id=$2`, first, last).Scan(&holder, &pool)
				return holder == "withdrawn" && pool == "invalid", holder + " " + pool, err
			})
			checkCatalog(release(first))
			if position(6) == last {
				t.Fatal("repair reused withdrawn pool")
			}
		})
	}
}
