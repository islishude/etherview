package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func (catalog *Postgres) TokenHolders(
	ctx context.Context,
	request TokenHolderRequest,
) (TokenHolderPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return TokenHolderPage{}, err
	}
	tokenAddress, checksummedToken, err := checksumInputAddress(request.TokenAddress)
	if err != nil {
		return TokenHolderPage{}, err
	}
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return TokenHolderPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return TokenHolderPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	summary, afterAddress, err := holderPageSummary(ctx, tx, request, tokenAddress, checksummedToken)
	if err != nil {
		return TokenHolderPage{}, err
	}
	rows, err := dbgen.New(tx).CatalogHolderPage(ctx, summary.ReleaseID, afterAddress, int64(limit+1))
	if err != nil {
		return TokenHolderPage{}, fmt.Errorf("query token holder page: %w", err)
	}

	items := make([]TokenHolder, 0, limit+1)
	for _, storedRow := range rows {
		holder, balance := storedRow.HolderAddress, storedRow.Balance
		blockNumber, observedHash, confidence := summary.ObservedBlockNumber, summary.ObservedBlockHash, NFTStateConfidenceRPCExact
		checksummedHolder, checksumErr := checksumAddressBytes(holder)
		if checksumErr != nil || !decimal.ValidUint256(balance) || balance == "0" {
			return TokenHolderPage{}, ErrCorruptData
		}
		items = append(items, TokenHolder{
			ChainID: request.ChainID, TokenAddress: checksummedToken,
			HolderAddress: checksummedHolder, Balance: balance, Confidence: confidence,
			ObservedBlockNumber: blockNumber, ObservedBlockHash: observedHash,
		})
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		boundary, _, decodeErr := checksumInputAddress(items[len(items)-1].HolderAddress)
		if decodeErr != nil {
			return TokenHolderPage{}, ErrCorruptData
		}
		next, err = encodeCursor(tokenHolderCursor{
			Version: cursorVersion, ChainID: request.ChainID,
			TokenAddress:   "0x" + hex.EncodeToString(tokenAddress),
			SnapshotNumber: summary.Snapshot.BlockNumber, SnapshotHash: summary.Snapshot.BlockHash,
			ReleaseID: summary.ReleaseID, AfterAddress: "0x" + hex.EncodeToString(boundary),
		})
		if err != nil {
			return TokenHolderPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return TokenHolderPage{}, err
	}
	return TokenHolderPage{Items: items, NextCursor: next, Summary: summary}, nil
}

func (catalog *Postgres) TokenHolderCount(
	ctx context.Context,
	chainID string,
	tokenAddressText string,
	releaseID int64,
) (TokenHolderSummary, error) {
	if err := validateChainID(chainID); err != nil {
		return TokenHolderSummary{}, err
	}
	tokenAddress, checksummedToken, err := checksumInputAddress(tokenAddressText)
	if err != nil {
		return TokenHolderSummary{}, err
	}
	// One statement selects both the immutable identity and its summary.
	return holderSummary(ctx, dbgen.New(catalog.options.PositionDB), chainID, tokenAddress, checksummedToken, releaseID)
}

func holderSummary(ctx context.Context, q *dbgen.Queries, chainID string, address []byte, token string, releaseID int64) (TokenHolderSummary, error) {
	var chain pgtype.Numeric
	if err := chain.Scan(chainID); err != nil {
		return TokenHolderSummary{}, err
	}
	var row dbgen.CatalogHolderReadSnapshotRow
	var err error
	if releaseID == 0 {
		row, err = q.CatalogHolderReadSnapshot(ctx, chain, address)
	} else {
		selected, queryErr := q.CatalogHolderRelease(ctx, chain, address, releaseID)
		if errors.Is(queryErr, pgx.ErrNoRows) {
			return TokenHolderSummary{}, ErrInvalidCursor
		}
		row, err = dbgen.CatalogHolderReadSnapshotRow(selected), queryErr
	}
	snapshot, err := completedSnapshot(chainID, row.Number, row.BlockHash, StageHolder, err)
	if err != nil {
		return TokenHolderSummary{}, err
	}
	if !decimal.ValidUint256(row.HolderCount) || !decimal.ValidUint256(row.TotalSupply) || row.TotalSupply != row.BalanceSum {
		return TokenHolderSummary{}, ErrCorruptData
	}
	return TokenHolderSummary{
		ChainID: chainID, TokenAddress: token, ReleaseID: row.ReleaseID, Snapshot: snapshot,
		HolderCount: row.HolderCount, TotalSupply: row.TotalSupply, ReconciledBalanceSum: row.BalanceSum,
		ObservedBlockNumber: row.Number, ObservedBlockHash: snapshot.BlockHash,
	}, nil
}

func holderPageSummary(ctx context.Context, tx pgx.Tx, request TokenHolderRequest, tokenAddress []byte, token string) (TokenHolderSummary, []byte, error) {
	q := dbgen.New(tx)
	if request.Cursor == "" {
		summary, err := holderSummary(ctx, q, request.ChainID, tokenAddress, token, request.ReleaseID)
		return summary, make([]byte, 20), err
	}
	var cursor tokenHolderCursor
	if err := decodeCursor(request.Cursor, &cursor); err != nil ||
		cursor.Version != cursorVersion || cursor.ChainID != request.ChainID ||
		cursor.TokenAddress != "0x"+hex.EncodeToString(tokenAddress) || cursor.ReleaseID < 1 ||
		(request.ReleaseID != 0 && request.ReleaseID != cursor.ReleaseID) {
		return TokenHolderSummary{}, nil, ErrInvalidCursor
	}
	after, err := decodeFixedHex(cursor.AfterAddress, 20)
	if err != nil || cursor.AfterAddress != "0x"+hex.EncodeToString(after) {
		return TokenHolderSummary{}, nil, ErrInvalidCursor
	}
	summary, err := holderSummary(ctx, q, request.ChainID, tokenAddress, token, cursor.ReleaseID)
	if err != nil {
		return TokenHolderSummary{}, nil, err
	}
	if summary.Snapshot.BlockNumber != cursor.SnapshotNumber || summary.Snapshot.BlockHash != cursor.SnapshotHash {
		return TokenHolderSummary{}, nil, ErrInvalidCursor
	}
	return summary, after, nil
}
