package state

import (
	"context"
	"errors"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/jackc/pgx/v5"
)

// BalanceHistory uses the PostgreSQL writer for a single read-only snapshot.
// A proof miss has no RPC, cache write or acquisition path.
type BalanceHistory struct {
	DB      dbaccess.Database
	ChainID uint64
}

func (h BalanceHistory) HistoricalBalance(ctx context.Context, request publicquery.HistoricalBalanceRequest) (gen.HistoricalBalance, error) {
	tx, err := h.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return gen.HistoricalBalance{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	q := dbgen.New(tx)
	chain := dbaccess.NumericFromUint64(h.ChainID)
	number := request.BlockNumber
	var hash []byte
	if request.Marker != "" {
		marker, readErr := q.NativeBalanceCanonicalMarker(ctx, request.Marker, chain)
		if errors.Is(readErr, pgx.ErrNoRows) {
			return gen.HistoricalBalance{}, publicquery.ErrNotReady
		}
		if readErr != nil {
			return gen.HistoricalBalance{}, readErr
		}
		number, err = decimal.ParseUint64(marker.Height)
		hash = marker.BlockHash
	} else if request.BlockHash == nil {
		hash, err = q.NativeBalanceCanonicalNumber(ctx, chain, dbaccess.NumericFromUint64(number))
	} else {
		hash = request.BlockHash[:]
		var height string
		height, err = q.NativeBalanceCanonicalHash(ctx, chain, hash)
		if err == nil {
			number, err = decimal.ParseUint64(height)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		complete, readErr := q.CoreHistoryComplete(ctx, chain)
		if readErr != nil {
			return gen.HistoricalBalance{}, readErr
		}
		if !complete {
			return gen.HistoricalBalance{}, publicquery.ErrNotReady
		}
		return gen.HistoricalBalance{}, publicquery.ErrNotFound
	}
	if err != nil {
		return gen.HistoricalBalance{}, err
	}
	target := dbaccess.NumericFromUint64(number)
	rows, err := q.NativeBalanceRead(ctx, dbgen.NativeBalanceReadParams{
		ChainID: chain, BlockNumber: target, BlockHash: hash, Addresses: [][]byte{request.Address[:]},
	})
	if err != nil {
		return gen.HistoricalBalance{}, err
	}
	row := rows[0]
	if row.Balance == "" {
		// A missing baseline includes Genesis in the unresolved range.
		// Otherwise ask only about blocks strictly after the last proof.
		var start uint64
		if row.Baseline != "" {
			baseline, err := decimal.ParseUint64(row.Baseline)
			if err != nil {
				return gen.HistoricalBalance{}, err
			}
			start = baseline + 1
		}
		miss, err := q.NativeBalanceMiss(ctx, dbgen.NativeBalanceMissParams{
			ChainID: chain, StartNumber: dbaccess.NumericFromUint64(start), BlockNumber: target, Address: request.Address[:],
		})
		if err != nil {
			return gen.HistoricalBalance{}, err
		}
		switch {
		case miss.Disputed:
			return gen.HistoricalBalance{}, publicquery.NewCapabilityUnavailableError("native_balance", "failed", "balance_integrity_conflict")
		case miss.Pending:
			return gen.HistoricalBalance{}, publicquery.ErrNotReady
		case row.Baseline == "":
			return gen.HistoricalBalance{}, publicquery.NewCapabilityUnavailableError("native_balance", "unavailable", "balance_baseline_missing")
		default:
			return gen.HistoricalBalance{}, publicquery.NewCapabilityUnavailableError("native_balance", "unavailable", "balance_coverage_incomplete")
		}
	}
	if !decimal.ValidUint256(row.Balance) {
		return gen.HistoricalBalance{}, ErrNativeBalanceIntegrity
	}
	if err := tx.Commit(ctx); err != nil {
		return gen.HistoricalBalance{}, err
	}
	return gen.HistoricalBalance{
		ChainId: strconv.FormatUint(h.ChainID, 10), Address: request.Address.Hex(),
		BlockHash: common.BytesToHash(hash).Hex(), BlockNumber: strconv.FormatUint(number, 10),
		Balance: row.Balance,
	}, nil
}
