package enssync

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/islishude/etherview/internal/chaininput"
	ensresolver "github.com/islishude/etherview/internal/ens"
	"github.com/islishude/etherview/internal/ethrpc"
)

type RuntimeSource struct {
	Manifest Manifest
	Pool     *ethrpc.Pool
	Gateways []string
}
type RuntimeOptions struct {
	Source       RuntimeSource
	Policy       EffectivePolicy
	Collector    CollectorOptions
	Worker       WorkerOptions
	PollInterval time.Duration
	Logger       *slog.Logger
	Observer     ensresolver.Observer
}
type Runtime struct {
	options   RuntimeOptions
	collector *Collector
	worker    Worker
	sourceID  atomic.Int64
}

func NewRuntime(repo *Repository, options RuntimeOptions) (*Runtime, error) {
	if repo == nil || options.PollInterval < 100*time.Millisecond || options.PollInterval > time.Minute {
		return nil, ErrInvalidInput
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	source := options.Source
	m := source.Manifest
	if m.Policy != options.Policy.Digest || m.TargetChainID != options.Policy.TargetChainID {
		return nil, ErrSourceIdentity
	}
	collector, e := NewCollector(repo, m, source.Pool, options.Collector)
	if e != nil {
		return nil, e
	}
	workerOptions := options.Worker
	workerOptions.SourceID = 0
	workerOptions.Observer = options.Observer
	workerOptions.Manifest = collector.manifest
	workerOptions.Pool = source.Pool
	workerOptions.Registry = m.Registry
	workerOptions.UniversalResolver = m.UniversalResolver
	workerOptions.Gateways = source.Gateways
	worker, e := prepareWorker(repo, workerOptions, collector.digest)
	if e != nil {
		return nil, e
	}
	return &Runtime{options: options, collector: collector, worker: *worker}, nil
}

type CollectionService struct{ runtime *Runtime }
type ResolutionService struct {
	runtime *Runtime
	index   int
}

func (r *Runtime) CollectionService() *CollectionService { return &CollectionService{r} }
func (r *Runtime) ResolutionService(index int) *ResolutionService {
	return &ResolutionService{r, index}
}
func (*CollectionService) Name() string   { return "ens-collection" }
func (s *ResolutionService) Name() string { return "ens-resolution-" + strconv.Itoa(s.index) }
func (s *CollectionService) Run(ctx context.Context) error {
	r := s.runtime
	worker := r.worker
	return poll(ctx, r.options.PollInterval, func() {
		if worker.options.SourceID == 0 {
			id, err := r.collector.EnsureSource(ctx)
			if err != nil {
				r.report(ctx, "identity", err)
				return
			}
			policy := r.options.Policy
			policy.SourceID = id
			if err := worker.repo.RegisterPolicy(ctx, policy); err != nil {
				r.report(ctx, "policy", err)
				return
			}
			worker.options.SourceID = id
			r.sourceID.Store(id)
		}
		if _, err := r.collector.Step(ctx, true); err != nil && !errors.Is(err, chaininput.ErrPending) {
			r.report(ctx, "collection", err)
		}
		if err := worker.Schedule(ctx, 100); err != nil {
			r.report(ctx, "schedule", err)
		}
	})
}
func (s *ResolutionService) Run(ctx context.Context) error {
	r := s.runtime
	worker := r.worker
	return poll(ctx, r.options.PollInterval, func() {
		worker.options.SourceID = r.sourceID.Load()
		if worker.options.SourceID == 0 {
			return
		}
		// Each lane has bounded work and yields to collection and cancellation.
		for range 16 {
			worked, err := worker.Step(ctx)
			if err != nil {
				r.report(ctx, "resolution", err)
			}
			if !worked || ctx.Err() != nil {
				break
			}
		}
	})
}
func poll(ctx context.Context, interval time.Duration, step func()) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			if ctx.Err() != nil {
				return nil
			}
			step()
			timer.Reset(interval)
		}
	}
}
func (r *Runtime) report(ctx context.Context, phase string, e error) {
	if ctx.Err() != nil {
		return
	}
	code := "storage_unavailable"
	if typed, ok := errors.AsType[*ensresolver.ResolutionError](e); ok {
		code = typed.Code
	} else {
		for _, known := range []error{ErrInvalidInput, ErrFenceLost, ErrSourceIdentity, ErrSourceIntegrity, ErrCoverageGap, ErrUnsupportedDeployment, ErrCollectionLimit, ErrInvalidEvent, ErrRPCUnavailable} {
			if errors.Is(e, known) {
				code = known.Error()
				break
			}
		}
	}
	if r.options.Observer != nil {
		r.options.Observer.RecordENS(ensresolver.MetricObservation{Direction: phase, Outcome: "error"})
	}
	r.options.Logger.WarnContext(ctx, "ENS background work deferred", "phase", phase, "code", code)
}
