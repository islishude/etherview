package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/chainbundle"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func (r *PostgresRepository) ConfigureIndex(ctx context.Context, chainID string, configuredStart uint64) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: chainWriteIsolation})
	if err != nil {
		return fmt.Errorf("begin index configuration: %w", err)
	}
	defer func() { dbaccess.Rollback(ctx, tx) }()
	if err := lockChain(ctx, tx, chainID); err != nil {
		return err
	}
	if err := ensureChain(ctx, tx, chainID); err != nil {
		return err
	}
	stored, exists, err := queryConfiguredStartTx(ctx, tx, chainID, true)
	if err != nil {
		return err
	}
	if exists {
		if stored != configuredStart {
			return fmt.Errorf("%w: stored=%d requested=%d", ErrIndexConfigurationMismatch, stored, configuredStart)
		}
		return nil
	}
	if err := dbgen.New(tx).StoreConfigureIndex(ctx, chainID, decimal(configuredStart)); err != nil {
		return fmt.Errorf("insert index configuration: %w", err)
	}
	if _, present, err := queryCanonicalTip(ctx, tx, chainID, false); err != nil {
		return err
	} else if present {
		return fmt.Errorf("%w: configure the index before publishing blocks", ErrConflict)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit index configuration: %w", err)
	}
	return nil
}

func (r *PostgresRepository) Coverage(ctx context.Context, chainID string) (CoreCoverage, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return CoreCoverage{}, false, err
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return CoreCoverage{}, false, fmt.Errorf("begin coverage read: %w", err)
	}
	defer func() { dbaccess.Rollback(ctx, tx) }()
	coverage, exists, err := queryCoverageTx(ctx, tx, chainID)
	if err != nil {
		return CoreCoverage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CoreCoverage{}, false, fmt.Errorf("commit coverage read: %w", err)
	}
	return coverage, exists, nil
}

func (r *PostgresRepository) CommitCanonicalSegment(ctx context.Context, chainID string, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	return r.commitSegment(ctx, chainID, bundles, nil, nil)
}

func (r *PostgresRepository) AppendAfter(ctx context.Context, chainID string, tip Anchor, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	return r.commitSegment(ctx, chainID, bundles, &tip, nil)
}

func (r *PostgresRepository) CommitBackfillSegment(ctx context.Context, lease BackfillLease, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	if err := validateBackfillLease(lease); err != nil {
		return CoreCoverage{}, err
	}
	return r.commitSegment(ctx, lease.ChainID, bundles, nil, &lease)
}

func (r *PostgresRepository) commitSegment(ctx context.Context, chainID string, bundles []chainbundle.Bundle, tip *Anchor, lease *BackfillLease) (CoreCoverage, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return CoreCoverage{}, err
	}
	segment, err := r.prepare(ctx, chainID, bundles)
	if err != nil {
		return CoreCoverage{}, err
	}
	return r.attach(ctx, chainID, segment, tip, lease)
}

func (r *PostgresRepository) attach(ctx context.Context, chainID string, segment preparedRange, tip *Anchor, lease *BackfillLease) (CoreCoverage, error) {
	references := segment.refs
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: chainWriteIsolation})
	if err != nil {
		return CoreCoverage{}, fmt.Errorf("begin canonical segment commit: %w", err)
	}
	defer func() { dbaccess.Rollback(ctx, tx) }()
	if err := lockChain(ctx, tx, chainID); err != nil {
		return CoreCoverage{}, err
	}
	if lease != nil {
		if err := r.checkTerm(ctx, tx, chainID); err != nil {
			return CoreCoverage{}, err
		}
		if _, err := dbgen.New(tx).StoreBackfillAnchor(ctx, chainID, lease.Token, r.writer.term); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return CoreCoverage{}, ErrLeaseLost
			}
			return CoreCoverage{}, err
		}
	}
	if err := segment.check(ctx, tx, chainID); err != nil {
		return CoreCoverage{}, err
	}
	configuredStart, configured, err := queryConfiguredStartTx(ctx, tx, chainID, true)
	if err != nil {
		return CoreCoverage{}, err
	}
	if !configured {
		return CoreCoverage{}, ErrIndexNotConfigured
	}
	first, last := references[0], references[len(references)-1]
	if first.Number < configuredStart {
		return CoreCoverage{}, fmt.Errorf("%w: segment starts before configured height %d", ErrConflict, configuredStart)
	}
	from, to := first.Number, last.Number
	if from > 0 {
		from--
	}
	if to < math.MaxUint64 {
		to++
	}
	rows, err := dbgen.New(tx).StoreLockCanonicalSegment(ctx, chainID, decimal(from), decimal(to))
	if err != nil {
		return CoreCoverage{}, fmt.Errorf("lock canonical segment: %w", err)
	}
	existing := make(map[uint64]BlockRef, len(rows))
	for _, row := range rows {
		reference, _, decodeErr := decodeBlockRef(dbgen.StoreCanonicalTipRow(row), nil, "decode canonical segment")
		if decodeErr != nil {
			return CoreCoverage{}, decodeErr
		}
		existing[reference.Number] = reference
	}
	newCanonical := make([]bool, len(references))
	for index, reference := range references {
		stored, exists := existing[reference.Number]
		if exists && (stored.Hash != reference.Hash || stored.ParentHash != reference.ParentHash) {
			return CoreCoverage{}, fmt.Errorf("%w: height %d already maps to another canonical identity", ErrConflict, reference.Number)
		}
		newCanonical[index] = !exists
	}
	if first.Number > 0 {
		if lower, exists := existing[first.Number-1]; exists && first.ParentHash != lower.Hash {
			return CoreCoverage{}, fmt.Errorf("%w: segment parent does not match lower canonical boundary", ErrConflict)
		}
	}
	if last.Number < math.MaxUint64 {
		if upper, exists := existing[last.Number+1]; exists && upper.ParentHash != last.Hash {
			return CoreCoverage{}, fmt.Errorf("%w: upper canonical boundary does not descend from segment", ErrConflict)
		}
	}

	window, err := queryWindowTx(ctx, tx, chainID)
	if err != nil {
		return CoreCoverage{}, err
	}
	if tip != nil {
		if window == nil || window.End != tip.Number || first.Number <= tip.Number {
			return CoreCoverage{}, ErrConflict
		}
		if err := checkAnchor(ctx, tx, chainID, window.End, tip); err != nil {
			return CoreCoverage{}, err
		}
	}
	next, err := extendWindow(window, BlockRange{Start: first.Number, End: last.Number}, lease)
	if err != nil {
		return CoreCoverage{}, err
	}
	newRevisions := make([]int64, 0, len(references))
	newReferences := make([]BlockRef, 0, len(references))
	outboxMessages := make([]coreOutboxMessage, 0, len(references))
	for index, reference := range references {
		if !newCanonical[index] {
			continue
		}
		newReferences = append(newReferences, reference)
		newRevisions = append(newRevisions, segment.revisions[index])
		outboxMessages = append(outboxMessages, coreOutboxMessage{
			Topic: "core.block.canonical", Reference: reference,
		})
	}
	if len(newReferences) == 0 {
		coverage, _, err := queryCoverageTx(ctx, tx, chainID)
		return coverage, err
	}
	change, err := r.newView(ctx, tx, chainID)
	if err != nil {
		return CoreCoverage{}, err
	}
	if err := insertCanonicalBlocksTx(ctx, tx, chainID, newReferences, newRevisions, change.Seq); err != nil {
		return CoreCoverage{}, err
	}
	if err := insertCoreOutboxBatchTx(ctx, tx, chainID, outboxMessages); err != nil {
		return CoreCoverage{}, err
	}
	if err := dbgen.New(tx).StoreSetChainWindow(ctx, chainID, decimal(next.Start), decimal(next.End)); err != nil {
		return CoreCoverage{}, err
	}
	coverage, exists, err := queryCoverageTx(ctx, tx, chainID)
	if err != nil {
		return CoreCoverage{}, err
	}
	if !exists {
		return CoreCoverage{}, ErrIndexNotConfigured
	}
	if window == nil || next.End > window.End {
		if err := insertRuntimeHeadEventTx(ctx, tx, chainID, last); err != nil {
			return CoreCoverage{}, err
		}
	}
	if coverage.FromStart() {
		checkpoint := NewCoreCheckpoint(*coverage.Highest)
		if err := checkCheckpointTx(ctx, tx, chainID, checkpoint, false); err != nil {
			return CoreCoverage{}, err
		}
		if err := upsertCheckpointTx(ctx, tx, chainID, checkpoint); err != nil {
			return CoreCoverage{}, err
		}
	}
	if lease != nil {
		if next.Start == lease.Range.Start {
			err = releaseBackfill(ctx, dbgen.New(tx), *lease)
		} else {
			err = lockBackfillOwner(ctx, tx, *lease)
		}
		if err != nil {
			return CoreCoverage{}, err
		}
	}
	kind := "append"
	if window == nil {
		kind = "start"
	} else if lease != nil {
		kind = "prepend"
	}
	if err := change.commit(ctx, tx, chainID, kind, nil); err != nil {
		return CoreCoverage{}, fmt.Errorf("commit canonical segment: %w", err)
	}
	return coverage, nil
}

func (r *PostgresRepository) ClaimBackfillRange(
	ctx context.Context,
	chainID string,
	target BlockRange,
	owner string,
	now time.Time,
	ttl time.Duration,
) (BackfillLease, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return BackfillLease{}, false, err
	}
	if err := validateBackfillClaim(target, owner, now, ttl); err != nil {
		return BackfillLease{}, false, err
	}
	now = now.UTC()
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: chainWriteIsolation})
	if err != nil {
		return BackfillLease{}, false, fmt.Errorf("begin backfill range claim: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := lockChain(ctx, tx, chainID); err != nil {
		return BackfillLease{}, false, err
	}
	configuredStart, configured, err := queryConfiguredStartTx(ctx, tx, chainID, true)
	if err != nil {
		return BackfillLease{}, false, err
	}
	if !configured {
		return BackfillLease{}, false, ErrIndexNotConfigured
	}
	if target.Start < configuredStart {
		return BackfillLease{}, false, fmt.Errorf("%w: backfill range starts before configured height %d", ErrConflict, configuredStart)
	}
	window, err := queryWindowTx(ctx, tx, chainID)
	if err != nil {
		return BackfillLease{}, false, err
	}
	if !canPrepend(window, target) {
		return BackfillLease{}, false, nil
	}
	if err := r.checkTerm(ctx, tx, chainID); err != nil {
		return BackfillLease{}, false, err
	}
	lease := newBackfillLease(chainID, target, owner, now, ttl)
	expires, err := dbgen.New(tx).StoreClaimBackfill(ctx, dbgen.StoreClaimBackfillParams{WriterTerm: r.writer.term,
		ChainID: chainID, FirstHeight: decimal(target.Start), LastHeight: decimal(target.End),
		Owner: lease.Owner, LeaseToken: lease.Token, TtlUs: ttl.Microseconds(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BackfillLease{}, false, nil
	}
	if err != nil {
		return BackfillLease{}, false, fmt.Errorf("claim adjacent history: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return BackfillLease{}, false, fmt.Errorf("commit backfill claim: %w", err)
	}
	lease.ExpiresAt = expires.Time.UTC()
	return lease, true, nil
}

func (r *PostgresRepository) RenewBackfillRange(ctx context.Context, lease BackfillLease, now time.Time, ttl time.Duration) (BackfillLease, error) {
	if err := validateBackfillLease(lease); err != nil {
		return BackfillLease{}, err
	}
	if err := validateBackfillClaim(lease.Range, lease.Owner, now, ttl); err != nil {
		return BackfillLease{}, err
	}
	expires, err := dbgen.New(r.db).StoreRenewBackfill(ctx, dbgen.StoreRenewBackfillParams{
		ChainID: lease.ChainID, Owner: lease.Owner, LeaseToken: lease.Token, TtlUs: ttl.Microseconds(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BackfillLease{}, ErrLeaseLost
	}
	if err != nil {
		return BackfillLease{}, fmt.Errorf("renew backfill lease: %w", err)
	}
	lease.ExpiresAt = expires.Time.UTC()
	return lease, nil
}

func (r *PostgresRepository) ReleaseBackfillRange(ctx context.Context, lease BackfillLease) error {
	if err := validateBackfillLease(lease); err != nil {
		return err
	}
	return releaseBackfill(ctx, dbgen.New(r.db), lease)
}

// The final left expansion consumes the lease within the publication transaction.
func releaseBackfill(ctx context.Context, q *dbgen.Queries, lease BackfillLease) error {
	rows, err := q.StoreReleaseBackfill(ctx, dbgen.StoreReleaseBackfillParams{
		ChainID: lease.ChainID, FirstHeight: decimal(lease.Range.Start), LastHeight: decimal(lease.Range.End),
		Owner: lease.Owner, LeaseToken: lease.Token,
	})
	if err != nil {
		return fmt.Errorf("release backfill lease: %w", err)
	}
	if rows == 0 {
		return ErrLeaseLost
	}
	return nil
}

func queryConfiguredStartTx(
	ctx context.Context,
	tx pgx.Tx,
	chainID string,
	forUpdate bool,
) (uint64, bool, error) {
	queries := dbgen.New(tx)
	var value string
	var err error
	if forUpdate {
		value, err = queries.StoreLockConfiguredStart(ctx, chainID)
	} else {
		value, err = queries.StoreConfiguredStart(ctx, chainID)
	}

	if err == pgx.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("query index configuration: %w", err)
	}
	configuredStart, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("decode configured index start: %w", err)
	}
	return configuredStart, true, nil
}

func lockBackfillOwner(ctx context.Context, tx pgx.Tx, lease BackfillLease) error {
	_, err := dbgen.New(tx).StoreLockBackfillOwner(ctx, dbgen.StoreLockBackfillOwnerParams{
		ChainID: lease.ChainID, FirstHeight: decimal(lease.Range.Start), LastHeight: decimal(lease.Range.End),
		Owner: lease.Owner, LeaseToken: lease.Token,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return fmt.Errorf("lock backfill owner: %w", err)
	}
	return nil
}

func queryWindowTx(ctx context.Context, tx pgx.Tx, chainID string) (*BlockRange, error) {
	row, err := dbgen.New(tx).StoreChainWindow(ctx, chainID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read chain window: %w", err)
	}
	start, err := strconv.ParseUint(row.FirstHeight, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("decode first height: %w", err)
	}
	end, err := strconv.ParseUint(row.LastHeight, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("decode last height: %w", err)
	}
	return &BlockRange{Start: start, End: end}, nil
}

func queryCoverageTx(ctx context.Context, tx pgx.Tx, chainID string) (CoreCoverage, bool, error) {
	start, exists, err := queryConfiguredStartTx(ctx, tx, chainID, false)
	if err != nil || !exists {
		return CoreCoverage{}, false, err
	}
	window, err := queryWindowTx(ctx, tx, chainID)
	if err != nil {
		return CoreCoverage{}, false, err
	}
	c, err := readEdges(start, window, func(height uint64) (BlockRef, bool, error) {
		return queryCanonicalBlock(ctx, tx, chainID, height, false)
	})
	return c, err == nil, err
}
