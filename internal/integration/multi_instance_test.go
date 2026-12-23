//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/mempool"
	"github.com/islishude/etherview/internal/metadata"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type replicaHeadSource struct {
	bundle  chainbundle.Bundle
	entered chan struct{}
	release chan struct{}
}

func (s *replicaHeadSource) ObserveHead(ctx context.Context) (syncer.HeadObservation, error) {
	b, err := s.BundleByNumber(ctx, ethrpc.PurposeHead, s.bundle.Block.NumberU64())
	if err != nil {
		return syncer.HeadObservation{}, err
	}
	return syncer.HeadObservation{
		Reference: store.BlockRef{Number: b.Block.NumberU64(), Hash: b.Block.Hash(), ParentHash: b.Block.ParentHash()},
		Fetch:     func(context.Context) (chainbundle.Bundle, error) { return b, nil },
		Finality:  func(context.Context) (*store.BlockRef, *store.BlockRef, error) { return nil, nil, nil },
	}, nil
}
func (s *replicaHeadSource) BundleByNumber(ctx context.Context, _ ethrpc.Purpose, _ uint64) (chainbundle.Bundle, error) {
	if s.entered != nil {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return chainbundle.Bundle{}, ctx.Err()
		}
	}
	return s.bundle, nil
}
func TestLiveSyncReplicasFenceExpiredTermAndDelayedHead(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	b0 := testBundle(0, testHash(1), testHash(0), testHash(10), "replica-0")
	b1 := testBundle(1, testHash(2), b0.Block.Hash(), testHash(11), "replica-1")
	b2 := testBundle(2, testHash(3), b1.Block.Hash(), testHash(12), "replica-2")
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{b0, b1}); err != nil {
		t.Fatal(err)
	}
	slow := &replicaHeadSource{bundle: b1, entered: make(chan struct{}), release: make(chan struct{})}
	makeService := func(src *replicaHeadSource) *syncer.Service {
		return &syncer.Service{ChainID: "1", Workers: 1, Source: src, Repository: repo, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", StartBlock: 0, MaxReorgDepth: 128, Repository: repo}, Tracker: &syncer.Tracker{}}
	}
	done := make(chan error, 1)
	go func() { done <- makeService(slow).Cycle(ctx) }()
	select {
	case <-slow.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	if err := makeService(&replicaHeadSource{bundle: b2}).Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	before, _, err := repo.CanonicalTip(ctx, "1")
	if err != nil || before.Number != 1 {
		t.Fatalf("contender changed head: %v %v", before, err)
	}
	execFixture(t, ctx, db, `UPDATE chain_writers SET expires_at=clock_timestamp() WHERE chain_id=1`)
	if err := makeService(&replicaHeadSource{bundle: b2}).Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	tip, _, err := repo.CanonicalTip(ctx, "1")
	if err != nil || tip.Number != 2 {
		t.Fatalf("new tip=%v err=%v", tip, err)
	}
	close(slow.release)
	if err := <-done; !errors.Is(err, store.ErrWriterLost) {
		t.Fatalf("stale writer accepted delayed response: %v", err)
	}
	tip, _, err = repo.CanonicalTip(ctx, "1")
	if err != nil || tip.Number != 2 {
		t.Fatalf("stale writer changed tip=%v err=%v", tip, err)
	}
}

type conflictingFinalitySource struct {
	*replicaHeadSource
	finalized store.BlockRef
	conflict  chan struct{}
}

func (s *conflictingFinalitySource) ObserveHead(ctx context.Context) (syncer.HeadObservation, error) {
	head, err := s.replicaHeadSource.ObserveHead(ctx)
	head.Finality = func(context.Context) (*store.BlockRef, *store.BlockRef, error) {
		ref := s.finalized
		select {
		case <-s.conflict:
			ref.Hash = testHash(99)
		default:
		}
		return nil, &ref, nil
	}
	return head, err
}

func TestSafetyHaltRequiresOperatorRecovery(t *testing.T) {
	for _, failStatus := range []bool{false, true} {
		t.Run(fmt.Sprintf("statusFailure=%t", failStatus), func(t *testing.T) {
			db := newMigratedPostgres(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			repo, err := store.NewPostgresRepository(db)
			if err != nil {
				t.Fatal(err)
			}
			status, err := events.NewPostgresStore(db, "1", events.PostgresOptions{})
			if err != nil {
				t.Fatal(err)
			}
			genesis := testBundle(0, testHash(1), testHash(0), testHash(10), "halt-0")
			tip := testBundle(1, testHash(2), genesis.Block.Hash(), testHash(11), "halt-1")
			if err := store.BindChainIdentity(ctx, db, "1", genesis.Block.Hash()); err != nil {
				t.Fatal(err)
			}
			commitCanonical(t, ctx, repo, genesis)
			commitCanonical(t, ctx, repo, tip)
			src := &conflictingFinalitySource{&replicaHeadSource{bundle: tip}, mustBlockRef(t, genesis), make(chan struct{})}
			wake := make(chan struct{}, 1)
			service := syncer.Service{ChainID: "1", Workers: 1, PollInterval: time.Hour, LeaseDuration: time.Minute,
				Source: src, Repository: repo, Tracker: &syncer.Tracker{}, Status: status, Wake: wake,
				Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
			done := make(chan struct{})
			go func(run context.Context) {
				defer close(done)
				if err := service.Run(run); !errors.Is(err, context.Canceled) {
					t.Errorf("sync exited: %v", err)
				}
			}(ctx)
			defer func() { cancel(); <-done }()
			await := func(want bool) {
				t.Helper()
				for {
					var stored, ready, watch bool
					err := db.QueryRow(ctx, `SELECT s.ready,c.ready,EXISTS (SELECT FROM watch_finality WHERE chain_id=1)
				FROM sync_runtime_status s JOIN current_sync_status c USING(chain_id) WHERE chain_id=1`).Scan(&stored, &ready, &watch)
					if err != nil && !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
					if err == nil && stored == (want || failStatus) && ready == want && watch == want && service.Tracker.Snapshot().Ready == want {
						return
					}
					select {
					case <-ctx.Done():
						t.Fatalf("stored=%v ready=%v watch=%v want=%v", stored, ready, watch, want)
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			await(true)
			// Keep the previous successful row on disk even after both lanes stop.
			if failStatus {
				execFixture(t, ctx, db, "ALTER TABLE sync_runtime_status ADD CONSTRAINT refuse_halt CHECK(ready)")
			}
			close(src.conflict)
			wake <- struct{}{}
			await(false)
			// An independent process has healthy inputs and no in-memory halt.
			next := testBundle(2, testHash(3), tip.Block.Hash(), testHash(12), "halt-2")
			other, err := store.NewPostgresRepository(db)
			if err != nil {
				t.Fatal(err)
			}
			replica := syncer.Service{ChainID: "1", Workers: 1, Source: &replicaHeadSource{bundle: next}, Repository: other, Tracker: &syncer.Tracker{}, Status: status, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: other}}
			if err := replica.Cycle(ctx); err != nil {
				t.Fatal(err)
			}
			if head, _, err := other.CanonicalTip(ctx, "1"); err != nil || head.Number != 1 || replica.Tracker.Snapshot().Ready {
				t.Fatalf("replica bypassed halt: %+v %v", head, err)
			}
			assertRowCount(t, ctx, db, "SELECT count(*) FROM watch_finality", 0)
			cancel()
			<-done
			ctx = t.Context()
			if failStatus {
				execFixture(t, ctx, db, "ALTER TABLE sync_runtime_status DROP CONSTRAINT refuse_halt")
			}
			var id string
			var term int64
			if err := db.QueryRow(ctx, "SELECT dataset_id::text,term FROM chains JOIN chain_writers USING(chain_id) WHERE halt_code='finalized_reorg'").Scan(&id, &term); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, "UPDATE chain_writers SET expires_at=now()-interval '1 hour'")
			if err := replica.Cycle(ctx); err != nil || replica.Tracker.Snapshot().Ready {
				t.Fatalf("restarted during halt: %v", err)
			}
			q := dbgen.New(db)
			resume := dbgen.ResumeHaltedWriterParams{ChainID: "1", ExpectedID: id, GenesisHash: genesis.Block.Hash().Bytes(), Term: term + 1, Reason: "reconciled finality against trusted anchor"}
			if n, err := q.ResumeHaltedWriter(ctx, resume); err != nil || n != 0 {
				t.Fatalf("wrong term resumed: %d %v", n, err)
			}
			resume.Term = term
			active, err := db.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			locked, err := dbgen.New(active).PinServingDataset(ctx)
			if err != nil || !locked {
				active.Release()
				t.Fatalf("pin serving dataset: %v", err)
			}
			n, resumeErr := q.ResumeHaltedWriter(ctx, resume)
			_, err = active.Exec(ctx, "SELECT pg_advisory_unlock_all()")
			active.Release()
			if err != nil {
				t.Fatal(err)
			}
			if resumeErr != nil || n != 0 {
				t.Fatalf("resumed online: %d %v", n, resumeErr)
			}
			if n, err := q.ResumeHaltedWriter(ctx, resume); err != nil || n != 1 {
				t.Fatalf("resume: %d %v", n, err)
			}
			if err := replica.Cycle(ctx); err != nil || !replica.Tracker.Snapshot().Ready {
				t.Fatalf("new term: %v", err)
			}
			assertRowCount(t, ctx, db, "SELECT count(*) FROM sync_resumptions WHERE halt_code='finalized_reorg'", 1)
			assertRowCount(t, ctx, db, "SELECT count(*) FROM canonical_blocks WHERE number=2", 1)
		})
	}
}

func TestMaintenanceReplicasFenceLostSessionRepair(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	original := testBundle(0, testHash(41), testHash(0), testHash(42), "replica-repair")
	commitCanonical(t, ctx, repo, original)
	older, err := withIntegrationBlockRawField(original, "replicaMarker", "old")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := withIntegrationBlockRawField(original, "replicaMarker", "new")
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.QueryRow(ctx, `INSERT INTO repair_requests(chain_id,operation,stage,from_block,to_block,reason) VALUES(1,'repair','core',0,0,'replica recovery regression') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	slow := &replicaHeadSource{bundle: older, entered: make(chan struct{}), release: make(chan struct{})}
	makeWorker := func(src *replicaHeadSource, name string) *maintenance.Worker {
		r, e := maintenance.NewPostgresRepository(db)
		if e != nil {
			t.Fatal(e)
		}
		ex, e := maintenance.NewExecutor("1", src, &indexer.Canonicalizer{ChainID: "1", MaxReorgDepth: 128, Repository: repo}, repo, queue)
		if e != nil {
			t.Fatal(e)
		}
		w, e := maintenance.NewWorker(r, ex, maintenance.WorkerOptions{WorkerID: name})
		if e != nil {
			t.Fatal(e)
		}
		return w
	}
	a, b := makeWorker(slow, "replica-a"), makeWorker(&replicaHeadSource{bundle: newer}, "replica-b")
	done := make(chan error, 1)
	go func() { _, e := a.ProcessOne(ctx); done <- e }()
	select {
	case <-slow.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var pid int32
	if err := db.QueryRow(ctx, `SELECT pid FROM pg_locks WHERE locktype='advisory' AND classid=2147483648::oid AND objid=$1::oid AND objsubid=1 AND granted`, id).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var killed bool
	if err := db.QueryRow(ctx, `SELECT pg_terminate_backend($1,5000)`, pid).Scan(&killed); err != nil || !killed {
		t.Fatalf("terminate owned test session=%t err=%v", killed, err)
	}
	if found, e := b.ProcessOne(ctx); e != nil || !found {
		t.Fatalf("takeover found=%t err=%v", found, e)
	}
	var value string
	read := func() string {
		if e := db.QueryRow(ctx, `SELECT raw->>'replicaMarker' FROM blocks WHERE chain_id=1 AND hash=$1`, original.Block.Hash().Bytes()).Scan(&value); e != nil {
			t.Fatal(e)
		}
		return value
	}
	if got := read(); got != "new" {
		t.Fatalf("takeover wrote %q", got)
	}
	close(slow.release)
	e := <-done
	if e == nil {
		t.Fatal("expected terminal transition on lost connection to fail")
	}
	if got := read(); got != "new" {
		t.Fatalf("stale repair overwrote takeover: final raw=%q", got)
	}

}

type replicaMempoolSource struct {
	raw              json.RawMessage
	entered, release chan struct{}
}

func (s replicaMempoolSource) PendingTransactions(ctx context.Context) (json.RawMessage, string, error) {
	if s.entered != nil {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, "rpc", ctx.Err()
		}
	}
	return s.raw, "rpc", nil
}
func TestMempoolReplicasFenceLostSessionSnapshot(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := store.BindChainIdentity(ctx, db, "1", testHash(1)); err != nil {
		t.Fatal(err)
	}
	repo, err := mempool.NewPostgres(db, mempool.PostgresOptions{ChainID: 1, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := mempoolIntegrationTransaction(t, 1, time.Now(), time.Now().Add(time.Minute))
	raw := json.RawMessage(fmt.Sprintf(`{"pending":{"%s":{"1":%s}},"queued":{}}`, tx.From, tx.Raw))
	entered, release := make(chan struct{}), make(chan struct{})
	var clockMu sync.Mutex
	now := time.Now().UTC()
	opts := mempool.PollerOptions{ChainID: 1, PollInterval: time.Second, Retention: time.Minute, MaxTransactions: 10, MaxResponseBytes: 1 << 20, Now: func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); now = now.Add(time.Millisecond); return now }}
	a, err := mempool.NewPoller(replicaMempoolSource{raw, entered, release}, repo, opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := mempool.NewPoller(replicaMempoolSource{raw: json.RawMessage(`{"pending":{},"queued":{}}`)}, repo, opts)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Cycle(ctx) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := b.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	var initial int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM mempool_status`).Scan(&initial); err != nil || initial != 0 {
		t.Fatalf("contender published: %d %v", initial, err)
	}
	terminateRuntimeSession(t, ctx, db, "etherview:mempool-poll:1")
	if err := b.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("lost mempool session accepted old response")
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT transaction_count FROM mempool_status WHERE chain_id=1`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("stale response overwrote snapshot: count=%d", count)
	}

}

func TestMetadataReplicasSerializeIdenticalEnqueue(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	blockHash := testHash(920)
	bundle := testBundle(0, blockHash, testHash(0), testHash(9_200), "metadata-source")
	blockHash = bundle.Block.Hash()
	commitCanonical(t, ctx, core, bundle)
	token := testAddress(921)
	if _, err := db.Exec(ctx, `
		INSERT INTO token_contracts (
			chain_id, address, code_hash, standard, confidence, metadata_state,
			observed_block_number, observed_block_hash
		) VALUES (1, $1, $2, 'erc721', 'high', 'pending', 0, $3)`,
		mustBytes(t, token), mustBytes(t, testHash(922)), mustBytes(t, blockHash)); err != nil {
		t.Fatalf("insert NFT contract: %v", err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO token_events (
			chain_id, block_number, block_hash, log_index, sub_index,
			transaction_hash, token_address, standard, event_kind,
			from_address, to_address, token_id, amount, confidence, raw
		) VALUES (1, 0, $1, 0, 0, $2, $3, 'erc721', 'transfer',
			$4, $5, 42, 1, 'high', '{}')`,
		mustBytes(t, blockHash), mustBytes(t, bundle.Block.Transactions()[0].Hash()),
		mustBytes(t, token), mustBytes(t, testAddress(923)), mustBytes(t, testAddress(924))); err != nil {
		t.Fatalf("insert NFT event candidate: %v", err)
	}
	repository, err := metadata.NewPostgresRepository(db, "1")
	if err != nil {
		t.Fatal(err)
	}
	candidate, found, err := repository.NextNFTSource(ctx)
	if err != nil || !found || candidate.Token != token || candidate.TokenID != "42" ||
		candidate.BlockHash != blockHash || candidate.Standard != metadata.NFTStandardERC721 {
		t.Fatalf("source candidate = %+v found=%t err=%v", candidate, found, err)
	}
	other, err := metadata.NewPostgresRepository(db, "1")
	if err != nil {
		t.Fatal(err)
	}
	duplicate, found, err := other.NextNFTSource(ctx)
	if err != nil || !found || duplicate != candidate {
		t.Fatalf("duplicate=%+v found=%v error=%v", duplicate, found, err)
	}
	gate := &concurrentMetadataDB{Pool: db, ready: make(chan struct{}, 2), release: make(chan struct{})}
	request := metadata.NFTRequest{ChainID: "1", Token: candidate.Token, TokenID: candidate.TokenID, BlockNumber: candidate.BlockNumber, BlockHash: candidate.BlockHash, SourceURI: "https://metadata.example/42.json"}
	outcomes := make(chan error, 2)
	for range 2 {
		r, e := metadata.NewPostgresRepository(gate, "1")
		if e != nil {
			t.Fatal(e)
		}
		go func() { _, e := r.EnqueueNFT(ctx, request); outcomes <- e }()
	}
	for range 2 {
		select {
		case <-gate.ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(gate.release)
	for range 2 {
		if err := <-outcomes; err != nil {
			t.Fatalf("identical concurrent enqueue: %v", err)
		}
	}
	var jobs int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM durable_jobs WHERE kind='metadata'`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("jobs=%d error=%v", jobs, err)
	}
	// Source discovery must acquire before selecting/fetching and publish using
	// the same session. Two independent repositories model separate replicas.
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, e := repository.WithSourceDiscovery(ctx, func(scoped metadata.NFTSourceRepository) error {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return scoped.RecordNFTSource(ctx, metadata.NFTSourceObservation{Candidate: candidate, State: metadata.NFTSourceFound, SourceURI: request.SourceURI})
		})
		done <- e
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ran, e := other.WithSourceDiscovery(ctx, func(metadata.NFTSourceRepository) error { return fmt.Errorf("contender executed discovery") })
	if e != nil || ran {
		t.Fatalf("discovery contention ran=%v error=%v", ran, e)
	}
	terminateRuntimeSession(t, ctx, db, "etherview:nft-source:1")
	ran, e = other.WithSourceDiscovery(ctx, func(scoped metadata.NFTSourceRepository) error {
		return scoped.RecordNFTSource(ctx, metadata.NFTSourceObservation{Candidate: candidate, State: metadata.NFTSourceUnavailable, ErrorCode: "token_uri_unavailable"})
	})
	if e != nil || !ran {
		t.Fatalf("discovery takeover ran=%v error=%v", ran, e)
	}
	close(release)
	if e := <-done; e == nil {
		t.Fatal("stale discovery published")
	}

}

type concurrentMetadataDB struct {
	*pgxpool.Pool
	ready   chan struct{}
	release chan struct{}
}

func (d *concurrentMetadataDB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, e := d.Pool.BeginTx(ctx, opts)
	if e != nil {
		return nil, e
	}
	if _, e = tx.Exec(ctx, "SELECT 1"); e != nil {
		_ = tx.Rollback(ctx)
		return nil, e
	}
	d.ready <- struct{}{}
	select {
	case <-d.release:
		return tx, nil
	case <-ctx.Done():
		_ = tx.Rollback(ctx)
		return nil, ctx.Err()
	}
}

// The lock is scoped to this test's isolated migration schema; terminate only
// its owned connection to model a server-side disconnect during external work.
func terminateRuntimeSession(t *testing.T, ctx context.Context, db *pgxpool.Pool, key string) {
	t.Helper()
	var killed bool
	err := db.QueryRow(ctx, `SELECT pg_terminate_backend(pid,5000) FROM pg_locks
 WHERE locktype='advisory' AND granted AND objsubid=1
 AND classid=((hashtextextended(current_schema() || ':' || $1,0)>>32)&4294967295)::oid
 AND objid=(hashtextextended(current_schema() || ':' || $1,0)&4294967295)::oid`, key).Scan(&killed)
	if err != nil || !killed {
		t.Fatalf("terminate test runtime session: killed=%v error=%v", killed, err)
	}
}

func TestRuntimeSessionLockCleanupAndSnapshotBoundary(t *testing.T) {
	db := newMigratedPostgres(t)
	for _, mode := range []string{"success", "failure", "cancel", "panic"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key := "test:session-cleanup:" + mode
			func() {
				defer func() {
					if p := recover(); p != nil && mode != "panic" {
						t.Fatalf("unexpected panic: %v", p)
					}
				}()
				ran, err := dbaccess.WithSessionLock(ctx, db, key, func(session dbaccess.Database) error {
					var pid int32
					if e := session.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); e != nil {
						return e
					}
					var idle bool
					if e := db.QueryRow(ctx, "SELECT state='idle' AND xact_start IS NULL FROM pg_stat_activity WHERE pid=$1", pid).Scan(&idle); e != nil {
						return e
					}
					if !idle {
						return errors.New("external work retains a database snapshot")
					}
					switch mode {
					case "failure":
						return errors.New("controlled failure")
					case "cancel":
						cancel()
						return ctx.Err()
					case "panic":
						panic("controlled panic")
					}
					return nil
				})
				if !ran || (mode == "success" && err != nil) || (mode != "success" && err == nil) {
					t.Fatalf("ran=%v error=%v", ran, err)
				}
			}()
			// A pooled connection may reacquire its own advisory lock recursively,
			// so successful reacquisition alone does not prove that cleanup ran.
			var remaining int
			if err := db.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks
 WHERE locktype='advisory' AND granted AND objsubid=1
 AND classid=((hashtextextended(current_schema() || ':' || $1,0)>>32)&4294967295)::oid
 AND objid=(hashtextextended(current_schema() || ':' || $1,0)&4294967295)::oid`, key).Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("session lock survived cleanup: count=%d error=%v", remaining, err)
			}
			ran, err := dbaccess.WithSessionLock(t.Context(), db, key, func(dbaccess.Database) error { return nil })
			if err != nil || !ran {
				t.Fatalf("released session not reacquirable: ran=%v error=%v", ran, err)
			}
		})
	}
}
