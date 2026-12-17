package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/islishude/etherview/internal/components"
)

func applyRoleEnvironment(cfg *Config, lookup func(string) (string, bool), forcedRoles []string) (bool, error) {
	for _, removed := range []string{
		"COMPILER_SANDBOX",
		"TURNSTILE_VERIFICATION_ENABLED",
		"TURNSTILE_CSV_EXPORT_ENABLED",
		"FEATURE_X402_BILLING",
		"X402_NETWORK",
		"X402_ASSET",
		"X402_ASSET_DECIMALS",
		"X402_ASSET_EIP712_NAME",
		"X402_ASSET_EIP712_VERSION",
		"X402_RECIPIENT",
		"X402_MINIMUM_TOPUP_AMOUNT_ATOMIC",
		"X402_MAXIMUM_TOPUP_AMOUNT_ATOMIC",
		"X402_ASSET_TRANSFER_METHODS",
		"X402_FACILITATOR_URL",

		"X402_COARSE_IP_RATE",
		"X402_COARSE_IP_BURST",
		"X402_MAX_BUFFERED_RESPONSE_BYTES",
		"X402_MAX_CAPTURED_HEADER_BYTES",
		"VERIFICATION_RUNNER_ENDPOINT",
		"VERIFICATION_RUNNER_IMAGE",
	} {
		if _, exists := lookup(envPrefix + removed); exists {
			return false, fmt.Errorf("%s%s is no longer supported", envPrefix, removed)
		}
	}
	if err := setBool(lookup, "FEATURE_USER_AUTH", &cfg.Features.UserAuth); err != nil {
		return false, err
	}
	if err := setBool(lookup, "FEATURE_USER_API_KEYS", &cfg.Features.UserAPIKeys); err != nil {
		return false, err
	}
	if err := setBool(lookup, "FEATURE_API_BILLING", &cfg.Features.APIBilling); err != nil {
		return false, err
	}
	if err := setBool(lookup, "FEATURE_X402_TOPUPS", &cfg.Features.X402Topups); err != nil {
		return false, err
	}
	if forcedRoles != nil {
		cfg.Runtime.Roles = slices.Clone(forcedRoles)
	} else if value, ok := lookup(envPrefix + "ROLES"); ok {
		cfg.Runtime.Roles = strings.Split(value, ",")
	}
	roles, err := components.ParseRoles(cfg.Runtime.Roles)
	if err != nil {
		return false, err
	}
	apiRole := slices.Contains(roles, components.RoleAPI)
	return apiRole, nil
}

func applySecretEnvironment(cfg *Config, lookup func(string) (string, bool), readFile func(string) ([]byte, error), apiRole bool) error {
	if err := setBool(lookup, "TURNSTILE_ENABLED", &cfg.Turnstile.Enabled); err != nil {
		return err
	}
	setString(lookup, "TURNSTILE_SITE_KEY", &cfg.Turnstile.SiteKey)
	cfg.Turnstile.SecretKey = ""
	if apiRole && cfg.Turnstile.Enabled {
		key, err := lookupValueOrFile("TURNSTILE_SECRET_KEY", lookup, readFile)
		if err != nil {
			return err
		}
		cfg.Turnstile.SecretKey = key
	}
	if err := setBool(lookup, "PUSH_ENABLED", &cfg.Push.Enabled); err != nil {
		return err
	}
	setString(lookup, "PUSH_PUBLIC_KEY", &cfg.Push.PublicKey)
	setString(lookup, "PUSH_CONTACT", &cfg.Push.Contact)
	if err := setBool(lookup, "PUSH_UNSAFE_ALLOW_PRIVATE_NETWORKS", &cfg.Push.UnsafeAllowPrivateNetworks); err != nil {
		return err
	}
	roles, _ := components.ParseRoles(cfg.Runtime.Roles)
	if cfg.Push.Enabled && slices.Contains(roles, components.RoleMaintenance) {
		key, err := lookupValueOrFile("PUSH_PRIVATE_KEY", lookup, readFile)
		if err != nil {
			return err
		}
		cfg.Push.PrivateKey = key
	}
	secret, err := lookupValueOrFile("DATABASE_URL", lookup, readFile)
	if err != nil {
		return err
	}
	if secret != "" {
		cfg.Database.URL = secret
	}
	secretRead, err := lookupValueOrFile("DATABASE_READ_URL", lookup, readFile)
	if err != nil {
		return err
	}
	if secretRead != "" {
		cfg.Database.ReadURL = secretRead
	}
	setString(lookup, "SERVER_ADDRESS", &cfg.Server.Address)
	setString(lookup, "SERVER_METRICS_ADDRESS", &cfg.Server.MetricsAddress)
	setString(lookup, "SERVER_PUBLIC_URL", &cfg.Server.PublicURL)
	setString(lookup, "SERVER_TLS_CERT_FILE", &cfg.Server.TLSCertFile)
	setString(lookup, "SERVER_TLS_KEY_FILE", &cfg.Server.TLSKeyFile)
	setString(lookup, "CHAIN_GENESIS_HASH", &cfg.Chain.GenesisHash)
	setString(lookup, "CHAIN_GENESIS_FILE", &cfg.Chain.GenesisFile)
	setString(lookup, "CHAIN_GENESIS_URL", &cfg.Chain.GenesisURL)
	setString(lookup, "CHAIN_GENESIS_SHA256", &cfg.Chain.GenesisSHA256)
	setString(lookup, "CHAIN_NAME", &cfg.Chain.Name)
	setString(lookup, "CHAIN_NATIVE_SYMBOL", &cfg.Chain.NativeSymbol)
	setString(lookup, "CHAIN_NATIVE_NAME", &cfg.Chain.NativeName)
	if value, ok := lookup(envPrefix + "WALLET_ADD_CHAIN_RPC_URLS"); ok {
		cfg.Wallet.AddChain.RPCURLs = splitCSV(value)
	}
	if value, ok := lookup(envPrefix + "WALLET_ADD_CHAIN_BLOCK_EXPLORER_URLS"); ok {
		cfg.Wallet.AddChain.BlockExplorerURLs = splitCSV(value)
	}
	if value, ok := lookup(envPrefix + "WALLET_ADD_CHAIN_ICON_URLS"); ok {
		cfg.Wallet.AddChain.IconURLs = splitCSV(value)
	}
	if apiRole || slices.Contains(roles, components.RoleVerification) {
		pepper, err := lookupValueOrFile("API_KEY_PEPPER", lookup, readFile)
		if err != nil {
			return err
		}
		if pepper != "" {
			cfg.Security.APIKeyPepper = pepper
		}
	} else {
		cfg.Security.APIKeyPepper = ""
	}
	if apiRole && cfg.Features.UserAuth {
		sessionPepper, err := lookupValueOrFile("SESSION_PEPPER", lookup, readFile)
		if err != nil {
			return err
		}
		if sessionPepper != "" {
			cfg.UserAuth.SessionPepper = sessionPepper
		}
	}
	if apiRole && cfg.Features.X402Topups {
		fingerprintPepper, err := lookupValueOrFile("X402_FINGERPRINT_PEPPER", lookup, readFile)
		if err != nil {
			return err
		}
		if fingerprintPepper != "" {
			cfg.Billing.FingerprintPepper = fingerprintPepper
		}
		headersJSON, err := lookupValueOrFile("X402_FACILITATOR_HEADERS", lookup, readFile)
		if err != nil {
			return err
		}
		if headersJSON != "" {
			headers, err := parsePaymentHeaders(headersJSON)
			if err != nil {
				return err
			}
			cfg.Billing.FacilitatorHeaders = headers
		}
	}
	return nil
}

func applyStringEnvironment(cfg *Config, lookup func(string) (string, bool), readFile func(string) ([]byte, error), apiRole bool) error {
	setString(lookup, "COMPILER_CACHE_DIRECTORY", &cfg.Verification.CacheDirectory)
	setString(lookup, "VERIFICATION_EXECUTOR_PATH", &cfg.Verification.ExecutorPath)
	setString(lookup, "VERIFICATION_GEAS_PATH", &cfg.Verification.GeasPath)
	if value, ok := lookup(envPrefix + "VERIFICATION_SOLIDITY_CATALOG_URL"); ok {
		if value = strings.TrimSpace(value); value != "" {
			cfg.Verification.CatalogURLs["solidity"] = value
		}
	}
	if value, ok := lookup(envPrefix + "VERIFICATION_ALLOWED_DOWNLOAD_ORIGINS"); ok {
		cfg.Verification.AllowedDownloadOrigins = splitCSV(value)
	}
	setString(lookup, "BYTECODE_DB_BASE_URL", &cfg.BytecodeDB.BaseURL)
	setString(lookup, "SOURCIFY_BASE_URL", &cfg.Sourcify.BaseURL)
	setString(lookup, "OBSERVABILITY_ENVIRONMENT", &cfg.Observability.Environment)
	setExactString(lookup, "LOG_LEVEL", &cfg.Observability.LogLevel)
	setExactString(lookup, "LOG_FORMAT", &cfg.Observability.LogFormat)
	setString(lookup, "OTLP_TRACE_ENDPOINT", &cfg.Observability.OTLPTraceEndpoint)
	for name, target := range map[string]*string{
		"NATS_URL":    &cfg.Adapters.NATSURL,
		"REDIS_URL":   &cfg.Adapters.RedisURL,
		"S3_ENDPOINT": &cfg.Adapters.S3Endpoint,
	} {
		value, err := lookupValueOrFile(name, lookup, readFile)
		if err != nil {
			return err
		}
		if value != "" {
			*target = value
		}
	}
	if apiRole && cfg.Adapters.S3Endpoint != "" {
		for name, target := range map[string]*string{
			"S3_ACCESS_KEY":    &cfg.Adapters.S3AccessKey,
			"S3_SECRET_KEY":    &cfg.Adapters.S3SecretKey,
			"S3_SESSION_TOKEN": &cfg.Adapters.S3SessionToken,
		} {
			value, err := lookupValueOrFile(name, lookup, readFile)
			if err != nil {
				return err
			}
			if value != "" {
				*target = value
			}
		}
	} else {
		cfg.Adapters.S3AccessKey = ""
		cfg.Adapters.S3SecretKey = ""
		cfg.Adapters.S3SessionToken = ""
	}
	setString(lookup, "ADAPTER_NAMESPACE", &cfg.Adapters.Namespace)
	setString(lookup, "S3_BUCKET", &cfg.Adapters.S3Bucket)
	setString(lookup, "S3_PREFIX", &cfg.Adapters.S3Prefix)
	setString(lookup, "S3_REGION", &cfg.Adapters.S3Region)
	setString(lookup, "PRICE_BASE_URL", &cfg.Adapters.PriceBaseURL)
	setString(lookup, "ENS_POLICY_DIGEST", &cfg.ENS.PolicyDigest)
	setString(lookup, "ENS_MANIFEST", &cfg.ENS.Manifest)
	setString(lookup, "DEFI_MANIFEST", &cfg.DeFi.Manifest)
	setString(lookup, "METADATA_IPFS_GATEWAY", &cfg.Metadata.IPFSGateway)
	if value, ok := lookup(envPrefix + "METADATA_IMAGE_NAVIGATION_ALLOWED_ORIGINS"); ok {
		cfg.Metadata.ImageNavigationAllowedOrigins = splitCSV(value)
	}
	if value, ok := lookup(envPrefix + "ERC4337_ENTRY_POINTS"); ok && strings.TrimSpace(value) != "" {
		entries, err := parseERC4337EntryPoints(value)
		if err != nil {
			return err
		}
		cfg.ERC4337.EntryPoints = entries
	}
	if value, ok := lookup(envPrefix + "ENS_GATEWAYS"); ok {
		cfg.ENS.Gateways = splitCSV(value)
	}
	return nil
}

func parseERC4337EntryPoints(value string) ([]ERC4337EntryPointConfig, error) {
	if len(value) > 16<<10 {
		return nil, errors.New("ETHERVIEW_ERC4337_ENTRY_POINTS exceeds 16384 bytes")
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	var entries []ERC4337EntryPointConfig
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("ETHERVIEW_ERC4337_ENTRY_POINTS must be a JSON array: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("ETHERVIEW_ERC4337_ENTRY_POINTS contains trailing data")
	}
	return entries, nil
}

func applyNumericEnvironment(cfg *Config, lookup func(string) (string, bool)) error {
	if err := setInt(lookup, "BYTECODE_DB_MAX_CONCURRENCY", &cfg.BytecodeDB.MaxConcurrency); err != nil {
		return err
	}
	if err := setInt64(lookup, "BYTECODE_DB_MAX_RESPONSE_BYTES", &cfg.BytecodeDB.MaxResponseBytes); err != nil {
		return err
	}
	if err := setUint64(lookup, "CHAIN_ID", &cfg.Chain.ID); err != nil {
		return err
	}
	if err := setUint64(lookup, "CHAIN_START_BLOCK", &cfg.Chain.StartBlock); err != nil {
		return err
	}
	if err := setUint64(lookup, "CHAIN_MAX_REORG_DEPTH", &cfg.Chain.MaxReorgDepth); err != nil {
		return err
	}
	if err := setUint8(lookup, "CHAIN_NATIVE_DECIMALS", &cfg.Chain.NativeDecimals); err != nil {
		return err
	}

	if err := setInt32(lookup, "DATABASE_MAX_CONNECTIONS", &cfg.Database.MaxConnections); err != nil {
		return err
	}
	if err := setInt32(lookup, "DATABASE_MIN_CONNECTIONS", &cfg.Database.MinConnections); err != nil {
		return err
	}
	if err := setInt32(lookup, "DATABASE_READ_MAX_CONNECTIONS", &cfg.Database.ReadMaxConnections); err != nil {
		return err
	}
	if err := setInt32(lookup, "DATABASE_READ_MIN_CONNECTIONS", &cfg.Database.ReadMinConnections); err != nil {
		return err
	}
	if err := setInt(lookup, "RPC_BATCH_SIZE", &cfg.RPC.BatchSize); err != nil {
		return err
	}
	if err := setInt(lookup, "WORKER_COUNT", &cfg.Runtime.WorkerCount); err != nil {
		return err
	}
	if err := setInt(lookup, "BACKFILL_WORKERS", &cfg.Runtime.BackfillWorkers); err != nil {
		return err
	}
	if err := setInt(lookup, "BACKFILL_BATCH_BLOCKS", &cfg.Runtime.BackfillBatchBlocks); err != nil {
		return err
	}
	if err := setInt64(lookup, "BACKFILL_BATCH_BYTES", &cfg.Runtime.BackfillBatchBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "BACKFILL_BATCH_ROWS", &cfg.Runtime.BackfillBatchRows); err != nil {
		return err
	}
	if err := setInt(lookup, "MEMPOOL_MAX_TRANSACTIONS", &cfg.Mempool.MaxTransactions); err != nil {
		return err
	}
	if err := setInt(lookup, "MEMPOOL_MAX_RESPONSE_BYTES", &cfg.Mempool.MaxResponseBytes); err != nil {
		return err
	}
	if err := setInt64(lookup, "MAINTENANCE_SEARCH_RETENTION_GENERATIONS", &cfg.Maintenance.SearchRetentionGenerations); err != nil {
		return err
	}
	if err := setInt(lookup, "MAINTENANCE_ADAPTER_DELETE_BATCH", &cfg.Maintenance.AdapterDeleteBatch); err != nil {
		return err
	}
	if err := setInt(lookup, "METADATA_MAX_DOCUMENT_BYTES", &cfg.Metadata.MaxDocumentBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "METADATA_MAX_REDIRECTS", &cfg.Metadata.MaxRedirects); err != nil {
		return err
	}
	if err := setInt(lookup, "ADAPTER_MAX_RESPONSE_BYTES", &cfg.Adapters.MaxResponseBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "ADAPTER_MAX_REDIRECTS", &cfg.Adapters.MaxRedirects); err != nil {
		return err
	}
	if err := setInt64(lookup, "ENS_MAX_RESPONSE_BYTES", &cfg.ENS.MaxResponseBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "ENS_MAX_CCIP_DEPTH", &cfg.ENS.MaxCCIPDepth); err != nil {
		return err
	}
	if err := setInt(lookup, "ENS_MAX_BATCH_ADDRESSES", &cfg.ENS.MaxBatchAddresses); err != nil {
		return err
	}
	if err := setInt(lookup, "ENS_MAX_CONCURRENCY", &cfg.ENS.MaxConcurrency); err != nil {
		return err
	}
	if err := setInt64(lookup, "S3_MAX_OBJECT_BYTES", &cfg.Adapters.S3MaxObjectBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "INGRESS_RATE", &cfg.Security.IngressRate); err != nil {
		return err
	}
	if err := setInt(lookup, "INGRESS_BURST", &cfg.Security.IngressBurst); err != nil {
		return err
	}
	if err := setInt(lookup, "SSE_MAX_CONNECTIONS", &cfg.Security.SSEMaxConnections); err != nil {
		return err
	}
	if err := setInt(lookup, "SSE_MAX_CONNECTIONS_PER_CLIENT", &cfg.Security.SSEMaxConnectionsPerClient); err != nil {
		return err
	}
	if err := setInt(lookup, "ANONYMOUS_RATE", &cfg.Security.AnonymousRate); err != nil {
		return err
	}
	if err := setInt(lookup, "ANONYMOUS_BURST", &cfg.Security.AnonymousBurst); err != nil {
		return err
	}
	if err := setInt(lookup, "USER_AUTH_API_KEY_RATE", &cfg.UserAuth.APIKeyRate); err != nil {
		return err
	}
	if err := setInt(lookup, "USER_AUTH_API_KEY_BURST", &cfg.UserAuth.APIKeyBurst); err != nil {
		return err
	}
	if err := setInt(lookup, "USER_AUTH_MAX_ACTIVE_API_KEYS", &cfg.UserAuth.MaxActiveAPIKeys); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_REQUEST_BYTES", &cfg.Verification.MaxRequestBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_JOB_BYTES", &cfg.Verification.MaxJobBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_QUEUED_JOBS", &cfg.Verification.MaxQueuedJobs); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_QUEUED_BYTES", &cfg.Verification.MaxQueuedBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_USER_JOBS", &cfg.Verification.MaxUserJobs); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_INPUT_BYTES", &cfg.Verification.MaxInputBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_MAX_OUTPUT_BYTES", &cfg.Verification.MaxOutputBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "VERIFICATION_WORKER_COUNT", &cfg.Verification.WorkerCount); err != nil {
		return err
	}
	if err := setBool(lookup, "DERIVED_VERIFY_ENABLED", &cfg.Verification.DerivedEnabled); err != nil {
		return err
	}
	if err := setBool(lookup, "DERIVED_VERIFY_BACKFILL_ENABLED", &cfg.Verification.DerivedBackfillEnabled); err != nil {
		return err
	}
	if err := setBool(lookup, "DERIVED_VERIFY_FORWARD_ENABLED", &cfg.Verification.DerivedForwardEnabled); err != nil {
		return err
	}
	if err := setInt(lookup, "DERIVED_VERIFY_WORKER_COUNT", &cfg.Verification.DerivedWorkerCount); err != nil {
		return err
	}
	if err := setInt(lookup, "DERIVED_VERIFY_MAX_TRACES_PER_SCAN", &cfg.Verification.DerivedMaxTracesPerScan); err != nil {
		return err
	}
	if err := setDuration(lookup, "VERIFICATION_CATALOG_REFRESH_INTERVAL", &cfg.Verification.CatalogRefreshInterval); err != nil {
		return err
	}
	if err := setDuration(lookup, "VERIFICATION_CATALOG_MAX_STALENESS", &cfg.Verification.CatalogMaxStaleness); err != nil {
		return err
	}
	if err := setInt(lookup, "SOURCIFY_MAX_REQUEST_BYTES", &cfg.Sourcify.MaxRequestBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "SOURCIFY_ATTEMPTS", &cfg.Sourcify.Attempts); err != nil {
		return err
	}
	if err := setInt(lookup, "SOURCIFY_MAX_POLLS", &cfg.Sourcify.MaxPolls); err != nil {
		return err
	}
	if err := setInt(lookup, "X402_MAX_PAYMENT_HEADER_BYTES", &cfg.Billing.MaxPaymentHeaderBytes); err != nil {
		return err
	}
	if err := setInt(lookup, "BILLING_MAX_CAPTURED_HEADER_BYTES", &cfg.Billing.MaxCapturedHeaderBytes); err != nil {
		return err
	}
	if err := setInt64(lookup, "SOURCIFY_MAX_RESPONSE_BYTES", &cfg.Sourcify.MaxResponseBytes); err != nil {
		return err
	}
	if err := setInt64(lookup, "X402_FACILITATOR_MAX_RESPONSE_BYTES", &cfg.Billing.FacilitatorMaxResponseBytes); err != nil {
		return err
	}
	if err := setInt64(lookup, "BILLING_MAX_BUFFERED_RESPONSE_BYTES", &cfg.Billing.MaxBufferedResponseBytes); err != nil {
		return err
	}
	if err := setFloat64(lookup, "TRACE_SAMPLE_RATIO", &cfg.Observability.TraceSampleRatio); err != nil {
		return err
	}
	return nil
}

func applyDurationEnvironment(cfg *Config, lookup func(string) (string, bool)) error {
	for name, target := range map[string]*time.Duration{
		"SERVER_SHUTDOWN_TIMEOUT":        &cfg.Server.ShutdownTimeout,
		"SERVER_READ_TIMEOUT":            &cfg.Server.ReadTimeout,
		"SERVER_WRITE_TIMEOUT":           &cfg.Server.WriteTimeout,
		"SERVER_REQUEST_TIMEOUT":         &cfg.Server.RequestTimeout,
		"SERVER_PAYMENT_REQUEST_TIMEOUT": &cfg.Server.PaymentRequestTimeout,
		"DATABASE_CONNECT_TIMEOUT":       &cfg.Database.ConnectTimeout,
		"DATABASE_STATEMENT_TIMEOUT":     &cfg.Database.StatementTimeout,
		"RPC_REQUEST_TIMEOUT":            &cfg.RPC.RequestTimeout,
		"CHAIN_GENESIS_FETCH_TIMEOUT":    &cfg.Chain.GenesisFetchTimeout,
		"POLL_INTERVAL":                  &cfg.Runtime.PollInterval,
		"LEASE_DURATION":                 &cfg.Runtime.LeaseDuration,
		"MEMPOOL_POLL_INTERVAL":          &cfg.Mempool.PollInterval,
		"MEMPOOL_RETENTION":              &cfg.Mempool.Retention,
		"MAINTENANCE_INTERVAL":           &cfg.Maintenance.Interval,
		"METADATA_FETCH_TIMEOUT":         &cfg.Metadata.FetchTimeout,
		"ADAPTER_FETCH_TIMEOUT":          &cfg.Adapters.FetchTimeout,
		"ADAPTER_CONNECT_TIMEOUT":        &cfg.Adapters.ConnectTimeout,
		"ADAPTER_OPERATION_TIMEOUT":      &cfg.Adapters.OperationTimeout,
		"REDIS_CACHE_TTL":                &cfg.Adapters.RedisCacheTTL,
		"ADAPTER_PRICE_FRESHNESS":        &cfg.Adapters.PriceFreshness,
		"ADAPTER_FAILURE_TTL":            &cfg.Adapters.FailureTTL,
		"ENS_RESOLUTION_FRESHNESS":       &cfg.ENS.ResolutionFreshness,
		"ENS_SNAPSHOT_TTL":               &cfg.ENS.SnapshotTTL,
		"ENS_FAILURE_TTL":                &cfg.ENS.FailureTTL,
		"ENS_REQUEST_TIMEOUT":            &cfg.ENS.RequestTimeout,
		"VERIFICATION_TIMEOUT":           &cfg.Verification.Timeout,
		"BYTECODE_DB_TIMEOUT":            &cfg.BytecodeDB.Timeout,
		"BYTECODE_DB_REQUEST_INTERVAL":   &cfg.BytecodeDB.RequestInterval,
		"BYTECODE_DB_COOLDOWN":           &cfg.BytecodeDB.Cooldown,
		"SOURCIFY_TIMEOUT":               &cfg.Sourcify.Timeout,
		"SOURCIFY_POLL_INTERVAL":         &cfg.Sourcify.PollInterval,
		"TRACE_EXPORT_TIMEOUT":           &cfg.Observability.TraceExportTimeout,
		"METRICS_REFRESH_INTERVAL":       &cfg.Observability.MetricsRefreshInterval,
		"SYNC_PROGRESS_LOG_INTERVAL":     &cfg.Observability.SyncProgressLogInterval,
		"USER_AUTH_CHALLENGE_TTL":        &cfg.UserAuth.ChallengeTTL,
		"USER_AUTH_SESSION_TTL":          &cfg.UserAuth.SessionTTL,
		"USER_AUTH_LAST_USED_INTERVAL":   &cfg.UserAuth.LastUsedInterval,
		"X402_FACILITATOR_TIMEOUT":       &cfg.Billing.FacilitatorTimeout,
		"X402_REQUIREMENT_MAX_TIMEOUT":   &cfg.Billing.RequirementMaxTimeout,
		"X402_RESERVATION_TTL":           &cfg.Billing.ReservationTTL,
		"BILLING_TOPUP_INTENT_TTL":       &cfg.Billing.TopupIntentTTL,
		"BILLING_USAGE_RESERVATION_TTL":  &cfg.Billing.UsageReservationTTL,
	} {
		if err := setDuration(lookup, name, target); err != nil {
			return err
		}
	}
	return nil
}

func applyBooleanEnvironment(cfg *Config, lookup func(string) (string, bool)) error {
	for name, target := range map[string]*bool{
		"FEATURE_TRACE":                                       &cfg.Features.Trace,
		"FEATURE_STATE_DIFF":                                  &cfg.Features.StateDiff,
		"FEATURE_MEMPOOL":                                     &cfg.Features.Mempool,
		"FEATURE_HISTORICAL_STATE":                            &cfg.Features.HistoricalState,
		"FEATURE_VERIFICATION":                                &cfg.Features.Verification,
		"BYTECODE_DB_ENABLED":                                 &cfg.BytecodeDB.Enabled,
		"BYTECODE_DB_UNSAFE_ALLOW_PRIVATE_NETWORKS":           &cfg.BytecodeDB.UnsafeAllowPrivateNetworks,
		"FEATURE_SOURCIFY":                                    &cfg.Features.Sourcify,
		"SOURCIFY_UNSAFE_ALLOW_PRIVATE_NETWORKS":              &cfg.Sourcify.UnsafeAllowPrivateNetworks,
		"FEATURE_NFT_METADATA":                                &cfg.Features.NFTMetadata,
		"FEATURE_PRICING":                                     &cfg.Features.Pricing,
		"DEFI_ENABLED":                                        &cfg.DeFi.Enabled,
		"FEATURE_ENS":                                         &cfg.Features.ENS,
		"FEATURE_USER_OPERATIONS":                             &cfg.Features.UserOperations,
		"FEATURE_USER_AUTH":                                   &cfg.Features.UserAuth,
		"FEATURE_USER_API_KEYS":                               &cfg.Features.UserAPIKeys,
		"FEATURE_API_BILLING":                                 &cfg.Features.APIBilling,
		"FEATURE_X402_TOPUPS":                                 &cfg.Features.X402Topups,
		"FEATURE_SAFE_PROXY_DETECTION":                        &cfg.Features.SafeProxyDetection,
		"FEATURE_DIAMOND_PROXY_DETECTION":                     &cfg.Features.DiamondProxyDetection,
		"PUBLIC_VERIFICATION":                                 &cfg.Security.PublicVerification,
		"METADATA_UNSAFE_ALLOW_PRIVATE_NETWORKS":              &cfg.Metadata.UnsafeAllowPrivateNetworks,
		"VERIFICATION_UNSAFE_ALLOW_PRIVATE_DOWNLOAD_NETWORKS": &cfg.Verification.UnsafeAllowPrivateDownloadNetworks,
		"S3_PATH_STYLE":                                       &cfg.Adapters.S3PathStyle,
		"OTLP_TRACE_INSECURE":                                 &cfg.Observability.OTLPTraceInsecure,
	} {
		if err := setBool(lookup, name, target); err != nil {
			return err
		}
	}
	if value, ok := lookup(envPrefix + "ALLOWED_ORIGINS"); ok {
		cfg.Security.AllowedOrigins = splitCSV(value)
	}
	if value, ok := lookup(envPrefix + "TRUSTED_PROXIES"); ok {
		cfg.Security.TrustedProxies = splitCSV(value)
	}
	if value, ok := lookup(envPrefix + "X402_FACILITATOR_ALLOWED_CIDRS"); ok {
		cfg.Billing.FacilitatorAllowedCIDRs = splitCSV(value)
	}
	return nil
}

func applyRPCEnvironment(cfg *Config, lookup func(string) (string, bool), readFile func(string) ([]byte, error), _ bool) error {
	roles, err := components.ParseRoles(cfg.Runtime.Roles)
	if err != nil {
		return err
	}
	if !slices.Contains(roles, components.RoleSync) {
		cfg.RPC.Endpoints = nil
		return nil
	}
	rpcURLs, err := lookupValueOrFile("RPC_URLS", lookup, readFile)
	if err != nil {
		return err
	}
	if rpcURLs != "" {
		endpoints, err := parseEnvironmentRPCEndpoints(rpcURLs)
		if err != nil {
			return err
		}
		cfg.RPC.Endpoints = endpoints
	}
	return nil
}
