package syncer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chainbundle/testfixture"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/store"
)

type fakeSource struct {
	mu       sync.Mutex
	head     uint64
	bundles  map[uint64]chainbundle.Bundle
	calls    []uint64
	purposes []ethrpc.Purpose
}

type notifyingSource struct {
	*fakeSource
	headCalls chan struct{}
}

type bundleHashSource struct {
	mu      sync.Mutex
	bundles map[common.Hash]chainbundle.Bundle
	calls   int
}

func newBundleHashSource(
	bundles ...chainbundle.Bundle,
) *bundleHashSource {
	source := &bundleHashSource{
		bundles: make(map[common.Hash]chainbundle.Bundle, len(bundles)),
	}
	for _, bundle := range bundles {
		hash, _ := bundle.BlockHash()
		source.bundles[hash] = bundle
	}
	return source
}

func (s *bundleHashSource) BundleByHash(
	_ context.Context,
	hash common.Hash,
) (chainbundle.Bundle, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	bundle, exists := s.bundles[hash]
	return bundle, exists, nil
}

type statusRecorder struct {
	mu       sync.Mutex
	statuses []events.SyncStatus
	err      error
}

type capturedLog struct {
	message string
	attrs   map[string]string
	level   slog.Level
}

type captureLogHandler struct{ records chan capturedLog }

func (handler *captureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (handler *captureLogHandler) Handle(_ context.Context, record slog.Record) error {
	entry := capturedLog{message: record.Message, attrs: make(map[string]string), level: record.Level}
	record.Attrs(func(attribute slog.Attr) bool {
		entry.attrs[attribute.Key] = attribute.Value.Resolve().String()
		return true
	})
	handler.records <- entry
	return nil
}
func (handler *captureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return handler }
func (handler *captureLogHandler) WithGroup(string) slog.Handler      { return handler }

func (r *statusRecorder) RecordStatus(_ context.Context, status events.SyncStatus) (events.Event, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses = append(r.statuses, status)
	return events.Event{ID: uint64(len(r.statuses))}, r.err
}

func (r *statusRecorder) last() events.SyncStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statuses[len(r.statuses)-1]
}

func (r *statusRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.statuses)
}

type zeroStatusRecorder struct{}

func (zeroStatusRecorder) RecordStatus(context.Context, events.SyncStatus) (events.Event, error) {
	return events.Event{}, nil
}

func (s *notifyingSource) ObserveHead(ctx context.Context) (HeadObservation, error) {
	select {
	case s.headCalls <- struct{}{}:
	case <-ctx.Done():
		return HeadObservation{}, ctx.Err()
	}
	return s.fakeSource.ObserveHead(ctx)
}

func (s *fakeSource) ObserveHead(ctx context.Context) (HeadObservation, error) {
	s.mu.Lock()
	head := s.head
	s.mu.Unlock()
	return s.observeAt(ctx, head)
}

func (s *fakeSource) observeAt(ctx context.Context, n uint64) (HeadObservation, error) {
	b, err := s.BundleByNumber(ctx, ethrpc.PurposeHead, n)
	if err != nil {
		return HeadObservation{}, err
	}
	return HeadObservation{Reference: mustSyncTestRef(b), At: s.observeAt, Finality: s.Finality, Fetch: func(context.Context) (chainbundle.Bundle, error) { return b, nil }}, nil
}

func (s *fakeSource) BundleByNumber(
	_ context.Context,
	purpose ethrpc.Purpose,
	number uint64,
) (chainbundle.Bundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, number)
	s.purposes = append(s.purposes, purpose)
	bundle, ok := s.bundles[number]
	if !ok {
		return chainbundle.Bundle{}, errors.New("missing fixture")
	}
	return bundle, nil
}

func (*fakeSource) Finality(context.Context) (*store.BlockRef, *store.BlockRef, error) {
	return nil, nil, nil
}

func TestCycleFillsBoundedGapAndPublishesReadiness(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	source := &fakeSource{head: 2, bundles: testChain(3)}
	tracker := &Tracker{}
	canonicalizer := &indexer.Canonicalizer{
		ChainID: "1", StartBlock: 0, MaxReorgDepth: 128,
		Repository: repository,
	}
	service := &Service{
		ChainID: "1", StartBlock: 0, Workers: 2, BackfillBatchBlocks: 1,
		Source: source, Repository: repository, Canonicalizer: canonicalizer, Tracker: tracker,
	}
	if err := service.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := tracker.Snapshot()
	if !first.Ready || !first.IndexedKnown || first.Indexed != 2 || first.HighestCovered != 2 || !first.HighestKnown || first.BackfillComplete {
		t.Fatalf("first snapshot = %+v", first)
	}
	if err := service.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := tracker.Snapshot()
	if second.Indexed != 2 || !second.Ready || !second.BackfillComplete {
		t.Fatalf("second snapshot = %+v", second)
	}
	if second.Latest != 2 || second.LastError != "" {
		t.Fatalf("second snapshot = %+v", second)
	}
	checkpoint, exists, err := repository.Checkpoint(context.Background(), "1", store.CoreCheckpoint)
	if err != nil || !exists || checkpoint.ContiguousThrough != 2 {
		t.Fatalf("checkpoint = %+v exists=%v error=%v", checkpoint, exists, err)
	}
}

func TestAdjacentBackfillResumesFromGapAndHonoursBudget(t *testing.T) {
	ctx := t.Context()
	repo := &segmentRecordingRepository{Repository: store.NewMemoryRepository()}
	chain := testChain(6)
	var maxWork chainbundle.WorkSize
	for _, b := range chain {
		size, err := chainbundle.MeasureWork(b)
		if err != nil {
			t.Fatal(err)
		}
		maxWork.RawBytes = max(maxWork.RawBytes, size.RawBytes)
		maxWork.Rows = max(maxWork.Rows, size.Rows)
	}
	missing := chain[2]
	delete(chain, 2)
	svc := &Service{ChainID: "1", Workers: 3, Source: &fakeSource{head: 5, bundles: chain}, Repository: repo, Tracker: &Tracker{},
		BackfillBatchRows: 2 * maxWork.Rows, BackfillBatchBytes: 2 * maxWork.RawBytes,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err := svc.Cycle(ctx); err == nil {
		t.Fatal("missing block was not reported")
	}
	window, _, err := repo.Coverage(ctx, "1")
	if err != nil || window.Lowest.Number != 3 || window.Highest.Number != 5 || window.FromStart() {
		t.Fatalf("partial window=%+v err=%v", window, err)
	}
	if _, ok, err := repo.CanonicalBlock(ctx, "1", 1); err != nil || ok {
		t.Fatalf("history crossed a gap: %v", err)
	}
	chain[2] = missing
	svc.BackfillBatchBytes = 2
	if err := svc.Cycle(ctx); !errors.Is(err, ErrBackfillWorkLimit) {
		t.Fatalf("oversize=%v", err)
	}
	svc.BackfillBatchBytes = 2 * maxWork.RawBytes
	if err := svc.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if !svc.Tracker.Snapshot().BackfillComplete || !slices.Equal(repo.Segments(), []int{1, 1, 1, 1, 1}) {
		t.Fatalf("history incomplete or over budget: %v", repo.Segments())
	}
}

type segmentRecordingRepository struct {
	store.Repository
	mu       sync.Mutex
	segments []int
}

func (r *segmentRecordingRepository) WithChainWriter(ctx context.Context, chainID string, ttl time.Duration, f func(context.Context, store.Repository) error) (bool, error) {
	return r.Repository.WithChainWriter(ctx, chainID, ttl, func(run context.Context, _ store.Repository) error { return f(run, r) })
}

func (r *segmentRecordingRepository) CommitBackfillSegment(ctx context.Context, lease store.BackfillLease, bundles []chainbundle.Bundle) (store.CoreCoverage, error) {
	r.mu.Lock()
	r.segments = append(r.segments, len(bundles))
	r.mu.Unlock()
	return r.Repository.CommitBackfillSegment(ctx, lease, bundles)
}

func (repository *segmentRecordingRepository) Segments() []int {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	return slices.Clone(repository.segments)
}

func TestCyclePersistsAuthoritativeStatusAndSignalsRelay(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	recorder := &statusRecorder{}
	wake := make(chan struct{}, 4)
	service := &Service{
		ChainID: "1", StartBlock: 0, Workers: 1,
		Source: &fakeSource{head: 0, bundles: testChain(1)}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{
			ChainID: "1", StartBlock: 0, MaxReorgDepth: 128, Repository: repository,
		},
		Tracker: &Tracker{}, Status: recorder,
		EventWake: func() { wake <- struct{}{} },
	}
	if err := service.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := recorder.last()
	if !status.LatestKnown || !status.IndexedKnown || !status.HighestCoveredKnown ||
		status.Latest != 0 || status.Indexed != 0 || status.HighestCovered != 0 ||
		!status.BackfillComplete || !status.Ready || status.ErrorCode != "" || status.PolledAt.IsZero() {
		t.Fatalf("persisted status = %+v", status)
	}
	select {
	case <-wake:
	default:
		t.Fatal("durable event relay was not signaled")
	}
}

func TestSameHeightReplacementNeedsAnotherHeadObservation(t *testing.T) {
	ctx := t.Context()
	repository := store.NewMemoryRepository()
	chain := testChain(2)
	service := &Service{
		ChainID: "1", Source: &fakeSource{head: 1, bundles: chain}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{},
	}
	if err := service.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if !service.Tracker.Snapshot().Ready {
		t.Fatal("first head never became ready")
	}
	// A new writer publishes an alternate head before the old lane reports.
	chain[1] = testBundle(1, mustSyncTestRef(chain[0]).Hash, 123)
	next := &Service{
		ChainID: "1", Source: service.Source, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository, MaxReorgDepth: 8},
		Tracker:       &Tracker{},
	}
	if err := next.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	session := &syncSession{service, repository}
	if err := session.recordRuntimeStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if snapshot := service.Tracker.Snapshot(); snapshot.Ready || snapshot.BackfillComplete {
		t.Fatalf("ready for an unobserved replacement: %+v", snapshot)
	}
}

func TestBackfillWorkersDoNotFloodRuntimeStatusLedger(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repository := store.NewMemoryRepository()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	chain := testChain(2)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{chain[1]}); err != nil {
		t.Fatal(err)
	}
	recorder := &statusRecorder{}
	service := &Service{
		ChainID: "1", PollInterval: time.Hour,
		Source: &fakeSource{head: 1, bundles: chain}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{
			ChainID: "1", Repository: repository,
		},
		Tracker: &Tracker{}, Status: recorder,
	}
	service.latest.Store(&headSample{BlockRef: mustSyncTestRef(chain[1]), at: service.now()})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- (&syncSession{service, repository}).runBackfill(runCtx, nil, "worker-0")
	}()
	deadline := time.Now().Add(time.Second)
	for {
		coverage, _, err := repository.Coverage(ctx, "1")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if coverage.FromStart() {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("backfill worker did not commit its bounded range")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("backfill shutdown error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("backfill worker did not stop")
	}
	if got := recorder.count(); got != 0 {
		t.Fatalf("backfill worker persisted %d status events, want 0", got)
	}
}

type failingHeadSource struct{ Source }

func (failingHeadSource) ObserveHead(context.Context) (HeadObservation, error) {
	return HeadObservation{}, errors.New("upstream https://user:secret@example.invalid failed")
}

func TestCyclePersistsOnlySanitizedFailureCode(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	recorder := &statusRecorder{}
	base := &fakeSource{head: 0, bundles: testChain(1)}
	service := &Service{
		ChainID: "1", Source: failingHeadSource{Source: base}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{}, Status: recorder,
	}
	err := service.Cycle(context.Background())
	if err == nil {
		t.Fatal("expected authoritative head failure")
	}
	status := recorder.last()
	if status.LatestKnown || status.ErrorCode != "sync_cycle_failed" {
		t.Fatalf("persisted failure status = %+v", status)
	}
	if status.ErrorCode == err.Error() {
		t.Fatal("raw upstream error was persisted")
	}
}

func TestFatalBackfillStatusRetainsSafetyHaltIdentity(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	if err := repository.ConfigureIndex(t.Context(), "1", 0); err != nil {
		t.Fatal(err)
	}
	recorder := &statusRecorder{}
	service := &Service{
		ChainID: "1", WorkerID: "sync-a", Repository: repository,
		Tracker: &Tracker{}, Status: recorder,
	}
	service.noteRuntimeLane("backfill", indexer.ErrFinalizedReorg)
	service.noteRuntimeLane("backfill", nil)
	service.noteRuntimeLane("live", nil)
	if err := (&syncSession{service, repository}).recordRuntimeStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := recorder.last()
	if status.ErrorCode != "finalized_reorg" || !status.SafetyHalt || status.Ready {
		t.Fatalf("fatal backfill status = %+v", status)
	}
}

func TestRunDoesNotLogCredentialBearingRPCError(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	base := &fakeSource{head: 0, bundles: testChain(1)}
	logs := &captureLogHandler{records: make(chan capturedLog, 1)}
	service := &Service{
		ChainID: "1", PollInterval: time.Hour,
		Source: failingHeadSource{Source: base}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{}, Logger: slog.New(logs),
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	select {
	case entry := <-logs.records:
		cancel()
		if entry.message != "core sync cycle failed; polling will retry" ||
			entry.attrs["error_code"] != "sync_cycle_failed" || entry.attrs["error_type"] == "" {
			t.Fatalf("sync log = %+v", entry)
		}
		for key, value := range entry.attrs {
			if strings.Contains(value, "secret") || strings.Contains(value, "example.invalid") {
				t.Fatalf("credential-bearing RPC error leaked through %s=%q", key, value)
			}
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for sanitized sync log")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("sync shutdown error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sync service did not stop")
	}
}

func TestSyncProgressLogCoalescesChangesAndSkipsIdleStatus(t *testing.T) {
	t.Parallel()
	logs := &captureLogHandler{records: make(chan capturedLog, 4)}
	service := &Service{
		Logger: slog.New(logs), SyncProgressLogInterval: 30 * time.Second,
	}
	start := time.Date(2026, 7, 28, 1, 2, 3, 0, time.UTC)
	status := events.SyncStatus{
		Latest: 10, Indexed: 5, HighestCovered: 10,
		LatestKnown: true, IndexedKnown: true, HighestCoveredKnown: true,
		PolledAt: start,
	}
	service.logProgress(t.Context(), status)
	first := <-logs.records
	if first.message != "core sync progress" || first.level != slog.LevelInfo ||
		first.attrs["latest_block"] != "10" || first.attrs["indexed_block"] != "5" ||
		first.attrs["highest_covered_block"] != "10" || first.attrs["lag_blocks"] != "5" {
		t.Fatalf("first progress log=%+v", first)
	}

	status.Latest = 11
	status.HighestCovered = 11
	status.PolledAt = start.Add(5 * time.Second)
	service.logProgress(t.Context(), status)
	assertNoCapturedLog(t, logs.records)

	// The intermediate height remains pending and is emitted once the interval
	// has elapsed, even though this poll observes the same latest snapshot.
	status.PolledAt = start.Add(35 * time.Second)
	service.logProgress(t.Context(), status)
	second := <-logs.records
	if second.attrs["latest_block"] != "11" || second.attrs["lag_blocks"] != "6" {
		t.Fatalf("coalesced progress log=%+v", second)
	}

	status.PolledAt = start.Add(70 * time.Second)
	service.logProgress(t.Context(), status)
	assertNoCapturedLog(t, logs.records)

	status.Latest = 12
	status.ErrorCode = "sync_cycle_failed"
	status.PolledAt = start.Add(71 * time.Second)
	service.logProgress(t.Context(), status)
	assertNoCapturedLog(t, logs.records)
}

func TestSyncProgressLogRequiresActiveStatusReporter(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	if err := repository.ConfigureIndex(t.Context(), "1", 0); err != nil {
		t.Fatal(err)
	}
	logs := &captureLogHandler{records: make(chan capturedLog, 2)}
	now := time.Date(2026, 7, 28, 2, 3, 4, 0, time.UTC)
	service := &Service{
		ChainID: "1", Repository: repository, Tracker: &Tracker{},
		Status: zeroStatusRecorder{}, Logger: slog.New(logs),
		Now: func() time.Time { return now },
	}
	service.latest.Store(&headSample{Number: 10, at: now})
	if err := (&syncSession{service, repository}).recordRuntimeStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertNoCapturedLog(t, logs.records)

	service.Status = &statusRecorder{}
	if err := (&syncSession{service, repository}).recordRuntimeStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry := <-logs.records
	if entry.message != "core sync progress" || entry.attrs["latest_block"] != "10" {
		t.Fatalf("active reporter progress log=%+v", entry)
	}
}

func assertNoCapturedLog(t *testing.T, records <-chan capturedLog) {
	t.Helper()
	select {
	case entry := <-records:
		t.Fatalf("unexpected log=%+v", entry)
	default:
	}
}

func TestCycleReportsStatusPersistenceFailure(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	recorder := &statusRecorder{err: errors.New("database unavailable")}
	service := &Service{
		ChainID: "1", Source: &fakeSource{head: 0, bundles: testChain(1)}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{}, Status: recorder,
	}
	if err := service.Cycle(context.Background()); err == nil || !strings.Contains(err.Error(), "persist sync runtime status") {
		t.Fatalf("cycle error = %v", err)
	}
}

func TestCycleHandlesAuthoritativeHeadMovingBackward(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	source := &fakeSource{head: 2, bundles: testChain(3)}
	canonicalizer := &indexer.Canonicalizer{
		ChainID: "1", StartBlock: 0, MaxReorgDepth: 128,
		Repository: repository,
	}
	service := &Service{
		ChainID: "1", Workers: 2, Source: source, Repository: repository,
		Canonicalizer: canonicalizer, Tracker: &Tracker{},
	}
	if err := service.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	source.mu.Lock()
	source.head = 1
	source.mu.Unlock()
	if err := service.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	tip, exists, err := repository.CanonicalTip(context.Background(), "1")
	if err != nil || !exists || tip.Number != 1 {
		t.Fatalf("tip = %+v exists=%v error=%v", tip, exists, err)
	}
}

func TestLiveReplacesOverlapBeforeCatchingUp(t *testing.T) {
	ctx := t.Context()
	repo := store.NewMemoryRepository()
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	old := syncTestChain(7, 1)
	if _, err := repo.CommitCanonicalSegment(ctx, "1", old); err != nil {
		t.Fatal(err)
	}
	chain := testChain(25)
	parent := old[4].Block.Hash()
	for n := uint64(5); n <= 24; n++ {
		chain[n] = testBundle(n, parent, byte(80+n))
		parent = chain[n].Block.Hash()
	}
	src := &fakeSource{head: 24, bundles: chain}
	svc := &Service{ChainID: "1", Repository: repo, Source: src, Tracker: &Tracker{}, Workers: 2, BackfillBatchBlocks: 3,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", MaxReorgDepth: 2, Repository: repo, HeadSource: newBundleHashSource(chain[5])}}
	for _, height := range []uint64{6, 9, 12, 15, 18, 21, 24} {
		if err := svc.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		tip, _, err := repo.CanonicalTip(ctx, "1")
		if err != nil || tip.Hash != chain[height].Block.Hash() {
			t.Fatalf("want %d got %+v %v", height, tip, err)
		}
		if height == 6 && !slices.Equal(src.calls, []uint64{24, 6}) {
			t.Fatalf("downloaded the backlog before replacing the overlap: %v", src.calls)
		}
	}
	if _, ok, err := repo.BundleByHash(ctx, "1", old[6].Block.Hash()); err != nil || !ok {
		t.Fatalf("old tip missing: %v", err)
	}
}

type blockingHistorySource struct {
	bundle         chainbundle.Bundle
	headCalls      chan struct{}
	historyStarted chan struct{}
}

func (s *blockingHistorySource) ObserveHead(ctx context.Context) (HeadObservation, error) {
	select {
	case s.headCalls <- struct{}{}:
	case <-ctx.Done():
		return HeadObservation{}, ctx.Err()
	}
	return HeadObservation{Reference: mustSyncTestRef(s.bundle), Fetch: func(context.Context) (chainbundle.Bundle, error) { return s.bundle, nil }, Finality: s.Finality}, nil
}
func (s *blockingHistorySource) BundleByNumber(
	ctx context.Context,
	purpose ethrpc.Purpose,
	_ uint64,
) (chainbundle.Bundle, error) {
	if purpose == ethrpc.PurposeHead {
		return s.bundle, nil
	}
	select {
	case s.historyStarted <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return chainbundle.Bundle{}, ctx.Err()
}

func (*blockingHistorySource) Finality(context.Context) (*store.BlockRef, *store.BlockRef, error) {
	return nil, nil, nil
}

func TestBlockedHistoryWorkerDoesNotConsumeWakeOrDelayLiveHeadLane(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	wake := make(chan struct{}, 1)
	source := &blockingHistorySource{
		bundle: testChain(3)[2], headCalls: make(chan struct{}, 4), historyStarted: make(chan struct{}, 1),
	}
	service := &Service{
		ChainID: "1", PollInterval: time.Hour, Source: source, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{}, Wake: wake,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	waitForHeadCall(t, source.headCalls)
	select {
	case <-source.historyStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("history worker did not start")
	}
	wake <- struct{}{}
	waitForHeadCall(t, source.headCalls)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sync service did not stop")
	}
}

func TestFatalClassificationStopsUnsafeReorgs(t *testing.T) {
	t.Parallel()
	for _, err := range []error{store.ErrReorgBudget, indexer.ErrFinalizedReorg, indexer.ErrReorgTooDeep, indexer.ErrNoCommonAncestor, indexer.ErrSourceInconsistent} {
		if !isFatal(err) {
			t.Fatalf("%v must be fatal", err)
		}
	}
	if isFatal(indexer.ErrGap) {
		t.Fatal("transient gap must be retried")
	}
}

func TestRunKeepsFatalSafetyHaltObservableUntilOperatorStopsIt(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	observer := &recordingSyncObserver{halted: make(chan string, 1)}
	service := &Service{
		ChainID: "1", StartBlock: 0, PollInterval: time.Hour,
		Source: fatalHeadSource{err: indexer.ErrFinalizedReorg}, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repository},
		Tracker:       &Tracker{}, Observer: observer,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	select {
	case reason := <-observer.halted:
		if held, err := repository.WithChainWriter(ctx, "1", time.Minute, func(context.Context, store.Repository) error { return nil }); err != nil || held {
			cancel()
			t.Fatalf("writer acquired during safety halt: %v", err)
		}
		if reason != "finalized_reorg" {
			t.Fatalf("halt reason=%q", reason)
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("fatal sync halt was not reported")
	}
	select {
	case err := <-done:
		cancel()
		t.Fatalf("fatal sync halt exited before operator cancellation: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("halt shutdown error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("halted sync service did not stop on operator cancellation")
	}
}

type fatalHeadSource struct{ err error }

func (source fatalHeadSource) ObserveHead(context.Context) (HeadObservation, error) {
	return HeadObservation{}, source.err
}

func (fatalHeadSource) BundleByNumber(
	context.Context,
	ethrpc.Purpose,
	uint64,
) (chainbundle.Bundle, error) {
	return chainbundle.Bundle{}, errors.New("unexpected bundle request")
}

func (fatalHeadSource) Finality(context.Context) (*store.BlockRef, *store.BlockRef, error) {
	return nil, nil, nil
}

type recordingSyncObserver struct {
	halted chan string
}

func (*recordingSyncObserver) SetSyncLag(uint64)   {}
func (*recordingSyncObserver) ObserveReorg(uint64) {}
func (observer *recordingSyncObserver) RecordSyncHalt(reason string) {
	observer.halted <- reason
}

func TestRunWakeTriggersEarlyAuthoritativePoll(t *testing.T) {
	t.Parallel()
	wake := make(chan struct{}, 1)
	service, source := runnableService(time.Hour, wake)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	waitForHeadCall(t, source.headCalls)
	wake <- struct{}{}
	waitForHeadCall(t, source.headCalls)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sync service did not stop")
	}
}

func TestRunPollingContinuesWhenWakeMessagesAreMissed(t *testing.T) {
	t.Parallel()
	service, source := runnableService(10*time.Millisecond, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	waitForHeadCall(t, source.headCalls)
	// No wake signal is sent. The regular polling interval remains the
	// authoritative fallback for disconnects and lost WebSocket messages.
	waitForHeadCall(t, source.headCalls)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sync service did not stop")
	}
}

func runnableService(interval time.Duration, wake <-chan struct{}) (*Service, *notifyingSource) {
	repository := store.NewMemoryRepository()
	source := &notifyingSource{
		fakeSource: &fakeSource{head: 0, bundles: testChain(1)},
		headCalls:  make(chan struct{}, 4),
	}
	canonicalizer := &indexer.Canonicalizer{
		ChainID: "1", StartBlock: 0, MaxReorgDepth: 128,
		Repository: repository,
	}
	return &Service{
		ChainID: "1", PollInterval: interval,
		Source: source, Repository: repository, Canonicalizer: canonicalizer,
		Tracker: &Tracker{}, Wake: wake,
	}, source
}

func waitForHeadCall(t *testing.T, calls <-chan struct{}) {
	t.Helper()
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("authoritative head was not polled")
	}
}

func testChain(length int) map[uint64]chainbundle.Bundle {
	bundles := make(map[uint64]chainbundle.Bundle, length)
	var parent common.Hash
	for index := range length {
		bundles[uint64(index)] = testBundle(
			uint64(index),
			parent,
			byte(index+1),
		)
		parent = mustSyncTestRef(bundles[uint64(index)]).Hash
	}
	return bundles
}

func syncTestChain(
	length int,
	firstExtraData byte,
) []chainbundle.Bundle {
	chain := make([]chainbundle.Bundle, length)
	var parent common.Hash
	for index := range length {
		chain[index] = testBundle(
			uint64(index),
			parent,
			firstExtraData+byte(index),
		)
		parent = mustSyncTestRef(chain[index]).Hash
	}
	return chain
}

func testBundle(
	number uint64,
	parent common.Hash,
	extraData byte,
) chainbundle.Bundle {
	bundle, err := testfixture.New(testfixture.Options{
		Number:     number,
		ParentHash: parent,
		ExtraData:  []byte{extraData},
	})
	if err != nil {
		panic(err)
	}
	return bundle
}

func mustSyncTestRef(bundle chainbundle.Bundle) store.BlockRef {
	reference, err := store.RefFromBundle(bundle)
	if err != nil {
		panic(err)
	}
	return reference
}

func TestSkippedLivePollDoesNotRenewStatusFromOldObservation(t *testing.T) {
	repository := store.NewMemoryRepository()
	source := &fakeSource{head: 2, bundles: testChain(3)}
	statuses := &statusRecorder{}
	service := &Service{ChainID: "1", Workers: 2, Source: source, Repository: repository,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", MaxReorgDepth: 128, Repository: repository}, Tracker: &Tracker{}, Status: statuses}
	if err := service.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := statuses.count()
	acquired, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := repository.WithChainWriter(t.Context(), "1", time.Minute, func(context.Context, store.Repository) error { close(acquired); <-release; return nil })
		done <- err
	}()
	<-acquired
	err := service.Cycle(t.Context())
	close(release)
	if lockErr := <-done; lockErr != nil {
		t.Fatal(lockErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses.count(); got != before {
		t.Fatalf("skipped poll refreshed status: before=%d after=%d", before, got)
	}
}

type observedHeadSource struct {
	*fakeSource
	fullFetches, finalityCalls int
	safe, finalized            *store.BlockRef
}

func (source *observedHeadSource) ObserveHead(context.Context) (HeadObservation, error) {
	bundle := source.bundles[source.head]
	ref, err := store.RefFromBundle(bundle)
	if err != nil {
		return HeadObservation{}, err
	}
	return HeadObservation{Reference: ref, At: source.observeAt, Finality: source.Finality, Fetch: func(context.Context) (chainbundle.Bundle, error) { source.fullFetches++; return bundle, nil }}, nil
}
func (source *observedHeadSource) Finality(context.Context) (*store.BlockRef, *store.BlockRef, error) {
	source.finalityCalls++
	return source.safe, source.finalized, nil
}

func TestAdjacentHeadContradictionRejectsEntireBatch(t *testing.T) {
	for _, width := range []uint64{2, 8} {
		chain := testChain(5)
		repo := store.NewMemoryRepository()
		source := &observedHeadSource{fakeSource: &fakeSource{head: 1, bundles: chain}}
		service := &Service{ChainID: "1", BackfillBatchBlocks: width, Source: source, Repository: repo, Tracker: &Tracker{}, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
		ctx := t.Context()
		if err := service.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		f := mustSyncTestRef(chain[3])
		fork := testBundle(3, chain[2].Block.Hash(), 92)
		chain[4] = testBundle(4, fork.Block.Hash(), 93)
		source.head, source.finalized = 4, &f
		if width == 8 {
			safe := mustSyncTestRef(chain[4])
			source.safe = &safe
		}
		if err := service.Cycle(ctx); !errors.Is(err, indexer.ErrFinalizedReorg) {
			t.Errorf("width %d: %v", width, err)
		}
		tip, _, _ := repo.CanonicalTip(ctx, "1")
		fin, _, _ := repo.Finality(ctx, "1")
		if tip.Number != 1 || fin.Finalized != nil || fin.Safe != nil {
			t.Errorf("width %d published H=%d markers=%+v", width, tip.Number, fin)
		}
	}
}

func TestAdjacentMarkersRejectBeforeDistantHeadPrefix(t *testing.T) {
	chain := testChain(8)
	repo := store.NewMemoryRepository()
	source := &observedHeadSource{fakeSource: &fakeSource{head: 1, bundles: chain}}
	service := &Service{ChainID: "1", BackfillBatchBlocks: 2, Source: source, Repository: repo, Tracker: &Tracker{}, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err := service.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	finalized := mustSyncTestRef(chain[3])
	fork := testBundle(3, chain[2].Block.Hash(), 92)
	safe := mustSyncTestRef(testBundle(4, fork.Block.Hash(), 93))
	source.head, source.safe, source.finalized = 7, &safe, &finalized
	if err := service.Cycle(t.Context()); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Errorf("adjacent markers: %v", err)
	}
	if tip, _, err := repo.CanonicalTip(t.Context(), "1"); err != nil || tip.Number != 1 {
		t.Fatalf("prefix published: %v %v", tip, err)
	}
}

func TestFinalityContradictionDoesNotPublishPrefix(t *testing.T) {
	chain := testChain(5)
	repo := store.NewMemoryRepository()
	source := &observedHeadSource{fakeSource: &fakeSource{head: 1, bundles: chain}}
	service := &Service{ChainID: "1", Source: source, Repository: repo, Tracker: &Tracker{}, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err := service.Cycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	fork := testBundle(2, chain[1].Block.Hash(), 93)
	chain[3] = testBundle(3, fork.Block.Hash(), 94)
	chain[4] = testBundle(4, chain[3].Block.Hash(), 95)
	f := mustSyncTestRef(chain[3])
	first := mustSyncTestRef(chain[2])
	source.head, source.safe, source.finalized = 4, &f, &first
	if err := service.Cycle(t.Context()); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Fatalf("second marker contradiction: %v", err)
	}
	if tip, _, err := repo.CanonicalTip(t.Context(), "1"); err != nil || tip.Number != 1 {
		t.Fatalf("first marker published: %v %v", tip, err)
	}
	source.head, source.finalized = 4, &f
	if err := service.liveOnceOwned(t.Context(), repo, service.Canonicalizer); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Fatalf("contradiction: %v", err)
	}
	if tip, _, err := repo.CanonicalTip(t.Context(), "1"); err != nil || tip.Number != 1 {
		t.Fatalf("prefix published: %v %v", tip, err)
	}
}

func TestLiveFinalityWaitsForHistoryAndRejectsConflictingAdvance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := store.NewMemoryRepository()
	chain := testChain(5)
	finalized, safe := mustSyncTestRef(chain[1]), mustSyncTestRef(chain[2])
	source := &observedHeadSource{fakeSource: &fakeSource{head: 3, bundles: chain}, safe: &safe, finalized: &finalized}
	service := &Service{ChainID: "1", Source: source, Repository: repo, Tracker: &Tracker{}, BackfillBatchBlocks: 1,
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	for i := range 3 {
		if err := service.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		f, _, err := repo.Finality(ctx, "1")
		if err != nil || (f.Safe != nil) != (i >= 1) || (f.Finalized != nil) != (i >= 2) {
			t.Fatalf("cycle %d markers=%+v err=%v", i, f, err)
		}
	}
	fork2 := testBundle(2, chain[1].Block.Hash(), 42)
	fork3 := testBundle(3, fork2.Block.Hash(), 43)
	source.head = 4
	conflicting := safe
	conflicting.Hash = fork2.Block.Hash()
	source.safe = nil
	source.finalized = &conflicting
	if err := service.Cycle(ctx); !errors.Is(err, indexer.ErrFinalizedReorg) {
		t.Fatalf("conflicting finalized marker error=%v", err)
	}
	if tip, _, err := repo.CanonicalTip(ctx, "1"); err != nil || tip.Number != 3 || service.Tracker.Snapshot().Ready {
		t.Fatalf("published past contradictory finality: tip=%+v err=%v", tip, err)
	}
	source.head = 3
	chain[2], chain[3] = fork2, fork3
	service.Canonicalizer.Source = newBundleHashSource(fork2, fork3, chain[1])
	if err := service.liveOnceOwned(ctx, repo, service.Canonicalizer); err != nil {
		t.Fatal(err)
	}
	if got, _, err := repo.Finality(ctx, "1"); err != nil || got.Finalized.Hash != conflicting.Hash {
		t.Fatalf("replacement finality %+v %v", got, err)
	}
}

func TestLiveHeadSkipsUnchangedBundleButContinuesFinality(t *testing.T) {
	t.Parallel()
	repository := store.NewMemoryRepository()
	if err := repository.ConfigureIndex(t.Context(), "1", 0); err != nil {
		t.Fatal(err)
	}
	source := &observedHeadSource{fakeSource: &fakeSource{head: 0, bundles: testChain(2)}}
	canonicalizer := &indexer.Canonicalizer{ChainID: "1", Repository: repository}
	service := &Service{ChainID: "1", Source: source, Repository: repository, Canonicalizer: canonicalizer, Tracker: &Tracker{}}
	for range 4 {
		if err := service.liveOnceOwned(t.Context(), repository, canonicalizer); err != nil {
			t.Fatal(err)
		}
	}
	if source.fullFetches != 1 || source.finalityCalls != 4 {
		t.Fatalf("full=%d finality=%d", source.fullFetches, source.finalityCalls)
	}
	source.head = 1
	if err := service.liveOnceOwned(t.Context(), repository, canonicalizer); err != nil {
		t.Fatal(err)
	}
	source.head = 0
	if err := service.liveOnceOwned(t.Context(), repository, canonicalizer); err != nil {
		t.Fatal(err)
	}
	if source.fullFetches != 3 {
		t.Fatalf("short head must be applied; full=%d", source.fullFetches)
	}
}
