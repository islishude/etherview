package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/polling"
	pgx "github.com/jackc/pgx/v5"
)

type RollupWorkerOptions struct {
	ServiceName   string
	ChainID       uint64
	PollInterval  time.Duration
	RetryInterval time.Duration
	Now           func() time.Time
	Logger        *slog.Logger
	Observer      RollupObserver
}

type RollupObserver interface {
	RecordAnalyticsRollup(result string)
	SetAnalyticsRollupState(dirtyHours int64, oldestDirtySeconds, backfillProgress float64)
}

func (options *RollupWorkerOptions) defaults() {
	if options.ServiceName == "" {
		options.ServiceName = "historical-analytics-rollup"
	}
	if options.PollInterval <= 0 {
		options.PollInterval = time.Second
	}
	if options.RetryInterval <= 0 {
		options.RetryInterval = min(options.PollInterval, 5*time.Second)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
}

type RollupWorker struct {
	db      dbaccess.Database
	options RollupWorkerOptions
}

func NewRollupWorker(db dbaccess.Database, options RollupWorkerOptions) (*RollupWorker, error) {
	if db == nil {
		return nil, errors.New("analytics rollup worker requires a database")
	}
	options.defaults()
	options.ServiceName = strings.TrimSpace(options.ServiceName)
	if options.ServiceName == "" || len(options.ServiceName) > 128 || options.ChainID == 0 {
		return nil, errors.New("analytics rollup worker options are invalid")
	}
	return &RollupWorker{db: db, options: options}, nil
}

func (worker *RollupWorker) Name() string {
	return worker.options.ServiceName
}

func (worker *RollupWorker) Run(ctx context.Context) error {
	delay := time.Duration(0)
	for {
		if delay > 0 {
			if err := polling.Delay(ctx, delay); err != nil {
				return err
			}
		}
		result, err := worker.RunOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			worker.options.Logger.WarnContext(ctx, "analytics rollup recompute failed",
				"event", "analytics_rollup_failed", "component", worker.Name(),
				"error_code", "analytics_rollup_failed",
				"error_type", fmt.Sprintf("%T", err),
				"retry_in_ms", worker.options.RetryInterval.Milliseconds(),
			)
			if worker.options.Observer != nil {
				worker.options.Observer.RecordAnalyticsRollup("failed")
			}
			delay = worker.options.RetryInterval
			continue
		}
		if worker.options.Observer != nil {
			worker.options.Observer.SetAnalyticsRollupState(
				result.DirtyHours, result.OldestDirtySeconds, result.BackfillProgress,
			)
		}
		if result.Published {
			worker.options.Logger.InfoContext(ctx, "analytics rollup recompute completed",
				"event", "analytics_rollup_completed", "component", worker.Name(),
				"bucket_start", result.BucketStart.UTC().Format(time.RFC3339),
				"dirty_generation", result.Generation,
			)
			if worker.options.Observer != nil {
				worker.options.Observer.RecordAnalyticsRollup("succeeded")
			}
			delay = 0
		} else if !result.BucketStart.IsZero() {
			if worker.options.Observer != nil {
				worker.options.Observer.RecordAnalyticsRollup("pending")
			}
			delay = 0
		} else {
			delay = worker.options.PollInterval
		}
	}
}

type RollupResult struct {
	Locked             bool
	Published          bool
	BucketStart        time.Time
	Generation         int64
	DirtyHours         int64
	OldestDirtySeconds float64
	BackfillProgress   float64
}

func (worker *RollupWorker) RunOnce(ctx context.Context) (RollupResult, error) {
	now := worker.options.Now().UTC()
	tx, err := worker.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return RollupResult{}, fmt.Errorf("begin analytics rollup: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	chainID := dbaccess.NumericFromUint64(worker.options.ChainID)
	q := dbgen.New(tx)
	locked, err := q.AnalyticsWriteRollupLock(ctx, new(strconv.FormatUint(worker.options.ChainID, 10)))
	if err != nil {
		return RollupResult{}, fmt.Errorf("lock analytics rollup: %w", err)
	}
	if !locked {
		return RollupResult{}, nil
	}
	if err := q.AnalyticsWriteReconcile(ctx, chainID); err != nil {
		return RollupResult{}, fmt.Errorf("reconcile analytics sources: %w", err)
	}
	result := RollupResult{Locked: true}
	dirty, err := q.AnalyticsWriteNextDirty(ctx, chainID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return RollupResult{}, fmt.Errorf("select analytics dirty hour: %w", err)
	default:
		result.BucketStart, result.Generation = dirty.BucketStart.Time.UTC(), dirty.Generation
		written, err := q.AnalyticsWriteRecomputeRollup(ctx, chainID, dirty.BucketStart)
		if err != nil {
			return RollupResult{}, fmt.Errorf("recompute analytics hour: %w", err)
		}
		// Missing sources stay unpublished. A later publication wakes this
		// hour in its own transaction, including when the result is empty.
		deleted, err := q.AnalyticsWriteDeleteDirty(ctx, chainID, dirty.BucketStart, dirty.Generation)
		if err != nil {
			return RollupResult{}, fmt.Errorf("consume analytics dirty hour: %w", err)
		}
		if deleted != 1 {
			return RollupResult{}, ErrCorruptData
		}
		result.Published = written > 0
	}
	if err := q.AnalyticsWriteRefreshBackfill(ctx, chainID); err != nil {
		return RollupResult{}, fmt.Errorf("refresh analytics backfill state: %w", err)
	}
	metrics, err := q.AnalyticsWriteRollupMetrics(ctx, analyticsTime(now), chainID)
	if err != nil {
		return RollupResult{}, fmt.Errorf("read analytics rollup metrics: %w", err)
	}
	result.DirtyHours = metrics.Count
	result.OldestDirtySeconds = metrics.OldestDirtySeconds
	result.BackfillProgress = metrics.BackfillPercent
	if err := tx.Commit(ctx); err != nil {
		return RollupResult{}, fmt.Errorf("commit analytics rollup: %w", err)
	}
	return result, nil
}
