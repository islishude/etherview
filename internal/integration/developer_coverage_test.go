//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestDeveloperCoreCoverageDistinguishesGapsFromAuthoritativeResults(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create PostgreSQL repository: %v", err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatalf("configure index: %v", err)
	}

	block0 := developerCoverageBundle(0, testHash(30_000), testHash(0), testHash(31_000))
	block1 := developerCoverageBundle(1, testHash(30_001), testHash(30_000), testHash(31_001))
	block2 := developerCoverageBundle(2, testHash(30_002), testHash(30_001), testHash(31_002))
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block2}); err != nil {
		t.Fatalf("open recent window: %v", err)
	}

	// Coverage on another chain must never fill the gap on chain 1.
	execFixture(t, ctx, db, "INSERT INTO chains (chain_id) VALUES (2)")
	execFixture(t, ctx, db, "INSERT INTO core_coverage_ranges (chain_id, range_start, range_end) VALUES (2, 0, 2)")
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	blocks := catalog.BlockReader{DB: db, ChainID: 1}
	miner := testAddress(1)
	hash := block1.Block.Transactions()[0].Hash()
	for _, kind := range []publicquery.ActivityKind{publicquery.Transactions, publicquery.Logs, publicquery.Withdrawals} {
		if _, err := reader.Activity(ctx, publicquery.ActivityFilter{Kind: kind}, "", 10); !errors.Is(err, publicquery.ErrUnavailable) {
			t.Fatalf("%s across chain 1 gap: %v", kind, err)
		}
	}
	if _, err := reader.Activity(ctx, publicquery.ActivityFilter{Kind: publicquery.Transactions, FromBlock: 3}, "", 10); !errors.Is(err, publicquery.ErrUnavailable) {
		t.Fatalf("future range error = %v", err)
	}
	if _, err := blocks.Receipt(ctx, hash, true); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("receipt gap error = %v", err)
	}
	target := big.NewInt(1700000001)
	if _, err := blocks.ByTime(ctx, target, "before"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("time gap error = %v", err)
	}
	if _, err := blocks.Countdown(ctx, big.NewInt(4)); !errors.Is(err, catalog.ErrEstimateUnavailable) {
		t.Fatalf("single-block countdown error = %v", err)
	}
	recent, err := blocks.BeneficiaryBlocks(ctx, miner.Hex(), "asc", "", 10)
	if err != nil || len(recent.Blocks) != 1 || recent.Blocks[0].Number != "2" {
		t.Fatalf("recent beneficiary=%+v err=%v", recent, err)
	}

	prependHistory(t, ctx, repository, []chainbundle.Bundle{block0, block1})
	for _, block := range []chainbundle.Bundle{block0, block1, block2} {
		markTokenStageComplete(t, ctx, db, block)
		markTraceStageComplete(t, ctx, db, block)
	}
	blockOneReference := mustBlockRef(t, block1)
	execFixture(t, ctx, db, `
		INSERT INTO normalized_traces (
			chain_id, block_number, block_hash, transaction_hash,
			transaction_index, trace_path, parent_path, depth, call_type,
			from_address, to_address, value, gas, gas_used, input, output,
			error, reverted
		) VALUES (1, 1, $1, $2, 0, '0', '', 1, 'CALL',
			$3, $4, 5, 21000, 20000, ''::bytea, ''::bytea,
			NULL, FALSE)`,
		mustBytes(t, blockOneReference.Hash), mustBytes(t, block1.Block.Transactions()[0].Hash()),
		mustBytes(t, testAddress(10)), mustBytes(t, testAddress(11)),
	)

	activity := func(f publicquery.ActivityFilter) publicquery.ActivityPage {
		t.Helper()
		page, err := reader.Activity(ctx, f, "", 10)
		if err != nil {
			t.Fatalf("%s: %v", f.Kind, err)
		}
		return page
	}
	txs := activity(publicquery.ActivityFilter{Kind: publicquery.Transactions, Address: miner.Hex()}).Transactions
	if len(txs) != 3 || *txs[0].BlockNumber != "0" || *txs[2].BlockNumber != "2" {
		t.Fatalf("covered transactions=%+v", txs)
	}
	if rows := activity(publicquery.ActivityFilter{Kind: publicquery.Transactions, To: miner.Hex()}).Transactions; len(rows) != 3 {
		t.Fatalf("destination transactions=%+v", rows)
	}
	calls := activity(publicquery.ActivityFilter{Kind: publicquery.InternalTransactions, From: testAddress(10).Hex(), To: testAddress(11).Hex()}).Calls
	if len(calls) != 1 || *calls[0].Value != "5" {
		t.Fatalf("covered calls=%+v", calls)
	}
	withdrawals := activity(publicquery.ActivityFilter{Kind: publicquery.Withdrawals, Address: testAddress(2).Hex()}).Withdrawals
	if len(withdrawals) != 1 || withdrawals[0].Index != "1" || withdrawals[0].Amount != "3200000000" || withdrawals[0].BlockNumber != "1" {
		t.Fatalf("withdrawals=%+v", withdrawals)
	}
	f := publicquery.ActivityFilter{Kind: publicquery.Logs}
	if logs := activity(f).Logs; len(logs) != 3 || logs[0].BlockNumber != "0" || logs[2].BlockNumber != "2" {
		t.Fatalf("covered logs=%+v", logs)
	}
	first, third := testHash(9000), testHash(9002)
	f.Topics[0], f.Topics[2] = &first, &third
	if logs := activity(f).Logs; len(logs) != 0 {
		t.Fatalf("AND topics=%+v", logs)
	}
	f.Or[2] = true
	if logs := activity(f).Logs; len(logs) != 3 {
		t.Fatalf("OR topics=%+v", logs)
	}
	mined, err := blocks.BeneficiaryBlocks(ctx, miner.Hex(), "asc", "", 10)
	if err != nil || len(mined.Blocks) != 3 || mined.Blocks[0].Number != "0" || mined.Blocks[2].Number != "2" {
		t.Fatalf("beneficiary blocks=%+v err=%v", mined, err)
	}
	if _, err := blocks.ByTime(ctx, target, "before"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("unknown head: %v", err)
	}
	watchLive(t, db)
	if timed, err := blocks.ByTime(ctx, target, "before"); err != nil || timed.Number != "1" {
		t.Fatalf("block by time=%+v err=%v", timed, err)
	}
	if _, err := blocks.Countdown(ctx, big.NewInt(4)); err != nil {
		t.Fatal(err)
	}
	if receipt, err := blocks.Receipt(ctx, hash, true); err != nil || !receipt.Success || receipt.FailureReason != nil {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	counts, err := blocks.Counts(ctx, "1")
	if err != nil || counts.Transactions != "1" || *counts.Internal != "1" || *counts.ERC20 != "0" || *counts.ERC721 != "0" || *counts.ERC1155 != "0" {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}

	blockZeroReference := mustBlockRef(t, block0)
	execFixture(t, ctx, db, `
		UPDATE receipts
		SET raw = (raw - 'status') || jsonb_build_object('root', $3::text)
		WHERE chain_id = 1 AND block_number = 0 AND block_hash = $1 AND tx_hash = $2`,
		mustBytes(t, blockZeroReference.Hash), mustBytes(t, block0.Block.Transactions()[0].Hash()),
		"0x"+strings.Repeat("00", common.HashLength),
	)
	tipReference := mustBlockRef(t, block2)
	stateProvider := &fundingAccountSnapshot{
		blockNumber: fmt.Sprint(tipReference.Number), blockHash: tipReference.Hash.String(),
	}
	funding, err := blocks.FirstFunding(ctx, stateProvider, miner)
	if err != nil || funding.BlockNumber != "0" || funding.Amount != "1" || funding.Source == "" || funding.TransactionHash != block0.Block.Transactions()[0].Hash().Hex() {
		t.Fatalf("first funding=%+v err=%v", funding, err)
	}
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='trace@4' AND block_hash=$1`, tipReference.Hash.Bytes())
	if _, err := blocks.FirstFunding(ctx, stateProvider, miner); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("funding after tip coverage withdrawal: %v", err)
	}
}

func developerCoverageBundle(number uint64, blockHash, parentHash, transactionHash common.Hash) chainbundle.Bundle {
	miner := testAddress(1)
	gasPrice := big.NewInt(2_000_000_000)
	withdrawals := []*types.Withdrawal{}
	if number == 1 {
		withdrawals = append(withdrawals, &types.Withdrawal{
			Index: 1, Validator: 117823, Address: testAddress(2), Amount: 3_200_000_000,
		})
	}
	bundle, err := newIntegrationBundle(integrationBundleOptions{
		Number:     number,
		ParentHash: parentHash,
		ExtraData:  []byte("developer-coverage"),
		Coinbase:   miner,
		Transactions: []integrationTransactionOptions{{
			Type:     types.LegacyTxType,
			To:       &miner,
			GasPrice: gasPrice,
			Value:    new(big.Int).SetUint64(number + 1),
			Data:     transactionHash.Bytes(),
			Logs: []*types.Log{{
				Address: testAddress(3),
				Topics:  []common.Hash{testHash(9_000)},
				Data:    []byte("developer-coverage"),
			}},
		}},
		Withdrawals: withdrawals,
		RawExtra:    map[string]any{"integrationVariant": "developer-coverage"},
	})
	if err != nil {
		panic(fmt.Sprintf("build developer coverage bundle: %v", err))
	}
	registerFixtureIdentities(blockHash, bundle.Block.Hash(), transactionHash, bundle.Block.Transactions()[0].Hash())
	return bundle
}

type fundingAccountSnapshot struct {
	blockNumber, blockHash string
}

func (state *fundingAccountSnapshot) AccountKind(context.Context, string) (string, string, string, error) {
	return "eoa", state.blockNumber, state.blockHash, nil
}

func markTraceStageComplete(t *testing.T, ctx context.Context, db *pgxpool.Pool, block chainbundle.Bundle) {
	t.Helper()
	publishTraceFixture(t, ctx, db, block, traceStageCallTracerResponse(t, block.Block.Transactions()[0]), enrich.ReplaySource{})
}

// Replaying a stage reuses successful inputs for the same hash. Only
// fixtures that require a new upstream response should discard this row.
func discardTraceInput(t *testing.T, ctx context.Context, db *pgxpool.Pool, hash common.Hash) {
	t.Helper()
	result, err := db.Exec(ctx, `DELETE FROM block_inputs
 WHERE chain_id=1 AND block_hash=$1 AND kind=$2 AND version=1
   AND error_code='' AND evidence IS NOT NULL`, hash.Bytes(), enrich.TraceStage.String())
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("discard collected trace at %s: rows=%d err=%v", hash, result.RowsAffected(), err)
	}
}

func publishTraceFixture(t *testing.T, ctx context.Context, db *pgxpool.Pool, block chainbundle.Bundle, response json.RawMessage, replay enrich.ReplaySource) {
	t.Helper()
	reference := mustBlockRef(t, block)
	if _, err := db.Exec(ctx, `
		UPDATE transactional_outbox
		SET published_at = clock_timestamp()
		WHERE chain_id = 1 AND topic = 'core.block.canonical' AND message_key = $1`,
		reference.Hash.String(),
	); err != nil {
		t.Fatal(err)
	}
	word, err := enrich.ParseWord(reference.Hash.String())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.TraceStage, ChainID: "1", BlockHash: word, BlockNumber: reference.Number, Replay: replay,
	}); err != nil {
		t.Fatal(err)
	}
	runTracePublication(t, ctx, db, reference.Number, traceFixturePool(t, block, response))
}

func traceFixturePool(t *testing.T, block chainbundle.Bundle, response json.RawMessage) *ethrpc.Pool {
	t.Helper()
	hashes := make([]common.Hash, len(block.Block.Transactions()))
	for index, transaction := range block.Block.Transactions() {
		hashes[index] = transaction.Hash()
	}
	service := &traceStageService{
		blockHash: block.Block.Hash(), hashes: hashes,
		raw: response,
	}
	client := newIntegrationRPCClient(t, "debug", service)
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{
		Name: "developer-trace", Client: client,
		Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeTrace: true},
		Capabilities: ethrpc.CapabilityReport{Methods: map[string]ethrpc.Availability{
			ethrpc.CapabilityDebugTrace: ethrpc.AvailabilityAvailable,
		}},
	}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func runTracePublication(t *testing.T, ctx context.Context, db *pgxpool.Pool, height uint64, pool *ethrpc.Pool) {
	t.Helper()
	var processor enrich.Processor
	var err error
	if pool == nil {
		processor, err = enrich.NewTraceProcessor(db, enrich.TraceLimits{})
	} else {
		processor, err = newTraceFixture(db, pool, enrich.TraceLimits{})
	}
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{
		ID: "developer-trace-" + fmt.Sprint(height), LeaseDuration: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	processed, err := worker.ProcessOne(ctx)
	if err != nil || !processed {
		t.Fatalf("publish trace stage for block %d: processed=%t error=%v", height, processed, err)
	}
}
