//go:build runtimee2e && producte2e

package runtimee2e

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/enssync"
	"github.com/islishude/etherview/internal/enssync/ensfixture"
)

func TestProductionNameHistory(t *testing.T) {
	for _, mode := range []string{"monolith", "distributed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			const start = 1_800_000_000
			h := newAllocationHarness(t, mode, start-1)
			h.project.Env["ETHERVIEW_RUNTIME_FEATURE_ENS"] = "true"
			h.startAllocationNode()
			key := deterministicRuntimeKey(t, "name-history")
			real := ensfixture.NewWithOwner(t, crypto.PubkeyToAddress(key.PublicKey))
			m := real.Migration()
			real.RegisterV1(m, "branch", true, false)
			node := real.RegisterV1(m, "plain", false, false)
			real.Call(m.Registry, "setResolver", node, common.HexToAddress("0x1234"))
			ccip := real.DeployTestCode(common.FromHex("0x" + strings.TrimSpace(unavailableCCIPCreation)))
			real.Call(m.Registrar, "register", new(big.Int).SetBytes(crypto.Keccak256([]byte("ccip"))), real.Owner, big.NewInt(10000000))
			real.Call(real.Registry, "register", "ccip", real.Owner, common.Address{}, ccip.Address, big.NewInt(0), uint64(1900000000))
			var accepted any
			h.rpcCall(ctx, &accepted, "anvil_setBalance", real.Owner.Hex(), "0x3635c9adc5dea00000")
			send := func(i int) string {
				execution := real.Executions[i]
				tx := types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(1), Nonce: uint64(i), Data: execution.Data, To: execution.To, Gas: 30_000_000, GasTipCap: big.NewInt(1_000_000_000), GasFeeCap: big.NewInt(10_000_000_000)})
				return h.sendRawTransaction(ctx, tx, key)
			}
			for i := range real.Executions {
				h.ensTransactions = append(h.ensTransactions, send(i))
			}
			h.mine(ctx, start)
			h.fixture.blockOneHash = h.latestBlock(ctx).Hash
			// The registrar owns registration. The Universal Resolver follows the
			// migration mirror in the new registry for forward lookups.
			manifest := enssync.Manifest{Registry: m.Registry.Address, UniversalResolver: m.Universal.Address, TargetChainID: "1", SourceChainID: "1", Policy: crypto.Keccak256Hash([]byte("runtime-name-history")), Start: 1, ParentName: "eth", CoinType: "60"}
			for _, entry := range []struct {
				c       ensfixture.Contract
				profile string
			}{
				{m.Registry, "registry"}, {m.Registrar, "registrar"}, {m.Wrapper, "wrapper"}, {m.Resolver, "resolver"}, {m.Reverse, "reverse"}, {m.DefaultReverse, "default_reverse"}, {m.Universal, "universal"}, {m.Root, "v2_registry"}, {real.Registry, "v2_registry"},
			} {
				manifest.Deployments = append(manifest.Deployments, enssync.Deployment{Address: entry.c.Address, Profile: entry.profile, Number: 1, CodeHash: crypto.Keccak256Hash(entry.c.Code)})
			}
			h.saveENSManifest(ctx, manifest)
			if err := os.WriteFile(filepath.Join(h.artifacts, "ens", "candidates.txt"), []byte("imported.eth\nplain.eth\nbranch.eth\nccip.eth\n"), 0644); err != nil {
				t.Fatal(err)
			}
			h.startTopology(ctx)
			h.connectDatabase(ctx)
			h.resolveAPI(ctx)
			h.waitReady(ctx)
			h.waitCanonical(ctx, 1, h.fixture.blockOneHash)
			worker := "etherview"
			if mode == "distributed" {
				worker = "enrich"
			}
			replay := func(id string) {
				h.compose(ctx, "exec", "-T", worker, "/etherview", "ens", "replay", "--config=/etc/etherview/config.yaml", "--source-id", "1", "--batch-id", id, "--after-candidate-id", "0", "--limit", "1000", "--reason", "review registration")
			}
			profile := func(label, hash, previous string) gen.NameDetail {
				t.Helper()
				var detail gen.NameDetailResponse
				waitFor(t, ctx, "profile "+label, func() (bool, string, error) {
					detail = gen.NameDetailResponse{}
					err := h.getJSON(ctx, "/api/v1/names/"+label+".eth", &detail)
					o := detail.Data.ProfileObservation
					return err == nil && o != nil && o.ObservedBlockHash == hash && o.Publication != previous, fmt.Sprintf("%+v %v", o, err), nil
				})
				return detail.Data
			}
			h.enterPhase("import, unknown resolver and unavailable CCIP")
			var unseen gen.NameDetailResponse
			h.mustGetJSON(ctx, "/api/v1/names/imported.eth", &unseen)
			if unseen.Data.State != "not_indexed" {
				t.Fatalf("unseen %+v", unseen.Data)
			}
			h.compose(ctx, "exec", "-T", worker, "/etherview", "ens", "import", "--config=/etc/etherview/config.yaml", "--source-id", "1", "--batch-id", "names", "--file", "/etc/etherview/ens/candidates.txt")
			imported := profile("imported", h.fixture.blockOneHash, "")
			if imported.RegistrationState != "unregistered" {
				t.Fatalf("import %+v", imported)
			}
			owned := func(d gen.NameDetail) bool {
				return d.RegistrationState == "registered" && d.Registrant.Value != nil && strings.EqualFold(*d.Registrant.Value, real.Owner.Hex())
			}
			plain := profile("plain", h.fixture.blockOneHash, "")
			if !owned(plain) || plain.Controller.State != "unsupported" {
				t.Fatalf("unsupported resolver %+v", plain)
			}
			waitFor(t, ctx, "CCIP failure", func() (bool, string, error) {
				var failed bool
				err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.id=j.candidate_id WHERE c.lookup_key='ccip.eth' AND j.failure_code='ccip_unavailable')`).Scan(&failed)
				return failed, fmt.Sprint(failed), err
			})
			failed := profile("ccip", h.fixture.blockOneHash, "")
			if !owned(failed) || failed.ResolvedAddress.Value != nil {
				t.Fatalf("CCIP affected registration %+v", failed)
			}
			h.enterPhase("replay after restart")
			h.compose(ctx, "restart", worker)
			h.resolveAPI(ctx)
			h.waitReady(ctx)
			replay("restart")
			refreshed := profile("imported", h.fixture.blockOneHash, imported.ProfileObservation.Publication)
			if refreshed.RegistrationState != imported.RegistrationState {
				t.Fatalf("refresh %+v", refreshed)
			}
			h.enterPhase("replace migration")
			wrapped := profile("branch", h.fixture.blockOneHash, "")
			if !owned(wrapped) || wrapped.Controller.Model == nil || *wrapped.Controller.Model != "wrapped_manager" {
				t.Fatalf("wrapper %+v", wrapped)
			}
			var snapshot string
			h.rpcCall(ctx, &snapshot, "evm_snapshot")
			nonce := len(real.Executions)
			real.MigrateV1(m, "branch", true, false)
			tx := send(nonce)
			h.mine(ctx, start+1)
			fork := h.latestBlock(ctx).Hash
			h.waitCanonical(ctx, 2, fork)
			history := func(present bool) {
				waitFor(t, ctx, "migration history", func() (bool, string, error) {
					var page gen.NameHistoryResponse
					if err := h.getJSON(ctx, "/api/v1/names/branch.eth/history", &page); err != nil {
						return false, err.Error(), nil
					}
					found := false
					for _, item := range page.Data.Items {
						if item.BlockHash == fork && item.TransactionHash == tx {
							found = true
						}
					}
					return len(page.Data.Items) > 0 && found == present, fmt.Sprint(len(page.Data.Items)), nil
				})
			}
			history(true)
			var reverted bool
			h.rpcCall(ctx, &reverted, "evm_revert", snapshot)
			if !reverted {
				t.Fatal("revert failed")
			}
			h.mine(ctx, start+2)
			restored := h.latestBlock(ctx).Hash
			h.waitCanonical(ctx, 2, restored)
			replay("replacement")
			if d := profile("branch", restored, ""); !owned(d) || d.Controller.Model == nil || *d.Controller.Model != "wrapped_manager" {
				t.Fatalf("restored %+v", d)
			}
			history(false)
			for i, state := range []gen.NameDetailRegistrationState{"grace_period", "expired"} {
				h.enterPhase(string(state))
				h.mine(ctx, start+10000001+uint64(i)*8000000)
				hash := h.latestBlock(ctx).Hash
				h.waitCanonical(ctx, uint64(i+3), hash)
				replay("expiry" + fmt.Sprint(i))
				d := profile("plain", hash, "")
				if d.RegistrationState != state || d.Registrant.Value != nil || d.Controller.Value != nil {
					t.Fatalf("expiry %+v", d)
				}
			}
		})
	}
}
