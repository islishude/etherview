//go:build runtimee2e && producte2e

package runtimee2e

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus/beacon"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
)

// Generate the withdrawals root and post-state with geth. The HTTP source
// exposes only these immutable blocks and the unchanged predeploy.
type allocationChain struct {
	blocks    []*types.Block
	predeploy common.Address
	code      hexutil.Bytes
}

func (c *allocationChain) ChainId() hexutil.Uint64       { return 1 }
func (c *allocationChain) BlockNumber() hexutil.Uint64   { return hexutil.Uint64(len(c.blocks) - 1) }
func (c *allocationChain) GetBlockReceipts(string) []any { return []any{} }
func (c *allocationChain) GetBlockByNumber(n rpc.BlockNumber, _ bool) map[string]any {
	if n < 0 {
		n = rpc.BlockNumber(c.BlockNumber())
	}
	if int(n) >= len(c.blocks) {
		return nil
	}
	block := c.blocks[n]
	data, _ := json.Marshal(block.Header())
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		panic(err)
	}
	result["withdrawals"] = block.Withdrawals()
	result["transactions"] = []any{}
	result["uncles"] = []any{}
	result["size"] = hexutil.EncodeUint64(uint64(block.Size()))
	return result
}
func (c *allocationChain) GetBlockByHash(hash common.Hash, full bool) map[string]any {
	for i, b := range c.blocks {
		if b.Hash() == hash {
			return c.GetBlockByNumber(rpc.BlockNumber(i), full)
		}
	}
	return nil
}
func (c *allocationChain) account(addr common.Address, ref rpc.BlockNumberOrHash) (types.Account, error) {
	if ref.BlockHash != nil {
		for i, block := range c.blocks {
			if block.Hash() != *ref.BlockHash {
				continue
			}
			if addr == c.predeploy {
				return types.Account{Code: c.code, Nonce: 1, Balance: big.NewInt(7)}, nil
			}
			balance := new(big.Int)
			if addr == c.blocks[1].Withdrawals()[0].Address {
				balance.SetUint64(42)
				for _, b := range c.blocks[1 : i+1] {
					balance.Add(balance, new(big.Int).SetUint64(b.Withdrawals()[0].Amount*params.GWei))
				}
			}
			return types.Account{Balance: balance}, nil
		}
	}
	return types.Account{}, fmt.Errorf("unrecognized state reference")
}
func (c *allocationChain) GetCode(addr common.Address, ref rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	a, e := c.account(addr, ref)
	return a.Code, e
}
func (c *allocationChain) GetBalance(addr common.Address, ref rpc.BlockNumberOrHash) (*hexutil.Big, error) {
	a, e := c.account(addr, ref)
	return (*hexutil.Big)(a.Balance), e
}
func (c *allocationChain) GetTransactionCount(addr common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	a, e := c.account(addr, ref)
	return hexutil.Uint64(a.Nonce), e
}

func (c *allocationChain) GetStorageAt(addr common.Address, _ string, ref rpc.BlockNumberOrHash) (common.Hash, error) {
	_, err := c.account(addr, ref)
	return common.Hash{}, err
}

// The generated blocks have withdrawals but no transaction executions.
func (c *allocationChain) TraceBlockByHash(hash common.Hash, _ json.RawMessage) ([]any, error) {
	if c.GetBlockByHash(hash, false) == nil {
		return nil, fmt.Errorf("unknown block")
	}
	return []any{}, nil
}

func TestProductionAllocation(t *testing.T) {
	recipient := common.HexToAddress("0x1000000000000000000000000000000000000001")
	chain := allocationChain{predeploy: common.HexToAddress("0x2000000000000000000000000000000000000002"), code: common.FromHex(noCBORRuntimeBytecode)}
	cfg := *params.AllDevChainProtocolChanges
	cfg.ChainID = big.NewInt(1)
	// Shanghai includes withdrawals without requiring later system predeploys.
	cfg.CancunTime, cfg.PragueTime, cfg.OsakaTime, cfg.BogotaTime = nil, nil, nil, nil
	cfg.BlobScheduleConfig = nil
	spec := &core.Genesis{Config: &cfg, Timestamp: 1789948800, GasLimit: 30000000, Difficulty: big.NewInt(0), Alloc: types.GenesisAlloc{
		recipient: {Balance: big.NewInt(42)}, chain.predeploy: {Balance: big.NewInt(7), Nonce: 1, Code: chain.code},
	}}
	db, blocks, _ := core.GenerateChainWithGenesis(spec, beacon.New(ethash.NewFaker()), 2, func(i int, g *core.BlockGen) {
		g.AddWithdrawal(&types.Withdrawal{Address: recipient, Amount: 3200000000 + uint64(i), Validator: 110 + uint64(i)})
	})
	defer func() { _ = db.Close() }()
	chain.blocks = append([]*types.Block{spec.ToBlock()}, blocks...)
	server := rpc.NewServer()
	if err := server.RegisterName("eth", &chain); err != nil {
		t.Fatal(err)
	}
	if err := server.RegisterName("debug", &chain); err != nil {
		t.Fatal(err)
	}
	src := httptest.NewServer(server)
	defer src.Close()
	for _, mode := range []string{"monolith", "distributed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			h := newAllocationHarness(t, mode, spec.Timestamp)
			h.rpcProxy = startReceiptProxy(t, src.URL)
			env := h.project.Env
			env["ETHERVIEW_RUNTIME_RPC_URL"] = h.rpcProxy.containerURL()
			h.fixture.genesisHash = chain.blocks[0].Hash().Hex()
			env["ETHERVIEW_CHAIN_GENESIS_HASH"] = h.fixture.genesisHash
			mount := filepath.Join(h.artifacts, "genesis.json")
			raw, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(mount, raw, 0644); err != nil {
				t.Fatal(err)
			}
			override := filepath.Join(h.artifacts, "genesis.yaml")
			if err = os.WriteFile(override, fmt.Appendf(nil, `services:
  etherview: &genesis
    environment:
      ETHERVIEW_CHAIN_GENESIS_FILE: /fixture/genesis.json
      ETHERVIEW_FEATURE_MEMPOOL: "false"
    volumes:
      - "%s:/fixture/genesis.json:ro"
  sync: *genesis
  api: *genesis
  enrich: *genesis
  maintenance: *genesis
`, mount), 0600); err != nil {
				t.Fatal(err)
			}
			h.project.Files = append(h.project.Files, override)
			h.startTopology(ctx)
			h.connectDatabase(ctx)
			h.resolveAPI(ctx)
			h.waitReady(ctx)
			h.waitCanonical(ctx, 2, blocks[1].Hash().Hex())
			var first, second gen.GenesisAccountListResponse
			path := "/api/v1/genesis/accounts?limit=1"
			waitFor(t, ctx, "authenticated genesis import", func() (bool, string, error) {
				err := h.getJSON(ctx, path, &first)
				return err == nil && first.Meta.NextCursor != nil, fmt.Sprint(err), nil
			})
			h.mustGetJSON(ctx, path+"&cursor="+url.QueryEscape(*first.Meta.NextCursor), &second)
			if len(first.Data) != 1 || len(second.Data) != 1 || second.Meta.NextCursor != nil {
				t.Fatal("genesis page boundaries")
			}
			byAddress := map[string]gen.GenesisAccount{first.Data[0].Address: first.Data[0], second.Data[0].Address: second.Data[0]}
			a, b := byAddress[recipient.Hex()], byAddress[chain.predeploy.Hex()]
			if a.BlockHash != env["ETHERVIEW_CHAIN_GENESIS_HASH"] || b.BlockHash != a.BlockHash || a.Type != "eoa" || a.Balance != "42" || b.Type != "contract" || b.Balance != "7" || b.Nonce != "1" || b.CodeHash != crypto.Keccak256Hash(chain.code).Hex() {
				t.Fatalf("genesis accounts %+v", byAddress)
			}
			var pre gen.AddressResponse
			h.mustGetJSON(ctx, "/api/v1/addresses/"+chain.predeploy.Hex(), &pre)
			if pre.Data.Origin == nil || pre.Data.Origin.State != "genesis" || pre.Data.Origin.TransactionHash != nil || pre.Data.CodeHash == nil || *pre.Data.CodeHash != b.CodeHash {
				t.Fatalf("predeploy %+v", pre.Data)
			}
			var received gen.AddressWithdrawalListResponse
			h.mustGetJSON(ctx, "/api/v1/addresses/"+recipient.Hex()+"/withdrawals", &received)
			if len(received.Data) != 2 {
				t.Fatalf("withdrawals %+v", received.Data)
			}
			for i, w := range received.Data {
				var block gen.BlockResponse
				h.mustGetJSON(ctx, "/api/v1/blocks/"+w.BlockHash, &block)
				if block.Data.Withdrawals == nil || len(*block.Data.Withdrawals) != 1 {
					t.Fatal("block missing withdrawal")
				}
				item := (*block.Data.Withdrawals)[0]
				if w.BlockHash != blocks[1-i].Hash().Hex() || w.Address != recipient.Hex() || w.Amount != fmt.Sprint(3200000001-i) || w.ValidatorIndex != fmt.Sprint(111-i) || w.Index != fmt.Sprint(1-i) || item.Index != w.Index || item.Address != w.Address || item.ValidatorIndex != w.ValidatorIndex || item.Amount != w.Amount {
					t.Fatalf("withdrawal %+v, block %+v", w, item)
				}
			}
			t.Log("two genesis pages, genesis origin and two canonical withdrawal receipts agree")
		})
	}
}
