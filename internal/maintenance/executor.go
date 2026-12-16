package maintenance

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/islishude/etherview/internal/store"
)

// BundleSource is the numbered RPC path used by a core repair. Implementations
// must pin every returned bundle to one endpoint; syncer.RPCSource supplies
// that guarantee through ethrpc.Fetcher.
type BundleSource interface {
	BundleByNumber(context.Context, ethrpc.Purpose, uint64) (chainbundle.Bundle, error)
}

// BundleCanonicalizer is deliberately the same apply boundary used by normal
// history synchronization. Maintenance must not invent a second canonicality
// implementation or use the authoritative-head truncation path.
type BundleCanonicalizer interface {
	Refresh(context.Context, chainbundle.Bundle, store.RefreshOptions) (indexer.ApplyResult, error)
}

type CanonicalBlockSource interface {
	CanonicalBlock(context.Context, string, uint64) (store.BlockRef, bool, error)
}

// ReplayQueue exposes only durable scheduling operations needed by reindex.
// Requeue is responsible for preserving an active lease.
type ReplayQueue interface {
	Enqueue(context.Context, stagecontract.EnqueueRequest) (enrich.EnqueueResult, error)
	Requeue(context.Context, enrich.Job) error
}

// Executor is the production RangeExecutor shared by monolith and split-role
// deployments. A repair re-fetches core bundles; a reindex only schedules
// block-hash-scoped derived work. These operations are intentionally separate.
type Executor struct {
	chainID       string
	source        BundleSource
	canonicalizer BundleCanonicalizer
	canonical     CanonicalBlockSource
	queue         ReplayQueue
}

var _ RangeExecutor = (*Executor)(nil)

func NewExecutor(
	chainID string,
	source BundleSource,
	canonicalizer BundleCanonicalizer,
	canonical CanonicalBlockSource,
	queue ReplayQueue,
) (*Executor, error) {
	if err := validateCanonicalDecimal(chainID, 78); err != nil || chainID == "0" {
		return nil, errors.New("maintenance executor chain ID must be a canonical positive decimal integer")
	}
	if source == nil {
		return nil, errors.New("maintenance executor requires an RPC bundle source")
	}
	if canonicalizer == nil {
		return nil, errors.New("maintenance executor requires a canonicalizer")
	}
	if canonical == nil {
		return nil, errors.New("maintenance executor requires a canonical block source")
	}
	if queue == nil {
		return nil, errors.New("maintenance executor requires an enrichment queue")
	}
	return &Executor{
		chainID: chainID, source: source, canonicalizer: canonicalizer,
		canonical: canonical, queue: queue,
	}, nil
}

func NewReindexExecutor(chainID string, canonical CanonicalBlockSource, queue ReplayQueue) (*Executor, error) {
	if err := validateCanonicalDecimal(chainID, 78); err != nil || chainID == "0" || canonical == nil || queue == nil {
		return nil, errors.New("reindex requires a chain identity, canonical source and queue")
	}
	return &Executor{chainID: chainID, canonical: canonical, queue: queue}, nil
}

func (executor *Executor) Repair(ctx context.Context, request Request) error {
	if err := executor.validate(request, OperationRepair); err != nil {
		return err
	}
	if request.Stage != "core" {
		return fmt.Errorf("%w: repair only supports core, got %q", ErrInvalidRequest, request.Stage)
	}
	return forBlockRange(ctx, request.FromBlock, request.ToBlock, func(number uint64) error {
		bundle, err := executor.source.BundleByNumber(ctx, ethrpc.PurposeHistory, number)
		if err != nil {
			return fmt.Errorf("repair core block %d: fetch history bundle: %w", number, err)
		}
		actual, err := bundle.Number()
		if err != nil {
			return fmt.Errorf("repair core block %d: decode fetched height: %w", number, err)
		}
		if actual != number {
			return fmt.Errorf("repair core block %d: RPC source returned height %d", number, actual)
		}
		if _, err := executor.canonicalizer.Refresh(ctx, bundle, store.RefreshOptions{
			AllowFinalized: request.AllowFinalized,
		}); err != nil {
			return fmt.Errorf("repair core block %d: apply canonical bundle: %w", number, err)
		}
		return nil
	})
}

func (executor *Executor) Reindex(ctx context.Context, request Request) error {
	if err := executor.validate(request, OperationReindex); err != nil {
		return err
	}
	stage, _ := replayStage(request.Stage) // Validated by the shared admission rule.
	// Success means that every immutable block/stage job was scheduled,
	// explicitly replayed, or was already protected by an active lease. It does
	// not claim that the asynchronous enrichment output is already complete.
	return forBlockRange(ctx, request.FromBlock, request.ToBlock, func(number uint64) error {
		if number == 0 && stage == stagecontract.NativeBalance {
			return nil // Genesis is authenticated by the allocation importer.
		}
		reference, exists, err := executor.canonical.CanonicalBlock(ctx, executor.chainID, number)
		if err != nil {
			return fmt.Errorf("reindex %s block %d: read canonical block: %w", stage, number, err)
		}
		if !exists {
			return fmt.Errorf("reindex %s block %d: canonical block is unavailable", stage, number)
		}
		if reference.Number != number {
			return fmt.Errorf("reindex %s block %d: canonical source returned height %d", stage, number, reference.Number)
		}
		work := stagecontract.EnqueueRequest{
			Stage: stage, ChainID: executor.chainID,
			BlockHash: reference.Hash, BlockNumber: number,
		}
		if stage == stagecontract.NativeBalance {
			kind := enrich.NativeBalanceRepairReplay
			if request.OnlyMissing {
				kind = enrich.NativeBalanceMissingReplay
			}
			work.Replay = stagecontract.ReplaySource{Kind: kind, Key: strconv.FormatInt(request.ID, 10)}
		}
		result, err := executor.queue.Enqueue(ctx, work)
		if err != nil {
			return fmt.Errorf("reindex %s block %d: enqueue durable job: %w", stage, number, err)
		}
		if stage == stagecontract.NativeBalance || result.Created {
			return nil
		}
		if err := executor.queue.Requeue(ctx, result.Job); err != nil && !errors.Is(err, enrich.ErrJobBusy) {
			return fmt.Errorf("reindex %s block %d: replay existing job: %w", stage, number, err)
		}
		return nil
	})
}

func (executor *Executor) validate(request Request, operation Operation) error {
	if executor == nil || (operation == OperationRepair && (executor.source == nil || executor.canonicalizer == nil)) || executor.canonical == nil || executor.queue == nil {
		return errors.New("use nil or incomplete maintenance executor")
	}
	if err := request.Validate(); err != nil {
		return err
	}
	if request.ChainID != executor.chainID {
		return fmt.Errorf(
			"%w: request chain %s does not match configured chain %s",
			ErrInvalidRequest, request.ChainID, executor.chainID,
		)
	}
	if request.Operation != operation {
		return fmt.Errorf(
			"%w: %s executor cannot run %s request",
			ErrInvalidRequest, operation, request.Operation,
		)
	}
	return nil
}

func replayStage(name string) (stagecontract.ID, bool) {
	switch name {
	case "requests":
		return stagecontract.Requests, true
	case "consensus":
		return stagecontract.Consensus, true
	case "blob":
		return stagecontract.Blob, true
	case "native_transfer":
		return stagecontract.NativeTransfer, true
	case "native_balance":
		return stagecontract.NativeBalance, true
	case "proxy":
		return stagecontract.Proxy, true
	case "abi":
		return stagecontract.ABI, true
	case "token":
		return stagecontract.Token, true
	case "holder":
		return stagecontract.Holder, true
	case "stats":
		return stagecontract.Stats, true
	case "trace":
		return stagecontract.Trace, true
	case "state_diff":
		return stagecontract.StateDiff, true
	case "userop":
		return stagecontract.UserOperation, true
	default:
		return stagecontract.ID{}, false
	}
}

func forBlockRange(ctx context.Context, from, to uint64, visit func(uint64) error) error {
	for number := from; ; number++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(number); err != nil {
			return err
		}
		if number == to {
			return nil
		}
	}
}

// Bind routes every core mutation and replay enqueue through the claim session.
// A disconnected owner cannot publish through an unrelated pool connection.
func (executor *Executor) Bind(lease Lease) (RangeExecutor, error) {
	if lease.session == nil || lease.session.released || lease.session.conn == nil || lease.session.request != lease.Request {
		return nil, ErrLeaseLost
	}
	repository, err := store.NewPostgresRepository(lease.session.conn)
	if err != nil {
		return nil, err
	}
	queue, err := enrich.NewPostgresJobQueue(lease.session.conn)
	if err != nil {
		return nil, err
	}
	if lease.Request.Operation == OperationReindex {
		return NewReindexExecutor(executor.chainID, repository, queue)
	}
	canonicalizer := &indexer.Canonicalizer{ChainID: executor.chainID, Repository: repository}
	return NewExecutor(executor.chainID, executor.source, canonicalizer, repository, queue)
}
