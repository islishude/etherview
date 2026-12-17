package enrich

import (
	"context"
	"encoding/json"
	"errors"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func lockBalancePeer(ctx context.Context, tx pgx.Tx, job Job, peer StageID) error {
	var chain pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return err
	}
	id, err := dbgen.New(tx).EnrichLegacySelectDependentReplayTargetID(ctx, dbgen.EnrichLegacySelectDependentReplayTargetIDParams{
		ChainID: chain, Payload: []byte(job.BlockHash.String()), Stage: peer.Name, StageVersion: int32(peer.Version),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return lockPublicationJobTx(ctx, tx, id)
}

// Called after the final lease CAS and immutable ledger insert, also for
// failure, exhaustion and supersession. Never consume a successor's inputs.
func finishBalancePublication(ctx context.Context, q *dbgen.Queries, job Job, result StageResult, id durablePublicationIdentity, state string) error {
	var chain pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return err
	}
	number := dbaccess.NumericFromUint64(job.BlockNumber)
	switch {
	case state == string(ResultComplete) && result.Details["outcome"] == balanceOutcomeIndexed:
		rows, err := q.NativeBalanceInstall(ctx, id.jobID, id.generation)
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrStagePublicationConflict
		}
	case state == string(ResultFailed) && result.Details["outcome"] == balanceOutcomeConflict:
		late, err := json.Marshal(result.balanceDisputes.lateExact)
		if err != nil {
			return err
		}
		if err := q.NativeBalanceQuarantine(ctx, dbgen.NativeBalanceQuarantineParams{ChainID: chain, BlockNumber: number, BlockHash: job.BlockHash[:],
			JobID: &id.jobID, Generation: &id.generation, Reason: result.Details["reason"], DisputedAddresses: result.balanceDisputes.addresses, LateExact: late}); err != nil {
			return err
		}
	}
	return q.NativeBalanceConsume(ctx, dbgen.NativeBalanceConsumeParams{ChainID: chain, BlockNumber: number, BlockHash: job.BlockHash[:], Generation: id.generation})
}

func withdrawBalanceDependency(ctx context.Context, tx pgx.Tx, source Job) error {
	var chain pgtype.Numeric
	if err := chain.Scan(source.ChainID); err != nil {
		return err
	}
	id, next, err := durableJobGeneration(source)
	if err != nil {
		return err
	}
	// Maintenance takes the balance fence before the canonical row, and
	// late exact writers take the canonical row before the serving pointer.
	// Never hold the pointer while waiting for the balance fence.
	if err := lockBalancePeer(ctx, tx, source, NativeBalanceStage); err != nil {
		return err
	}
	count, err := dbgen.New(tx).NativeBalanceInvalidateDiff(ctx, dbgen.NativeBalanceInvalidateDiffParams{ChainID: chain, BlockNumber: dbaccess.NumericFromUint64(source.BlockNumber), BlockHash: source.BlockHash[:], JobID: &id, NextGeneration: &next})
	if err != nil || count == 0 {
		return err
	}
	_, err = requestDependentStageReplayForKindTx(ctx, tx, source, NativeBalanceStage, "stage-invalidation")
	return err
}

// A failed read and State Diff publication can commit in either order.
// Recheck from both sides under the balance publication lock. When recovery
// races a failure, the second committer schedules exactly one replay.
func wakeBalanceAfterDiff(ctx context.Context, tx pgx.Tx, job Job) error {
	var chain pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return err
	}
	q := dbgen.New(tx)
	if job.Stage == StateDiffStage {
		if err := lockBalancePeer(ctx, tx, job, NativeBalanceStage); err != nil {
			return err
		}
		// Preserve the generation and completed BAL acquisition of a waiting job.
		if err := q.NativeBalanceWakeWaiters(ctx, chain, job.BlockHash[:]); err != nil {
			return err
		}
	}
	diff, err := q.NativeBalanceReadyReplaySource(ctx, chain, job.BlockHash[:], dbaccess.NumericFromUint64(job.BlockNumber))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	source := Job{ID: diff.JobID, Stage: StateDiffStage, Generation: uint64(diff.JobGeneration),
		ChainID: job.ChainID, BlockNumber: job.BlockNumber, BlockHash: job.BlockHash}
	_, err = requestDependentStageReplayTx(ctx, tx, source, NativeBalanceStage)
	return err
}
