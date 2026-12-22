package query

import (
	"context"
	"errors"
	"fmt"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/islishude/etherview/internal/api/gen"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/publicquery"
)

const homeSnapshotLimit = 6

var _ publicquery.HomeSnapshotReader = (*PostgresReader)(nil)

func (r *PostgresReader) HomeSnapshot(ctx context.Context) (publicquery.HomeSnapshotState, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return publicquery.HomeSnapshotState{}, fmt.Errorf("begin home snapshot: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)

	eventID, err := r.homeEventID(ctx, tx)
	if err != nil {
		return publicquery.HomeSnapshotState{}, err
	}
	status, err := r.status(ctx, tx, r.transactionRuntimeStatus(tx), nil)
	if err != nil {
		return publicquery.HomeSnapshotState{}, fmt.Errorf("read home status: %w", err)
	}
	blocks, transactions, err := r.homeActivity(ctx, tx)
	if err != nil {
		return publicquery.HomeSnapshotState{}, err
	}
	if err := r.consensusSlots(ctx, tx, blocks); err != nil {
		return publicquery.HomeSnapshotState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return publicquery.HomeSnapshotState{}, fmt.Errorf("commit home snapshot: %w", err)
	}
	return publicquery.HomeSnapshotState{
		EventID: eventID, Status: status,
		Blocks: blocks, Transactions: transactions,
	}, nil
}

func (r *PostgresReader) homeEventID(ctx context.Context, tx pgx.Tx) (uint64, error) {
	id, err := dbgen.New(tx).GetHomeRuntimeEventID(ctx, r.chainNumeric)
	if err != nil {
		return 0, fmt.Errorf("query home runtime event identity: %w", err)
	}
	if id < 0 {
		return 0, errors.New("home runtime event identity is invalid")
	}
	return uint64(id), nil
}

func (r *PostgresReader) transactionRuntimeStatus(tx pgx.Tx) RuntimeStatusFunc {
	return func(ctx context.Context) (RuntimeStatus, bool, error) {
		row, err := dbgen.New(tx).GetHomeRuntimeStatus(ctx, r.chainNumeric)
		if errors.Is(err, pgx.ErrNoRows) {
			return RuntimeStatus{}, false, nil
		}
		if err != nil {
			return RuntimeStatus{}, false, fmt.Errorf("query home runtime status: %w", err)
		}
		status := RuntimeStatus{BackfillComplete: row.BackfillComplete, Ready: row.Ready, ObservedAt: &row.LastPollAt.Time}
		status.Latest, status.LatestKnown, err = nullableRuntimeQuantity(row.LatestNumber)
		if err != nil {
			return RuntimeStatus{}, false, fmt.Errorf("decode home latest block: %w", err)
		}
		status.Indexed, status.IndexedKnown, err = nullableRuntimeQuantity(row.IndexedNumber)
		if err != nil {
			return RuntimeStatus{}, false, fmt.Errorf("decode home indexed block: %w", err)
		}
		status.HighestCovered, status.HighestCoveredKnown, err = nullableRuntimeQuantity(row.HighestCoveredNumber)
		if err != nil {
			return RuntimeStatus{}, false, fmt.Errorf("decode home highest covered block: %w", err)
		}
		return status, true, nil
	}
}

func nullableRuntimeQuantity(value pgtype.Numeric) (uint64, bool, error) {
	if !value.Valid {
		return 0, false, nil
	}
	number, err := storedHeight(value)
	return number, err == nil, err
}

func (r *PostgresReader) homeActivity(
	ctx context.Context,
	tx pgx.Tx,
) ([]gen.Block, []gen.Transaction, error) {
	queries := dbgen.New(tx)
	tip, err := queries.GetCurrentQueryTip(ctx, r.chainNumeric)
	if errors.Is(err, pgx.ErrNoRows) {
		return []gen.Block{}, []gen.Transaction{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("query home canonical tip: %w", err)
	}
	tipNumber, err := parseDecimalUint64(tip.CanonicalNumber)
	if err != nil {
		return nil, nil, fmt.Errorf("decode home canonical tip: %w", err)
	}
	if _, err := decodeHashBytes(tip.BlockHash); err != nil {
		return nil, nil, fmt.Errorf("decode home canonical tip: %w", err)
	}

	height := dbaccess.NumericFromUint64(tipNumber)
	blockRows, err := queries.QueryListBlocksFirst(ctx, r.chainNumeric, height, homeSnapshotLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("query home blocks: %w", err)
	}
	blocks := make([]gen.Block, 0, homeSnapshotLimit)
	for _, storedRow := range blockRows {
		record, scanErr := r.decodeBlock(dbgen.QueryListBlocksFirstRow(storedRow), true)
		if scanErr != nil {

			return nil, nil, scanErr
		}
		blocks = append(blocks, record.Model)
	}

	transactionRows, err := queries.QueryListTransactionsFirst(ctx, r.chainNumeric, height, homeSnapshotLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("query home transactions: %w", err)
	}

	transactions := make([]gen.Transaction, 0, homeSnapshotLimit)
	for _, storedRow := range transactionRows {
		record, scanErr := r.decodeTransaction(dbgen.ListBlockTransactionsRow(storedRow), tipNumber)
		if scanErr != nil {
			return nil, nil, scanErr
		}
		if !record.Model.Canonical {
			return nil, nil, errors.New("home transaction query returned an orphan inclusion")
		}
		transactions = append(transactions, record.Model)
	}

	return blocks, transactions, nil
}
