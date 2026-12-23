// Package syncer implements independent authoritative live-head and durable
// historical-coverage lanes. WebSocket notifications wake only the live lane;
// PostgreSQL coverage and range leases are the restart-safe backfill truth.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/polling"
	"github.com/islishude/etherview/internal/store"
)

const (
	defaultBackfillBatchBlocks = store.MaxBackfillRangeBlocks
	defaultBackfillBatchBytes  = 256 << 20
	defaultBackfillBatchRows   = 200_000
)

var ErrBackfillWorkLimit = errors.New("backfill bundle exceeds configured work limit")

// Source separates scheduling from JSON-RPC transport. PurposeHead calls are
// never issued by a historical worker, so a blocked history endpoint cannot
// consume a WebSocket wake or delay the next authoritative head poll.
type Source interface {
	ObserveHead(context.Context) (HeadObservation, error)
	BundleByNumber(context.Context, ethrpc.Purpose, uint64) (chainbundle.Bundle, error)
}

type Observer interface {
	SetSyncLag(uint64)
	ObserveReorg(uint64)
	RecordSyncHalt(string)
}

type StatusRecorder interface {
	RecordStatus(context.Context, events.SyncStatus) (events.Event, error)
}

type Tracker struct {
	current atomic.Pointer[Snapshot]
}

type Snapshot struct {
	Latest           uint64
	Indexed          uint64
	HighestCovered   uint64
	Known            bool
	IndexedKnown     bool
	HighestKnown     bool
	Ready            bool
	BackfillComplete bool
	LastPollAt       time.Time
	LastError        string
}

func (t *Tracker) Snapshot() Snapshot {
	if t != nil {
		if snapshot := t.current.Load(); snapshot != nil {
			return *snapshot
		}
	}
	return Snapshot{}
}

func (t *Tracker) record(status events.SyncStatus) {
	if t == nil {
		return
	}
	t.current.Store(&Snapshot{
		Latest: status.Latest, Indexed: status.Indexed, HighestCovered: status.HighestCovered,
		Known: status.LatestKnown, IndexedKnown: status.IndexedKnown, HighestKnown: status.HighestCoveredKnown,
		Ready: status.Ready, BackfillComplete: status.BackfillComplete,
		LastPollAt: status.PolledAt.UTC(), LastError: status.ErrorCode,
	})
}

type headSample struct {
	store.BlockRef
	at time.Time
}

type Service struct {
	ChainID                 string
	StartBlock              uint64
	PollInterval            time.Duration
	Workers                 int
	BackfillBatchBlocks     uint64
	BackfillBatchBytes      uint64
	BackfillBatchRows       uint64
	WorkerID                string
	LeaseDuration           time.Duration
	Source                  Source
	Repository              store.Repository
	Canonicalizer           *indexer.Canonicalizer
	Status                  StatusRecorder
	EventWake               func()
	Tracker                 *Tracker
	Observer                Observer
	Logger                  *slog.Logger
	Wake                    <-chan struct{}
	Now                     func() time.Time
	SyncProgressLogInterval time.Duration

	latest          atomic.Pointer[headSample]
	statusMu        sync.Mutex
	liveErrorCode   string
	backfillErrCode string
	safetyHaltCode  string
	haltRecorded    bool
	progressMu      sync.Mutex
	lastProgress    syncProgressSnapshot
	lastProgressAt  time.Time
	progressLogged  bool
}

type syncProgressSnapshot struct {
	latest, indexed, highest  uint64
	latestKnown, indexedKnown bool
	highestKnown              bool
	lag                       uint64
	backfillComplete, ready   bool
}

func (s *Service) Name() string { return "core-sync" }

func (s *Service) Run(ctx context.Context) error {
	if err := s.validate(); err != nil {
		return err
	}
	if err := s.Repository.ConfigureIndex(ctx, s.ChainID, s.StartBlock); err != nil {
		return fmt.Errorf("configure core index coverage: %w", err)
	}
	for ctx.Err() == nil {
		_, err := s.Repository.WithChainWriter(ctx, s.ChainID, s.leaseDuration(), func(run context.Context, repository store.Repository) error {
			return (&syncSession{s, repository}).run(run)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// The operator must clear the durable halt before restart.
			if isFatal(err) {
				reason := cycleErrorCode(err)
				if s.Observer != nil {
					s.Observer.RecordSyncHalt(reason)
				}
				s.logger().ErrorContext(ctx, "core sync halted on canonical safety boundary; operator repair and restart are required",
					"error_code", reason, "error_type", fmt.Sprintf("%T", err))
				<-ctx.Done()
				return ctx.Err()
			}
			s.logger().WarnContext(ctx, "writer unavailable, retrying", "error_code", "chain_writer_unavailable")
		}
		if err := polling.Wait(ctx, s.pollInterval(), s.Wake); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type syncSession struct {
	*Service
	writer store.Repository
}

func (s *syncSession) run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	backfillWake := make(chan struct{}, 1)
	results := make(chan error, 2)
	go func() { results <- s.runLive(runCtx, backfillWake) }()
	go func() { results <- s.runBackfill(runCtx, backfillWake, s.backfillOwner()) }()
	err := <-results
	cancel()
	other := <-results
	// A simultaneous writer loss must not turn a safety halt into a retry.
	if isFatal(other) {
		return other
	}
	if !isFatal(err) && ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

// Cycle is the deterministic single-step test and operator path. Production
// Run does not call it: live polling and historical work run independently.
func (s *Service) Cycle(ctx context.Context) error {
	if err := s.validate(); err != nil {
		return err
	}
	if err := s.Repository.ConfigureIndex(ctx, s.ChainID, s.StartBlock); err != nil {
		return fmt.Errorf("configure core index coverage: %w", err)
	}
	_, err := s.Repository.WithChainWriter(ctx, s.ChainID, s.leaseDuration(), func(run context.Context, repository store.Repository) error {
		return (&syncSession{s, repository}).cycle(run)
	})
	return err
}

func (s *syncSession) cycle(ctx context.Context) error {
	liveErr := s.liveOnce(ctx)
	s.noteRuntimeLane("live", liveErr)
	if liveErr != nil {
		statusErr := s.recordRuntimeStatus(ctx)
		if isFatal(liveErr) && s.Observer != nil {
			s.Observer.RecordSyncHalt(cycleErrorCode(liveErr))
		}
		return errors.Join(liveErr, statusErr)
	}
	_, backfillErr := s.backfillOnce(ctx, s.backfillOwner())
	s.noteRuntimeLane("backfill", backfillErr)
	statusErr := s.recordRuntimeStatus(ctx)
	if isFatal(backfillErr) && s.Observer != nil {
		s.Observer.RecordSyncHalt(cycleErrorCode(backfillErr))
	}
	return errors.Join(backfillErr, statusErr)
}

func (s *syncSession) runLive(ctx context.Context, backfillWake chan<- struct{}) error {
	logger := s.logger()
	for {
		err := s.liveOnce(ctx)
		s.noteRuntimeLane("live", err)
		statusErr := s.recordRuntimeStatus(ctx)
		if statusErr != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "core sync status persistence failed; polling will retry",
				"error_code", "status_persistence_failed", "error_type", fmt.Sprintf("%T", statusErr))
		}
		select {
		case backfillWake <- struct{}{}:
		default:
		}
		if isFatal(err) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "core sync cycle failed; polling will retry",
				"event", "core_sync_cycle_failed", "component", s.Name(), "lane", "live",
				"latest_block", strconv.FormatUint(s.Tracker.Snapshot().Latest, 10),
				"error_code", cycleErrorCode(err), "error_type", fmt.Sprintf("%T", err))
		}
		// Do not add a poll interval between successful catch-up batches.
		if err == nil && statusErr == nil && ctx.Err() == nil {
			progress := s.Tracker.Snapshot()
			if progress.IndexedKnown && progress.Indexed < progress.Latest {
				continue
			}
		}
		if err := polling.Wait(ctx, s.pollInterval(), s.Wake); err != nil {
			return err
		}
	}
}

func (s *syncSession) runBackfill(ctx context.Context, wake <-chan struct{}, owner string) error {
	logger := s.logger()
	for {
		didWork, err := s.backfillOnce(ctx, owner)
		s.noteRuntimeLane("backfill", err)
		if isFatal(err) {
			if statusErr := s.recordRuntimeStatus(ctx); statusErr != nil {
				logger.WarnContext(ctx, "core backfill halt status persistence failed",
					"error_code", "status_persistence_failed", "error_type", fmt.Sprintf("%T", statusErr))
			}
			return err
		}
		if err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "core backfill range failed; retrying from durable coverage",
				"event", "core_sync_cycle_failed", "component", s.Name(), "lane", "backfill",
				"latest_block", strconv.FormatUint(s.Tracker.Snapshot().Latest, 10),
				"error_code", events.CodeBackfillCycleFailed, "error_type", fmt.Sprintf("%T", err))
		}
		if didWork && err == nil {
			continue
		}
		if err := polling.Wait(ctx, s.pollInterval(), wake); err != nil {
			return err
		}
	}
}

func (s *syncSession) liveOnce(ctx context.Context) error {
	canonicalizer := *s.Canonicalizer
	canonicalizer.Repository = s.writer
	return s.liveOnceOwned(ctx, s.writer, &canonicalizer)
}

func (s *Service) noteRuntimeLane(lane string, laneErr error) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	code := cycleErrorCode(laneErr)
	halted := events.IsSafetyHaltCode(code)
	if halted && s.safetyHaltCode == "" {
		s.safetyHaltCode = code
	}
	if lane == "live" {
		s.liveErrorCode = code
	} else {
		if code != "" && !halted {
			code = events.CodeBackfillCycleFailed
		}
		s.backfillErrCode = code
	}
}

func (s *syncSession) recordRuntimeStatus(ctx context.Context) error {
	// Serialize both lanes through publication so an older successful poll
	// cannot overwrite a safety halt already published by the other lane.
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	// Stop selection independently of the fallible status snapshot and
	// outbox. Keep the term while retrying transient database failures.
	if s.safetyHaltCode != "" && !s.haltRecorded {
		for {
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := s.writer.HaltWriter(save, s.ChainID, s.safetyHaltCode)
			cancel()
			if err == nil {
				s.haltRecorded = true
				break
			}
			if errors.Is(err, store.ErrWriterLost) || ctx.Err() != nil {
				return err
			}
			s.logger().ErrorContext(ctx, "persist sync safety halt failed", "error_code", s.safetyHaltCode)
			if err := polling.Wait(ctx, time.Second, nil); err != nil {
				return err
			}
		}
	}
	head := s.latest.Load()
	coverage, exists, err := s.Repository.Coverage(ctx, s.ChainID)
	if err != nil {
		return fmt.Errorf("read coverage for runtime status: %w", err)
	}
	if !exists {
		return errors.New("core index coverage disappeared")
	}
	var status events.SyncStatus
	if head != nil {
		status.Latest, status.LatestKnown, status.PolledAt = head.Number, true, head.at
	}
	switch {
	case s.safetyHaltCode != "":
		status.ErrorCode = s.safetyHaltCode
	case s.liveErrorCode != "":
		status.ErrorCode = s.liveErrorCode
	default:
		status.ErrorCode = s.backfillErrCode
	}
	status.SafetyHalt = events.IsSafetyHaltCode(status.ErrorCode)
	if coverage.Highest != nil {
		status.IndexedHash = coverage.Highest.Hash.Bytes()
		status.Indexed, status.IndexedKnown = coverage.Highest.Number, true
		status.HighestCovered, status.HighestCoveredKnown = coverage.Highest.Number, true
	}
	caughtUp := head != nil && coverage.Highest != nil && head.BlockRef == *coverage.Highest
	status.BackfillComplete = caughtUp && coverage.FromStart()
	status.Ready = caughtUp && s.liveErrorCode == "" && !status.SafetyHalt
	s.Tracker.record(status)
	if s.Observer != nil {
		lag := status.Latest
		if status.LatestKnown && status.IndexedKnown {
			lag = 0
			if status.Latest > status.Indexed {
				lag = status.Latest - status.Indexed
			}
		}
		s.Observer.SetSyncLag(lag)
	}
	if s.Status == nil || ctx.Err() != nil {
		return nil
	}
	status.WriterOwner, status.WriterTerm = s.writer.WriterIdentity()
	event, err := s.Status.RecordStatus(ctx, status)
	if err != nil {
		return fmt.Errorf("persist sync runtime status: %w", err)
	}
	if event.ID != 0 {
		s.signalEvents()
		s.logProgress(ctx, status)
	}
	return nil
}

func (s *Service) logProgress(ctx context.Context, status events.SyncStatus) {
	if status.ErrorCode != "" || !status.LatestKnown {
		return
	}
	snapshot := syncProgressSnapshot{
		latest: status.Latest, indexed: status.Indexed, highest: status.HighestCovered,
		latestKnown: status.LatestKnown, indexedKnown: status.IndexedKnown,
		highestKnown: status.HighestCoveredKnown, lag: syncStatusLag(status),
		backfillComplete: status.BackfillComplete, ready: status.Ready,
	}
	now := status.PolledAt.UTC()
	s.progressMu.Lock()
	if s.progressLogged && snapshot == s.lastProgress {
		s.progressMu.Unlock()
		return
	}
	if s.progressLogged && !now.Before(s.lastProgressAt) &&
		now.Sub(s.lastProgressAt) < s.syncProgressLogInterval() {
		s.progressMu.Unlock()
		return
	}
	s.lastProgress = snapshot
	s.lastProgressAt = now
	s.progressLogged = true
	s.progressMu.Unlock()

	s.logger().InfoContext(ctx, "core sync progress",
		"latest_block", strconv.FormatUint(status.Latest, 10),
		"indexed_block", knownBlockNumber(status.Indexed, status.IndexedKnown),
		"highest_covered_block", knownBlockNumber(status.HighestCovered, status.HighestCoveredKnown),
		"lag_blocks", strconv.FormatUint(snapshot.lag, 10),
		"backfill_complete", status.BackfillComplete,
		"ready", status.Ready,
	)
}

func syncStatusLag(status events.SyncStatus) uint64 {
	if !status.LatestKnown || !status.IndexedKnown {
		return status.Latest
	}
	if status.Latest > status.Indexed {
		return status.Latest - status.Indexed
	}
	return 0
}

func knownBlockNumber(number uint64, known bool) string {
	if !known {
		return ""
	}
	return strconv.FormatUint(number, 10)
}

func (s *Service) publish(result indexer.ApplyResult) {
	if result.Disposition == indexer.DispositionAlreadyKnown {
		return
	}
	if result.Disposition == indexer.DispositionReorganized && s.Observer != nil {
		s.Observer.ObserveReorg(uint64(len(result.Detached)))
	}
	attributes := []any{
		"event", "canonical_chain_transitioned", "component", s.Name(),
		"disposition", result.Disposition,
		"new_tip", slog.GroupValue(
			slog.String("number", strconv.FormatUint(result.NewTip.Number, 10)),
			slog.String("hash", strings.ToLower(result.NewTip.Hash.Hex())),
		),
		"attached_count", len(result.Attached), "detached_count", len(result.Detached),
	}
	if result.OldTip != nil {
		attributes = append(attributes, "old_tip", slog.GroupValue(
			slog.String("number", strconv.FormatUint(result.OldTip.Number, 10)),
			slog.String("hash", strings.ToLower(result.OldTip.Hash.Hex())),
		))
	}
	if result.Ancestor != nil {
		attributes = append(attributes, "ancestor", slog.GroupValue(
			slog.String("number", strconv.FormatUint(result.Ancestor.Number, 10)),
			slog.String("hash", strings.ToLower(result.Ancestor.Hash.Hex())),
		))
	}
	if result.Disposition == indexer.DispositionReorganized || result.Disposition == indexer.DispositionInitialized {
		s.logger().Info("canonical chain transitioned", attributes...)
	} else {
		s.logger().Debug("canonical chain transitioned", attributes...)
	}
	s.signalEvents()
}

func (s *Service) signalEvents() {
	if s.EventWake != nil {
		s.EventWake()
	}
}

func (s *Service) validate() error {
	if s == nil || s.Source == nil || s.Repository == nil || s.Canonicalizer == nil {
		return errors.New("core sync service is not fully configured")
	}
	if s.ChainID == "" || s.Canonicalizer.ChainID != s.ChainID || s.Canonicalizer.StartBlock != s.StartBlock {
		return errors.New("core sync chain identity or configured start is inconsistent")
	}
	if s.Tracker == nil {
		return errors.New("core sync tracker is nil")
	}
	return nil
}

func (s *Service) pollInterval() time.Duration {
	if s.PollInterval <= 0 {
		return 2 * time.Second
	}
	return s.PollInterval
}

func (s *Service) syncProgressLogInterval() time.Duration {
	if s.SyncProgressLogInterval <= 0 {
		return 30 * time.Second
	}
	return s.SyncProgressLogInterval
}

func (s *Service) workerCount() int {
	if s.Workers <= 0 {
		return 1
	}
	return s.Workers
}

func (s *Service) backfillBatchBlocks() uint64 {
	if s.BackfillBatchBlocks == 0 || s.BackfillBatchBlocks > store.MaxBackfillRangeBlocks {
		return defaultBackfillBatchBlocks
	}
	return s.BackfillBatchBlocks
}

func (s *Service) backfillBatchBytes() uint64 {
	if s.BackfillBatchBytes < 2 {
		return defaultBackfillBatchBytes
	}
	return s.BackfillBatchBytes
}

func (s *Service) backfillBatchRows() uint64 {
	if s.BackfillBatchRows < 2 {
		return defaultBackfillBatchRows
	}
	return s.BackfillBatchRows
}

func (s *Service) leaseDuration() time.Duration {
	if s.LeaseDuration <= 0 {
		return 30 * time.Second
	}
	return s.LeaseDuration
}

func (s *Service) backfillOwner() string {
	if s.WorkerID == "" {
		return "core-sync"
	}
	if len(s.WorkerID) > 128 {
		return s.WorkerID[:128]
	}
	return s.WorkerID
}

func (s *Service) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func isFatal(err error) bool {
	return events.IsSafetyHaltCode(cycleErrorCode(err))
}

func cycleErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrHeadDisagreement):
		return "head_disagreement"
	case errors.Is(err, indexer.ErrFinalizedReorg):
		return events.CodeFinalizedReorg
	case errors.Is(err, indexer.ErrReorgTooDeep), errors.Is(err, store.ErrReorgBudget):
		return events.CodeReorgTooDeep
	case errors.Is(err, indexer.ErrNoCommonAncestor):
		return events.CodeNoCommonAncestor
	case errors.Is(err, indexer.ErrSourceInconsistent):
		return events.CodeSourceInconsistent
	default:
		return events.CodeSyncCycleFailed
	}
}
