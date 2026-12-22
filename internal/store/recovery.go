package store

import (
	"context"
	"errors"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
)

var ErrDatasetInUse = errors.New("stop all serving roles before rotating the restored dataset")
var ErrDatasetMismatch = errors.New("expected a single restored chain with matching genesis and dataset ID")

// RotateRestoredDataset is an offline operator action. The supplied anchor
// must come from outside the backup. Preserve a later safe block if present.
func RotateRestoredDataset(ctx context.Context, db dbaccess.Database, expected ChainIdentity, anchor BlockRef) (string, error) {
	repo, err := NewPostgresRepository(db)
	if err != nil {
		return "", err
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: chainWriteIsolation})
	if err != nil {
		return "", err
	}
	defer dbaccess.Rollback(ctx, tx)
	q := dbgen.New(tx)
	locked, err := q.LockRestoredDataset(ctx)
	if err != nil {
		return "", err
	}
	if !locked {
		return "", ErrDatasetInUse
	}
	if err := lockChain(ctx, tx, expected.ChainID); err != nil {
		return "", err
	}
	id, err := q.RotateRestoredDataset(ctx, expected.ChainID, expected.GenesisHash.Bytes(), expected.DatasetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrDatasetMismatch
	}
	if err != nil {
		return "", err
	}
	previous, _, err := queryFinality(ctx, tx, expected.ChainID, true)
	if err != nil {
		return "", err
	}
	safe := previous.Safe
	if safe == nil || safe.Number < anchor.Number {
		safe = &anchor
	}
	if err := q.ExpireRestoredLeases(ctx); err != nil {
		return "", err
	}
	if err := repo.commitFinality(ctx, tx, expected.ChainID, Finality{Safe: safe, Finalized: &anchor}); err != nil {
		return "", err
	}
	return id, nil
}
