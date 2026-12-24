//go:build integration

package integration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
)

type sealedHead struct{ *replicaHeadSource }

func (s sealedHead) ObserveHead(ctx context.Context) (syncer.HeadObservation, error) {
	head, err := s.replicaHeadSource.ObserveHead(ctx)
	head.Fetch = func(context.Context) (chainbundle.Bundle, error) {
		return chainbundle.Bundle{}, errors.New("block body no longer available")
	}
	return head, err
}

func TestPreparedRangeInvisibleUntilAuthorizedRestart(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	a := testBundle(0, testHash(601), testHash(0), testHash(602), "first")
	b := testBundle(1, testHash(603), a.Block.Hash(), testHash(604), "second")
	h := testBundle(2, testHash(605), b.Block.Hash(), testHash(606), "head")
	for _, batch := range [][]chainbundle.Bundle{{a, b}, {h}} {
		if err := repo.PrepareRange(ctx, "1", batch); err != nil {
			t.Fatal(err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_bundle_seals`, 3)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM receipts`, 3)
	for _, table := range []string{"canonical_blocks", "canonical_attachments", "chain_changes", "core_coverage_ranges", "transactional_outbox"} {
		assertRowCount(t, ctx, db, "SELECT count(*) FROM "+table, 0)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	bh, th := h.Block.Hash().Hex(), h.Block.Transactions()[0].Hash().Hex()
	if _, err := reader.Block(ctx, bh); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("unattached block returned %v", err)
	}
	// New process. The trusted header is still available, but fetching a
	// body fails and the head source has no usable historical blocks.
	next, _ := store.NewPostgresRepository(db)
	service := syncer.Service{ChainID: "1", Workers: 2, BackfillBatchBlocks: 2, Tracker: &syncer.Tracker{}, Repository: next,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: next}, Source: sealedHead{&replicaHeadSource{bundle: h}}}
	if err := service.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Block(ctx, bh); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Transaction(ctx, th); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO sync_runtime_status(chain_id,writer_term,latest_number,last_poll_at) VALUES(1,1,5,now()) ON CONFLICT(chain_id) DO UPDATE SET latest_number=5,ready=false,backfill_complete=false`); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Block(ctx, "3"); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("ahead block: %v", err)
	}
	if _, _, err := reader.BlockTransactions(ctx, "3", "", 10); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("ahead transactions: %v", err)
	}
	counts := catalog.BlockReader{DB: db, ChainID: 1}
	if _, err := counts.Counts(ctx, "3"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("ahead counts: %v", err)
	}
	if _, err := counts.Counts(ctx, "6"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("future counts: %v", err)
	}
	if _, err := reader.Search(ctx, "3", 10); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("ahead search: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE sync_runtime_status SET latest_number=2 WHERE chain_id=1`); err != nil {
		t.Fatal(err)
	}
	hidden := testBundle(2, testHash(607), b.Block.Hash(), testHash(608), "unselected")
	if err := next.PrepareRange(ctx, "1", []chainbundle.Bundle{hidden}); err != nil {
		t.Fatal(err)
	}
	bh, th = hidden.Block.Hash().Hex(), hidden.Block.Transactions()[0].Hash().Hex()
	if _, err := reader.Block(ctx, bh); !errors.Is(err, publicquery.ErrNotFound) {
		t.Fatalf("unattached block after startup returned %v", err)
	}
	if _, err := reader.Transaction(ctx, th); !errors.Is(err, publicquery.ErrNotFound) {
		t.Fatalf("unattached transaction returned %v", err)
	}
	if _, _, err := reader.BlockTransactions(ctx, bh, "", 10); !errors.Is(err, publicquery.ErrNotFound) {
		t.Fatalf("unattached block transactions returned %v", err)
	}
	for _, hash := range []string{bh, th} {
		hits, err := reader.Search(ctx, hash, 10)
		if err != nil || len(hits) > 0 {
			t.Fatalf("search leaked unpublished facts %+v %v", hits, err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_attachments WHERE detached_seq IS NULL`, 3)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes WHERE kind IN ('start','prepend') AND new_high=2`, 2)
	if _, err := next.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{h}); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes`, 2)
	altered, err := withIntegrationBlockRawField(h, "providerNote", "disagrees")
	if err != nil {
		t.Fatal(err)
	}
	if err := next.PrepareRange(ctx, "1", []chainbundle.Bundle{altered}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("same-hash conflict %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_bundle_evidence WHERE reason='conflict'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM blocks WHERE raw ? 'providerNote'`, 0)
	if err := next.RefreshCanonical(ctx, "1", altered, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_bundle_evidence WHERE reason='repair'`, 1)
	if ok, err := next.ResumePrepared(ctx, "1", store.BlockRange{Start: 2, End: 2}, h.Block.Hash(), nil, nil); ok || err != nil {
		t.Fatalf("superseded preparation usable=%t %v", ok, err)
	}
}

func TestAttachmentLifetimeRejectsFirstClaimAfterReturn(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	genesis := testBundle(0, testHash(610), testHash(0), testHash(611), "genesis")
	a := testBundle(1, testHash(612), genesis.Block.Hash(), testHash(613), "A")
	b := testBundle(1, testHash(614), genesis.Block.Hash(), testHash(615), "B")
	commitCanonical(t, ctx, repo, genesis)
	commitCanonical(t, ctx, repo, a)
	q, _ := enrich.NewPostgresJobQueue(db)
	if _, err := q.Enqueue(ctx, enrich.EnqueueRequest{ChainID: "1", BlockNumber: 1, BlockHash: a.Block.Hash(), Stage: enrich.StatsStage}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := q.Claim(ctx, "before", []enrich.StageID{enrich.StatsStage}, time.Minute)
	if !ok || err != nil {
		t.Fatalf("claim=%v %v", ok, err)
	}
	prior, err := repo.CanonicalAnchor(ctx, "1", 1)
	if err != nil {
		t.Fatal(err)
	}
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{a}, []chainbundle.Bundle{b}, "A to B")
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{b}, []chainbundle.Bundle{a}, "B to A")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_attachments WHERE number=0 AND detached_seq IS NULL`, 1)
	assertRowCount(t, ctx, db, `SELECT count(DISTINCT attached_seq) FROM canonical_attachments WHERE block_hash=$1`, 2, a.Block.Hash().Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_attachments h JOIN canonical_blocks c ON h.chain_id=c.chain_id AND h.number=c.number AND h.attached_seq=c.attachment WHERE h.detached_seq IS NULL AND h.block_hash=$1`, 1, a.Block.Hash().Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_attachments WHERE detached_seq>attached_seq`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_bundle_seals`, 3)
	child := testBundle(2, testHash(616), a.Block.Hash(), testHash(617), "delayed child")
	if _, err := repo.AppendAfter(ctx, "1", prior, []chainbundle.Bundle{child}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("delayed append extended a different lifetime: %v", err)
	}
	if ok, err := repo.ResumePrepared(ctx, "1", store.BlockRange{Start: 2, End: 2}, child.Block.Hash(), &prior, nil); ok || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("delayed recovery extended a different lifetime: ok=%t err=%v", ok, err)
	}
	if err := repo.RefreshCanonical(ctx, "1", a, store.RefreshOptions{Expected: &prior}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("old attachment refreshed same hash: %v", err)
	}
	if err := repo.ApplyReorg(ctx, "1", store.Reorg{ExpectedTip: &prior, Ancestor: mustBlockRef(t, genesis),
		Detached: []store.BlockRef{mustBlockRef(t, a)}, Attached: []chainbundle.Bundle{b},
		Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, b)), Reason: "late branch"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("old attachment changed selection: %v", err)
	}
	// Exercise the identity check even after any pending outbox fence is gone.
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	processor, _ := enrich.NewPostgresStatsProcessor(db)
	result, err := processor.ProcessLease(ctx, lease, q)
	if err != nil || result.Details["outcome"] != "stale_canonical_skipped" {
		t.Fatalf("first attachment published %+v err=%v", result, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM published_block_stage_results WHERE stage='stats'`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_statistics WHERE block_hash=$1`, 0, a.Block.Hash().Bytes())
}

func TestChainWriterExpiresWhileWaitingForFinalLock(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	b := testBundle(0, testHash(823), testHash(0), testHash(824), "check")
	ok, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		execFixture(t, run, db, "UPDATE chain_writers SET expires_at=clock_timestamp()+interval '2 seconds' WHERE chain_id=1")
		l, e := db.Begin(run)
		if e != nil {
			return e
		}
		defer dbaccess.Rollback(ctx, l)
		if _, e = l.Exec(run, "SELECT term FROM chain_writers WHERE chain_id=1 FOR UPDATE"); e != nil {
			return e
		}
		ch := make(chan error, 1)
		go func() { _, e := w.CommitCanonicalSegment(run, "1", []chainbundle.Bundle{b}); ch <- e }()
		var waiting bool
		for !waiting {
			if e = db.QueryRow(run, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))", l.Conn().PgConn().PID()).Scan(&waiting); e != nil {
				return e
			}
			select {
			case x := <-ch:
				t.Fatalf("ended before scheduled wait %v", x)
			case <-time.After(5 * time.Millisecond):
			}
		}
		var expired bool
		for !expired {
			if err := db.QueryRow(run, "SELECT clock_timestamp() >= expires_at FROM chain_writers WHERE chain_id=1").Scan(&expired); err != nil {
				return err
			}
			if !expired {
				time.Sleep(10 * time.Millisecond)
			}
		}
		if e = l.Rollback(run); e != nil {
			return e
		}
		e = <-ch
		if !errors.Is(e, store.ErrWriterLost) {
			t.Errorf("inner publication returned %v", e)
		}
		return e
	})
	if !ok || !errors.Is(err, store.ErrWriterLost) {
		t.Fatalf("acquired=%v error=%v", ok, err)
	}
	for _, table := range []string{"canonical_blocks", "canonical_attachments", "chain_changes", "transactional_outbox", "runtime_events", "core_coverage_ranges", "index_checkpoints", "browsing_blocks", "browsing_coverage"} {
		assertRowCount(t, ctx, db, "SELECT count(*) FROM "+table, 0)
	}
}

func TestChainWriterRejectsExpiredTermAcrossBothEdgesAndFinality(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	a := testBundle(0, testHash(621), testHash(0), testHash(622), "parent")
	b := testBundle(1, testHash(623), a.Block.Hash(), testHash(624), "left")
	c := testBundle(2, testHash(625), b.Block.Hash(), testHash(626), "right")
	commitCanonical(t, ctx, repo, b)
	var old store.Repository
	ok, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		old = w
		if _, ok, err := w.ClaimBackfillRange(run, "1", store.BlockRange{}, "old", time.Now(), time.Hour); !ok || err != nil {
			t.Fatalf("old claim=%v %v", ok, err)
		}
		execFixture(t, run, db, `UPDATE chain_writers SET expires_at=clock_timestamp()`)
		return nil
	})
	if !ok || !errors.Is(err, store.ErrWriterLost) {
		t.Fatalf("lost term=%v %v", ok, err)
	}
	ok, err = repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		lease, found, err := w.ClaimBackfillRange(run, "1", store.BlockRange{}, "new", time.Now(), time.Minute)
		if err != nil || !found {
			t.Fatalf("claim=%t %v", found, err)
		}
		if _, err = old.CommitBackfillSegment(run, lease, []chainbundle.Bundle{a}); !errors.Is(err, store.ErrWriterLost) {
			t.Fatalf("old prepend %v", err)
		}
		if _, err = old.CommitCanonicalSegment(run, "1", []chainbundle.Bundle{c}); !errors.Is(err, store.ErrWriterLost) {
			t.Fatalf("old append %v", err)
		}
		if err = old.RefreshCanonical(run, "1", b, store.RefreshOptions{}); !errors.Is(err, store.ErrWriterLost) {
			t.Fatalf("old repair %v", err)
		}
		assertRowCount(t, run, db, "SELECT count(*) FROM core_bundle_evidence WHERE reason='repair'", 0)
		ref := mustBlockRef(t, b)
		if err = old.UpdateFinality(run, "1", store.Finality{Safe: &ref}); !errors.Is(err, store.ErrWriterLost) {
			t.Fatalf("old finality %v", err)
		}
		assertRowCount(t, run, db, `SELECT count(*) FROM chain_changes`, 1)
		execFixture(t, run, db, `CREATE FUNCTION expire_history() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN UPDATE core_backfill_leases SET expires_at=clock_timestamp(); RETURN NEW; END $$`)
		execFixture(t, run, db, `CREATE CONSTRAINT TRIGGER expire_history AFTER INSERT ON chain_changes DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION expire_history()`)
		if _, err = w.CommitBackfillSegment(run, lease, []chainbundle.Bundle{a}); !errors.Is(err, store.ErrLeaseLost) {
			t.Fatalf("history expiry %v", err)
		}
		assertRowCount(t, run, db, `SELECT count(*) FROM chain_changes`, 1)
		execFixture(t, run, db, `DROP TRIGGER expire_history ON chain_changes`)
		if _, err = w.CommitBackfillSegment(run, lease, []chainbundle.Bundle{a}); err != nil {
			return err
		}
		_, err = w.CommitCanonicalSegment(run, "1", []chainbundle.Bundle{c})
		return err
	})
	if !ok || err != nil {
		t.Fatalf("takeover=%v %v", ok, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes`, 3)
	assertRowCount(t, ctx, db, `SELECT count(DISTINCT writer_term) FROM chain_changes`, 2)
}

func TestChainWriterExpiryDuringDeferredPublicationRollsBack(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	block := testBundle(0, testHash(823), testHash(0), testHash(824), "interrupted")
	execFixture(t, ctx, db, `CREATE FUNCTION expire_during_publication() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN UPDATE chain_writers SET expires_at=clock_timestamp() WHERE chain_id=NEW.chain_id; RETURN NEW; END $$`)
	execFixture(t, ctx, db, `CREATE CONSTRAINT TRIGGER expire_writer AFTER INSERT ON chain_changes
        DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION expire_during_publication()`)
	ok, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		_, err := w.CommitCanonicalSegment(run, "1", []chainbundle.Bundle{block})
		return err
	})
	if !ok || !errors.Is(err, store.ErrWriterLost) {
		t.Fatalf("late expiry %v %v", ok, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_prepared_ranges`, 1)
	for _, table := range []string{"canonical_blocks", "canonical_attachments", "chain_changes", "core_coverage_ranges", "transactional_outbox"} {
		assertRowCount(t, ctx, db, "SELECT count(*) FROM "+table, 0)
	}
}

func TestSameHashRepairRejectsPriorWorkWithoutDetaching(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, _ := store.NewPostgresRepository(db)
	block := testBundle(0, testHash(902), testHash(0), testHash(903), "repair")
	commitCanonical(t, ctx, repo, block)
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	before, err := repo.CanonicalAnchor(ctx, "1", 0)
	if err != nil {
		t.Fatal(err)
	}
	queue, _ := enrich.NewPostgresJobQueue(db)
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StatsStage, ChainID: "1", BlockHash: block.Block.Hash()}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := queue.Claim(ctx, "before-repair", []enrich.StageID{enrich.StatsStage}, time.Minute)
	if !ok || err != nil {
		t.Fatalf("claim=%t %v", ok, err)
	}
	replacement, err := withIntegrationBlockRawField(block, "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RefreshCanonical(ctx, "1", replacement, store.RefreshOptions{Expected: &before}); err != nil {
		t.Fatal(err)
	}
	if after, err := repo.CanonicalAnchor(ctx, "1", 0); err != nil || before != after {
		t.Fatalf("repair changed attachment %+v %v", after, err)
	}
	processor, _ := enrich.NewPostgresStatsProcessor(db)
	got, err := processor.ProcessLease(ctx, lease, queue)
	if err != nil || got.Details["outcome"] != "stale_canonical_skipped" {
		t.Fatalf("pre-repair publication %+v %v", got, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM published_block_stage_results WHERE stage='stats'`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_statistics`, 0)
}

func TestBeneficiaryLookupRequiresGenesisForCompleteHistory(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 7); err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, testBundle(7, testHash(917), testHash(916), testHash(927), "configured start"))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_blocks WHERE stage<>'core'`, 0)
	core, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, blockErr := core.Block(ctx, "6")
	_, txErr := core.Transaction(ctx, testHash(650).Hex())
	_, searchErr := core.Search(ctx, "6", 10)
	_, balanceErr := (state.BalanceHistory{DB: db, ChainID: 1}).HistoricalBalance(ctx, publicquery.HistoricalBalanceRequest{BlockNumber: 6})
	for name, err := range map[string]error{"block": blockErr, "transaction": txErr, "search": searchErr, "balance": balanceErr} {
		if !errors.Is(err, publicquery.ErrNotReady) {
			t.Errorf("%s below window: %v", name, err)
		}
	}
	reader := catalog.BlockReader{DB: db, ChainID: 1}
	if _, err := reader.Counts(ctx, "8"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("future without an observation: %v", err)
	}
	execFixture(t, ctx, db, "INSERT INTO sync_runtime_status(chain_id, writer_term, latest_number, last_poll_at) VALUES (1, 1, 5, now()) ON CONFLICT (chain_id) DO UPDATE SET latest_number=5")
	if _, err := reader.Counts(ctx, "6"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("missing prefix with an older head: %v", err)
	}
	if _, err := reader.Counts(ctx, "7"); err != nil {
		t.Fatalf("known block with an older head: %v", err)
	}
	page, err := reader.BeneficiaryBlocks(ctx, testAddress(1).Hex(), "desc", "", 1)
	if err != nil || len(page.Blocks) != 1 || page.Snapshot.Browsing.State != "partial" || page.Snapshot.Browsing.FromBlock != "7" {
		t.Fatalf("configured history: %+v %v", page.Snapshot.Browsing, err)
	}
	if _, err := reader.BeneficiaryBlocks(ctx, testAddress(2).Hex(), "desc", "", 1); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("unproven absence: %v", err)
	}
}

func TestPositionCursorsPinCoreRangeAndRevision(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(910), testHash(0), testHash(920), "genesis")
	one := testBundle(1, testHash(911), genesis.Block.Hash(), testHash(921), "one")
	two := testBundle(2, testHash(912), one.Block.Hash(), testHash(922), "two")
	three := testBundle(3, testHash(913), two.Block.Hash(), testHash(923), "three")
	commit := func(blocks ...chainbundle.Bundle) {
		t.Helper()
		if _, err := core.CommitCanonicalSegment(ctx, "1", blocks); err != nil {
			t.Fatal(err)
		}
	}
	commit(one, two)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]func(string, int) (int, publicquery.PageInfo, error){
		"blocks": func(cursor string, limit int) (int, publicquery.PageInfo, error) {
			items, next, err := reader.Blocks(ctx, cursor, limit)
			return len(items), next, err
		},
		"transactions": func(cursor string, limit int) (int, publicquery.PageInfo, error) {
			items, next, err := reader.Transactions(ctx, cursor, limit)
			return len(items), next, err
		},
		"address transactions": func(cursor string, limit int) (int, publicquery.PageInfo, error) {
			items, next, err := reader.AddressTransactions(ctx, testAddress(2).Hex(), cursor, limit)
			return len(items), next, err
		},
		"address withdrawals": func(cursor string, limit int) (int, publicquery.PageInfo, error) {
			items, next, err := reader.AddressWithdrawals(ctx, testAddress(4).Hex(), cursor, limit)
			return len(items), next, err
		},
	}
	beneficiaries := catalog.BlockReader{DB: db, ChainID: 1}
	for _, order := range []string{"asc", "desc"} {
		pages["beneficiary "+order] = func(cursor string, limit int) (int, publicquery.PageInfo, error) {
			page, err := beneficiaries.BeneficiaryBlocks(ctx, testAddress(1).Hex(), order, cursor, limit)
			return len(page.Blocks), publicquery.PageInfo{NextCursor: page.Next, Browsing: page.Snapshot.Browsing}, err
		}
	}
	cursors := map[string]string{}
	firstPage := func(state, from, to string) {
		t.Helper()
		for name, read := range pages {
			count, info, err := read("", 1)
			cursor := info.NextCursor
			if err != nil || count != 1 || cursor == "" {
				t.Fatalf("%s first page: count=%d cursor=%q err=%v", name, count, cursor, err)
			}
			if b := info.Browsing; b == nil || b.State != state || b.FromBlock != from || b.ToBlock != to {
				t.Fatalf("%s first page coverage: %+v", name, b)
			}
			cursors[name] = cursor
		}
	}
	checkInvalid := func(change string) {
		t.Helper()
		for name, read := range pages {
			if _, _, err := read(cursors[name], 10); !errors.Is(err, publicquery.ErrInvalidCursor) && !errors.Is(err, catalog.ErrInvalidCursor) {
				t.Errorf("%s after %s: %v", name, change, err)
			}
		}
	}
	firstPage("partial", "1", "2")
	prependHistory(t, ctx, core, []chainbundle.Bundle{genesis})
	commit(three)
	for name, read := range pages {
		count, info, err := read(cursors[name], 10)
		if b := info.Browsing; err != nil || count != 1 || info.NextCursor != "" || b == nil || b.State != "partial" || b.FromBlock != "1" || b.ToBlock != "2" {
			t.Errorf("%s expanded beyond original [1,2]: count=%d coverage=%+v err=%v", name, count, b, err)
		}
	}
	repaired, err := withIntegrationBlockRawField(one, "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err := core.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	checkInvalid("same-hash repair below the page boundary")
	firstPage("complete", "0", "3")
	other := testBundle(3, testHash(914), two.Block.Hash(), testHash(924), "other")
	applyDerivedReorg(t, ctx, core, two, []chainbundle.Bundle{three}, []chainbundle.Bundle{other}, "A to B")
	applyDerivedReorg(t, ctx, core, two, []chainbundle.Bundle{other}, []chainbundle.Bundle{three}, "B to A")
	checkInvalid("same-hash reattachment")
}

func TestBlockTransactionCursorPinsAttachmentAndBundle(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(930), testHash(0), testHash(940), "genesis")
	one, err := newIntegrationBundle(integrationBundleOptions{
		Number: 1, ParentHash: genesis.Block.Hash(),
		Transactions: []integrationTransactionOptions{{Data: []byte{1}}, {Data: []byte{2}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, one}); err != nil {
		t.Fatal(err)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	hash := one.Block.Hash().Hex()
	first := func(id string, canonical bool) string {
		t.Helper()
		items, next, err := reader.BlockTransactions(ctx, id, "", 1)
		if err != nil || len(items) != 1 || items[0].Canonical != canonical || next == "" {
			t.Fatalf("first page %s canonical=%t items=%v next=%q err=%v", id, canonical, items, next, err)
		}
		return next
	}
	stale := func(id, cursor, change string) {
		t.Helper()
		if _, _, err := reader.BlockTransactions(ctx, id, cursor, 1); !errors.Is(err, publicquery.ErrInvalidCursor) {
			t.Errorf("accepted cursor for %s after %s: %v", id, change, err)
		}
	}
	heightPage, hashPage := first("1", true), first(hash, true)
	repaired, err := withIntegrationBlockRawField(one, "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err := core.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	stale("1", heightPage, "same-hash repair")
	stale(hash, hashPage, "same-hash repair")
	canonicalPage := first(hash, true)
	other := testBundle(1, testHash(931), genesis.Block.Hash(), testHash(941), "other")
	applyDerivedReorg(t, ctx, core, genesis, []chainbundle.Bundle{repaired}, []chainbundle.Bundle{other}, "A to B")
	stale(hash, canonicalPage, "detach")
	orphanPage := first(hash, false)
	items, next, err := reader.BlockTransactions(ctx, hash, orphanPage, 1)
	if err != nil || len(items) != 1 || items[0].Canonical || next != "" || items[0].TransactionIndex == nil || *items[0].TransactionIndex != 1 {
		t.Fatalf("retained orphan continuation: items=%v next=%q err=%v", items, next, err)
	}
	applyDerivedReorg(t, ctx, core, genesis, []chainbundle.Bundle{other}, []chainbundle.Bundle{repaired}, "B to A")
	stale(hash, canonicalPage, "same-hash reattachment")
	stale(hash, orphanPage, "same-hash reattachment")
}

func TestRestoredDatasetFencesCopiedWork(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	genesis := testBundle(0, testHash(930), testHash(0), testHash(931), "genesis")
	one := testBundle(1, testHash(932), genesis.Block.Hash(), testHash(933), "one")
	if err := store.BindChainIdentity(ctx, db, "1", genesis.Block.Hash()); err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, genesis)
	commitCanonical(t, ctx, repo, one)
	original, err := store.ReadChainIdentity(ctx, db, "1")
	if err != nil {
		t.Fatal(err)
	}
	anchor := mustBlockRef(t, one)
	q, _ := enrich.NewPostgresJobQueue(db)
	if _, err := q.Enqueue(ctx, enrich.EnqueueRequest{ChainID: "1", BlockNumber: 1, BlockHash: one.Block.Hash(), Stage: enrich.StatsStage}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := q.Claim(ctx, "before", []enrich.StageID{enrich.StatsStage}, time.Hour)
	if err != nil || !ok {
		t.Fatalf("claim %v %v", ok, err)
	}
	ok, err = repo.WithChainWriter(ctx, "1", time.Hour, func(ctx context.Context, old store.Repository) error {
		conflict := store.BlockRef{Number: 1, Hash: testHash(934)}
		if _, err := store.RotateRestoredDataset(ctx, db, original, conflict); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("wrong anchor: %v", err)
		}
		if err := q.Renew(ctx, lease, time.Hour); err != nil {
			t.Fatalf("failed rotation lost lease: %v", err)
		}
		if err := old.UpdateFinality(ctx, "1", store.Finality{Safe: &anchor, Finalized: &anchor}); err != nil {
			t.Fatalf("failed rotation lost writer: %v", err)
		}
		if _, err := store.RotateRestoredDataset(ctx, db, original, mustBlockRef(t, genesis)); !errors.Is(err, store.ErrFinalityRegress) {
			t.Fatalf("earlier anchor: %v", err)
		}
		id, err := store.RotateRestoredDataset(ctx, db, original, anchor)
		if err != nil || id == original.DatasetID {
			t.Fatalf("rotation %q %v", id, err)
		}
		if _, err := store.RotateRestoredDataset(ctx, db, original, anchor); !errors.Is(err, store.ErrDatasetMismatch) {
			t.Fatalf("reused rotation request: %v", err)
		}
		got, err := store.ReadChainIdentity(ctx, db, "1")
		if err != nil || got.DatasetID != id || got.GenesisHash != original.GenesisHash {
			t.Fatalf("identity %+v %v", got, err)
		}
		two := testBundle(2, testHash(935), one.Block.Hash(), testHash(936), "two")
		if _, err := old.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{two}); !errors.Is(err, store.ErrWriterLost) {
			t.Fatalf("old writer: %v", err)
		}
		return nil
	})
	if !ok || !errors.Is(err, store.ErrWriterLost) {
		t.Fatalf("old writer release %v %v", ok, err)
	}
	if err := q.Renew(ctx, lease, time.Hour); !errors.Is(err, enrich.ErrLeaseLost) {
		t.Fatalf("renew copied job: %v", err)
	}
	next, ok, err := q.Claim(ctx, "after", []enrich.StageID{enrich.StatsStage}, time.Hour)
	if err != nil || !ok || next.Job.ID != lease.Job.ID || next.Token == lease.Token {
		t.Fatalf("reclaim %+v %v", next, err)
	}
	if err := q.Retry(ctx, lease, enrich.Retry{Reason: "stale"}); !errors.Is(err, enrich.ErrLeaseLost) {
		t.Fatalf("late job result: %v", err)
	}
	if err := q.Renew(ctx, next, time.Hour); err != nil {
		t.Fatal(err)
	}
}

type forkHistory map[common.Hash]chainbundle.Bundle

func (h forkHistory) BundleByHash(_ context.Context, hash common.Hash) (chainbundle.Bundle, bool, error) {
	b, ok := h[hash]
	return b, ok, nil
}

type preparedPrefixSource struct {
	*replicaHeadSource
	prefix []chainbundle.Bundle
}

func (s preparedPrefixSource) ObserveHead(ctx context.Context) (syncer.HeadObservation, error) {
	head, err := s.replicaHeadSource.ObserveHead(ctx)
	head.At = func(ctx context.Context, height uint64) (syncer.HeadObservation, error) {
		return (&replicaHeadSource{bundle: s.prefix[height]}).ObserveHead(ctx)
	}
	head.Finality = func(context.Context) (*store.BlockRef, *store.BlockRef, error) {
		last := s.prefix[len(s.prefix)-1].Block
		return nil, &store.BlockRef{Number: last.NumberU64(), Hash: last.Hash(), ParentHash: last.ParentHash()}, nil
	}
	return head, err
}

func TestAdjacentFinalityRejectsSealedPrefix(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	var prefix []chainbundle.Bundle
	parent := testHash(0)
	for n := uint64(0); n <= 3; n++ {
		block := testBundle(n, testHash(5900+n), parent, testHash(8900+n), "first branch")
		prefix = append(prefix, block)
		parent = block.Block.Hash()
	}
	if _, err = repo.CommitCanonicalSegment(ctx, "1", prefix[:2]); err != nil {
		t.Fatal(err)
	}
	if err = repo.PrepareRange(ctx, "1", prefix[2:]); err != nil {
		t.Fatal(err)
	}
	// H=1. The observed F=3 authorizes an already sealed prefix in
	// isolation, but the head at 4 explicitly names a different parent.
	head := testBundle(4, testHash(5914), testHash(5913), testHash(8914), "second branch")
	src := preparedPrefixSource{&replicaHeadSource{bundle: head}, prefix}
	service := syncer.Service{ChainID: "1", BackfillBatchBlocks: 2, Workers: 1, Source: src, Repository: repo, Tracker: &syncer.Tracker{}, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err = service.Cycle(ctx); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Errorf("head and finality: %v", err)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM core_bundle_seals", 4)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM canonical_blocks", 2)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM chain_changes", 1)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM transactional_outbox", 2)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM chain_finality WHERE finalized_number IS NOT NULL", 0)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM chain_writers WHERE halt_code='finalized_reorg'", 1)
}

func TestPostgresForkBeforeWindowChecksAncestorBeforePublication(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	ancestor := testBundle(2, testHash(5502), testHash(5501), testHash(6502), "common")
	history := forkHistory{ancestor.Block.Hash(): ancestor}
	branch := func(seed uint64) []chainbundle.Bundle {
		var result []chainbundle.Bundle
		parent := ancestor.Block.Hash()
		for n := uint64(3); n <= 5; n++ {
			block := testBundle(n, testHash(seed+n), parent, testHash(seed+1000+n), "branch")
			parent = block.Block.Hash()
			history[parent] = block
			result = append(result, block)
		}
		return result
	}
	old, next := branch(5510), branch(5520)
	if _, err := repo.CommitCanonicalSegment(ctx, "1", old[1:]); err != nil {
		t.Fatal(err)
	}
	c := indexer.Canonicalizer{ChainID: "1", Repository: repo, Source: history, MaxReorgDepth: 10}
	marker := mustBlockRef(t, ancestor)
	marker.Hash = testHash(5532)
	if _, err := c.ApplyHead(ctx, next[2], &marker); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Fatalf("inconsistent ancestor: %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_blocks WHERE block_hash IN ($1,$2)`, 2, old[1].Block.Hash().Bytes(), old[2].Block.Hash().Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes`, 1)
	marker = mustBlockRef(t, ancestor)
	if _, err := c.ApplyHead(ctx, next[2], &marker); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_blocks WHERE block_hash IN ($1,$2,$3,$4)`, 4, ancestor.Block.Hash().Bytes(), next[0].Block.Hash().Bytes(), next[1].Block.Hash().Bytes(), next[2].Block.Hash().Bytes())
}

func TestReorgRejectsExcessiveDependentWritesBeforeDetaching(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	g := testBundle(0, testHash(5400), testHash(0), testHash(7400), "root")
	old := testBundle(1, testHash(5401), g.Block.Hash(), testHash(7401), "old")
	next := testBundle(1, testHash(5402), g.Block.Hash(), testHash(7402), "next")
	commitCanonical(t, ctx, repo, g)
	commitCanonical(t, ctx, repo, old)
	execFixture(t, ctx, db, `INSERT INTO block_journals(chain_id,block_hash,stage,sequence,payload,canonical)
        SELECT 1,$1,'derived',i,'{}',true FROM generate_series(1,100001) i`, old.Block.Hash().Bytes())
	change := store.Reorg{Ancestor: mustBlockRef(t, g), Detached: []store.BlockRef{mustBlockRef(t, old)}, Attached: []chainbundle.Bundle{next},
		Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, next)), Reason: "dependency budget"}
	if err := repo.ApplyReorg(ctx, "1", change); !errors.Is(err, store.ErrReorgBudget) {
		t.Fatalf("journal budget: %v", err)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM chain_changes", 2)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM canonical_blocks WHERE block_hash=$1", 1, old.Block.Hash().Bytes())
	assertRowCount(t, ctx, db, "SELECT count(*) FROM transactional_outbox", 2)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM block_journals WHERE canonical AND stage='derived'", 100001)
}

func TestReorgPreparesBoundedBatchesBeforeOneSwitch(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	g := testBundle(0, testHash(5600), testHash(0), testHash(7600), "root")
	commitCanonical(t, ctx, repo, g)
	old := testBundle(1, testHash(5700), g.Block.Hash(), testHash(7700), "detached")
	commitCanonical(t, ctx, repo, old)
	parent := g
	change := store.Reorg{Ancestor: mustBlockRef(t, g), Detached: []store.BlockRef{mustBlockRef(t, old)}, Reason: "bounded preparation"}
	for i := uint64(1); i <= 65; i++ {
		parent = testBundle(i, testHash(5800+i), parent.Block.Hash(), testHash(7800+i), "new branch")
		change.Attached = append(change.Attached, parent)
	}
	change.Checkpoint = store.NewCoreCheckpoint(mustBlockRef(t, parent))
	// Fail the second batch after the first has committed. No new block can
	// become public until a retry finishes the whole replacement.
	execFixture(t, ctx, db, `ALTER TABLE core_bundle_seals ADD CONSTRAINT stop_last_batch CHECK (number < 65)`)
	if err := repo.ApplyReorg(ctx, "1", change); err == nil {
		t.Fatal("unexpected success with an unsealable final batch")
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_bundle_seals`, 66)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_blocks`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_blocks WHERE block_hash=$1`, 1, old.Block.Hash().Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes`, 2)
	execFixture(t, ctx, db, `ALTER TABLE core_bundle_seals DROP CONSTRAINT stop_last_batch`)
	if err := repo.ApplyReorg(ctx, "1", change); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_prepared_ranges WHERE last_height-first_height>=64`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM chain_changes`, 3)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_blocks`, 66)
}

var errLostReply = errors.New("test: dropped reply after committed transaction")

type dropCommitReply struct{ store.Repository }

func (r dropCommitReply) WithChainWriter(ctx context.Context, chain string, ttl time.Duration, fn func(context.Context, store.Repository) error) (bool, error) {
	return r.Repository.WithChainWriter(ctx, chain, ttl, func(run context.Context, w store.Repository) error { return fn(run, dropCommitReply{w}) })
}

func (r dropCommitReply) AppendAfter(ctx context.Context, c string, a store.Anchor, b []chainbundle.Bundle) (store.CoreCoverage, error) {
	_, e := r.Repository.AppendAfter(ctx, c, a, b)
	if e == nil {
		e = errLostReply
	}
	return store.CoreCoverage{}, e
}

func (r dropCommitReply) CommitBackfillSegment(ctx context.Context, l store.BackfillLease, b []chainbundle.Bundle) (store.CoreCoverage, error) {
	_, e := r.Repository.CommitBackfillSegment(ctx, l, b)
	if e == nil {
		e = errLostReply
	}
	return store.CoreCoverage{}, e
}

type commitReplySource struct {
	*replicaHeadSource
	genesis chainbundle.Bundle
}

func (r commitReplySource) BundleByNumber(_ context.Context, _ ethrpc.Purpose, n uint64) (chainbundle.Bundle, error) {
	if n == 0 {
		return r.genesis, nil
	}
	return r.bundle, nil
}

func TestLostCommitReplyPreservesAttachmentsAndOutbox(t *testing.T) {
	for _, left := range []bool{false, true} {
		db := newMigratedPostgres(t)
		ctx := t.Context()
		repo, _ := store.NewPostgresRepository(db)
		g := testBundle(0, testHash(500), testHash(0), testHash(600), "g")
		b := testBundle(1, testHash(501), g.Block.Hash(), testHash(601), "b")
		if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
			t.Fatal(err)
		}
		if left {
			commitCanonical(t, ctx, repo, b)
		} else {
			commitCanonical(t, ctx, repo, g)
		}
		src := commitReplySource{&replicaHeadSource{bundle: b}, g}
		run := func(r store.Repository) error {
			s := &syncer.Service{ChainID: "1", Workers: 1, LeaseDuration: time.Minute, Source: src, Repository: r, Tracker: &syncer.Tracker{}, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: r}}
			return s.Cycle(ctx)
		}
		first := run(dropCommitReply{repo})
		if !errors.Is(first, errLostReply) {
			t.Fatal(first)
		}
		read := func() string {
			t.Helper()
			assertRowCount(t, ctx, db, "SELECT count(*) FROM chain_changes", 2)
			assertRowCount(t, ctx, db, "SELECT count(*) FROM transactional_outbox WHERE topic='core.block.canonical'", 2)
			var attachments string
			if err := db.QueryRow(ctx, "SELECT string_agg(concat(number,'@',attachment),',' ORDER BY number) FROM canonical_blocks").Scan(&attachments); err != nil {
				t.Fatal(err)
			}
			return attachments
		}
		before := read()
		reopened, err := store.NewPostgresRepository(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := run(reopened); err != nil {
			t.Fatal(err)
		}
		if after := read(); after != before {
			t.Fatalf("history=%t changed attachments after restart: %s -> %s", left, before, after)
		}
	}
}
