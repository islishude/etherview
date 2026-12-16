package app

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5/pgtype"
)

func configuredCompleteness(cfg config.Config, rpcBuild *RPCBuild) gen.Completeness {
	trace := configuredStageState(cfg.Features.Trace)
	if cfg.Features.Trace && rpcBuild != nil && rpcCapability(cfg, rpcBuild, ethrpc.PurposeTrace, ethrpc.CapabilityDebugTrace, ethrpc.CapabilityParityTrace) == gen.StageStateUnavailable {
		trace = gen.StageStateUnavailable
	}
	diff := configuredStageState(cfg.Features.StateDiff)
	if stateDiffCapability(cfg, rpcBuild) == gen.StageStateUnavailable {
		diff = gen.StageStateUnavailable
	}
	return gen.Completeness{
		Core: gen.StageStateComplete, Trace: trace, StateDiff: &diff,
		Metadata:       configuredStageState(cfg.Features.NFTMetadata),
		State:          historicalStateCompleteness(cfg, rpcBuild),
		UserOperations: configuredStageState(cfg.Features.UserOperations),
	}
}

func configuredStageState(enabled bool) gen.StageState {
	if enabled {
		return gen.StageStatePending
	}
	return gen.StageStateUnavailable
}

func historicalStateCompleteness(cfg config.Config, rpcBuild *RPCBuild) gen.StageState {
	if !cfg.Features.HistoricalState {
		return gen.StageStateUnavailable
	}
	return rpcCapability(cfg, rpcBuild, ethrpc.PurposeState, ethrpc.CapabilityHistoricalState)
}

func stateDiffCapability(cfg config.Config, rpcBuild *RPCBuild) gen.StageState {
	if !cfg.Features.StateDiff {
		return gen.StageStateUnavailable
	}
	return rpcCapability(cfg, rpcBuild, ethrpc.PurposeTrace, ethrpc.CapabilityStateDiff)
}

func rpcCapability(cfg config.Config, rpcBuild *RPCBuild, purpose ethrpc.Purpose, capabilities ...string) gen.StageState {
	if rpcBuild == nil {
		return gen.StageStatePending
	}
	state := gen.StageStateUnavailable
	for _, endpoint := range cfg.RPC.Endpoints {
		if !rpcPurposes(endpoint.Purposes)[purpose] {
			continue
		}
		for _, capability := range capabilities {
			switch rpcBuild.Reports[endpoint.Name].Status(capability) {
			case ethrpc.AvailabilityAvailable:
				return gen.StageStateComplete
			case ethrpc.AvailabilityUnknown:
				state = gen.StageStatePending
			}
		}
	}
	return state
}

// syncCapabilityReader keeps the API's model defaults in step with the latest
// successful sync probe, including when the API starts before sync.
type syncCapabilityReader struct {
	q        *dbgen.Queries
	chain    pgtype.Numeric
	observed atomic.Pointer[dbgen.ReadSyncCapabilitiesRow]
}

func (*syncCapabilityReader) Name() string { return "sync-capability-reader" }
func (r *syncCapabilityReader) Run(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		value, err := r.q.ReadSyncCapabilities(ctx, r.chain)
		if err == nil {
			r.observed.Store(&value)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
func (r *syncCapabilityReader) apply(value gen.Completeness) gen.Completeness {
	if observed := r.observed.Load(); observed != nil {
		if value.State == gen.StageStatePending {
			value.State = gen.StageState(observed.HistoricalState)
		}
		// A successful probe establishes acquisition support, never a
		// completed block. Only a published State Diff can report complete.
		if value.StateDiff != nil && *value.StateDiff == gen.StageStatePending && observed.StateDiff == string(gen.StageStateUnavailable) {
			value.StateDiff = new(gen.StageStateUnavailable)
		}
		if value.Trace == gen.StageStatePending {
			value.Trace = gen.StageState(observed.Trace)
		}
	}
	return value
}
