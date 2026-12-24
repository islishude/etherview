//go:build integration

package integration_test

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestAddressOriginRequiresCompleteCanonicalHistory(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	factory, contract, funded := testAddress(10), testAddress(11), testAddress(12)
	miner, withdrawal := testAddress(13), testAddress(14)
	var blocks []chainbundle.Bundle
	var parent common.Hash
	for index, tx := range []integrationTransactionOptions{
		{To: &factory},
		{To: &funded, Value: big.NewInt(0)},
		{To: &funded, Failed: true, Value: big.NewInt(2)},
		{To: &funded, Value: big.NewInt(3)},
		{To: &factory},
	} {
		options := integrationBundleOptions{Number: uint64(index), ParentHash: parent,
			Coinbase: miner, Transactions: []integrationTransactionOptions{tx}}
		if index == 1 {
			options.Withdrawals = []*types.Withdrawal{{Index: 7, Validator: 1, Address: withdrawal, Amount: 1},
				{Index: 8, Validator: 2, Address: funded, Amount: 1}}
		}
		block, err := newIntegrationBundle(options)
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, block)
		parent = block.Block.Hash()
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", blocks); err != nil {
		t.Fatal(err)
	}
	tip := blocks[4].Block
	if _, err := reader.AddressOrigin(ctx, funded.Hex(), gen.AddressSummaryTypeEoa, tip.NumberU64(), blocks[1].Block.Hash()); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("mismatched reference error = %v", err)
	}
	lookup := func(address common.Address, kind gen.AddressSummaryType) gen.AddressOrigin {
		t.Helper()
		origin, err := reader.AddressOrigin(ctx, address.Hex(), kind, tip.NumberU64(), tip.Hash())
		if err != nil {
			t.Fatal(err)
		}
		return origin
	}
	if got := lookup(funded, gen.AddressSummaryTypeEoa); got.State != gen.AddressOriginStateUnavailable {
		t.Fatalf("origin without trace coverage = %+v", got)
	}
	for _, block := range blocks[:4] {
		markTraceStageComplete(t, ctx, db, block)
	}
	// A known earlier candidate still needs Trace coverage through the
	// account observation, including the unrelated last block.
	if got := lookup(funded, gen.AddressSummaryTypeEoa); got.State != gen.AddressOriginStateUnavailable {
		t.Fatalf("funding jumped over late Trace: %+v", got)
	}
	nested := testAddress(16)
	first := blocks[0].Block
	execFixture(t, ctx, db, `
		INSERT INTO normalized_traces (
			chain_id, block_number, block_hash, transaction_hash, transaction_index,
			trace_path, parent_path, depth, call_type, from_address, to_address,
			created_address, value, gas, gas_used, input, output, reverted
		) VALUES
			(1,0,$1,$2,0,'0','',1,'CALL',$3,$4,NULL,0,5000,1000,'','',FALSE),
			(1,0,$1,$2,0,'1','',1,'CALL',$3,$4,NULL,1,5000,1000,'','',TRUE),
			(1,0,$1,$2,0,'3','',1,'CALL',$4,$4,NULL,5,5000,1000,'','',FALSE),
            (1,0,$1,$2,0,'4','',1,'DELEGATECALL',$3,$4,NULL,5,5000,1000,'','',FALSE),
            (1,0,$1,$2,0,'10','',1,'CALL',$4,$6,NULL,5,5000,1000,'','',FALSE),
            (1,0,$1,$2,0,'5','',1,'CALL',$3,$6,NULL,5,5000,1000,'','',FALSE),
            (1,0,$1,$2,0,'2','',1,'CREATE2',$3,NULL,$5,0,50000,21000,'','',FALSE)`,
		first.Hash().Bytes(), first.Transactions()[0].Hash().Bytes(), factory.Bytes(), funded.Bytes(), contract.Bytes(), nested.Bytes())
	if got := lookup(contract, gen.AddressSummaryTypeContract); got.State != gen.AddressOriginStateFound || got.TransactionHash == nil || *got.TransactionHash != first.Transactions()[0].Hash().Hex() {
		t.Fatalf("later trace gap hid proven creation: %+v", got)
	}
	if got := lookup(testAddress(15), gen.AddressSummaryTypeContract); got.State != gen.AddressOriginStateUnavailable {
		t.Fatalf("negative without full trace: %+v", got)
	}
	markTraceStageComplete(t, ctx, db, blocks[4])
	if got := lookup(nested, gen.AddressSummaryTypeEoa); got.SourceAddress == nil || *got.SourceAddress != factory.Hex() {
		t.Fatalf("numeric call order = %+v", got)
	}

	funding := blocks[3].Block
	sender, err := types.Sender(types.LatestSignerForChainID(big.NewInt(1)), funding.Transactions()[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []gen.AddressSummaryType{gen.AddressSummaryTypeEoa, gen.AddressSummaryTypeDelegatedEoa} {
		got := lookup(funded, kind)
		if got.State != gen.AddressOriginStateFound || got.Kind != gen.Funding ||
			got.SourceAddress == nil || *got.SourceAddress != sender.Hex() ||
			got.TransactionHash == nil || *got.TransactionHash != funding.Transactions()[0].Hash().Hex() {
			t.Fatalf("first successful funding for %s = %+v", kind, got)
		}
	}
	if got := lookup(contract, gen.AddressSummaryTypeContract); got.State != gen.AddressOriginStateFound ||
		got.Kind != gen.ContractCreation || got.SourceAddress == nil || *got.SourceAddress != factory.Hex() ||
		got.TransactionHash == nil || *got.TransactionHash != first.Transactions()[0].Hash().Hex() {
		t.Fatalf("internal creation = %+v", got)
	}
	if got := lookup(withdrawal, gen.AddressSummaryTypeEoa); got.State != gen.AddressOriginStateFound ||
		got.Kind != gen.Withdrawal || got.WithdrawalIndex == nil || *got.WithdrawalIndex != "7" ||
		got.BlockNumber == nil || *got.BlockNumber != "1" || got.BlockHash == nil || *got.BlockHash != blocks[1].Block.Hash().Hex() ||
		got.TransactionHash != nil || got.SourceAddress != nil {
		t.Fatalf("withdrawal = %+v", got)
	}
	if got := lookup(miner, gen.AddressSummaryTypeEoa); got.State != gen.AddressOriginStateFound ||
		got.Kind != gen.BlockFeeRecipient || got.BlockHash == nil || *got.BlockHash != first.Hash().Hex() ||
		got.BlockNumber == nil || *got.BlockNumber != "0" || got.WithdrawalIndex != nil || got.TransactionHash != nil || got.SourceAddress != nil {
		t.Fatalf("first fee recipient = %+v", got)
	}
	if got := lookup(testAddress(15), gen.AddressSummaryTypeEoa); got.State != gen.AddressOriginStateNotFound {
		t.Fatalf("empty complete history = %+v", got)
	}
}
