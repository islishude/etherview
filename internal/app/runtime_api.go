package app

import (
	"context"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	dbgen "github.com/islishude/etherview/internal/db/gen"

	"github.com/islishude/etherview/internal/analytics"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/components"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/contractartifact"
	"github.com/islishude/etherview/internal/erc4337"
	"github.com/islishude/etherview/internal/etherscan"

	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/metadata"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/userauth"
	"github.com/islishude/etherview/internal/verify"
	"github.com/islishude/etherview/internal/watchlist"
	webui "github.com/islishude/etherview/web"
)

func (assembly runtimeAssembly) registerAPIComponents() error {
	b := assembly.backend
	ctx := assembly.ctx
	cfg := assembly.cfg
	roleSet := assembly.roleSet
	db := assembly.db
	readDB := assembly.readDB
	logger := assembly.logger
	registry := assembly.registry
	telemetry := assembly.telemetry

	pendingRepository := assembly.pendingRepository
	runtimeEvents := assembly.runtimeEvents
	redisAccelerator := assembly.redisAccelerator
	broker := assembly.broker
	compilerCatalog := assembly.compilerCatalog
	verificationReader := assembly.verificationReader
	verificationSubmitter := assembly.verificationSubmitter
	compatibilityVerification := assembly.compatibilityVerification
	lifecycle := assembly.lifecycle
	componentRegistry := assembly.componentRegistry
	chainID := assembly.chainID
	if roleSet[components.RoleAPI] {
		var (
			canonicalState state.CanonicalSource = state.PostgresCanonicalSource{DB: db, ChainID: chainID}
			nftState       catalog.NFTStateReconciler
			erc20State     catalog.ERC20StateReconciler
			namePolicy     common.Hash
			addressNames   httpapi.AddressNameReader
			priceProvider  etherscan.PriceProvider
		)
		defiReader, err := newDeFiReader(readDB, cfg)
		if err != nil {
			return err
		}
		ensService, err := newENSReader(db, cfg)
		if err != nil {
			return err
		}
		if ensService != nil {
			namePolicy = common.HexToHash(cfg.ENS.PolicyDigest)
			addressNames = ensService
		}
		priceProvider, err = newAPIPriceProvider(db, cfg)
		if err != nil {
			return err
		}
		accountDemand := &state.BalanceDemand{Store: state.PostgresNativeBalances{DB: db, ChainID: chainID}, Timeout: min(cfg.Server.RequestTimeout, cfg.Server.WriteTimeout)}
		stateReconciler := state.NewStoredTokenReconciler(accountDemand, canonicalState)
		nftState = stateReconciler
		erc20State = stateReconciler
		traceCache, err := newAPITraceCache(ctx, cfg)
		if err != nil {
			return err
		}
		catalogReader, err := catalog.NewPostgres(readDB, catalog.Options{
			NFTState: nftState, ERC20State: erc20State,
			TraceCache: traceCache, Logger: logger,
		})
		if err != nil {
			return err
		}
		analyticsReader, err := analytics.NewReader(readDB)
		if err != nil {
			return err
		}
		completeness := configuredCompleteness(cfg, nil)
		capabilities := &syncCapabilityReader{q: dbgen.New(db)}
		if err := capabilities.chain.Scan(chainID); err != nil {
			return err
		}
		if err := componentRegistry.Register(components.RoleAPI, "07-sync-capabilities", func() (components.Service, error) { return capabilities, nil }); err != nil {
			return err
		}
		userOperationRegistry, err := apiUserOperationRegistry(cfg)
		if err != nil {
			return err
		}
		archive, err := consensusArchive(ctx, cfg)
		if err != nil {
			return err
		}
		queryOptions := query.Options{SyncCapabilities: capabilities.apply,
			Consensus: cfg.Consensus, BlobArchive: archive,
			ChainID: cfg.Chain.ID, StartBlock: cfg.Chain.StartBlock,
			RuntimeStatus: func(callbackCtx context.Context) (query.RuntimeStatus, bool, error) {
				status, exists, err := runtimeEvents.Status(callbackCtx)
				return query.RuntimeStatus{
					Latest: status.Latest, Indexed: status.Indexed, HighestCovered: status.HighestCovered,
					LatestKnown: status.LatestKnown, IndexedKnown: status.IndexedKnown,
					HighestCoveredKnown: status.HighestCoveredKnown,
					BackfillComplete:    status.BackfillComplete, Ready: status.Ready,
				}, exists, err
			},
			OptionalStages: completeness, NamePolicy: namePolicy,
			UserOperationRegistry: userOperationRegistry,
		}
		reader, err := query.NewPostgresReader(readDB, queryOptions)
		if err != nil {
			return err
		}
		writerReader, err := query.NewPostgresReader(db, queryOptions)
		if err != nil {
			return err
		}
		homeFeed, err := httpapi.NewHomeFeed(writerReader, broker, httpapi.HomeFeedOptions{
			ChainID: cfg.Chain.ID,
			Logger:  logger,
		})
		if err != nil {
			return err
		}
		if err := componentRegistry.Register(
			components.RoleAPI,
			"09-home-snapshot-feed",
			func() (components.Service, error) { return homeFeed, nil },
		); err != nil {
			return err
		}
		var baseReader httpapi.Reader = reader
		if readDB != db && ensService != nil {
			writerSearchReader, err := query.NewPostgresReader(db, queryOptions)
			if err != nil {
				return err
			}
			baseReader = searchRoutingReader{Reader: reader, search: writerSearchReader}
		}
		var publicReader httpapi.Reader
		var (
			compatibilityState etherscan.StateProvider
			delegationBindings httpapi.DelegationBindingReader
		)
		stateReader := &state.Reader{SyncCapabilities: capabilities.apply,
			Base: baseReader, Completeness: completeness,
			BalanceDemand: accountDemand,
			Balances:      state.PostgresNativeBalances{DB: db, ChainID: chainID},
			Canonical:     canonicalState, Origin: reader, DelegationHistory: writerReader,
		}
		publicReader = stateReader
		compatibilityState = stateReader
		delegationBindings = stateReader
		readinessStatus := publicReader.Status
		if redisAccelerator != nil {
			cachedReader := redisStatusReader{Reader: publicReader, cache: redisAccelerator, chainID: cfg.Chain.ID}
			publicReader = cachedReader
			readinessStatus = cachedReader.ReadinessStatus
		}
		// Included identity must win over a node-local replacement observation,
		// so the unified detail lookup cannot inherit replica lag when enabled.
		transactionReader := selectTransactionDetailReader(cfg.Features.Mempool, publicReader, writerReader)
		artifactResolver, err := contractartifact.NewResolver(db)
		if err != nil {
			return err
		}
		compatibilityOptions := etherscan.PostgresOptions{
			ChainID: cfg.Chain.ID, State: compatibilityState, Price: priceProvider, BlobReader: writerReader,
			ERC20State: erc20State, NFTState: nftState,
			Verification: compatibilityVerification, Artifacts: artifactResolver,
			VerificationMaxInputBytes: cfg.Verification.MaxInputBytes,
		}
		readCompatibilityBackend, err := etherscan.NewPostgresBackend(readDB, compatibilityOptions)
		if err != nil {
			return err
		}
		var (
			compatibilityBackend etherscan.Backend                  = readCompatibilityBackend
			verificationTargets  httpapi.VerificationTargetResolver = readCompatibilityBackend
		)
		if readDB != db {
			authoritativeBackend, err := etherscan.NewPostgresBackend(db, compatibilityOptions)
			if err != nil {
				return err
			}
			compatibilityBackend = replicaAwareEtherscanBackend{
				reader: readCompatibilityBackend, authoritative: authoritativeBackend,
			}
			verificationTargets = authoritativeBackend
		}
		var (
			metadataReader metadata.NFTMetadataReader
			mediaSource    metadata.NFTImageSource
			mediaProxy     *metadata.MediaProxy
		)
		if cfg.Features.NFTMetadata {
			metadataReader, err = metadata.NewPostgresMetadataReader(readDB, chainID, cfg.Metadata.IPFSGateway, cfg.Metadata.ImageNavigationAllowedOrigins)
			if err != nil {
				return err
			}
			mediaSource, err = metadata.NewPostgresImageSource(db, chainID)
			if err != nil {
				return err
			}
			mediaClient, err := newMetadataClient(cfg)
			if err != nil {
				return fmt.Errorf("configure NFT media proxy: %w", err)
			}
			mediaProxy, err = metadata.NewMediaProxy(mediaClient)
			if err != nil {
				return err
			}
		}
		var (
			userAuthenticator  httpapi.UserAuthenticator
			userAdministration httpapi.UserAdministration
			userAPIKeys        httpapi.UserAPIKeyAdministration
			userRepository     *userauth.PostgresRepository
		)
		watchService, err := watchlist.New(db, cfg.Chain.ID, watchlist.PushOptions{Enabled: cfg.Push.Enabled, PublicKey: cfg.Push.PublicKey})
		if err != nil {
			return err
		}
		if cfg.Features.UserAuth {
			userRepository, err = userauth.NewPostgresRepository(db, cfg.Chain.ID)
			if err != nil {
				return err
			}
			userService, err := userauth.NewService(userRepository, userauth.Options{
				ChainID: cfg.Chain.ID, PublicURL: cfg.Server.PublicURL,
				ChallengeTTL:  cfg.UserAuth.ChallengeTTL,
				SessionTTL:    cfg.UserAuth.SessionTTL,
				TouchInterval: cfg.UserAuth.LastUsedInterval,
				Pepper:        []byte(cfg.UserAuth.SessionPepper),
			})
			if err != nil {
				return err
			}
			userAuthenticator = httpapi.UserAuthAdapter{Service: userService}
			userAdministration = userRepository
		}
		if cfg.Features.UserAPIKeys {
			apiKeyRepository, err := auth.NewPostgresRepository(db)
			if err != nil {
				return err
			}
			userAPIKeys, err = auth.NewUserService(auth.Manager{
				Repository: apiKeyRepository,
				Pepper:     []byte(cfg.Security.APIKeyPepper),
			}, auth.UserKeyPolicy{
				Rate: cfg.UserAuth.APIKeyRate, Burst: cfg.UserAuth.APIKeyBurst,
				MaximumActive: cfg.UserAuth.MaxActiveAPIKeys,
			})
			if err != nil {
				return err
			}
		}
		billingReader, err := newBillingServices(cfg, db)
		if err != nil {
			return err
		}
		prepaidLedger, usageDispatcher, err := newPrepaidServices(cfg, db, logger, registry)
		if err != nil {
			return err
		}
		topupDispatcher, err := newRuntimeTopupDispatcher(cfg, billingReader, prepaidLedger, logger, registry, componentRegistry)
		if err != nil {
			return err
		}

		limiter := auth.Limiter(auth.NewMemoryLimiter(nil))
		if redisAccelerator != nil {
			limiter = redisAccelerator.Limiter(limiter)
		}
		compatibility := &etherscan.Handler{
			ChainID: cfg.Chain.ID, Backend: compatibilityBackend,
			MaxBody:      int64(cfg.Verification.MaxRequestBytes),
			PublicOrigin: cfg.Server.PublicURL, Usage: usageDispatcher, APIBilling: cfg.Features.APIBilling,
		}
		proxyReader := newProxyReaderAdapter(
			writerReader, cfg.Chain.ID,
		)
		webHandler := webui.NewHandler(webui.Options{TurnstileEnabled: cfg.Turnstile.Enabled})
		handler, err := httpapi.New(httpapi.Options{
			BoundGenesisHash:      assembly.boundGenesisHash,
			BalanceHistory:        state.BalanceHistory{DB: db, ChainID: cfg.Chain.ID},
			ObserveBalanceHistory: registry.ObserveNativeBalanceHistory,
			ConsensusReader:       writerReader,
			RequestsReader:        writerReader,
			Config:                cfg, Reader: publicReader, TransactionReader: transactionReader, AddressActivities: reader,
			AddressEnrichment: catalogReader, AddressNames: addressNames,
			DelegationBindings: delegationBindings, DelegationHistory: catalogReader,
			Genesis: reader, Catalog: catalogReader, DeFi: defiReader, UserOperations: reader, NativeTransfers: writerReader, Web: webHandler,
			WebRoutePattern: webHandler.RoutePattern,
			Analytics:       analyticsReader,
			ProxyReader:     proxyReader,
			Etherscan:       compatibility, Events: broker, HomeSnapshots: homeFeed,
			Mempool:            pendingRepository,
			VerificationReader: verificationReader, VerificationSubmitter: verificationSubmitter,
			CompilerCatalog:     verify.PublicCompilerCatalog{Catalog: compilerCatalog},
			VerificationTargets: verificationTargets,
			NFTMetadataReader:   metadataReader,
			NFTMediaSource:      mediaSource, NFTMediaProxy: mediaProxy,
			UserAuth: userAuthenticator, UserAdministration: userAdministration,
			UserAPIKeys:         userAPIKeys,
			Watchlist:           watchService,
			BillingReader:       billingReader,
			PrepaidBilling:      prepaidLedger,
			TopupBilling:        topupDispatcher,
			MaxVerificationBody: int64(cfg.Verification.MaxRequestBytes),
			Metrics:             registry.Handler(), Logger: logger, RuntimeReady: lifecycle.Ready,
			ReadinessStatus: readinessStatus,
			Requirements: httpapi.CapabilityRequirements{
				Watchlist: true,
				Native:    true, Catalog: true, Analytics: true,
				Compatibility: true, Events: true, HomeSnapshots: true,
				Metadata: true, Proxy: true, Verification: true, Web: true,
			},
		})
		if err != nil {
			return err
		}
		publicHandler, err := b.protectPublicAPI(db, cfg, registry, limiter, handler)
		if err != nil {
			return err
		}
		// Observe the final wire status, including budget-generated timeouts. The
		// budget still encloses authentication, admission and the payment handler.
		publicHandler = httpapi.RequestBudget(publicHandler, cfg.Server.RequestTimeout, cfg.Server.PaymentRequestTimeout)
		publicHandler = observability.HTTPMiddleware(publicHandler, observability.HTTPOptions{
			Registry: registry, Logger: logger, Component: "http-api", Telemetry: telemetry,
			Route: handler.RoutePattern, PanicResponse: httpapi.WriteRecoveredPanicResponse,
		})
		apiService := httpapi.NewService(cfg, publicHandler, logger)
		if err := componentRegistry.Register(components.RoleAPI, "20-public-api", func() (components.Service, error) {
			return apiService, nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func apiUserOperationRegistry(cfg config.Config) (*erc4337.Registry, error) {
	if !cfg.Features.UserOperations {
		return nil, nil
	}
	registry, err := erc4337.NewRegistry(cfg.ERC4337)
	if err != nil {
		return nil, err
	}
	return &registry, nil
}
