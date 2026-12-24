package query

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/browsing"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/stagecontract"
)

// Position lists keep the original lower edge across backfill. The Core
// revision also changes on an in-range repair or a new attachment of the
// same hash, which the tip and last-item hash checks cannot detect.
type positionRange struct {
	From     uint64 `json:"from"`
	Revision string `json:"revision"`
}

func (r *PostgresReader) pinPositionRange(
	ctx context.Context, tx pgx.Tx, window *positionRange,
	tip uint64, hash string, boundary uint64, continuation bool,
) (*browsing.Status, error) {
	var from string
	if continuation {
		if window.From > boundary || window.Revision == "" {
			return nil, ErrInvalidCursor
		}
		from = strconv.FormatUint(window.From, 10)
	}
	status, err := browsing.Read(ctx, tx, r.chainID, strconv.FormatUint(tip, 10), hash, stagecontract.ID{Name: "core", Version: 1}, from, "")
	if err != nil {
		return nil, err
	}
	if continuation {
		if status.State != "complete" || status.Revision != window.Revision {
			return nil, ErrInvalidCursor
		}
	} else {
		if status.State != "complete" || status.Revision == "0" {
			return nil, httpUnavailableNotReady()
		}
		window.From, err = parseDecimalUint64(status.FromBlock)
		if err != nil {
			return nil, fmt.Errorf("decode position range start: %w", err)
		}
		window.Revision = status.Revision
	}
	// The pinned interval must be fully published, even if it only covers
	// a suffix of the requested history. Backfill cannot expand a cursor.
	if window.From > r.startBlock {
		status.State = "partial"
	}
	return status, nil
}

type blockCursor struct {
	Range          positionRange `json:"range"`
	ChainID        string        `json:"chain_id"`
	SnapshotNumber uint64        `json:"snapshot_number"`
	SnapshotHash   string        `json:"snapshot_hash"`
	BeforeNumber   uint64        `json:"before_number"`
	BeforeHash     string        `json:"before_hash"`
}

func (r *PostgresReader) currentBlockCursor(ctx context.Context, tx pgx.Tx) (blockCursor, error) {
	tip, err := dbgen.New(tx).GetCurrentQueryTip(ctx, r.chainNumeric)
	if err != nil {
		if err == pgx.ErrNoRows {
			return blockCursor{}, httpUnavailableNotReady()
		}
		return blockCursor{}, fmt.Errorf("query canonical cursor snapshot: %w", err)
	}
	number, err := parseDecimalUint64(tip.CanonicalNumber)
	if err != nil {
		return blockCursor{}, fmt.Errorf("decode cursor snapshot number: %w", err)
	}
	hash, err := decodeHashBytes(tip.BlockHash)
	if err != nil {
		return blockCursor{}, err
	}
	return blockCursor{
		ChainID: r.chainID, SnapshotNumber: number, SnapshotHash: hash.String(),
		BeforeNumber: number, BeforeHash: hash.String(),
	}, nil
}

func (r *PostgresReader) validateBlockCursor(ctx context.Context, tx pgx.Tx, cursor blockCursor) error {
	if cursor.ChainID != r.chainID || cursor.BeforeNumber > cursor.SnapshotNumber {
		return fmt.Errorf("%w: cursor chain or ordering is invalid", ErrInvalidCursor)
	}
	snapshotHash, err := ethrpc.ParseHash(cursor.SnapshotHash)
	if err != nil {
		return fmt.Errorf("%w: invalid snapshot hash", ErrInvalidCursor)
	}
	beforeHash, err := ethrpc.ParseHash(cursor.BeforeHash)
	if err != nil {
		return fmt.Errorf("%w: invalid boundary hash", ErrInvalidCursor)
	}
	valid, err := dbgen.New(tx).ValidateBlockCursor(ctx, dbgen.ValidateBlockCursorParams{
		ChainID:        r.chainNumeric,
		SnapshotNumber: dbaccess.NumericFromUint64(cursor.SnapshotNumber), SnapshotHash: snapshotHash.Bytes(),
		BoundaryNumber: dbaccess.NumericFromUint64(cursor.BeforeNumber), BoundaryHash: beforeHash.Bytes(),
	})
	if err != nil {
		return fmt.Errorf("validate block cursor: %w", err)
	}
	if valid == nil {
		return errors.New("validate block cursor: invalid stored query value")
	}
	if !*valid {
		return fmt.Errorf("%w: canonical branch changed", ErrInvalidCursor)
	}
	return nil
}

func httpUnavailableNotReady() error {
	// Kept in this file to make the cursor path's empty-database behavior
	// explicit without treating an empty chain as a missing block.
	return fmt.Errorf("%w: canonical index is empty", publicquery.ErrNotReady)
}
