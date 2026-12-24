//go:build integration

package integration_test

import (
	"context"
	"errors"
	"math/big"
	"strings"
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
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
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
	logReader, err := catalog.NewPostgres(newMigratedPostgres(t), catalog.Options{PositionDB: db})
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
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{block}, "native reattach")
	if _, err := logReader.TransactionLogs(ctx, logRequest); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("log cursor survived reattachment: %v", err)
	}
	logRequest.Cursor = ""
	logRequest.Cursor = assertLogs().NextCursor
	repaired, err := withIntegrationBlockRawField(block, "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err = repository.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := logReader.TransactionLogs(ctx, logRequest); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("log cursor survived repair: %v", err)
	}
}

func TestAmsterdamProtocolLogsMatchReceipt(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	transfer := func(value byte) *types.Log {
		return &types.Log{
			Address: params.SystemAddress,
			Topics:  []common.Hash{nativetransfer.Topic, common.HexToHash("0x1"), common.HexToHash("0x2")},
			Data:    common.LeftPadBytes([]byte{value}, 32),
		}
	}
	// A preceding transaction makes the block log indices differ from the
	// positions within the receipt. The two transfers differ only in value.
	block, err := newIntegrationBundle(integrationBundleOptions{
		Amsterdam: true,
		Transactions: []integrationTransactionOptions{
			{Logs: []*types.Log{{Address: testAddress(44), Topics: []common.Hash{testHash(45)}}}},
			{Logs: []*types.Log{transfer(1), transfer(2)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repository, block)
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	transaction := catalog.TransactionResourceRequest{ChainID: "1", TransactionHash: block.Block.Transactions()[1].Hash().Hex()}
	address := catalog.AddressLogRequest{ChainID: "1", Address: params.SystemAddress.Hex()}
	if page, err := reader.TransactionLogs(ctx, transaction); err != nil || len(page.Items) != 2 || page.Items[1].LogIndex != "2" {
		t.Fatalf("transaction logs = %+v, err = %v", page, err)
	}
	if page, err := reader.AddressLogs(ctx, address); err != nil || len(page.Items) != 2 || page.Items[0].Log.LogIndex != "2" {
		t.Fatalf("address logs = %+v, err = %v", page, err)
	}
	assertCorrupt := func(t *testing.T) {
		t.Helper()
		if _, err := reader.TransactionLogs(ctx, transaction); !errors.Is(err, catalog.ErrCorruptData) {
			t.Errorf("transaction logs error = %v", err)
		}
		if _, err := reader.AddressLogs(ctx, address); !errors.Is(err, catalog.ErrCorruptData) {
			t.Errorf("address logs error = %v", err)
		}
	}
	for _, tc := range []struct{ field, replacement string }{
		{"transactionHash", testHash(48).Hex()},
		{"transactionIndex", "0x0"},
		{"blockHash", testHash(49).Hex()},
		{"blockNumber", "0x1"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			execFixture(t, ctx, db, `UPDATE receipts SET raw=jsonb_set($1::jsonb,ARRAY[$2::text],to_jsonb($3::text))
				WHERE tx_index=1`, block.RawReceipts[1], tc.field, tc.replacement)
			assertCorrupt(t)
		})
	}
	t.Run("duplicate log index", func(t *testing.T) {
		execFixture(t, ctx, db, `UPDATE receipts SET raw=jsonb_set($1::jsonb,'{logs}',($1::jsonb->'logs') || ($1::jsonb->'logs'->0))
			WHERE tx_index=1`, block.RawReceipts[1])
		assertCorrupt(t)
	})
	execFixture(t, ctx, db, `UPDATE receipts SET raw=$1::jsonb WHERE tx_index=1`, block.RawReceipts[1])
	for _, tc := range []struct{ name, path, replacement string }{
		{"amount from another log", "{data}", common.HexToHash("0x1").Hex()},
		{"recipient", "{topics,2}", common.HexToHash("0x3").Hex()},
		{"signature", "{topics,0}", testHash(46).Hex()},
		{"emitter", "{address}", testAddress(47).Hex()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execFixture(t, ctx, db, `UPDATE logs SET raw=jsonb_set($1::jsonb,$2::text::text[],to_jsonb($3::text))
				WHERE log_index=2`, block.RawLogs[1][1], tc.path, tc.replacement)
			assertCorrupt(t)
		})
	}
}

type logDetailReads struct {
	reading       bool
	queries, rows int64
}

func (r *logDetailReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.reading = strings.HasPrefix(data.SQL, "-- name: CatalogTransactionLogs ")
	return ctx
}

func (r *logDetailReads) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if r.reading {
		r.queries++
		r.rows += data.CommandTag.RowsAffected()
	}
}

func TestAmsterdamReceiptLogReadBudget(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]*types.Log, 500)
	for i := range entries {
		entries[i] = &types.Log{
			Address: params.SystemAddress,
			Topics:  []common.Hash{nativetransfer.Topic, common.HexToHash("0x1"), common.HexToHash("0x2")},
			Data:    common.LeftPadBytes([]byte{1}, 32),
		}
	}
	recipient := common.HexToHash("0x3")
	entries[300].Topics[2] = recipient
	block, err := newIntegrationBundle(integrationBundleOptions{
		Amsterdam: true, Transactions: []integrationTransactionOptions{{Logs: entries}, {Logs: entries}},
	})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repository, block)
	var reads logDetailReads
	config := db.Config().ConnConfig
	config.Tracer = &reads
	pool := testpgx.Pool(t, config, 1)
	defer pool.Close()
	reader, err := catalog.NewPostgres(pool, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	address := catalog.AddressLogRequest{ChainID: "1", Address: params.SystemAddress.Hex(), Topics: [4]string{2: recipient.Hex()}}
	page, err := reader.AddressLogs(ctx, address)
	if err != nil || len(page.Items) != 2 || page.NextCursor != "" || reads.queries != 2 || reads.rows != 2 {
		t.Errorf("filtered logs=%d detail queries=%d rows=%d err=%v", len(page.Items), reads.queries, reads.rows, err)
	}
	reads = logDetailReads{}
	tx := catalog.TransactionResourceRequest{ChainID: "1", TransactionHash: block.Block.Transactions()[0].Hash().Hex(), Limit: 2}
	logs, err := reader.TransactionLogs(ctx, tx)
	if err != nil || len(logs.Items) != 2 || logs.NextCursor == "" || reads.queries != 1 || reads.rows != 2 {
		t.Errorf("transaction logs=%d detail queries=%d rows=%d err=%v", len(logs.Items), reads.queries, reads.rows, err)
	}

	var size int
	if err := db.QueryRow(ctx, `SELECT octet_length(raw::text) FROM logs WHERE log_index=800`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	// Count the rows PostgreSQL actually sends, including the cost of a
	// receipt copy. A larger limit must not crowd out a smaller prefix.
	for _, tc := range []struct{ limit, pairs int }{
		{2, 2}, {3, 2}, {25, 1}, {25, 5},
	} {
		bounded, err := catalog.NewPostgres(pool, catalog.Options{MaxTraceDataBytes: 2 * tc.pairs * size})
		if err != nil {
			t.Fatal(err)
		}
		reads = logDetailReads{}
		request := tx
		request.Limit = tc.limit
		forward, err := bounded.TransactionLogs(ctx, request)
		if err != nil || len(forward.Items) != tc.pairs || forward.NextCursor == "" || reads.rows != int64(tc.pairs) {
			t.Errorf("transaction limit=%d pairs=%d logs=%d detail rows=%d err=%v", tc.limit, tc.pairs, len(forward.Items), reads.rows, err)
		}
		reads = logDetailReads{}
		backward, err := bounded.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Address, Limit: tc.limit})
		if err != nil || len(backward.Items) != tc.pairs || backward.NextCursor == "" || reads.rows != int64(tc.pairs) {
			t.Errorf("address limit=%d pairs=%d logs=%d detail rows=%d err=%v", tc.limit, tc.pairs, len(backward.Items), reads.rows, err)
		}
	}
	reader, err = catalog.NewPostgres(pool, catalog.Options{MaxTraceDataBytes: 2 * size})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"800", "300"} {
		page, err := reader.AddressLogs(ctx, address)
		if err != nil || len(page.Items) != 1 || page.Items[0].Log.LogIndex != want || (page.NextCursor != "") != (i == 0) {
			t.Fatalf("address page %d items=%d cursor=%q err=%v", i, len(page.Items), page.NextCursor, err)
		}
		address.Cursor = page.NextCursor
	}
	// Within one inclusion the receipt is stored in the opposite order
	// from the address page. The last block log must get the budget first.
	reverse := catalog.AddressLogRequest{ChainID: "1", Address: params.SystemAddress.Hex(), Limit: 2}
	for _, want := range []string{"999", "998"} {
		page, err := reader.AddressLogs(ctx, reverse)
		if err != nil || len(page.Items) != 1 || page.Items[0].Log.LogIndex != want || page.NextCursor == "" {
			t.Fatalf("reverse page starting at %s items=%d cursor=%q err=%v", want, len(page.Items), page.NextCursor, err)
		}
		reverse.Cursor = page.NextCursor
	}
	for _, want := range []string{"0", "1"} {
		logs, err := reader.TransactionLogs(ctx, tx)
		if err != nil || len(logs.Items) != 1 || logs.Items[0].LogIndex != want || logs.NextCursor == "" {
			t.Fatalf("transaction page starting at %s items=%d cursor=%q err=%v", want, len(logs.Items), logs.NextCursor, err)
		}
		tx.Cursor = logs.NextCursor
	}
	reader, err = catalog.NewPostgres(pool, catalog.Options{MaxTraceDataBytes: 2*size - 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.AddressLogs(ctx, address); !errors.Is(err, catalog.ErrUnavailable) {
		t.Errorf("oversized first log error = %v", err)
	}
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

func TestAmsterdamWriterScheduleAndRestart(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	const activation = uint64(1700000001)
	if err := repo.BindForkSchedule(ctx, 1, new(activation)); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []uint64{activation - 1, activation, activation + 1} {
		for _, active := range []bool{false, true} {
			bundle, err := newIntegrationBundle(integrationBundleOptions{Number: stamp - (activation - 1), Amsterdam: active, Timestamp: stamp})
			if err != nil {
				t.Fatal(err)
			}
			err = repo.PrepareRange(ctx, "1", []chainbundle.Bundle{bundle})
			if (err == nil) != (active == (stamp >= activation)) {
				t.Fatalf("time=%d fields=%v: %v", stamp, active, err)
			}
		}
	}
	reopened, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.BindForkSchedule(ctx, 1, nil); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("conflicting schedule: %v", err)
	}
}
