package syncer

import (
	"context"
	"log/slog"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5/pgtype"
)

// ExecutionInputs schedules exact-block acquisition independently of
// enrichment leases. Collectors perform RPC only after this batch commits.
type ExecutionInputs struct {
	DB               dbaccess.Database
	ChainID          string
	Trace, StateDiff bool
	PollInterval     time.Duration
	Logger           *slog.Logger
}

func (*ExecutionInputs) Name() string { return "execution-inputs" }

func (s *ExecutionInputs) Run(ctx context.Context) error {
	return pollAcquisition(ctx, s.PollInterval, s.Logger, "execution input scheduling deferred", "execution_inputs_unavailable", s.Schedule)
}

func (s *ExecutionInputs) Schedule(ctx context.Context) (bool, error) {
	var chain pgtype.Numeric
	if err := chain.Scan(s.ChainID); err != nil {
		return false, err
	}
	n, err := dbgen.New(s.DB).ScheduleExecutionInputs(ctx, chain, s.Trace, s.StateDiff)
	return n > 0, err
}
