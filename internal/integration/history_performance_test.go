//go:build integration

package integration_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
)

// BenchmarkMainnetHistory samples a fixed finalized suffix with a single
// bounded endpoint. Never auto-scale a live request budget with b.N.
func BenchmarkMainnetHistory(b *testing.B) {
	url := os.Getenv("ETHERVIEW_HISTORY_RPC")
	if url == "" {
		b.Skip("requires a dedicated history RPC")
	}
	if b.N != 1 {
		b.Fatal("run with -benchtime=1x")
	}
	ctx, cancel := context.WithTimeout(b.Context(), 2*time.Minute)
	defer cancel()
	db := newMigratedPostgres(b)
	client, err := ethrpc.NewClient(ctx, url, ethrpc.ClientOptions{RequestsPerSecond: 2})
	if err != nil {
		b.Fatal("cannot initialize the history endpoint")
	}
	defer client.Close()
	endpoint := ethrpc.Endpoint{Name: "history", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeHistory: true, ethrpc.PurposeTrace: true}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{endpoint}, ethrpc.PoolOptions{})
	if err != nil {
		b.Fatal(err)
	}
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		b.Fatal(err)
	}
	if err := store.BindChainIdentity(ctx, db, "1", params.MainnetGenesisHash); err != nil {
		b.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		b.Fatal(err)
	}
	const count = 4
	hash := common.HexToHash("0xaedf96ddfd7fbedb264e1d362fbf1b8ac35f8781f63d97411beea20967b1038a")
	fetch := ethrpc.Fetcher{ReceiptStrategy: ethrpc.ReceiptStrategyBlockMethod}
	var bundles []chainbundle.Bundle
	var transactions int
	var size int64
	var lsn string
	if err := db.QueryRow(ctx, `SELECT pg_database_size(current_database()),pg_current_wal_insert_lsn()::text`).Scan(&size, &lsn); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	start := time.Now()
	for range count {
		block, err := fetch.ByHash(ctx, &endpoint, hash)
		if err != nil {
			b.Fatalf("cannot fetch and validate history block %s", hash)
		}
		bundles = append(bundles, block)
		transactions += len(block.Block.Transactions())
		hash = block.Block.ParentHash()
	}
	slices.Reverse(bundles)
	if _, err := repo.CommitCanonicalSegment(ctx, "1", bundles); err != nil {
		b.Fatal(err)
	}
	core := time.Since(start)
	scheduler := syncer.ExecutionInputs{DB: db, ChainID: "1", Trace: true, StateDiff: true}
	if ok, err := scheduler.Schedule(ctx); err != nil || !ok {
		b.Fatalf("schedule %t: %v", ok, err)
	}
	collector := enrich.TraceInputCollector{DB: db, ChainID: "1", Trace: true, StateDiff: true, Pool: pool, Timeout: 15 * time.Second}
	for i := range count * 2 {
		if ok, err := collector.CollectOne(ctx); err != nil || !ok {
			b.Fatalf("history input acquisition stopped after %d items", i)
		}
	}
	elapsed := time.Since(start)
	b.StopTimer()
	var evidence int
	var growth, wal int64
	if err := db.QueryRow(ctx, `SELECT count(*),pg_database_size(current_database())-$1::bigint,
		pg_wal_lsn_diff(pg_current_wal_insert_lsn(),$2::pg_lsn)::bigint FROM block_inputs
		WHERE kind IN ('trace@4','state_diff@3') AND error_code='' AND evidence IS NOT NULL`, size, lsn).Scan(&evidence, &growth, &wal); err != nil || evidence != count*2 {
		b.Fatalf("execution inputs %d: %v", evidence, err)
	}
	b.ReportMetric(float64(transactions), "tx")
	b.ReportMetric(count/core.Seconds(), "core-blocks/s")
	b.ReportMetric(count/elapsed.Seconds(), "blocks-with-inputs/s")
	b.ReportMetric(float64(growth), "db-bytes")
	b.ReportMetric(float64(wal), "wal-bytes")
}
