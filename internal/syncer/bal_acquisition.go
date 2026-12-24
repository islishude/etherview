package syncer

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/islishude/etherview/internal/balanceprojection"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type BALCollector struct {
	oldest       bool // Alternate the newest height with the oldest due request.
	DB           dbaccess.Database
	ChainID      string
	Fetcher      *ethrpc.BALFetcher
	Timeout      time.Duration
	PollInterval time.Duration
	Logger       *slog.Logger
}

func (*BALCollector) Name() string { return "bal-acquisition" }
func (c *BALCollector) Run(ctx context.Context) error {
	return pollAcquisition(ctx, c.PollInterval, c.Logger, "BAL acquisition deferred", "bal_acquisition_unavailable", c.CollectOne)
}
func (c *BALCollector) CollectOne(ctx context.Context) (bool, error) {
	var chain pgtype.Numeric
	if err := chain.Scan(c.ChainID); err != nil {
		return false, err
	}
	q := dbgen.New(c.DB)
	job, err := q.BALDemandClaim(ctx, (c.Timeout + time.Second).Milliseconds(), chain, !c.oldest)
	if errors.Is(err, pgx.ErrNoRows) {
		c.oldest = false
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.oldest = !c.oldest
	fetchCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	raw, err := q.GetRawBlockByIdentity(fetchCtx, chain, job.BlockNumber, job.BlockHash)
	if err != nil {
		return true, err
	}
	var result ethrpc.BALResult
	code := "invalid"
	if block := decodeAcquisitionBlock(raw, job.BlockNumber, job.BlockHash); block != nil {
		result, err = c.Fetcher.Fetch(fetchCtx, block)
		switch {
		case err == nil:
			code = "ready"
		case errors.Is(err, ethrpc.ErrBALUnavailable):
			code = "unavailable"
		case errors.Is(err, ethrpc.ErrBALInvalid), errors.Is(err, ethrpc.ErrBALNotApplicable):
		case job.Attempts >= 4:
			code = "unavailable"
		default:
			return true, err
		}
	}
	var observations []byte
	if code == "ready" {
		observations, err = balanceprojection.Encode(result.List)
		if err != nil {
			code = "invalid"
		}
	}
	_, err = q.BALDemandFinish(ctx, dbgen.BALDemandFinishParams{Code: code, Observations: observations, Endpoint: result.Endpoint, ChainID: chain, BlockNumber: job.BlockNumber, BlockHash: job.BlockHash, Generation: job.Generation, ClaimToken: job.ClaimToken, Attempts: job.Attempts})
	return true, err
}
