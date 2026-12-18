//go:build integration

package integration_test

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/nativetransfer"
	"github.com/islishude/etherview/internal/store"
)

func TestAmsterdamReceiptLogsPaginationAndReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	repository, _ := store.NewPostgresRepository(db)
	genesis := testBundle(0, testHash(190000), testHash(0), testHash(190001), "native-pre-fork")
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis}); err != nil {
		t.Fatal(err)
	}
	from, to := common.HexToAddress("0x1234"), common.HexToAddress("0x5678")
	max := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	makeBlock := func(extra string, logs bool) chainbundle.Bundle {
		var entries []*types.Log
		if logs {
			for range 2 {
				entries = append(entries, &types.Log{Address: params.SystemAddress, Topics: []common.Hash{nativetransfer.Topic, common.BytesToHash(from[:]), common.BytesToHash(to[:])}, Data: max.FillBytes(make([]byte, 32))})
			}
		}
		bundle, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), ExtraData: []byte(extra), Amsterdam: true, GrossGasExtra: 1000, Transactions: []integrationTransactionOptions{{Type: 2, Logs: entries}}})
		if err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	block := makeBlock("native", true)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	logReader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	logRequest := catalog.TransactionResourceRequest{ChainID: "1", TransactionHash: block.Block.Transactions()[0].Hash().Hex(), Limit: 1}
	assertLogs := func() catalog.TransactionLogPage {
		t.Helper()
		page, err := logReader.TransactionLogs(ctx, logRequest)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("logs=%+v err=%v", page, err)
		}
		decoded := page.Items[0].Decoding
		if decoded.Status != "decoded" || decoded.Protocol != "eip7708" || decoded.Attribution.Mode != "protocol" || decoded.ABISource != nil {
			t.Fatalf("decoding=%+v", decoded)
		}
		if len(decoded.Arguments) != 3 || decoded.Arguments[2].Value != max.String() {
			t.Fatalf("amount=%+v", decoded)
		}
		return page
	}
	// Core receipt ingestion alone must make both log views decodable.
	addressRequest := catalog.AddressLogRequest{ChainID: "1", Address: params.SystemAddress.Hex()}
	addressLogs, err := logReader.AddressLogs(ctx, addressRequest)
	if err != nil || len(addressLogs.Items) != 2 {
		t.Fatalf("system logs=%+v err=%v", addressLogs, err)
	}
	decoded := addressLogs.Items[0].Log.Decoding
	if decoded.Protocol != "eip7708" || len(decoded.Arguments) != 3 || decoded.Arguments[2].Value != max.String() {
		t.Fatalf("system log=%+v", decoded)
	}
	firstLogs := assertLogs()
	if firstLogs.NextCursor == "" || firstLogs.Items[0].LogIndex != "0" {
		t.Fatalf("first logs=%+v", firstLogs)
	}
	logRequest.Cursor = firstLogs.NextCursor
	lastLogs := assertLogs()
	if lastLogs.NextCursor != "" || lastLogs.Items[0].LogIndex != "1" {
		t.Fatalf("last logs=%+v", lastLogs)
	}
	replacement := makeBlock("native-replacement", false)
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{block}, []chainbundle.Bundle{replacement}, "native replacement")
	if page, err := logReader.AddressLogs(ctx, addressRequest); err != nil || len(page.Items) != 0 {
		t.Fatalf("orphaned system logs=%+v err=%v", page, err)
	}
	logRequest.Cursor = firstLogs.NextCursor
	if _, err := logReader.TransactionLogs(ctx, logRequest); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("reorg log cursor: %v", err)
	}
	logRequest.Cursor = ""
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{block}, "native reattach")
	assertLogs()
}

func TestAmsterdamFailedReceiptCannotReportTransfer(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	// The receipts root authenticates the supplied logs, even when the
	// source reports a transfer alongside a failed execution status.
	block, err := newIntegrationBundle(integrationBundleOptions{
		Amsterdam: true,
		Transactions: []integrationTransactionOptions{{
			Failed: true,
			Logs: []*types.Log{{
				Address: params.SystemAddress,
				Topics:  []common.Hash{nativetransfer.Topic, common.HexToHash("0x1"), common.HexToHash("0x2")},
				Data:    common.LeftPadBytes([]byte{1}, 32),
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repository, block)
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = reader.TransactionLogs(ctx, catalog.TransactionResourceRequest{
		ChainID: "1", TransactionHash: block.Block.Transactions()[0].Hash().Hex(),
	})
	if !errors.Is(err, catalog.ErrCorruptData) {
		t.Errorf("failed transaction log error = %v", err)
	}
	_, err = reader.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: params.SystemAddress.Hex()})
	if !errors.Is(err, catalog.ErrCorruptData) {
		t.Errorf("failed system address log error = %v", err)
	}
}

func TestAmsterdamStatisticsSeparateGrossAndChargedGas(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, _ := store.NewPostgresRepository(db)
	bundle, err := newIntegrationBundle(integrationBundleOptions{Amsterdam: true, GrossGasExtra: 4000, BaseFee: big.NewInt(2), Transactions: []integrationTransactionOptions{{Type: 2, GasPrice: big.NewInt(3)}}})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repository, bundle)
	configureAtomicStatsStart(t, ctx, db)
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	queue, _ := enrich.NewPostgresJobQueue(db)
	processor, _ := enrich.NewPostgresStatsProcessor(db)
	word, _ := enrich.ParseWord(bundle.Block.Hash().Hex())
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StatsStage, ChainID: "1", BlockHash: word, BlockNumber: 0}); err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "amsterdam-stats", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := worker.ProcessOne(ctx); err != nil || !found {
		t.Fatalf("stats found=%t err=%v", found, err)
	}
	var gross, burn, fee, priority string
	if err := db.QueryRow(ctx, `SELECT gas_used::text,burned_wei::text,execution_gas_fee_wei::text,priority_fee_wei::text FROM block_statistics WHERE block_hash=$1`, bundle.Block.Hash().Bytes()).Scan(&gross, &burn, &fee, &priority); err != nil {
		t.Fatal(err)
	}
	if gross != "25000" || burn != "42000" || fee != "63000" || priority != "21000" {
		t.Fatalf("gross=%s burn=%s fee=%s priority=%s", gross, burn, fee, priority)
	}
}
