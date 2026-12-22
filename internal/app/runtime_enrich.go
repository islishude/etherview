package app

import (
	"github.com/islishude/etherview/internal/accelerator"
	"github.com/islishude/etherview/internal/components"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/erc4337"
)

func (assembly runtimeAssembly) registerEnrichComponents() error {
	cfg := assembly.cfg
	roleSet := assembly.roleSet
	db := assembly.db
	registry := assembly.registry
	businessObserver := assembly.businessObserver

	natsWake := assembly.natsWake
	outboxWake := assembly.outboxWake
	enrichJobWake := assembly.enrichJobWake
	componentRegistry := assembly.componentRegistry
	if roleSet[components.RoleEnrich] {
		tokenDetector := enrich.NewStoredTokenDetector(db)
		queue, err := enrich.NewPostgresJobQueue(db)
		if err != nil {
			return err
		}
		queue.BalanceCommitted = registry.ObserveNativeBalanceCommit
		stages := enrichmentDispatchStages(cfg.Features)
		if cfg.Consensus.Enabled {
			stages = append(stages, enrich.ConsensusStage, enrich.RequestsStage)
		}
		if cfg.Consensus.Blobs.Enabled {
			stages = append(stages, enrich.BlobStage)
		}
		dispatcher, err := enrich.NewOutboxDispatcher(db, queue, enrich.OutboxDispatcherOptions{
			PollInterval: cfg.Runtime.PollInterval,
			Stages:       stages,
			Wake:         outboxWake,
			Published: func() {
				if natsWake != nil {
					natsWake.Signal(accelerator.WakeJobs)
				}
			},
			Observer: businessObserver,
		})
		if err != nil {
			return err
		}
		if err := componentRegistry.Register(components.RoleEnrich, "30-enrichment-outbox", func() (components.Service, error) {
			return dispatcher, nil
		}); err != nil {
			return err
		}
		tokenProcessor, err := enrich.NewPostgresTokenProcessorWithDetector(db, tokenDetector)
		if err != nil {
			return err
		}
		proxyProcessor, err := enrich.NewPostgresProxyProcessorWithOptions(
			db, nil, enrich.ProxyLimits{}, enrich.ProxyDetectionOptions{
				SafeEnabled:    cfg.Features.SafeProxyDetection,
				DiamondEnabled: cfg.Features.DiamondProxyDetection,
				Observer:       registry,
			},
		)
		if err != nil {
			return err
		}
		abiProcessor, err := enrich.NewPostgresABIProcessorWithProxyDependency(db)
		if err != nil {
			return err
		}
		statsProcessor, err := enrich.NewPostgresStatsProcessor(db)
		if err != nil {
			return err
		}
		if err := componentRegistry.Register(components.RoleEnrich, "34-holder-releases", func() (components.Service, error) {
			return &enrich.HolderPublisher{DB: db, ChainID: cfg.Chain.ID, Rules: cfg.Holders, LeaseDuration: cfg.Runtime.LeaseDuration, PollInterval: cfg.Runtime.PollInterval, Logger: assembly.logger}, nil
		}); err != nil {
			return err
		}
		balanceProcessor, err := enrich.NewPostgresNativeBalanceProcessor(db, cfg.Features.StateDiff)
		if err != nil {
			return err
		}
		processors := []enrich.Processor{balanceProcessor, proxyProcessor, abiProcessor, tokenProcessor, statsProcessor}
		if cfg.Features.UserOperations {
			userRegistry, registryErr := erc4337.NewRegistry(cfg.ERC4337)
			if registryErr != nil {
				return registryErr
			}
			userOperationProcessor, processorErr := enrich.NewPostgresUserOperationProcessor(db, userRegistry)
			if processorErr != nil {
				return processorErr
			}
			processors = append(processors, userOperationProcessor)
		}
		if err := registerWorkerPool(
			componentRegistry,
			components.RoleEnrich,
			"35-core-enrichment",
			"enrichment-worker",
			cfg.Runtime.WorkerCount,
			func(index int, serviceName string) (components.Service, error) {
				return enrich.NewWorker(queue, processors, enrich.WorkerOptions{
					ServiceName:   serviceName,
					ID:            runtimeWorkerID(indexedWorkerName("enrich", index)),
					LeaseDuration: cfg.Runtime.LeaseDuration,
					PollInterval:  cfg.Runtime.PollInterval, Wake: enrichJobWake,
					Observer: businessObserver,
				})
			},
		); err != nil {
			return err
		}
	}
	return nil
}
