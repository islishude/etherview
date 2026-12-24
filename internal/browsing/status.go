// Package browsing owns publication-aware native explorer read metadata.
package browsing

import (
	"context"
	"fmt"

	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/jackc/pgx/v5/pgtype"
)

// Reserve the fixed-width UUID and separator before serializing a page.
const (
	MaximumOpaqueCursorLength  = 1024
	MaximumCursorPayloadLength = MaximumOpaqueCursorLength - len("00000000-0000-0000-0000-000000000000.")
)

type Status struct {
	State, ChainID, BlockNumber, BlockHash, FromBlock, ToBlock, Revision string
}

// Read shares the caller's repeatable-read transaction with data and cursor checks.
func Read(ctx context.Context, db dbgen.DBTX, chain, number, hash string, stage stagecontract.ID, from, digest string) (*Status, error) {
	return readRange(ctx, db, chain, number, hash, stage, Window{FrozenFrom: from, To: number, ConfigurationDigest: digest}, false)
}

// Window separates the requested lower bound from the first connected
// height pinned by the first page. Both matter for reporting a history gap.
type Window struct {
	RequestedFrom, FrozenFrom, To, ConfigurationDigest string
}

func ReadPositions(ctx context.Context, db dbgen.DBTX, chain, number, hash string, stage stagecontract.ID, window Window) (*Status, error) {
	return readRange(ctx, db, chain, number, hash, stage, window, true)
}

func readRange(ctx context.Context, db dbgen.DBTX, chain, number, hash string, stage stagecontract.ID, window Window, positions bool) (*Status, error) {
	var chainID, end, start, requested pgtype.Numeric
	if window.RequestedFrom != "" {
		if err := requested.Scan(window.RequestedFrom); err != nil {
			return nil, err
		}
	}
	if err := chainID.Scan(chain); err != nil {
		return nil, err
	}
	if err := end.Scan(window.To); err != nil {
		return nil, err
	}
	if window.FrozenFrom != "" {
		if err := start.Scan(window.FrozenFrom); err != nil {
			return nil, err
		}
	}
	row, err := dbgen.New(db).BrowsingStatus(ctx, dbgen.BrowsingStatusParams{
		ChainID: chainID, ToBlock: end, FromBlock: start, Stage: stage.Name,
		StageVersion: int32(stage.Version), ConfigurationDigest: window.ConfigurationDigest, PositionList: positions, RequestedFrom: requested,
	})
	if err != nil {
		return nil, fmt.Errorf("read browsing publication: %w", err)
	}
	return &Status{State: row.State, ChainID: chain, BlockNumber: number, BlockHash: hash, FromBlock: row.FromBlock, ToBlock: window.To, Revision: row.Revision}, nil
}
