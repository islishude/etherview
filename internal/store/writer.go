package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
)

var ErrWriterLost = errors.New("chain writer term is no longer current")

type writerTerm struct {
	owner string
	term  int64
}

func (r *PostgresRepository) WriterIdentity() (string, int64) {
	return r.writer.owner, r.writer.term
}

func (r *PostgresRepository) HaltWriter(ctx context.Context, chainID, code string) error {
	n, err := dbgen.New(r.db).StoreHaltWriter(ctx, dbgen.StoreHaltWriterParams{ChainID: chainID, Owner: r.writer.owner, Term: r.writer.term, Code: code})
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrWriterLost
	}
	return nil
}

// WithChainWriter binds both synchronization lanes to the same non-transferable
// term. No pooled connection is held across the callback. The database clock
// decides ownership, including when the heartbeat is stalled or interrupted.
func (r *PostgresRepository) WithChainWriter(ctx context.Context, chainID string, ttl time.Duration, work func(context.Context, Repository) error) (bool, error) {
	if ttl.Microseconds() <= 0 {
		return false, errors.New("chain writer lease must be positive")
	}
	q := dbgen.New(r.db)
	owner := uuid.NewString()
	term, err := q.StoreAcquireWriter(ctx, chainID, owner, ttl.Microseconds())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("acquire chain writer: %w", err)
	}
	scoped := *r
	scoped.writer = writerTerm{owner, term}
	run, cancel := context.WithCancelCause(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(ttl / 3)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				n, renewErr := q.StoreRenewWriter(run, dbgen.StoreRenewWriterParams{ChainID: chainID, Owner: owner, Term: term, TtlUs: ttl.Microseconds()})
				if renewErr != nil || n != 1 {
					cancel(errors.Join(ErrWriterLost, renewErr))
					return
				}
			}
		}
	}()
	defer cancel(nil)
	err = work(run, &scoped)
	cancel(nil)
	<-stopped
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	n, releaseErr := q.StoreReleaseWriter(cleanup, chainID, owner, term)
	if errors.Is(context.Cause(run), ErrWriterLost) || n != 1 || releaseErr != nil {
		return true, errors.Join(ErrWriterLost, err, releaseErr)
	}
	return true, err
}

func (r *PostgresRepository) checkTerm(ctx context.Context, tx pgx.Tx, chainID string) error {
	if r.writer.term == 0 {
		return nil
	}
	_, err := dbgen.New(tx).StoreWriterCurrent(ctx, chainID, r.writer.owner, r.writer.term)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWriterLost
	}
	return err
}

type viewChange struct {
	dbgen.StoreNewViewRow
	writerTerm
	standalone     bool
	backfill       *BackfillLease
	releaseHistory bool
}

// Call only under lockChain. A synchronous standalone mutation can acquire
// a transaction-scoped term only while no service owns the chain. A scoped
// repository never reacquires a term, including after its callback returns.
func (r *PostgresRepository) newView(ctx context.Context, tx pgx.Tx, chainID string) (viewChange, error) {
	q := dbgen.New(tx)
	change := viewChange{writerTerm: r.writer, standalone: r.writer.term == 0}
	var err error
	if change.standalone {
		change.owner = uuid.NewString()
		change.term, err = q.StoreAcquireWriter(ctx, chainID, change.owner, time.Minute.Microseconds())
	} else {
		err = r.checkTerm(ctx, tx, chainID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return viewChange{}, ErrWriterLost
	}
	if err != nil {
		return viewChange{}, err
	}
	change.StoreNewViewRow, err = q.StoreNewView(ctx, chainID)
	return change, err
}

// The final guarded operation keeps the term locked through COMMIT. Every
// prior effect (including deferred projections and wakes) rolls back on loss.
func (v viewChange) commit(ctx context.Context, tx pgx.Tx, chainID, kind string, ancestor []byte) error {
	q := dbgen.New(tx)
	n, err := q.StoreRecordChange(ctx, dbgen.StoreRecordChangeParams{
		ChainID: chainID, Seq: v.Seq, Term: v.term, Kind: kind, AncestorHash: ancestor,
		OldLow: v.OldLow, OldHigh: v.OldHigh, OldTip: v.OldTip,
	})
	if err != nil {
		return fmt.Errorf("record chain change: %w", err)
	}
	if n != 1 {
		return ErrConflict
	}
	if err := v.fence(ctx, q, chainID, v.standalone); err != nil {
		return err
	}
	// Both owners are locked. Check the history deadline after deferred
	// projections and the writer row lock, including the final chunk.
	if v.backfill != nil {
		if v.releaseHistory {
			err = releaseBackfill(ctx, q, *v.backfill)
		} else {
			err = lockBackfillOwner(ctx, tx, *v.backfill)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (w writerTerm) fence(ctx context.Context, q *dbgen.Queries, chainID string, release bool) error {
	// Run deferred projections before the final expiry check.
	if err := q.StoreFlushDeferred(ctx); err != nil {
		return err
	}
	if release {
		n, err := q.StoreReleaseWriter(ctx, chainID, w.owner, w.term)
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrWriterLost
		}
		return nil
	}
	halted, err := q.StoreFenceWriter(ctx, chainID, w.owner, w.term)
	if halted || errors.Is(err, pgx.ErrNoRows) {
		return ErrWriterLost
	}
	return err
}
