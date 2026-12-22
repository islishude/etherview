package catalog

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
)

var (
	ErrEstimateUnavailable = errors.New("block time estimate unavailable")
	ErrBlockAlreadyPassed  = errors.New("block number already passed")
)

// BlockReader serves block queries against one chain.
type BlockReader struct {
	DB      dbaccess.Database
	ChainID uint64
}

type TimedBlock struct {
	Number, Hash, Timestamp string
}

type BlockCountdown struct {
	Anchor, Tip                               TimedBlock
	SampleCount                               int
	Target, RemainingBlocks, EstimatedSeconds string
}

func (b BlockReader) requireFullCore(ctx context.Context, q *dbgen.Queries) error {
	complete, err := q.HasCompleteCoreHistory(ctx, dbaccess.NumericFromUint64(b.ChainID))
	if err != nil {
		return fmt.Errorf("read canonical coverage: %w", err)
	}
	if !complete {
		return ErrUnavailable
	}
	return nil
}

func (b BlockReader) ByTime(ctx context.Context, timestamp *big.Int, closest string) (TimedBlock, error) {
	var block TimedBlock
	chain := strconv.FormatUint(b.ChainID, 10)
	err := dbaccess.WithTransactionOptions(ctx, b.DB, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(q *dbgen.Queries) error {
		// A global nearest match (including absence) requires genesis through
		// the tip. Read that proof in exactly the same snapshot as the match.
		if err := b.requireFullCore(ctx, q); err != nil {
			return err
		}
		var err error
		var row dbgen.BlockByTimeBeforeRow
		switch closest {
		case "before":
			row, err = q.BlockByTimeBefore(ctx, chain, timestamp.String())
		case "after":
			var after dbgen.BlockByTimeAfterRow
			after, err = q.BlockByTimeAfter(ctx, chain, timestamp.String())
			row = dbgen.BlockByTimeBeforeRow(after)
		default:
			return ErrInvalidInput
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read block by time: %w", err)
		}
		observed, ok := decimal.ParseUint256(row.BlockTimestamp)
		if !ok || !decimal.ValidUint256(row.BlockNumber) || len(row.BlockHash) != common.HashLength ||
			closest == "before" && observed.Cmp(timestamp) > 0 || closest == "after" && observed.Cmp(timestamp) < 0 {
			return errors.New("invalid block time boundary")
		}
		block = TimedBlock{Number: row.BlockNumber, Hash: common.BytesToHash(row.BlockHash).Hex(), Timestamp: row.BlockTimestamp}
		return nil
	})
	return block, err
}

func (b BlockReader) Countdown(ctx context.Context, target *big.Int) (BlockCountdown, error) {
	// The query fixes the tip, its connected interval and both endpoints
	// in a single statement, so a separate snapshot transaction adds nothing.
	row, err := dbgen.New(b.DB).BlockCountdownBasis(ctx, dbaccess.NumericFromUint64(b.ChainID))
	if errors.Is(err, pgx.ErrNoRows) {
		return BlockCountdown{}, ErrUnavailable
	}
	if err != nil {
		return BlockCountdown{}, fmt.Errorf("read block countdown: %w", err)
	}
	current, currentOK := decimal.ParseUint256(row.CurrentSampleNumber)
	currentTime, currentTimeOK := decimal.ParseUint256(row.CurrentSampleTimestamp)
	anchor, anchorOK := decimal.ParseUint256(row.AnchorNumber)
	anchorTime, anchorTimeOK := decimal.ParseUint256(row.AnchorTimestamp)
	count, countOK := decimal.ParseUint256(row.SampleCountValue)
	configured, configuredOK := decimal.ParseUint256(row.CoverageConfiguredStart)
	start, startOK := decimal.ParseUint256(row.CoverageRangeStart)
	end, endOK := decimal.ParseUint256(row.CoverageRangeEnd)
	if !currentOK || !currentTimeOK || !anchorOK || !anchorTimeOK ||
		!countOK || !configuredOK || !startOK || !endOK {
		return BlockCountdown{}, errors.New("invalid countdown sample")
	}
	if len(row.TipHash) != common.HashLength || len(row.AnchorHash) != common.HashLength || start.Cmp(configured) < 0 ||
		anchor.Cmp(start) < 0 || end.Cmp(current) != 0 || currentTime.Cmp(anchorTime) < 0 {
		return BlockCountdown{}, errors.New("invalid countdown interval")
	}
	span := new(big.Int).Sub(current, anchor)
	if count.Sign() == 0 || count.Cmp(big.NewInt(128)) > 0 || new(big.Int).Add(span, big.NewInt(1)).Cmp(count) != 0 {
		return BlockCountdown{}, errors.New("countdown canonical samples are not continuous")
	}
	if target.Cmp(current) <= 0 {
		return BlockCountdown{}, ErrBlockAlreadyPassed
	}
	duration := new(big.Int).Sub(currentTime, anchorTime)
	if span.Sign() == 0 || duration.Sign() == 0 {
		return BlockCountdown{}, ErrEstimateUnavailable
	}
	remaining := new(big.Int).Sub(target, current)
	// Round up the full estimate, preserving fractional mean intervals.
	seconds := new(big.Int).Mul(remaining, duration)
	seconds.Add(seconds, new(big.Int).Sub(span, big.NewInt(1))).Div(seconds, span)
	return BlockCountdown{
		Anchor:      TimedBlock{Number: row.AnchorNumber, Hash: common.BytesToHash(row.AnchorHash).Hex(), Timestamp: row.AnchorTimestamp},
		Tip:         TimedBlock{Number: row.CurrentSampleNumber, Hash: common.BytesToHash(row.TipHash).Hex(), Timestamp: row.CurrentSampleTimestamp},
		SampleCount: int(count.Int64()), Target: target.String(), RemainingBlocks: remaining.String(), EstimatedSeconds: seconds.String(),
	}, nil
}
