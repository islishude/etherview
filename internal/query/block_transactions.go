package query

import (
	"context"
	"errors"
	"fmt"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/publicquery"
)

type blockPageTarget struct {
	ChainID        string      `json:"chain_id"`
	BlockNumber    uint64      `json:"block_number"`
	BlockHash      common.Hash `json:"block_hash"`
	Attachment     int64       `json:"attachment"`
	BundleRevision int64       `json:"bundle_revision"`
	Canonical      bool        `json:"canonical"`
}

type blockTransactionCursor struct {
	blockPageTarget
	AfterIndex int64 `json:"after_index"`
}

// BlockTransactions lists the transactions attached to one exact block
// identity. A height is resolved through the current canonical mapping; a
// hash is resolved directly so retained orphan blocks remain inspectable.
func (r *PostgresReader) BlockTransactions(
	ctx context.Context,
	identifier string,
	encodedCursor string,
	limit int,
) ([]gen.Transaction, string, error) {
	if limit <= 0 || limit > 100 {
		return nil, "", fmt.Errorf("block transaction limit %d is outside 1..100", limit)
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", fmt.Errorf("begin stable block transaction query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)

	tip, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return nil, "", err
	}
	target, err := r.resolveBlockPageTarget(ctx, tx, identifier)
	if err != nil {
		if encodedCursor != "" && (errors.Is(err, publicquery.ErrNotFound) || errors.Is(err, publicquery.ErrNotReady)) {
			return nil, "", ErrInvalidCursor
		}
		return nil, "", err
	}

	cursor := blockTransactionCursor{AfterIndex: -1}
	if encodedCursor != "" {
		if publicquery.DecodeCursor(encodedCursor, &cursor) != nil || cursor.blockPageTarget != target || cursor.AfterIndex < 0 {
			return nil, "", ErrInvalidCursor
		}
	}

	rows, err := dbgen.New(tx).ListBlockTransactions(ctx, dbgen.ListBlockTransactionsParams{
		ChainID: r.chainNumeric, BlockNumber: dbaccess.NumericFromUint64(target.BlockNumber),
		BlockHash: target.BlockHash.Bytes(), TxIndex: cursor.AfterIndex, Limit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("query block transaction page: %w", err)
	}

	records := make([]transactionRecord, 0, limit+1)
	for _, storedRow := range rows {
		record, err := r.decodeTransaction(storedRow, tip.SnapshotNumber)
		if err != nil {
			return nil, "", err
		}
		records = append(records, record)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, "", fmt.Errorf("commit stable block transaction query: %w", err)
	}

	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	items := make([]gen.Transaction, len(records))
	for index := range records {
		items[index] = records[index].Model
	}
	if !hasMore {
		return items, "", nil
	}
	last := records[len(records)-1]
	next, err := publicquery.EncodeCursor(blockTransactionCursor{
		blockPageTarget: target, AfterIndex: int64(last.Index),
	})
	if err != nil {
		return nil, "", fmt.Errorf("encode block transaction cursor: %w", err)
	}
	return items, next, nil
}

func (r *PostgresReader) resolveBlockPageTarget(ctx context.Context, tx pgx.Tx, identifier string) (blockPageTarget, error) {
	hash, byHash, err := parseHashIdentifier(identifier)
	if err != nil {
		return blockPageTarget{}, err
	}
	q := dbgen.New(tx)
	var row dbgen.GetBlockTransactionTargetByHashRow
	if byHash {
		row, err = q.GetBlockTransactionTargetByHash(ctx, r.chainNumeric, hash.Bytes())
	} else {
		number, parseErr := parseBlockNumber(identifier)
		if parseErr != nil {
			return blockPageTarget{}, parseErr
		}
		var canonical dbgen.GetBlockTransactionTargetByNumberRow
		canonical, err = q.GetBlockTransactionTargetByNumber(ctx, r.chainNumeric, dbaccess.NumericFromUint64(number))
		row = dbgen.GetBlockTransactionTargetByHashRow(canonical)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return blockPageTarget{}, r.coreMiss(ctx, q)
	}
	if err != nil {
		return blockPageTarget{}, fmt.Errorf("query block page target: %w", err)
	}
	number, err := parseDecimalUint64(row.BlockNumber)
	if err != nil {
		return blockPageTarget{}, fmt.Errorf("decode block page number: %w", err)
	}
	resolved, err := decodeHashBytes(row.BlockHash)
	if err != nil {
		return blockPageTarget{}, err
	}
	return blockPageTarget{
		ChainID: r.chainID, BlockNumber: number, BlockHash: resolved,
		Attachment: row.Attachment, BundleRevision: row.BundleRevision, Canonical: row.Canonical,
	}, nil
}
