package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	pgx "github.com/jackc/pgx/v5"
)

// stagePublication binds a production processor invocation to the PostgreSQL
// queue lease that must atomically publish its successful output.
type stagePublication struct {
	queue *PostgresJobQueue
	lease Lease
}

type stagePublicationOutcome uint8

const (
	stagePublicationNone stagePublicationOutcome = iota
	stagePublicationSucceeded
	stagePublicationFailed
	stagePublicationSuperseded
)

type stageWriter func(context.Context, pgx.Tx) (StageResult, error)

type durablePublicationIdentity struct {
	jobID      int64
	generation int64
}

// ProcessLease binds the claimed job and its heartbeat guard to this queue.
// Keep the lease itself free of the private binding used by Process.
func (queue *PostgresJobQueue) ProcessLease(ctx context.Context, lease Lease, processor AtomicProcessor) (StageResult, error) {
	job := lease.Job
	job.publication = &stagePublication{queue: queue, lease: lease}
	return processor.Process(ctx, job)
}

// runStageTransaction preserves the direct Process(Job) fixture path while
// routing every lease-bound production success through the PostgreSQL queue's
// atomic publisher.
func runStageTransaction(
	ctx context.Context,
	db dbaccess.Database,
	job Job,
	writer stageWriter,
) (StageResult, error) {
	if db == nil || writer == nil {
		return StageResult{}, errors.New("stage transaction requires a database and writer")
	}
	if job.publication != nil {
		if job.publication.queue == nil || job.publication.queue.db != db {
			return StageResult{}, ErrAtomicPublicationRequired
		}
		return job.publication.queue.publishSuccess(ctx, job.publication.lease, writer)
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return StageResult{}, fmt.Errorf("begin direct block stage: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	result, err := writer(ctx, tx)
	if err != nil {
		return StageResult{}, err
	}
	return commitStageResult(ctx, tx, job, result)
}

func (queue *PostgresJobQueue) publishSuccess(
	ctx context.Context,
	lease Lease,
	writer stageWriter,
) (StageResult, error) {
	identity, err := publicationIdentity(lease)
	if err != nil {
		return StageResult{}, err
	}
	tx, err := queue.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return StageResult{}, fmt.Errorf("begin atomic stage publication: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := enablePublicationProtocolTx(ctx, tx); err != nil {
		return StageResult{}, err
	}
	// State Diff invalidation takes the same locks in this order. A refreshed
	// BAL may replace a diff-backed pointer, so it also needs this fence.
	if lease.Job.Stage == NativeBalanceStage {
		if _, err := lockPeerStageTx(ctx, tx, lease.Job, StateDiffStage); err != nil {
			return StageResult{}, err
		}
	}
	// Every transaction that can touch both a durable job and its publication
	// rows takes the same advisory lock before any output, marker, or job row.
	// This is the cross-process lock order shared with replay and exhaustion.
	if err := lockPublicationJobTx(ctx, tx, identity.jobID); err != nil {
		return StageResult{}, err
	}
	// The first Diff job can appear after a balance publisher's peer lookup.
	// Join the balance fence before taking any canonical or output row locks.
	if lease.Job.Stage == StateDiffStage {
		if _, err := lockPeerStageTx(ctx, tx, lease.Job, NativeBalanceStage); err != nil {
			return StageResult{}, err
		}
	}
	if err := dbgen.New(tx).EnrichSavepointStageOutput(ctx); err != nil {
		return StageResult{}, fmt.Errorf("create atomic stage output savepoint: %w", err)
	}
	result, err := writer(ctx, tx)
	if err != nil {
		return StageResult{}, err
	}
	if err := result.validateForFinish(); err != nil {
		return StageResult{}, err
	}
	// A failed balance set can commit independent exact observations or
	// quarantine under this same lease, but never a journal or membership.
	failed := result.State != ResultComplete
	if failed && lease.Job.Stage != NativeBalanceStage {
		return StageResult{}, ErrAtomicPublicationRequired
	}
	if err := persistPublishedStageResultTx(ctx, tx, lease.Job, result, identity); err != nil {
		return StageResult{}, err
	}
	verified := lease.Job.Stage == NativeBalanceStage && result.Details["outcome"] == balanceOutcomeVerified
	if !failed && !verified {
		if err := persistPublishedJournalTx(ctx, tx, lease.Job, identity); err != nil {
			return StageResult{}, err
		}
	}
	encodedResult, err := json.Marshal(result)
	if err != nil {
		return StageResult{}, fmt.Errorf("encode atomic stage result: %w", err)
	}

	guard := lease.heartbeat
	if guard == nil {
		guard = &leaseHeartbeatGuard{}
	}
	// Only the final job CAS and commit exclude heartbeat renewal. RPC and the
	// potentially long stage writer never hold this in-process guard or the job
	// row lock.
	guard.mu.Lock()
	defer guard.mu.Unlock()
	deadline, err := dbgen.New(tx).EnrichLeaseDeadline(ctx, identity.jobID, new(lease.Token))
	if errors.Is(err, pgx.ErrNoRows) {
		return StageResult{}, ErrLeaseLost
	}
	if err != nil {
		return StageResult{}, err
	}
	updated, err := func() (int64, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(lease.Job.ChainID); err != nil {
			return 0, err
		}
		if lease.Job.Stage.Version > 2147483647 {
			return 0, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).EnrichAtomicPublishResult(ctx, dbgen.EnrichAtomicPublishResultParams{ID: identity.jobID, LeaseToken: new(lease.Token), CompletedGeneration: identity.generation, Result: []byte(string(encodedResult)), ChainID: queryValue0, Stage: lease.Job.Stage.Name, StageVersion: int32(lease.Job.Stage.Version), Payload: []byte(lease.Job.BlockHash.String()), Payload2: []byte(strconv.FormatUint(lease.Job.BlockNumber, 10))})
	}()
	if err != nil {
		return StageResult{}, fmt.Errorf("publish successful enrichment generation: %w", err)
	}
	affected := updated
	if affected == 1 {
		if err := persistDurablePublicationTx(ctx, tx, lease.Job, result, identity, string(result.State)); err != nil {
			return StageResult{}, err
		}
		if failed && result.Error != balanceIntegrityConflict {
			if err := wakeBalanceAfterDiff(ctx, tx, lease.Job); err != nil {
				return StageResult{}, err
			}
		}
		if err := dbaccess.CheckPublicationDeadline(ctx, dbgen.New(tx), deadline, ErrLeaseLost); err != nil {
			return StageResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			if failed {
				if !queue.confirmBalanceOutcome(ctx, identity, false, string(result.State), result.Error) {
					return StageResult{}, fmt.Errorf("commit balance failure: %w", err)
				}
			} else if !queue.confirmPublishedSuccess(ctx, identity) {
				return StageResult{}, fmt.Errorf("commit successful enrichment publication: %w", err)
			}
		}
		guard.finished = true
		queue.observeBalanceCommit(lease.Job, result)
		result.publication = stagePublicationSucceeded
		if failed {
			result.publication = stagePublicationFailed
		}
		return result, nil
	}

	// A newer replay request owns the next publication. Discard every write from
	// this generation, then consume the pending marker and old published state in
	// the same lease-fenced transaction. Any other CAS miss is a lost lease and
	// leaves no stage writes behind.
	if err := dbgen.New(tx).EnrichRollbackStageOutput(ctx); err != nil {
		return StageResult{}, fmt.Errorf("discard superseded stage output: %w", err)
	}
	consumed, err := func() (int64, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(lease.Job.ChainID); err != nil {
			return 0, err
		}
		if lease.Job.Stage.Version > 2147483647 {
			return 0, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).EnrichLegacyAtomicConsumePendingReplay(ctx, dbgen.EnrichLegacyAtomicConsumePendingReplayParams{ID: identity.jobID, LeaseToken: new(lease.Token), CompletedGeneration: identity.generation, ChainID: queryValue0, Stage: lease.Job.Stage.Name, StageVersion: int32(lease.Job.Stage.Version), Payload: []byte(lease.Job.BlockHash.String()), Payload2: []byte(strconv.FormatUint(lease.Job.BlockNumber, 10))})
	}()
	if err != nil {
		return StageResult{}, fmt.Errorf("consume pending enrichment generation: %w", err)
	}
	affected = consumed
	if affected != 1 {
		return StageResult{}, ErrLeaseLost
	}
	if err := clearStageReplayStateTx(ctx, tx, lease.Job); err != nil {
		return StageResult{}, err
	}
	if err := persistDurablePublicationTx(ctx, tx, lease.Job, result, identity, "superseded"); err != nil {
		return StageResult{}, err
	}
	if err := dbaccess.CheckPublicationDeadline(ctx, dbgen.New(tx), deadline, ErrLeaseLost); err != nil {
		return StageResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		if !queue.confirmSupersededPublication(ctx, identity) {
			return StageResult{}, fmt.Errorf("commit superseded enrichment publication: %w", err)
		}
	}
	guard.finished = true
	result.publication = stagePublicationSuperseded
	return result, nil
}

func publicationIdentity(lease Lease) (durablePublicationIdentity, error) {
	if err := lease.Job.Validate(); err != nil {
		return durablePublicationIdentity{}, err
	}
	if lease.Token == "" {
		return durablePublicationIdentity{}, errors.New("atomic stage publication lease token is empty")
	}
	id, err := strconv.ParseInt(lease.Job.ID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != lease.Job.ID {
		return durablePublicationIdentity{}, errors.New("atomic stage publication job ID must be a canonical positive BIGINT")
	}
	if lease.Job.Generation == 0 || lease.Job.Generation > uint64(math.MaxInt64) {
		return durablePublicationIdentity{}, errors.New("atomic stage publication generation is out of range")
	}
	return durablePublicationIdentity{jobID: id, generation: int64(lease.Job.Generation)}, nil
}

func persistPublishedStageResultTx(
	ctx context.Context,
	tx pgx.Tx,
	job Job,
	result StageResult,
	identity durablePublicationIdentity,
) error {
	details := result.Details
	if details == nil {
		details = map[string]string{}
	}
	encodedDetails, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode published stage details: %w", err)
	}
	var lastError *string
	if result.Error != "" {
		lastError = new(result.Error)
	}

	if err := func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(job.ChainID); err != nil {
			return err
		}
		queryValue1 := dbaccess.NumericFromUint64(job.BlockNumber)
		if job.Stage.Version > 2147483647 {
			return errors.New("invalid stored query value")
		}
		queryRow, err := dbgen.New(tx).EnrichLegacyInsertPublishedStageResult(ctx, dbgen.EnrichLegacyInsertPublishedStageResultParams{ChainID: queryValue0, BlockNumber: queryValue1, BlockHash: job.BlockHash[:], Stage: job.Stage.Name, StageVersion: int32(job.Stage.Version), State: string(result.State), Details: []byte(string(encodedDetails)), LastError: lastError, DurableJobID: new(identity.jobID), JobGeneration: new(identity.generation)})
		if err != nil {
			return err
		}
		_ = queryRow
		return nil
	}(); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		return fmt.Errorf("persist lease-bound block stage result: %w", err)
	}
	return nil
}

func persistPublishedJournalTx(
	ctx context.Context,
	tx pgx.Tx,
	job Job,
	identity durablePublicationIdentity,
) error {
	journal, err := encodeDerivedJournal(job.Stage)
	if err != nil {
		return err
	}

	err = func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(job.ChainID); err != nil {
			return err
		}
		sequence := dbaccess.NumericFromUint64(derivedJournalSequence)
		queryValue2 := dbaccess.NumericFromUint64(job.BlockNumber)
		queryRow, err := dbgen.New(tx).EnrichLegacyUpsertPublishedDerivedJournal(ctx, dbgen.EnrichLegacyUpsertPublishedDerivedJournalParams{ChainID: queryValue0, BlockHash: job.BlockHash[:], Stage: job.Stage.String(), Sequence: sequence, Payload: journal, Number: queryValue2, DurableJobID: new(identity.jobID), JobGeneration: new(identity.generation)})
		if err != nil {
			return err
		}
		_ = int(queryRow)
		return nil
	}()
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		return fmt.Errorf("persist lease-bound block stage journal: %w", err)
	}
	return nil
}

func persistDurablePublicationTx(
	ctx context.Context,
	tx pgx.Tx,
	job Job,
	result StageResult,
	identity durablePublicationIdentity,
	state string,
) error {
	details := result.Details
	if details == nil {
		details = map[string]string{}
	}
	encodedDetails, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode durable publication details: %w", err)
	}
	var lastError *string
	if state == string(ResultFailed) || state == string(ResultUnavailable) {
		lastError = new(result.Error)
	}

	err = func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(job.ChainID); err != nil {
			return err
		}
		queryValue1 := dbaccess.NumericFromUint64(job.BlockNumber)
		if job.Stage.Version > 2147483647 {
			return errors.New("invalid stored query value")
		}
		queryRow, err := dbgen.New(tx).EnrichLegacyInsertDurablePublication(ctx, dbgen.EnrichLegacyInsertDurablePublicationParams{JobID: identity.jobID, JobGeneration: identity.generation, ChainID: queryValue0, BlockNumber: queryValue1, BlockHash: job.BlockHash[:], Stage: job.Stage.Name, StageVersion: int32(job.Stage.Version), State: state, Details: []byte(string(encodedDetails)), LastError: lastError})
		if err != nil {
			return err
		}
		_ = int(queryRow)
		return nil
	}()
	if err != nil {
		return fmt.Errorf("persist durable stage publication: %w", err)
	}
	if job.Stage == NativeBalanceStage {
		return finishBalancePublication(ctx, dbgen.New(tx), job, result, identity, state)
	}
	if job.Stage == StateDiffStage && state == string(ResultComplete) && result.Details["outcome"] == "complete" {
		return wakeBalanceAfterDiff(ctx, tx, job)
	}
	return nil
}

func (queue *PostgresJobQueue) confirmPublishedSuccess(ctx context.Context, identity durablePublicationIdentity) bool {
	confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	var confirmed bool
	err := func() error {

		queryRow, err := dbgen.New(queue.db).EnrichLegacyConfirmPublishedSuccess(confirmCtx, identity.jobID, identity.generation)
		if err != nil {
			return err
		}
		confirmed = queryRow
		return nil
	}()
	return err == nil && confirmed
}

func (queue *PostgresJobQueue) confirmSupersededPublication(ctx context.Context, identity durablePublicationIdentity) bool {
	confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	var confirmed bool
	err := func() error {

		queryRow, err := dbgen.New(queue.db).EnrichLegacyConfirmSupersededPublication(confirmCtx, identity.jobID, identity.generation)
		if err != nil {
			return err
		}
		confirmed = queryRow
		return nil
	}()
	return err == nil && confirmed
}

func (queue *PostgresJobQueue) confirmBalanceOutcome(ctx context.Context, id durablePublicationIdentity, superseded bool, state, reason string) bool {
	if superseded {
		return queue.confirmSupersededPublication(ctx, id)
	}
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	confirmed, err := dbgen.New(queue.db).NativeBalanceConfirmedTerminal(check, dbgen.NativeBalanceConfirmedTerminalParams{
		JobID: id.jobID, JobGeneration: id.generation, State: state, Reason: reason})
	return err == nil && confirmed
}
