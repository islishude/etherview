package etherscan

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	dbaccess "github.com/islishude/etherview/internal/db"

	dbgen "github.com/islishude/etherview/internal/db/gen"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

// ErrCoreUnavailable means the requested canonical block interval has not
// been durably covered by core ingestion. Compatibility callers must not turn
// that incomplete history into either a partial result or a no-records result.
var ErrCoreUnavailable = errors.New("canonical core coverage unavailable")

func (b *PostgresBackend) beginCanonicalSnapshot(ctx context.Context) (pgx.Tx, error) {
	tx, err := b.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin canonical read snapshot: %w", err)
	}
	return tx, nil
}

// requireCanonicalCoreRange proves that one normalized durable coverage range
// contains the complete inclusive request after its upper bound is clamped to
// the canonical tip. An explicit request wholly above the tip has no existing
// blocks and returns ErrNotFound; every other missing proof is unavailable.
func (b *PostgresBackend) requireCanonicalCoreRange(
	ctx context.Context,
	queryer enrichmentQueryer,
	start string,
	end *string,
) (string, error) {
	startNumber, err := storedUint256(start, "core range start")
	if err != nil {
		return "", err
	}
	var upper pgtype.Numeric
	if end != nil {
		endNumber, err := storedUint256(*end, "core range end")
		if err != nil {
			return "", err
		}
		if endNumber.Cmp(startNumber) < 0 {
			return "", errors.New("canonical core range end precedes its start")
		}
		upper = pgtype.Numeric{Int: endNumber, Valid: true}
	}

	lower := pgtype.Numeric{Int: startNumber, Valid: true}
	row, err := dbgen.New(queryer).EtherscanCanonicalCoreRange(ctx, dbaccess.NumericFromUint64(b.chainID), lower, upper)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrCoreUnavailable
	}
	if err != nil {
		return "", fmt.Errorf("check canonical core range: %w", err)
	}
	tip := row.RequestedNumber
	tipNumber, err := storedUint256(tip, "canonical tip")
	if err != nil {
		return "", err
	}
	if startNumber.Cmp(tipNumber) > 0 {
		return tip, ErrNotFound
	}
	requestedEnd := tipNumber
	if upper.Valid && upper.Int.Cmp(tipNumber) < 0 {
		requestedEnd = upper.Int
	}
	if !row.ConfiguredStart.Valid || !row.RangeStart.Valid || !row.RangeEnd.Valid {
		return "", ErrCoreUnavailable
	}
	configured, err := storedCoverageHeight(row.ConfiguredStart, "configured index start")
	if err != nil {
		return "", err
	}
	rangeStart, err := storedCoverageHeight(row.RangeStart, "core coverage start")
	if err != nil {
		return "", err
	}
	rangeEnd, err := storedCoverageHeight(row.RangeEnd, "core coverage end")
	if err != nil {
		return "", err
	}
	if configured.Cmp(tipNumber) > 0 || rangeStart.Cmp(configured) < 0 ||
		rangeEnd.Cmp(rangeStart) < 0 || rangeEnd.Cmp(tipNumber) > 0 {
		return "", errors.New("stored canonical core coverage is inconsistent")
	}
	if rangeStart.Cmp(startNumber) > 0 || rangeEnd.Cmp(requestedEnd) < 0 {
		return "", ErrCoreUnavailable
	}
	return tip, nil
}

func storedCoverageHeight(value pgtype.Numeric, name string) (*big.Int, error) {
	text, err := dbaccess.NumericText(value)
	if err != nil {
		return nil, fmt.Errorf("check canonical core range: %w", err)
	}
	return storedUint256(text.String, name)
}
