package defi

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/chaininput"
	"github.com/islishude/etherview/internal/deficontract"
)

func TestAaveDiscoveryReportsUnreviewedReceiptsWithoutHolders(t *testing.T) {
	pool, provider, reserve, receipt := common.HexToAddress("0x1"), common.HexToAddress("0x2"), common.HexToAddress("0x3"), common.HexToAddress("0x4")
	hash := common.HexToHash("0xa")
	fixture := &callFixture{t: t, hash: hash, answers: map[string][]byte{
		key(pool, "getReservesList()"):                      append(words(32, 1), addrWord(reserve)...),
		key(provider, "getReserveTokensAddresses(address)"): append(addrWord(receipt), words(0, 0)...),
	}}
	d := Deployment{Protocol: deficontract.AaveV3, Contracts: []Contract{{Role: "pool", Address: pool}, {Role: "data_provider", Address: provider}}}
	for _, reviewed := range []bool{false, true} {
		if reviewed {
			d.ReceiptContracts = []Contract{{Role: "receipt", Address: receipt, CodeHash: crypto.Keccak256Hash([]byte{1})}}
		}
		items, next, done, err := Instruments(t.Context(), &State{RPC: fixture, Hash: hash}, d, 0)
		if err != nil || len(items) != 1 || next != 1 || !done {
			t.Fatalf("discovery failed: items=%v next=%d done=%v error=%v", items, next, done, err)
		}
		if (items[0].FailureCode == "") != reviewed {
			t.Fatalf("receipt review not reflected in discovery: reviewed=%v item=%+v", reviewed, items[0])
		}
	}
}

func TestDiscoveryReservesPublicationTime(t *testing.T) {
	factory := common.HexToAddress("0x1")
	hash := common.HexToHash("0xa")
	fixture := &callFixture{t: t, hash: hash, answers: map[string][]byte{key(factory, "allPairsLength()"): words(1)}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	items, next, done, err := Instruments(ctx, &State{RPC: fixture, Hash: hash}, Deployment{Protocol: deficontract.UniswapV2, Contracts: []Contract{{Role: "factory", Address: factory}}}, 0)
	if !errors.Is(err, deficontract.ErrUnavailable) || len(items) != 0 || next != 0 || done || fixture.seen != 1 {
		t.Fatalf("exhausted budget advanced discovery: items=%v next=%d done=%v calls=%d error=%v", items, next, done, fixture.seen, err)
	}
}

func TestPendingFactoryEntriesSubmitWholePageWithoutAdvancing(t *testing.T) {
	factory := common.HexToAddress("0x1")
	var indices []uint64
	client := rpcFunction(func(_ context.Context, out any, method string, args ...any) error {
		data := args[0].(map[string]any)["data"].(hexutil.Bytes)
		if len(data) == 4 {
			*out.(*string) = hexutil.Encode(words(30))
			return nil
		}
		indices = append(indices, new(big.Int).SetBytes(data[4:]).Uint64())
		return chaininput.ErrPending
	})
	rows, next, done, err := Instruments(t.Context(), &State{RPC: client, Hash: common.HexToHash("0x1")}, Deployment{Protocol: deficontract.UniswapV2, Contracts: []Contract{{Role: "factory", Address: factory}}}, 5)
	if !errors.Is(err, chaininput.ErrPending) || rows != nil || next != 5 || done || len(indices) != 20 {
		t.Fatalf("rows=%v next=%d done=%v calls=%v err=%v", rows, next, done, indices, err)
	}
	for i, index := range indices {
		if index != 5+uint64(i) {
			t.Fatalf("indices=%v", indices)
		}
	}
}
