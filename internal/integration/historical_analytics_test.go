//go:build integration

package integration_test

import (
	"context"
	"errors"
	"math/big"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/analytics"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/store"
)

func TestHistoricalAnalyticsFinalityAndIndependentSources(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 7, 28, 8, 0, 0, 0, time.UTC)
	genesis := analyticsBundle(t, 0, common.Hash{}, uint64(base.Unix()), 1, 1, "genesis")
	old := analyticsBundle(t, 1, genesis.Block.Hash(), uint64(base.Add(time.Hour).Unix()), 1, 2, "old")
	replacement := analyticsBundle(t, 1, genesis.Block.Hash(), uint64(base.Add(time.Hour).Unix()), 2, 3, "replacement")
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, old}); err != nil {
		t.Fatal(err)
	}
	published := newDerivedPublicationHarness(t, db, newDerivedProcessors(t, db))
	published.process(t, ctx, genesis)
	published.process(t, ctx, old)
	now := base.AddDate(1, 0, 0)
	worker, err := analytics.NewRollupWorker(db, analytics.RollupWorkerOptions{
		ChainID: 1, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func() analytics.RollupResult {
		t.Helper()
		result, err := worker.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	reader, err := analytics.NewReader(db)
	if err != nil {
		t.Fatal(err)
	}
	end := base.Add(4 * time.Hour)
	detail := func(metric analytics.Metric) (analytics.Series, error) {
		return reader.Detail(ctx, analytics.DetailRequest{
			ChainID: "1", Metric: metric, From: base, To: end, Interval: analytics.IntervalHour, Now: now,
		})
	}
	finalize := func(block chainbundle.Bundle) {
		t.Helper()
		ref := mustBlockRef(t, block)
		if err := repo.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
			t.Fatal(err)
		}
	}
	if result := run(); result.Published {
		t.Fatalf("wall time without finality published %+v", result)
	}
	finalize(genesis)
	if result := run(); result.Published {
		t.Fatalf("unconfirmed successor closed a bucket: %+v", result)
	}
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{old}, []chainbundle.Bundle{replacement}, "replace open hour")
	finalize(replacement)
	if result := run(); !result.Published || !result.BucketStart.Equal(base) {
		t.Fatalf("finalized successor should close genesis hour without its own stats: %+v", result)
	}
	published.stageList = []enrich.StageID{enrich.StatsStage}
	published.process(t, ctx, replacement)
	catalogReader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	aggregate, err := catalogReader.AggregateStats(ctx, catalog.AggregateStatsRequest{ChainID: "1", FromBlock: "0", ToBlock: "1"})
	if err != nil || aggregate.ToBlock != "1" || aggregate.Snapshot.BlockNumber != "1" || aggregate.TokenComplete || aggregate.TokenEventCount != nil {
		t.Fatalf("recent stats=%+v err=%v", aggregate, err)
	}
	stats, err := catalogReader.BlockStats(ctx, catalog.BlockStatsRequest{ChainID: "1", FromBlock: "0", ToBlock: "1"})
	if err != nil || len(stats) != 2 || stats[0].TokenTransferCount == nil || *stats[0].TokenTransferCount != "0" || stats[1].TokenTransferCount != nil {
		t.Fatalf("recent token completeness=%+v err=%v", stats, err)
	}
	if result := run(); result.Published {
		t.Fatalf("open finalized hour published: %+v", result)
	}
	boundary := analyticsBundle(t, 2, replacement.Block.Hash(), uint64(base.Add(3*time.Hour).Unix()), 1, 4, "boundary")
	commitCanonical(t, ctx, repo, boundary)
	finalize(boundary)
	if result := run(); !result.Published {
		t.Fatalf("stats waiting on token: %+v", result)
	}
	transactions := readAnalyticsTransactions(t, ctx, reader, base, end, now)
	if transactions.Snapshot.BlockNumber != "1" || !transactions.ToTime.Equal(base.Add(3*time.Hour)) ||
		len(transactions.Points) != 3 || transactions.Points[0].Value != "1" || transactions.Points[1].Value != "2" ||
		transactions.Points[2].Value != "0" || transactions.Points[2].Partial {
		t.Fatalf("wrong branch, boundary or proven empty hour: %+v", transactions)
	}
	checkTokenCutoff := func(want string) {
		t.Helper()
		for _, metric := range []analytics.Metric{analytics.MetricERC20Transfers, analytics.MetricNFTTransfers} {
			series, err := detail(metric)
			if err != nil || series.Snapshot.BlockNumber != want {
				t.Fatalf("%s cutoff=%+v err=%v", metric, series, err)
			}
		}
	}
	checkTokenCutoff("0")
	fees, err := detail(analytics.MetricExecutionFees)
	if err != nil || fees.Snapshot.BlockNumber != "1" {
		t.Fatalf("fee cutoff=%+v err=%v", fees, err)
	}
	published.stageList = []enrich.StageID{enrich.TokenStage}
	published.process(t, ctx, replacement)
	if result := run(); !result.Published {
		t.Fatalf("late token did not publish: %+v", result)
	}
	checkTokenCutoff("1")
	overview, err := reader.Overview(ctx, "1", now)
	if err != nil || len(overview.Metrics) != 18 || overview.Snapshot.BlockNumber != "1" {
		t.Fatalf("overview=%+v err=%v", overview, err)
	}
	// Replay withdraws both token series immediately, without touching fees.
	if _, err := published.queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.TokenStage, ChainID: "1", BlockNumber: 1,
		BlockHash: replacement.Block.Hash(), Replay: enrich.ReplaySource{Kind: "test", Key: "correct-token"},
	}); err != nil {
		t.Fatal(err)
	}
	checkTokenCutoff("0")
	still, err := detail(analytics.MetricExecutionFees)
	if err != nil || !reflect.DeepEqual(still.Points, fees.Points) {
		t.Fatalf("token replay invalidated fees: %+v err=%v", still, err)
	}
	if processed, err := published.worker.ProcessOne(ctx); err != nil || !processed {
		t.Fatalf("token replay processed=%t err=%v", processed, err)
	}
	checkTokenCutoff("0")
	if result := run(); !result.Published {
		t.Fatalf("token repair did not republish: %+v", result)
	}
	checkTokenCutoff("1")
	if result := run(); result.Published || !result.BucketStart.IsZero() {
		t.Fatalf("expected idle worker: %+v", result)
	}

	// Recent reads may advance into an open hour, but never past the
	// contiguous statistics prefix, even when Core has already finalized it.
	checkRecent := func(last string, count int) {
		t.Helper()
		blocks, err := catalogReader.BlockStats(ctx, catalog.BlockStatsRequest{ChainID: "1", FromBlock: "0", ToBlock: "2"})
		if err != nil || len(blocks) != count || blocks[count-1].BlockNumber != last {
			t.Fatalf("recent blocks=%+v err=%v", blocks, err)
		}
		summary, err := catalogReader.AggregateStats(ctx, catalog.AggregateStatsRequest{ChainID: "1", FromBlock: "0", ToBlock: "2"})
		if err != nil || summary.ToBlock != last || summary.Snapshot.BlockNumber != last || !summary.TokenComplete {
			t.Fatalf("recent summary=%+v err=%v", summary, err)
		}
	}
	checkRecent("1", 2)
	published.stageList = []enrich.StageID{enrich.StatsStage, enrich.TokenStage}
	published.process(t, ctx, boundary)
	checkRecent("2", 3)
	if result := run(); result.Published {
		t.Fatalf("recent stats closed an open UTC hour: %+v", result)
	}
	next := analyticsBundle(t, 3, boundary.Block.Hash(), uint64(end.Unix()), 1, 5, "next")
	commitCanonical(t, ctx, repo, next)
	finalize(next)
	if result := run(); !result.Published {
		t.Fatalf("next regular hour: %+v", result)
	}
	// The active rule cannot bridge an interior gap using a different version.
	middle := base.Add(time.Hour)
	var generation int64
	if err := db.QueryRow(ctx, `SELECT source_generation FROM chart_hourly_rollups
        WHERE chain_id=1 AND metric='execution-fees' AND bucket_start=$1`, middle).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE chart_hourly_rollups SET rule_version=2,numerator=999
        WHERE chain_id=1 AND metric='erc20-transfers' AND bucket_start=$1`, middle)
	if _, err := detail(analytics.MetricERC20Transfers); !errors.Is(err, analytics.ErrPending) {
		t.Fatalf("mixed transfer rules: %v", err)
	}
	overview, err = reader.Overview(ctx, "1", now)
	if err != nil || len(overview.Metrics) != 17 || !overview.Pending {
		t.Fatalf("one missing metric: count=%d pending=%t err=%v", len(overview.Metrics), overview.Pending, err)
	}
	for _, item := range overview.Metrics {
		if item.Metric == analytics.MetricERC20Transfers {
			t.Fatal("partial ERC-20 window was summarized")
		}
	}
	execFixture(t, ctx, db, `INSERT INTO chart_rollup_dirty_hours(chain_id,bucket_start) VALUES (1,$1)`, middle)
	if result := run(); !result.Published {
		t.Fatalf("missing rule was not rebuilt: %+v", result)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chart_hourly_rollups WHERE chain_id=1 AND metric='execution-fees'
        AND bucket_start=$1 AND source_generation=$2`, 1, middle, generation)
	transfers, err := detail(analytics.MetricERC20Transfers)
	if err != nil || len(transfers.Points) != 4 || transfers.Points[1].Value != "0" {
		t.Fatalf("rebuilt transfer series=%+v err=%v", transfers, err)
	}
	// Genesis has no parent interval. Blocks 1 and 2 contribute two and
	// one transactions over 3600 and 7200 seconds respectively.
	tps, err := detail(analytics.MetricAverageTPS)
	if err != nil || len(tps.Points) != 2 || tps.Summary.Average == nil || *tps.Summary.Average != "0.000277777777777778" {
		t.Fatalf("weighted TPS=%+v err=%v", tps, err)
	}

}

func TestHistoricalAnalyticsTenYearHourlyRollupQueryStaysBounded(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(95_000), common.Hash{}, testHash(95_001), "analytics-performance")
	commitCanonical(t, ctx, repository, genesis)
	from := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(10, 0, 0)
	if _, err := db.Exec(ctx, `
		INSERT INTO chart_hourly_rollups (
            chain_id, metric, rule_version, bucket_start, stage, stage_version, from_block, to_block,
            successor_hour, successor_hash, successor_attachment, block_count, numerator
        )
        SELECT 1, 'execution-fees', 1, bucket, 'stats', 4, 0, 0, bucket+interval '1 hour',
               decode(repeat('ab',32),'hex'), 1, 1, 21000
		FROM generate_series(
		    $1::timestamptz,
		    $2::timestamptz - interval '1 hour',
		    interval '1 hour'
		) AS bucket`, from, to); err != nil {
		t.Fatalf("seed ten-year hourly rollups: %v", err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO chart_rollup_backfill (
		    chain_id, available_from, available_to, completed_blocks,
		    total_blocks, complete
		) VALUES (1, $1, $2::timestamptz - interval '1 hour', 1, 1, true)
		ON CONFLICT (chain_id) DO UPDATE SET
		    available_from = EXCLUDED.available_from,
		    available_to = EXCLUDED.available_to,
		    completed_blocks = 1, total_blocks = 1, complete = true`,
		from, to,
	); err != nil {
		t.Fatalf("seed analytics coverage: %v", err)
	}
	reader, err := analytics.NewReader(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, years := range []int{1, 5, 10} {
		to := from.AddDate(years, 0, 0)
		durations := make([]time.Duration, 5)
		for index := range durations {
			started := time.Now()
			series, readErr := reader.Detail(ctx, analytics.DetailRequest{
				ChainID: "1", Metric: analytics.MetricExecutionFees,
				From: from, To: to, Interval: analytics.IntervalAuto,
				Now: time.Date(2026, 7, 28, 0, 0, 0, 0, time.UTC),
			})
			durations[index] = time.Since(started)
			if readErr != nil {
				t.Fatalf("read ten-year analytics: %v", readErr)
			}
			if len(series.Points) == 0 || len(series.Points) > 500 ||
				(years == 10 && series.Interval != analytics.IntervalMonth) {
				t.Fatalf("ten-year series interval=%s points=%d", series.Interval, len(series.Points))
			}
		}
		slices.Sort(durations)
		p95 := durations[len(durations)-1]
		t.Logf("%d-year hourly rollup query p95=%s samples=%v", years, p95, durations)
		if p95 >= 500*time.Millisecond {
			t.Fatalf("%d-year hourly rollup query p95=%s, want <500ms; samples=%v", years, p95, durations)
		}
	}
}

func readAnalyticsTransactions(
	t *testing.T,
	ctx context.Context,
	reader *analytics.Reader,
	from time.Time,
	to time.Time,
	now time.Time,
) analytics.Series {
	t.Helper()
	series, err := reader.Detail(ctx, analytics.DetailRequest{
		ChainID: "1", Metric: analytics.MetricTransactions,
		From: from, To: to, Interval: analytics.IntervalHour, Now: now,
	})
	if err != nil {
		t.Fatalf("read transaction analytics: %v", err)
	}
	return series
}

func analyticsBundle(
	t *testing.T,
	number uint64,
	parent common.Hash,
	timestamp uint64,
	transactionCount int,
	gasPrice int64,
	variant string,
) chainbundle.Bundle {
	t.Helper()
	to := testAddress(90)
	transactions := make([]integrationTransactionOptions, transactionCount)
	for index := range transactions {
		transactions[index] = integrationTransactionOptions{
			Type: types.DynamicFeeTxType, To: &to,
			Data:     []byte{byte(number), byte(index)},
			GasPrice: big.NewInt(gasPrice),
		}
	}
	bundle, err := newIntegrationBundle(integrationBundleOptions{
		Number: number, ParentHash: parent, Timestamp: timestamp,
		ExtraData: []byte(variant), Transactions: transactions,
	})
	if err != nil {
		t.Fatalf("build analytics bundle: %v", err)
	}
	return bundle
}
