package enrich

import (
	"context"
	"errors"

	"github.com/islishude/etherview/internal/chaininput"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// pendingInputs defers a missing prerequisite until independent probes have submitted
// their requests. Other failures still stop the batch immediately.
type pendingInputs struct{ err error }

func (p *pendingInputs) deferPending(err error) bool {
	if !errors.Is(err, errInputPending) {
		return false
	}
	p.err = errInputPending
	return true
}

type stageState struct{ *chaininput.Session }

func openStageState(ctx context.Context, db dbaccess.Database, job Job) (stageState, error) {
	var chain pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return stageState{}, err
	}
	session, err := chaininput.Open(ctx, db, chain, dbaccess.NumericFromUint64(job.BlockNumber), job.BlockHash, job.Stage.String())
	return stageState{session}, err
}

func (s stageState) check(err error) error {
	if issue := s.Err(); issue != nil && (err == nil || !errors.Is(issue, errInputPending)) {
		return issue
	}
	return err
}
