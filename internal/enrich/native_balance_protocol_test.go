package enrich

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func TestNativeBalanceTransactionBoundaries(t *testing.T) {
	txs := types.Transactions{types.NewTx(&types.LegacyTx{}), types.NewTx(&types.LegacyTx{Nonce: 1})}
	a, b, c := common.Address{19: 1}, common.Address{19: 2}, common.Address{19: 3}
	change := func(address common.Address, index int64, before, after string) dbgen.BalanceTransactionChangesRow {
		return dbgen.BalanceTransactionChangesRow{Address: address[:], TransactionIndex: index, TransactionHash: txs[index].Hash().Bytes(), BeforeBalance: before, AfterBalance: &after}
	}
	rows := []dbgen.BalanceTransactionChangesRow{
		change(a, 1, "42", "17"), change(a, 0, "17", "42"), // two transactions cancel
		change(b, 0, "41", "0"), // explicit zero
		change(c, 0, "0", "0"),  // creation without value
	}
	values := make(map[common.Address]string)
	candidate := balanceCandidate{values: values}
	if err := projectBalanceChanges(txs, rows, &candidate); err != nil || len(values) != 2 || values[a] != "17" || values[b] != "0" {
		t.Fatalf("projected balances %v err=%v", values, err)
	}
	// A later pre balance proves an earlier pre-only account survived.
	// Conversely a later pre-only account still needs proof even after
	// a previous transaction established membership.
	ambiguous := []dbgen.BalanceTransactionChangesRow{
		change(a, 1, "42", "17"), change(a, 0, "42", ""),
		change(b, 1, "41", ""), change(b, 0, "0", "41"),
	}
	ambiguous[1].AfterBalance, ambiguous[2].AfterBalance = nil, nil
	pending := balanceCandidate{values: make(map[common.Address]string)}
	if err := projectBalanceChanges(txs, ambiguous, &pending); err != nil || len(pending.values) != 1 || pending.values[a] != "17" ||
		len(pending.deletions) != 1 || !pending.deletions[b].otherChange {
		t.Fatalf("projected balances %v pending %v err=%v", pending.values, pending.deletions, err)
	}
	rows[1].AfterBalance = new("44")
	if err := projectBalanceChanges(txs, rows, &candidate); !errors.Is(err, errBalanceDiffInvalid) {
		t.Fatalf("discontinuous changes: %v", err)
	}
	rows[1] = change(a, 0, "17", "42")
	rows[0].TransactionHash = txs[0].Hash().Bytes()
	if err := projectBalanceChanges(txs, rows, &candidate); !errors.Is(err, errBalanceDiffInvalid) {
		t.Fatalf("wrong transaction: %v", err)
	}
}

func TestNativeBalanceProtocolCredits(t *testing.T) {
	a, b := common.Address{19: 1}, common.Address{19: 2}
	block := types.NewBlockWithHeader(&types.Header{Coinbase: a, Difficulty: new(big.Int)}).WithBody(types.Body{Withdrawals: types.Withdrawals{
		{Address: a, Amount: math.MaxUint64}, {Address: a, Amount: 2}, {Address: b, Amount: 3}, {Address: b, Amount: 4}, {Address: common.Address{}, Amount: 0},
	}})
	values := map[common.Address]string{a: "113"}
	credits := aggregateWithdrawals(block.Withdrawals())
	needed, err := applyBalanceProtocol(block, values, credits)
	if err != nil || len(needed) != 1 || !needed[b] || len(values) != 1 || values[a] != "18446744073709551617000000113" {
		t.Fatalf("credit or deduplication error: needed=%v values=%v err=%v", needed, values, err)
	}
	values[a] = new(uint256.Int).SetAllOne().Dec()
	if _, err := applyBalanceProtocol(block, values, credits); err == nil {
		t.Fatal("accepted overflowing withdrawal")
	}

	pow := types.NewBlockWithHeader(&types.Header{Coinbase: a, Difficulty: big.NewInt(1)}).WithBody(types.Body{Uncles: []*types.Header{{Coinbase: a}, {Coinbase: b}}})
	needed, err = applyBalanceProtocol(pow, values, nil)
	if err != nil || len(needed) != 2 || !needed[a] || !needed[b] {
		t.Fatalf("reward beneficiaries %v err=%v", needed, err)
	}
	unknown := types.NewBlockWithHeader(&types.Header{}).WithBody(*pow.Body())
	if _, err := applyBalanceProtocol(unknown, values, nil); !errors.Is(err, errBalanceProtocol) {
		t.Fatalf("unsupported rewards: %v", err)
	}
}

func TestNativeBalanceMainnetDAO(t *testing.T) {
	hash := common.HexToHash("0x4985f5ca3d2afbec36529aa96f74de3cc10a2a4a6c44f2157a57d2c6059a11bb")
	values := make(map[common.Address]string)
	if err := applyDAOBalances(hash, values); err != nil {
		t.Fatal(err)
	}
	// Exact balances observed at the fork hash, independently of the
	// pre-transition allocation. Zero-balance children had no change.
	if len(values) != 65 || values[params.DAORefundContract] != "12001961845205763407115004" ||
		values[common.HexToAddress("0xbb9bc244d798123fde783fcc1c72d3bb8c189413")] != "0" ||
		values[common.HexToAddress("0xb3fb0e5aba0e20e5c49d252dfd30e102b171a425")] != "" {
		t.Fatalf("wrong DAO membership or refund: %v", values)
	}
	if err := applyDAOBalances(common.Hash{}, values); !errors.Is(err, errBalanceProtocol) {
		t.Fatalf("unknown fork: %v", err)
	}
}
