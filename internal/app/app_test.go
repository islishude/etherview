package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/components"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/verify"
	"github.com/jackc/pgx/v5/pgxpool"
)

type appCompilerCacheInstallLocker struct{}

func (appCompilerCacheInstallLocker) WithCompilerCacheInstallLock(
	_ context.Context,
	_ [sha256.Size]byte,
	action func() error,
) error {
	return action()
}

type appPinger struct{ err error }

func (p appPinger) Ping(context.Context) error { return p.err }

type appBlockingService struct{ name string }

func (s appBlockingService) Name() string { return s.name }
func (s appBlockingService) Run(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestRPCPurposesExpandsAll(t *testing.T) {
	t.Parallel()
	purposes := rpcPurposes([]string{"all"})
	for _, purpose := range []ethrpc.Purpose{
		ethrpc.PurposeHead, ethrpc.PurposeHistory, ethrpc.PurposeState,
		ethrpc.PurposeTrace, ethrpc.PurposeMempool,
	} {
		if !purposes[purpose] {
			t.Fatalf("purpose %q was not expanded", purpose)
		}
	}
}

func TestEnrichRoleRequiresRPC(t *testing.T) {
	t.Parallel()
	if needsRPC(map[components.Role]bool{components.RoleEnrich: true}) {
		t.Fatal("enrich role requires a node connection")
	}
	if needsRPC(map[components.Role]bool{components.RoleAPI: true}) {
		t.Fatal("API-only role unexpectedly requires RPC")
	}
}

func TestEnrichmentDispatcherAlwaysSchedulesABIStage(t *testing.T) {
	t.Parallel()
	if got, want := enrichmentDispatchStages(config.FeatureConfig{}), []enrich.StageID{enrich.ProxyStage, enrich.ABIStage, enrich.TokenStage, enrich.StatsStage, enrich.NativeBalanceStage}; !slices.Equal(got, want) {
		t.Fatalf("core enrichment stages=%v want=%v", got, want)
	}
	got := enrichmentDispatchStages(config.FeatureConfig{Trace: true, StateDiff: true, UserOperations: true})
	if !slices.Contains(got, enrich.ProxyStage) ||
		!slices.Contains(got, enrich.ABIStage) || !slices.Contains(got, enrich.TraceStage) ||
		!slices.Contains(got, enrich.StateDiffStage) || !slices.Contains(got, enrich.UserOperationStage) {
		t.Fatalf("trace-enabled enrichment stages=%v", got)
	}
	for _, pair := range [][2]enrich.StageID{
		{enrich.StateDiffStage, enrich.NativeBalanceStage},
		{enrich.StateDiffStage, enrich.TraceStage},
		{enrich.TraceStage, enrich.ProxyStage},
		{enrich.ProxyStage, enrich.ABIStage},
	} {
		if slices.Index(got, pair[0]) >= slices.Index(got, pair[1]) {
			t.Errorf("reattachment must lock %s before %s", pair[0], pair[1])
		}
	}
	for _, stage := range got {
		if err := stage.Validate(); err != nil {
			t.Errorf("trace-enabled stage %s is invalid: %v", stage, err)
		}
	}
}

func TestTraceWorkerSelectionAndDispatch(t *testing.T) {
	t.Parallel()
	for _, features := range []config.FeatureConfig{{}, {Trace: true}, {StateDiff: true}, {Trace: true, StateDiff: true}} {
		cfg := config.Default()
		cfg.Features = features
		cfg.Adapters.NATSURL = "nats://example.invalid"
		stages := enrichmentDispatchStages(features)
		active := features.Trace || features.StateDiff
		workerComponents := productionComponentKeys(cfg, []components.Role{components.RoleTrace}, false)
		syncComponents := productionComponentKeys(cfg, []components.Role{components.RoleSync}, false)
		if slices.Contains(stages, enrich.TraceStage) != features.Trace ||
			slices.Contains(stages, enrich.StateDiffStage) != features.StateDiff ||
			!slices.Contains(stages, enrich.NativeBalanceStage) ||
			!slices.Contains(syncComponents, "11-bal-acquisition") ||
			!slices.Contains(syncComponents, "11-execution-inputs") ||
			slices.Contains(syncComponents, "16-trace-inputs") != active ||
			slices.Contains(workerComponents, "37-trace-enrichment-01") != active ||
			slices.Contains(workerComponents, "04-optional-nats-wake") != active ||
			slices.Contains(workerComponents, "50-role-trace") == active {
			t.Errorf("features=%+v stages=%v trace=%v sync=%v", features, stages, workerComponents, syncComponents)
		}
	}
}

func TestStateDiffCapabilityRequiresIndependentEvidence(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Features.Trace, cfg.Features.StateDiff = true, true
	cfg.RPC.Endpoints = []config.RPCEndpoint{{Name: "parity", Purposes: []string{"trace"}}}
	report := ethrpc.CapabilityReport{Methods: map[string]ethrpc.Availability{
		ethrpc.CapabilityParityTrace: ethrpc.AvailabilityAvailable,
		ethrpc.CapabilityStateDiff:   ethrpc.AvailabilityUnavailable,
	}}
	build := &RPCBuild{Reports: map[string]ethrpc.CapabilityReport{"parity": report}}
	if got := configuredCompleteness(cfg, build); got.Trace != gen.StageStatePending || *got.StateDiff != gen.StageStateUnavailable {
		t.Fatalf("Parity-only availability = %+v", got)
	}
	report.Methods[ethrpc.CapabilityStateDiff] = ethrpc.AvailabilityAvailable
	if stateDiffCapability(cfg, build) != gen.StageStateComplete || *configuredCompleteness(cfg, build).StateDiff != gen.StageStatePending {
		t.Fatal("a successful probe should not publish block coverage")
	}
}

func TestHistoricalStateCompletenessUsesConfiguredProbeEvidence(t *testing.T) {
	t.Parallel()
	stateEndpoint := config.RPCEndpoint{Name: "state", Purposes: []string{"state"}}
	for _, test := range []struct {
		name    string
		enabled bool
		build   *RPCBuild
		want    gen.StageState
	}{
		{name: "disabled", want: gen.StageStateUnavailable},
		{name: "waiting for sync probe", enabled: true, want: gen.StageStatePending},
		{
			name: "available", enabled: true,
			build: &RPCBuild{Reports: map[string]ethrpc.CapabilityReport{
				"state": {Methods: map[string]ethrpc.Availability{
					ethrpc.CapabilityHistoricalState: ethrpc.AvailabilityAvailable,
				}},
			}},
			want: gen.StageStateComplete,
		},
		{
			name: "unknown", enabled: true,
			build: &RPCBuild{Reports: map[string]ethrpc.CapabilityReport{
				"state": {Methods: map[string]ethrpc.Availability{
					ethrpc.CapabilityHistoricalState: ethrpc.AvailabilityUnknown,
				}},
			}},
			want: gen.StageStatePending,
		},
		{
			name: "missing report", enabled: true,
			build: &RPCBuild{Reports: map[string]ethrpc.CapabilityReport{}},
			want:  gen.StageStatePending,
		},
		{
			name: "unavailable", enabled: true,
			build: &RPCBuild{Reports: map[string]ethrpc.CapabilityReport{
				"state": {Methods: map[string]ethrpc.Availability{
					ethrpc.CapabilityHistoricalState: ethrpc.AvailabilityUnavailable,
				}},
			}},
			want: gen.StageStateUnavailable,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Default()
			cfg.Features.HistoricalState = test.enabled
			cfg.RPC.Endpoints = []config.RPCEndpoint{stateEndpoint}
			if got := historicalStateCompleteness(cfg, test.build); got != test.want {
				t.Fatalf("historical state completeness = %s, want %s", got, test.want)
			}
		})
	}
}

func TestProductionMonolithGraphEqualsUnionOfSplitRoleGraphs(t *testing.T) {
	t.Parallel()
	allRoles, _, err := componentRoles([]string{"all"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		cfg  config.Config
		wake bool
	}{
		{name: "optional workers disabled", cfg: config.Default()},
		{name: "consensus requests without blob archive", cfg: func() config.Config { cfg := config.Default(); cfg.Consensus.Enabled = true; return cfg }()},
		{name: "all optional workers enabled with websocket wake", cfg: func() config.Config {
			cfg := config.Default()
			cfg.Features.Mempool = true
			cfg.Consensus.Enabled = true
			cfg.Consensus.Blobs.Enabled = true
			cfg.Features.Trace = true
			cfg.Features.StateDiff = true
			cfg.Features.Verification = true
			cfg.Features.NFTMetadata = true
			cfg.Features.UserAuth = true
			cfg.Features.APIBilling = true
			cfg.Observability.OTLPTraceEndpoint = "https://otel.example:4318"
			return cfg
		}(), wake: true},
		{name: "state diff without trace", cfg: func() config.Config {
			cfg := config.Default()
			cfg.Adapters.NATSURL = "nats://127.0.0.1:4222"
			cfg.Features.StateDiff = true
			return cfg
		}()},
		{name: "optional NATS wake", cfg: func() config.Config {
			cfg := config.Default()
			cfg.Adapters.NATSURL = "nats://127.0.0.1:4222"
			cfg.Features.Trace = true
			return cfg
		}()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			monolith := productionComponentKeys(test.cfg, allRoles, test.wake)
			union := make(map[string]struct{})
			for _, role := range allRoles {
				for _, key := range productionComponentKeys(test.cfg, []components.Role{role}, test.wake) {
					union[key] = struct{}{}
				}
			}
			split := make([]string, 0, len(union))
			for key := range union {
				split = append(split, key)
			}
			slices.Sort(split)
			if !slices.Equal(monolith, split) {
				t.Fatalf("monolith=%v split union=%v", monolith, split)
			}
		})
	}
}

func TestProductionRoleGraphIsFeatureAwareAndExact(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		role  components.Role
		setup func(*config.Config)
		wake  bool
		want  []string
	}{
		{name: "api", role: components.RoleAPI, want: []string{"00-operations-http", "02-durable-metrics", "07-sync-capabilities", "08-runtime-event-relay", "20-public-api"}},
		{name: "api NATS", role: components.RoleAPI, setup: func(cfg *config.Config) {
			cfg.Adapters.NATSURL = "nats://127.0.0.1:4222"
		}, want: []string{"00-operations-http", "02-durable-metrics", "04-optional-nats-wake", "07-sync-capabilities", "08-runtime-event-relay", "20-public-api"}},
		{name: "api with OTLP", role: components.RoleAPI, setup: func(cfg *config.Config) {
			cfg.Observability.OTLPTraceEndpoint = "https://otel.example:4318"
		}, want: []string{"00-operations-http", "02-durable-metrics", "03-opentelemetry-traces", "07-sync-capabilities", "08-runtime-event-relay", "20-public-api"}},
		{name: "sync", role: components.RoleSync, want: []string{"00-operations-http", "02-durable-metrics", "06-rpc-recovery", "10-core-sync", "11-bal-acquisition", "11-balance-acquisition", "11-execution-inputs", "11-stage-state-inputs", "12-genesis-state", "13-core-repair"}},
		{name: "sync optional", role: components.RoleSync, wake: true, setup: func(cfg *config.Config) {
			cfg.Features.Mempool = true
		}, want: []string{"00-operations-http", "02-durable-metrics", "05-new-head-wake", "06-rpc-recovery", "10-core-sync", "11-bal-acquisition", "11-balance-acquisition", "11-execution-inputs", "11-stage-state-inputs", "12-genesis-state", "13-core-repair", "15-pending-mempool"}},
		{name: "enrich", role: components.RoleEnrich, want: []string{
			"00-operations-http", "02-durable-metrics", "30-enrichment-outbox", "34-holder-releases",
			"35-core-enrichment-01", "35-core-enrichment-02",
			"35-core-enrichment-03", "35-core-enrichment-04",
		}},
		{name: "trace disabled", role: components.RoleTrace, want: []string{"00-operations-http", "02-durable-metrics", "50-role-trace"}},
		{name: "trace enabled", role: components.RoleTrace, setup: func(cfg *config.Config) {
			cfg.Features.Trace = true
		}, want: []string{
			"00-operations-http", "02-durable-metrics",
			"37-trace-enrichment-01", "37-trace-enrichment-02",
			"37-trace-enrichment-03", "37-trace-enrichment-04",
		}},
		{name: "API submits without execution", role: components.RoleAPI, setup: func(cfg *config.Config) {
			cfg.Features.Verification = true
		}, want: []string{"00-operations-http", "02-durable-metrics", "07-sync-capabilities", "08-runtime-event-relay", "20-public-api"}},
		{name: "verification with solc-js", role: components.RoleVerification, setup: func(cfg *config.Config) {
			cfg.Features.Verification = true
		}, want: []string{
			"00-operations-http", "02-durable-metrics",
			"35-compiler-catalog-refresher", "36-verification-input-cleanup", "40-contract-verification-01",
		}},
		{name: "metadata disabled", role: components.RoleMetadata, want: []string{"00-operations-http", "02-durable-metrics", "50-role-metadata"}},
		{name: "metadata enabled", role: components.RoleMetadata, setup: func(cfg *config.Config) {
			cfg.Features.NFTMetadata = true
		}, want: []string{
			"00-operations-http", "02-durable-metrics", "41-nft-metadata-updates", "42-nft-metadata-discovery",
			"45-nft-metadata-01", "45-nft-metadata-02",
			"45-nft-metadata-03", "45-nft-metadata-04",
		}},
		{name: "maintenance", role: components.RoleMaintenance, want: []string{
			"00-operations-http", "02-durable-metrics",
			"44-historical-analytics-rollup",
			"45-maintenance-01", "45-maintenance-02",
			"45-maintenance-03", "45-maintenance-04",
			"46-catalog-maintenance",
		}},
		{
			name: "maintenance with user authentication cleanup",
			role: components.RoleMaintenance,
			setup: func(cfg *config.Config) {
				cfg.Features.UserAuth = true
			},
			want: []string{
				"00-operations-http", "02-durable-metrics",
				"44-historical-analytics-rollup",
				"45-maintenance-01", "45-maintenance-02",
				"45-maintenance-03", "45-maintenance-04",
				"46-catalog-maintenance",
				"47-user-auth-cleanup",
			},
		},
		{
			name: "maintenance with API billing expiry",
			role: components.RoleMaintenance,
			setup: func(cfg *config.Config) {
				cfg.Features.APIBilling = true
			},
			want: []string{
				"00-operations-http", "02-durable-metrics",
				"44-historical-analytics-rollup",
				"45-maintenance-01", "45-maintenance-02",
				"45-maintenance-03", "45-maintenance-04",
				"46-catalog-maintenance",
				"48-x402-billing-expiry",
				"49-prepaid-billing-expiry",
			},
		},
		{
			name: "maintenance with authentication and billing",
			role: components.RoleMaintenance,
			setup: func(cfg *config.Config) {
				cfg.Features.UserAuth = true
				cfg.Features.APIBilling = true
			},
			want: []string{
				"00-operations-http", "02-durable-metrics",
				"44-historical-analytics-rollup",
				"45-maintenance-01", "45-maintenance-02",
				"45-maintenance-03", "45-maintenance-04",
				"46-catalog-maintenance",
				"47-user-auth-cleanup",
				"48-x402-billing-expiry",
				"49-prepaid-billing-expiry",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.Default()
			if test.setup != nil {
				test.setup(&cfg)
			}
			got := productionComponentKeys(cfg, []components.Role{test.role}, test.wake)
			if !slices.Equal(got, test.want) {
				t.Fatalf("role=%s keys=%v want=%v", test.role, got, test.want)
			}
		})
	}
}

func TestProductionWorkerCountControlsDurableRoleGraphs(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Runtime.WorkerCount = 2
	cfg.Verification.WorkerCount = 2
	cfg.Verification.DerivedWorkerCount = 2
	cfg.Verification.DerivedEnabled = true
	cfg.Verification.DerivedBackfillEnabled = true
	cfg.Verification.DerivedForwardEnabled = true
	cfg.Features.Trace = true
	cfg.Features.Verification = true
	cfg.Features.NFTMetadata = true

	tests := []struct {
		role components.Role
		want []string
	}{
		{role: components.RoleEnrich, want: []string{
			"00-operations-http", "02-durable-metrics", "30-enrichment-outbox", "34-holder-releases",
			"35-core-enrichment-01", "35-core-enrichment-02",
		}},
		{role: components.RoleTrace, want: []string{
			"00-operations-http", "02-durable-metrics",
			"37-trace-enrichment-01", "37-trace-enrichment-02",
		}},
		{role: components.RoleVerification, want: []string{
			"00-operations-http", "02-durable-metrics",
			"35-compiler-catalog-refresher", "36-verification-input-cleanup",
			"40-contract-verification-01", "40-contract-verification-02",
			"41-factory-derived-verification-01", "41-factory-derived-verification-02",
			"42-factory-derived-forward-01", "42-factory-derived-forward-02",
		}},
		{role: components.RoleMetadata, want: []string{
			"00-operations-http", "02-durable-metrics", "41-nft-metadata-updates", "42-nft-metadata-discovery",
			"45-nft-metadata-01", "45-nft-metadata-02",
		}},
		{role: components.RoleMaintenance, want: []string{
			"00-operations-http", "02-durable-metrics",
			"44-historical-analytics-rollup",
			"45-maintenance-01", "45-maintenance-02",
			"46-catalog-maintenance",
		}},
	}
	for _, test := range tests {
		if got := productionComponentKeys(cfg, []components.Role{test.role}, false); !slices.Equal(got, test.want) {
			t.Errorf("role=%s keys=%v want=%v", test.role, got, test.want)
		}
	}
}

func TestProductionAssemblyGuardFailsClosedOnGraphDrift(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	roles := []components.Role{components.RoleAPI, components.RoleSync}
	exact := productionComponentKeys(cfg, roles, false)
	if err := validateProductionComponentGraph(cfg, roles, false, exact); err != nil {
		t.Fatalf("exact production graph: %v", err)
	}
	if err := validateProductionComponentGraph(cfg, roles, false, exact[1:]); err == nil {
		t.Fatal("missing production registration was accepted")
	}
	unexpected := append(slices.Clone(exact), "99-unowned-component")
	if err := validateProductionComponentGraph(cfg, roles, false, unexpected); err == nil {
		t.Fatal("unexpected production registration was accepted")
	}
}

func TestOperationalReadinessTracksSharedLifecycleAndDatabase(t *testing.T) {
	t.Parallel()
	lifecycle := components.NewLifecycle()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- components.RunWithOptions(ctx, []components.Service{
			appBlockingService{name: "worker"},
		}, components.RunOptions{Lifecycle: lifecycle, ShutdownTimeout: time.Second})
	}()
	waitAppLifecycleReady(t, lifecycle)

	service := &operationalService{db: appPinger{}, lifecycle: lifecycle}
	request := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		service.handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		return recorder
	}
	if recorder := request(); recorder.Code != http.StatusOK {
		t.Fatalf("ready status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	service.db = databasePingerGroup{
		appPinger{},
		appPinger{err: errors.New("reader unavailable")},
	}
	if recorder := request(); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready reader status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	service.db = appPinger{err: errors.New("database unavailable")}
	if recorder := request(); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready database status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	service.db = appPinger{}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("supervisor did not stop")
	}
	if recorder := request(); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("stopped status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func waitAppLifecycleReady(t *testing.T, lifecycle *components.Lifecycle) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("lifecycle did not become ready")
		case <-ticker.C:
			if lifecycle.Ready() {
				return
			}
		}
	}
}

func TestDatabaseErrorsRedactSecrets(t *testing.T) {
	t.Parallel()
	raw := "postgres://alice:very-secret@example.invalid/etherview"
	got := redactDatabaseError(errors.New("could not connect using "+raw+" password very-secret"), raw)
	if got == "" || containsAny(got, raw, "very-secret") {
		t.Fatalf("error was not redacted: %q", got)
	}
}

func TestPublicVerificationServiceHonorsSecuritySwitch(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	service := &verify.Service{}
	if got := publicVerificationService(cfg, service); got != nil {
		t.Fatalf("disabled public verification returned %p", got)
	}
	cfg.Security.PublicVerification = true
	if got := publicVerificationService(cfg, service); got != service {
		t.Fatalf("enabled public verification returned %p, want %p", got, service)
	}
}

func TestVerificationCompilerUsesCompleteConfiguration(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Verification.ExecutorPath = "/custom/runtime/etherview-solcjs"
	cfg.Verification.GeasPath = "/custom/bin/etherview-geas-compiler"
	cfg.Verification.CacheDirectory = "/custom/cache"
	cfg.Verification.Timeout = 17 * time.Second
	cfg.Verification.MaxInputBytes = 1234
	cfg.Verification.MaxOutputBytes = 5678
	cfg.Verification.UnsafeAllowPrivateDownloadNetworks = true

	installLocker := appCompilerCacheInstallLocker{}
	router, err := verificationCompiler(cfg, &verify.CompilerCatalog{}, installLocker)
	if err != nil {
		t.Fatal(err)
	}
	solcJS := router.SolcJS
	if solcJS.ExecutorPath != cfg.Verification.ExecutorPath ||
		solcJS.Timeout != cfg.Verification.Timeout ||
		solcJS.MaxInputBytes != cfg.Verification.MaxInputBytes ||
		solcJS.MaxOutputBytes != cfg.Verification.MaxOutputBytes {
		t.Fatalf("verification compiler configuration = %#v", solcJS)
	}
	if solcJS.Cache == nil ||
		solcJS.Cache.Root != cfg.Verification.CacheDirectory ||
		solcJS.Cache.Timeout != cfg.Verification.Timeout ||
		solcJS.Cache.UnsafeAllowPrivateNetworks != cfg.Verification.UnsafeAllowPrivateDownloadNetworks ||
		solcJS.Cache.InstallLocker == nil {
		t.Fatalf("verification compiler cache configuration = %#v", solcJS.Cache)
	}
	if router.Geas == nil || router.Geas.Path != cfg.Verification.GeasPath ||
		router.Geas.Timeout != cfg.Verification.Timeout ||
		router.Geas.MaxInputBytes != cfg.Verification.MaxInputBytes ||
		router.Geas.MaxOutputBytes != cfg.Verification.MaxOutputBytes {
		t.Fatalf("Geas compiler configuration = %#v", router.Geas)
	}

	if _, err := verificationCompiler(cfg, nil, installLocker); err == nil ||
		!strings.Contains(err.Error(), "catalog is unavailable") {
		t.Fatalf("nil verification catalog error = %v", err)
	}
	if _, err := verificationCompiler(cfg, &verify.CompilerCatalog{}, nil); err == nil ||
		!strings.Contains(err.Error(), "install locker is unavailable") {
		t.Fatalf("nil compiler cache install locker error = %v", err)
	}
}

func TestVerificationAssemblyRejectsMissingCompilerRuntime(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Features.Verification = true
	cfg.Verification.ExecutorPath = filepath.Join(t.TempDir(), "etherview-solcjs")
	assembly := runtimeAssembly{
		ctx: t.Context(), cfg: cfg, db: &pgxpool.Pool{},
		roleSet:           map[components.Role]bool{components.RoleVerification: true},
		componentRegistry: components.NewRegistry(),
		compilerCatalog:   &verify.CompilerCatalog{},
	}
	if err := assembly.registerVerificationComponents(); err == nil || !strings.Contains(err.Error(), "validate verification compiler runtime") {
		t.Fatalf("expected startup to reject the missing compiler runtime, got %v", err)
	}
}

func TestDisabledVerificationAndSourcifyRemainAbsentCapabilities(t *testing.T) {
	t.Parallel()
	var disabledVerification *verify.Service
	reader, submitter, compatibility := verificationCapabilityInterfaces(
		disabledVerification,
		disabledVerification,
	)
	if reader != nil || submitter != nil || compatibility != nil {
		t.Fatalf(
			"typed nil leaked across capability interfaces: reader=%T submitter=%T compatibility=%T",
			reader,
			submitter,
			compatibility,
		)
	}
	readOnlyVerification := &verify.Service{}
	reader, submitter, compatibility = verificationCapabilityInterfaces(readOnlyVerification, nil)
	if reader == nil || submitter != nil || compatibility != nil {
		t.Fatalf(
			"read-only verification capability mismatch: reader=%T submitter=%T compatibility=%T",
			reader,
			submitter,
			compatibility,
		)
	}

	handler, err := httpapi.New(httpapi.Options{
		Config:                config.Default(),
		Reader:                &appStatusReader{},
		VerificationReader:    reader,
		VerificationSubmitter: submitter,
		VerificationTargets:   verify.TargetResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	if recorder.Code != http.StatusOK ||
		!strings.Contains(recorder.Body.String(), `"verification":false`) ||
		!strings.Contains(recorder.Body.String(), `"sourcify":false`) {
		t.Fatalf("config status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSourcifyClientHonorsFeatureSwitchAndBounds(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	client, err := sourcifyClient(cfg)
	if err != nil || client != nil {
		t.Fatalf("disabled Sourcify client=%p error=%v", client, err)
	}
	cfg.Features.Sourcify = true
	client, err = sourcifyClient(cfg)
	if err != nil || client == nil {
		t.Fatalf("enabled Sourcify client=%p error=%v", client, err)
	}
	cfg.Sourcify.MaxResponseBytes = 64<<20 + 1
	if _, err := sourcifyClient(cfg); err == nil || !strings.Contains(err.Error(), "response limit") {
		t.Fatalf("unexpected propagated Sourcify bound error: %v", err)
	}
}

func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if candidate != "" && len(value) >= len(candidate) {
			for index := 0; index+len(candidate) <= len(value); index++ {
				if value[index:index+len(candidate)] == candidate {
					return true
				}
			}
		}
	}
	return false
}

type appMaintenanceRepository struct{}

func (*appMaintenanceRepository) Claim(context.Context, string) (maintenance.Lease, bool, error) {
	return maintenance.Lease{}, false, nil
}
func (*appMaintenanceRepository) GuardFinalized(context.Context, maintenance.Lease) error {
	return nil
}
func (*appMaintenanceRepository) Complete(context.Context, maintenance.Lease) error { return nil }
func (*appMaintenanceRepository) Fail(context.Context, maintenance.Lease, error) error {
	return nil
}
func (*appMaintenanceRepository) Release(context.Context, maintenance.Lease) error { return nil }

type appRangeExecutor struct{}

func (*appRangeExecutor) Repair(context.Context, maintenance.Request) error  { return nil }
func (*appRangeExecutor) Reindex(context.Context, maintenance.Request) error { return nil }

func TestRegisterMaintenanceWorkersUsesUniqueRealDurableWorkers(t *testing.T) {
	t.Parallel()
	registry := components.NewRegistry()
	if err := registerMaintenanceWorkers(
		registry,
		&appMaintenanceRepository{},
		&appRangeExecutor{},
		3,
		maintenance.WorkerOptions{},
	); err != nil {
		t.Fatal(err)
	}
	services, err := registry.Build([]components.Role{components.RoleMaintenance})
	if err != nil {
		t.Fatal(err)
	}
	if len(services) != 3 {
		t.Fatalf("services=%d", len(services))
	}
	for index, service := range services {
		if _, ok := service.(*maintenance.Worker); !ok {
			t.Fatalf("maintenance service type=%T", service)
		}
		wantName := indexedWorkerName("maintenance-worker", index)
		if service.Name() != wantName {
			t.Fatalf("maintenance service name=%q, want %q", service.Name(), wantName)
		}
	}
}

func TestRuntimeWorkerIDPreservesUniqueIndexedSuffix(t *testing.T) {
	t.Parallel()
	host := strings.Repeat("h", 256)
	first := runtimeWorkerIDForHost(host, 1234, indexedWorkerName("enrich", 0))
	second := runtimeWorkerIDForHost(host, 1234, indexedWorkerName("enrich", 1))
	if len(first) != 128 || len(second) != 128 {
		t.Fatalf("worker ID lengths=%d,%d", len(first), len(second))
	}
	if first == second || !strings.HasSuffix(first, "-1234-enrich-01") ||
		!strings.HasSuffix(second, "-1234-enrich-02") {
		t.Fatalf("worker IDs lost unique suffix: %q %q", first, second)
	}
}

type appCatalogCleaner struct {
	calls chan struct{}
	err   error
}

func (cleaner *appCatalogCleaner) Sweep(context.Context, uint64, int, time.Time) (maintenance.CatalogCleanupResult, error) {
	select {
	case cleaner.calls <- struct{}{}:
	default:
	}
	return maintenance.CatalogCleanupResult{}, cleaner.err
}

func TestCatalogHousekeeperRegistrationReadinessAndShutdown(t *testing.T) {
	t.Parallel()
	cleaner := &appCatalogCleaner{calls: make(chan struct{}, 1), err: errors.New("database secret")}
	registry := components.NewRegistry()
	if err := registerCatalogHousekeeper(registry, cleaner, nil, maintenance.CatalogHousekeeperOptions{
		ChainID: 1, Interval: 50 * time.Millisecond, RetryInterval: time.Millisecond,
		AdapterDeleteBatch: 1,
	}); err != nil {
		t.Fatal(err)
	}
	services, err := registry.Build([]components.Role{components.RoleMaintenance})
	if err != nil {
		t.Fatal(err)
	}
	if len(services) != 1 {
		t.Fatalf("services=%d", len(services))
	}
	if _, ok := services[0].(*maintenance.CatalogHousekeeper); !ok {
		t.Fatalf("catalog housekeeper service type=%T", services[0])
	}
	if services[0].Name() != "catalog-maintenance" {
		t.Fatalf("catalog housekeeper service name=%q", services[0].Name())
	}

	lifecycle := components.NewLifecycle()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- components.RunWithOptions(ctx, services, components.RunOptions{
			Lifecycle: lifecycle, ShutdownTimeout: time.Second,
		})
	}()
	waitAppLifecycleReady(t, lifecycle)
	select {
	case <-cleaner.calls:
	case <-time.After(time.Second):
		t.Fatal("catalog housekeeper did not attempt an immediate sweep")
	}
	if !lifecycle.Ready() {
		t.Fatal("retryable catalog cleanup failure withdrew readiness")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful catalog housekeeper shutdown: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("catalog housekeeper did not stop with the supervisor")
	}
	if lifecycle.Ready() {
		t.Fatal("catalog housekeeper lifecycle remained ready after shutdown")
	}
}

func TestOnlyMissingRejectsOtherOperationsBeforeOpeningDatabase(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ operation, stage string }{{"repair", "core"}, {"reindex", "state_diff"}} {
		err := new(Backend).Repair(t.Context(), config.Default(), test.operation, []string{"--stage", test.stage, "--only-missing", "--from", "1", "--to", "2", "--reason", "fill gaps"})
		if !errors.Is(err, maintenance.ErrInvalidRequest) {
			t.Fatalf("%s %s accepted: %v", test.operation, test.stage, err)
		}
	}
}

func TestValidateMaintenanceOperationStage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		operation string
		stage     string
		valid     bool
	}{
		{"repair", "core", true},
		{"repair", "token", false},
		{"reindex", "token", true},
		{"reindex", "native_balance", true},
		{"reindex", "stats", true},
		{"reindex", "trace", true},
		{"reindex", "holder", false},
		{"reindex", "core", false},
		{"reindex", "", false},
		{"unknown", "core", false},
	} {
		err := maintenance.ValidateOperationStage(maintenance.Operation(test.operation), test.stage, false, false)
		if (err == nil) != test.valid {
			t.Fatalf("operation=%q stage=%q valid=%v error=%v", test.operation, test.stage, test.valid, err)
		}
	}
}

func TestBrowserPushComponentRoleBoundary(t *testing.T) {
	cfg := config.Default()
	cfg.Features.UserAuth = true
	cfg.Push.Enabled = true
	for _, role := range []components.Role{components.RoleAPI, components.RoleSync, components.RoleEnrich, components.RoleMaintenance} {
		keys := productionComponentKeys(cfg, []components.Role{role}, false)
		if slices.Contains(keys, "43-browser-push") != (role == components.RoleMaintenance) {
			t.Fatalf("unexpected push component role=%s keys=%v", role, keys)
		}
	}
}

func (executor *appRangeExecutor) Bind(maintenance.Lease) (maintenance.RangeExecutor, error) {
	return executor, nil
}
