//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testdbguard"
)

func TestHomeCursorCannotSkipAnUncommittedReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	execFixture(t, ctx, db, `INSERT INTO chains (chain_id) VALUES (1),(2)`)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 16})
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background()) //nolint:errcheck
	const appendEvent = `INSERT INTO runtime_events(chain_id,event_type,payload) VALUES ($1,$2,'{}') RETURNING id`
	var reorgID uint64
	if err := first.QueryRow(ctx, appendEvent, 1, "reorg").Scan(&reorgID); err != nil {
		t.Fatal(err)
	}
	second, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := int32(second.Conn().PgConn().PID())
	wait, stop := context.WithCancel(ctx)
	defer stop()
	written := make(chan error, 1)
	go func() {
		defer second.Release()
		defer stop()
		_, err := second.Exec(ctx, appendEvent, 1, "status")
		written <- err
	}()
	// Read once the second writer is waiting or has already committed.
	if err := testdbguard.WaitBlocked(wait, db, pid, int32(first.Conn().PgConn().PID())); err != nil && wait.Err() == nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, appendEvent, 2, "head"); err != nil {
		t.Fatalf("another chain must be able to publish: %v", err)
	}
	before, err := reader.HomeSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	hints, err := ledger.Poll(ctx, before.EventID, 16)
	if err != nil || len(hints) != 2 || hints[0].ID != reorgID || hints[0].Type != "reorg" || hints[1].Type != "status" {
		t.Fatalf("snapshot cursor %d skipped reorg %d or status, hints=%v err=%v", before.EventID, reorgID, hints, err)
	}
	after, err := reader.HomeSnapshot(ctx)
	if err != nil || after.EventID != hints[1].ID {
		t.Fatalf("committed cursor=%d, want %d, err=%v", after.EventID, hints[1].ID, err)
	}
}

func TestCanonicalTransitionsAndRuntimeStatusShareDurableEventLedger(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	eventStore, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 16})
	if err != nil {
		t.Fatal(err)
	}

	genesis := testBundle(0, testHash(800), testHash(0), testHash(8_000), "runtime-genesis")
	oldOne := testBundle(1, testHash(801), testHash(800), testHash(8_001), "runtime-old-one")
	for _, bundle := range []chainbundle.Bundle{genesis, oldOne} {
		commitCanonical(t, ctx, repository, bundle)
	}
	newOne := testBundle(1, testHash(901), testHash(800), testHash(9_001), "runtime-new-one")
	reorg := store.Reorg{
		Ancestor: mustBlockRef(t, genesis), Detached: []store.BlockRef{mustBlockRef(t, oldOne)},
		Attached: []chainbundle.Bundle{newOne}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, newOne)),
		Reason: "integration runtime event",
	}
	if err := repository.ApplyReorg(ctx, "1", reorg); err != nil {
		t.Fatalf("apply event-producing reorg: %v", err)
	}
	statusEvent, err := recordSyncStatus(ctx, repository, eventStore, events.SyncStatus{
		IndexedHash: newOne.Block.Hash().Bytes(),
		Latest:      1, Indexed: 1, HighestCovered: 1,
		LatestKnown: true, IndexedKnown: true, HighestCoveredKnown: true,
		BackfillComplete: true, Ready: true, PolledAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("record durable sync status: %v", err)
	}
	status, exists, err := eventStore.Status(ctx)
	if err != nil || !exists || !status.LatestKnown || !status.IndexedKnown || status.Latest != 1 || status.Indexed != 1 || status.Ready {
		t.Fatalf("durable status = %+v, exists=%t, err=%v", status, exists, err)
	}
	replayed, err := eventStore.Replay(ctx, nil, 16)
	if err != nil {
		t.Fatalf("replay durable events: %v", err)
	}
	if len(replayed) != 7 {
		t.Fatalf("runtime events = %+v", replayed)
	}
	for index, wantType := range []string{"head", "status", "head", "status", "reorg", "status", "status"} {
		if replayed[index].Type != wantType || index > 0 && replayed[index-1].ID >= replayed[index].ID {
			t.Fatalf("runtime events lost canonical/publication/status ordering: %+v", replayed)
		}
	}
	for _, index := range []int{1, 3, 5} {
		var publication struct {
			Reason string `json:"reason"`
			Stage  string `json:"stage"`
		}
		if err := json.Unmarshal(replayed[index].Data, &publication); err != nil || publication.Reason != "browsing_publication" || publication.Stage != "core" {
			t.Fatalf("core browsing event=%+v error=%v", replayed[index], err)
		}
	}
	if replayed[len(replayed)-1].ID != statusEvent.ID {
		t.Fatalf("status event ID = %d, replay tail = %d", statusEvent.ID, replayed[len(replayed)-1].ID)
	}

	t.Run("home requests reach a replica whose relay missed the reorg", func(t *testing.T) {
		relay, err := events.NewDurableBroker(16, eventStore, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Only this API's local relay is behind. Clients saw the later
		// status event through a different replica of the same writer.
		for _, hint := range replayed[:4] {
			if _, err := relay.PublishStored(hint); err != nil {
				t.Fatal(err)
			}
		}
		reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
		if err != nil {
			t.Fatal(err)
		}
		home := &countedHomeReads{reader: reader}
		cfg := config.Default()
		cfg.Chain.ID = 1
		handler, err := httpapi.New(httpapi.Options{Config: cfg, Reader: reader, Events: relay, HomeSnapshots: home})
		if err != nil {
			t.Fatal(err)
		}
		floor := strconv.FormatUint(statusEvent.ID, 10)
		tip := newOne.Block.Hash().Hex()
		const clients = 128
		start := make(chan struct{})
		var group sync.WaitGroup
		for range clients {
			group.Go(func() {
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/home?min_event_id="+floor, nil)
				<-start
				handler.ServeHTTP(rec, req)
				var snapshot gen.HomeSnapshotResponse
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &snapshot) != nil || snapshot.EventId != floor ||
					len(snapshot.Data.Blocks) == 0 || snapshot.Data.Blocks[0].Hash != tip ||
					len(snapshot.Data.Transactions) == 0 || snapshot.Data.Transactions[0].BlockHash == nil ||
					*snapshot.Data.Transactions[0].BlockHash != tip {
					t.Errorf("expected writer event %s with block and transaction at %s, got HTTP %d event %s", floor, tip, rec.Code, snapshot.EventId)
				}
			})
		}
		close(start)
		group.Wait()
		t.Logf("%d home requests used %d writer snapshots", clients, home.reads.Load())
	})

	// A rejected canonical transition must not leave an event behind because
	// the canonical write and runtime event append share one transaction.
	if err := repository.ApplyReorg(ctx, "1", reorg); err == nil {
		t.Fatal("reapplying stale reorg unexpectedly succeeded")
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM runtime_events WHERE chain_id = 1`, 7)
}

type countedHomeReads struct {
	reader *query.PostgresReader
	reads  atomic.Int32
}

func (r *countedHomeReads) HomeSnapshot(ctx context.Context) (publicquery.HomeSnapshotState, error) {
	r.reads.Add(1)
	return r.reader.HomeSnapshot(ctx)
}

func TestBoundedRuntimeReplayAndIndependentAPIReplicaRelays(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := db.Exec(ctx, `INSERT INTO chains (chain_id) VALUES (1)`); err != nil {
		t.Fatalf("insert runtime event chain: %v", err)
	}
	repository, _ := store.NewPostgresRepository(db)
	firstStore, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	for number := range uint64(6) {
		if _, err := recordSyncStatus(ctx, repository, firstStore, events.SyncStatus{
			Latest: number, Indexed: number, HighestCovered: number,
			LatestKnown: true, IndexedKnown: true, HighestCoveredKnown: true,
			BackfillComplete: true, Ready: true, PolledAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("record status %d: %v", number, err)
		}
	}
	recent, err := firstStore.Replay(ctx, nil, 100)
	if err != nil || len(recent) != 3 {
		t.Fatalf("bounded replay = %+v, err=%v", recent, err)
	}
	oldCursor := recent[0].ID - 2
	if _, err := firstStore.Replay(ctx, &oldCursor, 3); !errors.Is(err, events.ErrExpiredCursor) {
		t.Fatalf("expired cursor error = %v", err)
	}
	futureCursor := recent[len(recent)-1].ID + 1
	if _, err := firstStore.Replay(ctx, &futureCursor, 3); !errors.Is(err, events.ErrFutureCursor) {
		t.Fatalf("future cursor error = %v", err)
	}
	validCursor := recent[0].ID - 1
	if replay, err := firstStore.Replay(ctx, &validCursor, 3); err != nil || len(replay) != 3 {
		t.Fatalf("valid bounded replay = %+v, err=%v", replay, err)
	}

	secondStore, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	lastID := recent[len(recent)-1].ID
	firstBroker, err := events.NewDurableBroker(3, firstStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	secondBroker, err := events.NewDurableBroker(3, secondStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	firstEvents, err := firstBroker.Subscribe(ctx, uintString(lastID))
	if err != nil {
		t.Fatal(err)
	}
	secondEvents, err := secondBroker.Subscribe(ctx, uintString(lastID))
	if err != nil {
		t.Fatal(err)
	}
	firstWake, secondWake := make(chan struct{}, 1), make(chan struct{}, 1)
	firstRelay, err := events.NewRelay(firstStore, firstBroker, events.RelayOptions{PollInterval: time.Hour, Wake: firstWake})
	if err != nil {
		t.Fatal(err)
	}
	secondRelay, err := events.NewRelay(secondStore, secondBroker, events.RelayOptions{PollInterval: time.Hour, Wake: secondWake})
	if err != nil {
		t.Fatal(err)
	}
	relayCtx, stopRelays := context.WithCancel(ctx)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- firstRelay.Run(relayCtx) }()
	go func() { secondDone <- secondRelay.Run(relayCtx) }()
	newEvent, err := recordSyncStatus(ctx, repository, firstStore, events.SyncStatus{
		Latest: 6, Indexed: 6, HighestCovered: 6,
		LatestKnown: true, IndexedKnown: true, HighestCoveredKnown: true,
		BackfillComplete: true, Ready: true, PolledAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	firstWake <- struct{}{}
	secondWake <- struct{}{}
	assertRuntimeEvent(t, firstEvents, newEvent.ID)
	assertRuntimeEvent(t, secondEvents, newEvent.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM runtime_events WHERE chain_id = 1`, 3)
	stopRelays()
	for name, done := range map[string]<-chan error{"first": firstDone, "second": secondDone} {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s relay shutdown error = %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s relay did not stop", name)
		}
	}
}

func recordSyncStatus(ctx context.Context, repo *store.PostgresRepository, ledger *events.PostgresStore, status events.SyncStatus) (events.Event, error) {
	var event events.Event
	acquired, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		status.WriterOwner, status.WriterTerm = w.WriterIdentity()
		var err error
		event, err = ledger.RecordStatus(run, status)
		return err
	})
	if err == nil && !acquired {
		return event, store.ErrWriterLost
	}
	return event, err
}

func TestSyncStatusRequiresActiveChainWriter(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	ledger, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 16})
	if err != nil {
		t.Fatal(err)
	}
	var previous events.SyncStatus
	for _, height := range []uint64{10, 9} {
		ok, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
			current := events.SyncStatus{Latest: height, LatestKnown: true, Indexed: height, IndexedKnown: true, HighestCovered: height, HighestCoveredKnown: true, Ready: true}
			current.WriterOwner, current.WriterTerm = w.WriterIdentity()
			e, err := ledger.RecordStatus(run, current)
			if err != nil || e.ID == 0 {
				t.Fatalf("current reporter %+v %v", e, err)
			}
			if previous.WriterTerm != 0 {
				for _, code := range []string{"", "sync_cycle_failed", "finalized_reorg"} {
					previous.ErrorCode = code
					previous.SafetyHalt = events.IsSafetyHaltCode(code)
					previous.Ready = code == ""
					e, err = ledger.RecordStatus(run, previous)
					if err != nil || e.ID != 0 {
						t.Fatalf("displaced reporter %+v %v", e, err)
					}
				}
			}
			previous = current
			return nil
		})
		if !ok || err != nil {
			t.Fatalf("acquire writer %t %v", ok, err)
		}
	}
	status, ok, err := ledger.Status(ctx)
	if !ok || err != nil || status.Latest != 9 || status.Ready {
		t.Fatalf("status %+v %v", status, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM runtime_events`, 2)
}

func assertRuntimeEvent(t *testing.T, stream <-chan events.Event, wantID uint64) {
	t.Helper()
	select {
	case event := <-stream:
		if event.ID != wantID || event.Type != "status" {
			t.Fatalf("runtime event = %+v, want status %d", event, wantID)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for runtime event %d", wantID)
	}
}

func uintString(value uint64) string {
	return strconv.FormatUint(value, 10)
}

func TestStatusRequiresSameHeadTermAndFreshObservation(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, _ := store.NewPostgresRepository(db)
	ledger, err := events.NewPostgresStore(db, "1", events.PostgresOptions{ReplayLimit: 16})
	if err != nil {
		t.Fatal(err)
	}
	block := testBundle(0, testHash(900), testHash(0), testHash(9000), "current")
	commitCanonical(t, ctx, repo, block)
	check := func(want bool) error {
		got, _, err := ledger.Status(ctx)
		if err != nil || got.Ready != want {
			t.Errorf("ready=%v want=%v err=%v", got.Ready, want, err)
		}
		return err
	}
	_, err = repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, w store.Repository) error {
		status := events.SyncStatus{LatestKnown: true, IndexedKnown: true, HighestCoveredKnown: true, Ready: true, IndexedHash: block.Block.Hash().Bytes(), PolledAt: time.Now().Add(-2 * time.Minute)}
		status.WriterOwner, status.WriterTerm = w.WriterIdentity()
		if _, err := ledger.RecordStatus(run, status); err != nil {
			return err
		}
		if err := check(false); err != nil {
			return err
		}
		status.PolledAt = time.Now()
		status.IndexedHash = testHash(901).Bytes()
		if _, err := ledger.RecordStatus(run, status); err != nil {
			return err
		}
		if err := check(false); err != nil {
			return err
		}
		status.IndexedHash = block.Block.Hash().Bytes()
		if _, err := ledger.RecordStatus(run, status); err != nil {
			return err
		}
		return check(true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.WithChainWriter(ctx, "1", time.Minute, func(context.Context, store.Repository) error { return check(false) }); err != nil {
		t.Fatal(err)
	}
}
