// Package apiops defines the single static identity, request schema, and
// billing metadata for native OpenAPI operations. HTTP routing and billing
// consume these values rather than infer policy from hostile request paths.
package apiops

import (
	"slices"
	"strings"
)

const DefaultBillableResponseBytes int64 = 8 << 20

type ID string

type ParameterLocation string

const (
	ParameterPath  ParameterLocation = "path"
	ParameterQuery ParameterLocation = "query"
)

type ParameterType string

const (
	ParameterBoolean         ParameterType = "boolean"
	ParameterAddress         ParameterType = "address"
	ParameterBillingState    ParameterType = "billing_state"
	ParameterBlockIdentifier ParameterType = "block_identifier"
	ParameterEVMNetwork      ParameterType = "evm_network"
	ParameterHash            ParameterType = "hash"
	ParameterInteger         ParameterType = "integer"
	ParameterOpaqueCursor    ParameterType = "opaque_cursor"
	ParameterRFC3339         ParameterType = "rfc3339"
	ParameterText            ParameterType = "text"
	ParameterUint256         ParameterType = "uint256"
	ParameterUUID            ParameterType = "uuid"
)

type RepetitionPolicy string

const (
	// RepetitionReject requires exactly one value whenever the parameter is
	// present. Path parameters are intrinsically singular but retain the same
	// explicit policy so the catalog has no implicit duplicate semantics.
	RepetitionReject RepetitionPolicy = "reject"
)

// ParameterSpec is the canonical resource schema for one path or query
// parameter. Bounds count UTF-8 bytes at the HTTP boundary. DefaultValue is
// meaningful only when HasDefault is true.
type ParameterSpec struct {
	Name         string
	In           ParameterLocation
	Type         ParameterType
	Required     bool
	Repetition   RepetitionPolicy
	HasDefault   bool
	DefaultValue string
	HasMinimum   bool
	Minimum      uint64
	HasMaximum   bool
	Maximum      uint64
	MinimumBytes int
	MaximumBytes int
	TrimSpace    bool
}

type Spec struct {
	ID          ID
	Method      string
	OpenAPIPath string
	MuxPattern  string
	Parameters  []ParameterSpec
	// BillingEligible describes legacy native payments. Prepaid developer
	// reads use Usage. The two payment mechanisms have separate ledgers.
	BillingEligible  bool
	Usage            Usage
	MaxResponseBytes int64
}

var catalog = []Spec{
	spec("submitBrowserAddressVerification", "POST", "/verification-jobs/local", false),
	spec("importBrowserSourcifyContract", "POST", "/verification-jobs/sourcify-import", false),
	spec("submitBrowserSourcifyVerification", "POST", "/verification-jobs/sourcify", false),
	spec("submitBrowserSourcifyFromEtherscan", "POST", "/verification-jobs/sourcify-from-etherscan", false),
	spec("getBrowserVerifierJob", "GET", "/verification-jobs/{id}", false, pathParameter("id", ParameterUUID)),
	spec("getStatus", "GET", "/status", false),
	spec("getPublicConfig", "GET", "/config", false),
	spec("listGenesisAccounts", "GET", "/genesis/accounts", false,
		cursorParameter(), limitParameter("25")),
	spec("createAuthChallenge", "POST", "/auth/challenge", false),
	spec("verifyAuthChallenge", "POST", "/auth/verify", false),
	spec("getAuthSession", "GET", "/auth/session", false),
	spec("logoutAuthSession", "POST", "/auth/logout", false),
	spec("getAdminOverview", "GET", "/admin/overview", false),
	spec("listCurrentUserWatches", "GET", "/users/me/watchlist", false),
	spec("createCurrentUserWatch", "POST", "/users/me/watchlist", false),
	spec("updateCurrentUserWatch", "PATCH", "/users/me/watchlist/{id}", false, watchResourceIDParameter()),
	spec("deleteCurrentUserWatch", "DELETE", "/users/me/watchlist/{id}", false, watchResourceIDParameter()),
	spec("listCurrentUserPushSubscriptions", "GET", "/users/me/push-subscriptions", false),
	spec("saveCurrentUserPushSubscription", "POST", "/users/me/push-subscriptions", false),
	spec("deleteCurrentUserPushSubscription", "DELETE", "/users/me/push-subscriptions/{id}", false, watchResourceIDParameter()),
	spec("exportCurrentUserAddressActivity", "POST", "/users/me/exports/address-activity", false),
	spec("listCurrentUserAPIKeys", "GET", "/users/me/api-keys", false,
		cursorParameter(), limitParameter("25")),
	spec("createCurrentUserAPIKey", "POST", "/users/me/api-keys", false),
	spec("rotateCurrentUserAPIKey", "POST", "/users/me/api-keys/{prefix}/rotate", false,
		pathParameter("prefix", ParameterText)),
	spec("deleteCurrentUserAPIKey", "DELETE", "/users/me/api-keys/{prefix}", false,
		pathParameter("prefix", ParameterText)),
	spec("revokeCurrentUserAPIKey", "POST", "/users/me/api-keys/{prefix}/revoke", false,
		pathParameter("prefix", ParameterText)),
	spec("listAdminUsers", "GET", "/admin/users", false,
		cursorParameter(), limitParameter("25"), boundedTextParameter("q", false, 0, 64, false)),
	spec("updateAdminUser", "PATCH", "/admin/users/{id}", false,
		pathParameter("id", ParameterUUID)),
	spec("revokeAdminUserSessions", "POST", "/admin/users/{id}/sessions/revoke", false,
		pathParameter("id", ParameterUUID)),
	spec("getBillingConfig", "GET", "/billing/config", false),
	spec("getCurrentBillingAccount", "GET", "/billing/account", false),
	spec("listCurrentBillingTopupIntents", "GET", "/billing/topup-intents", false,
		cursorParameter(), limitParameter("25")),
	spec("createBillingTopupIntent", "POST", "/billing/topup-intents", false),
	spec("getBillingTopupIntent", "GET", "/billing/topup-intents/{id}", false,
		pathParameter("id", ParameterUUID)),
	spec("payBillingTopupIntent", "POST", "/billing/topup-intents/{id}/pay", false,
		pathParameter("id", ParameterUUID)),
	spec("listCurrentUserBillingUsage", "GET", "/billing/usage", false,
		cursorParameter(), limitParameter("25")),
	spec("listCurrentUserBillingPayments", "GET", "/billing/payments", false,
		cursorParameter(), limitParameter("25")),
	spec("listAdminBillingPayments", "GET", "/admin/billing/payments", false,
		queryParameter("asset", ParameterAddress),
		cursorParameter(),
		queryParameter("from_time", ParameterRFC3339),
		limitParameter("25"),
		networkParameter(),
		boundedTextParameter("operation", false, 1, 128, false),
		queryParameter("state", ParameterBillingState),
		queryParameter("to_time", ParameterRFC3339)),
	spec("getAdminBillingSummary", "GET", "/admin/billing/summary", false,
		queryParameter("asset", ParameterAddress),
		queryParameter("from_time", ParameterRFC3339),
		networkParameter(),
		boundedTextParameter("operation", false, 1, 128, false),
		queryParameter("state", ParameterBillingState),
		queryParameter("to_time", ParameterRFC3339)),
	spec("listAdminBillingAccounts", "GET", "/admin/billing/accounts", false,
		cursorParameter(), limitParameter("25")),
	spec("adjustAdminBillingAccount", "POST", "/admin/billing/accounts/{id}/adjustments", false,
		pathParameter("id", ParameterUUID)),
	spec("listAdminBillingTopups", "GET", "/admin/billing/topups", false,
		cursorParameter(), limitParameter("25")),
	spec("listAdminBillingUsage", "GET", "/admin/billing/usage", false,
		cursorParameter(), limitParameter("25")),
	spec("getAdminPrepaidBillingSummary", "GET", "/admin/billing/prepaid-summary", false),
	spec("getBlockRequests", "GET", "/blocks/{id}/requests", false, pathParameter("id", ParameterBlockIdentifier), cursorParameter(), limitParameter("50"), queryParameter("request_type", ParameterText)),
	spec("getBlockConsensus", "GET", "/blocks/{id}/consensus", false, pathParameter("id", ParameterBlockIdentifier)),
	spec("getBlockBlobs", "GET", "/blocks/{id}/blobs", false, pathParameter("id", ParameterBlockIdentifier)),
	developerRead("listDeveloperTransactions", usage("account", "txlist", 5, "paged records or large artifact"), "/developer/transactions",
		activityParameters(
			queryParameter("from", ParameterAddress),
			queryParameter("to", ParameterAddress),
			queryParameter("operator", ParameterText),
		)...),
	developerRead("listDeveloperInternalTransactions", usage("account", "txlistinternal", 10, "derived joins, coverage checks or batch lookup"), "/developer/internal-transactions",
		activityParameters(
			queryParameter("from", ParameterAddress),
			queryParameter("to", ParameterAddress),
			queryParameter("operator", ParameterText),
			queryParameter("transaction_hash", ParameterHash),
		)...),
	developerRead("listDeveloperERC20Transfers", usage("account", "tokentx", 10, "derived joins, coverage checks or batch lookup"), "/developer/erc20-transfers",
		activityParameters(
			queryParameter("from", ParameterAddress),
			queryParameter("to", ParameterAddress),
			queryParameter("operator", ParameterText),
			queryParameter("contract", ParameterAddress),
		)...),
	developerRead("listDeveloperERC721Transfers", usage("account", "tokennfttx", 10, "derived joins, coverage checks or batch lookup"), "/developer/erc721-transfers",
		activityParameters(
			queryParameter("from", ParameterAddress),
			queryParameter("to", ParameterAddress),
			queryParameter("operator", ParameterText),
			queryParameter("contract", ParameterAddress),
		)...),
	developerRead("listDeveloperERC1155Transfers", usage("account", "token1155tx", 10, "derived joins, coverage checks or batch lookup"), "/developer/erc1155-transfers",
		activityParameters(
			queryParameter("from", ParameterAddress),
			queryParameter("to", ParameterAddress),
			queryParameter("operator", ParameterText),
			queryParameter("contract", ParameterAddress),
		)...),
	developerRead("listDeveloperWithdrawals", usage("account", "txsBeaconWithdrawal", 5, "paged records or large artifact"), "/developer/withdrawals",
		activityParameters()...),
	developerRead("listDeveloperLogs", usage("logs", "getLogs", 50, "bounded scan of up to 100000 blocks"), "/developer/logs",
		activityParameters(
			queryParameter("topic0", ParameterHash),
			queryParameter("topic0_1_opr", ParameterText),
			queryParameter("topic0_2_opr", ParameterText),
			queryParameter("topic0_3_opr", ParameterText),
			queryParameter("topic1", ParameterHash),
			queryParameter("topic1_2_opr", ParameterText),
			queryParameter("topic1_3_opr", ParameterText),
			queryParameter("topic2", ParameterHash),
			queryParameter("topic2_3_opr", ParameterText),
			queryParameter("topic3", ParameterHash),
		)...),
	developerRead("getDeveloperContractABI", usage("contract", "getabi", 1, "single record or published aggregate"), "/developer/contracts/{address}/abi",
		pathParameter("address", ParameterAddress)),
	developerRead("getDeveloperContractSource", usage("contract", "getsourcecode", 5, "paged records or large artifact"), "/developer/contracts/{address}/source",
		pathParameter("address", ParameterAddress)),
	developerRead("getDeveloperContractCreations", usage("contract", "getcontractcreation", 10, "derived joins, coverage checks or batch lookup"), "/developer/contracts/creations",
		boundedTextParameter("addresses", true, 42, 214, false)),
	developerRead("getDeveloperFirstFunding", usage("account", "fundedby", 10, "derived joins, coverage checks or batch lookup"), "/developer/addresses/{address}/first-funding",
		pathParameter("address", ParameterAddress)),
	developerRead("getDeveloperTransactionStatus", usage("transaction", "getstatus", 1, "single record or published aggregate"), "/developer/transactions/{hash}/status",
		pathParameter("hash", ParameterHash)),
	developerRead("getDeveloperReceiptStatus", usage("transaction", "gettxreceiptstatus", 1, "single record or published aggregate"), "/developer/transactions/{hash}/receipt-status",
		pathParameter("hash", ParameterHash)),
	developerRead("getDeveloperTokenInfo", usage("token", "tokeninfo", 2, "exact state or bounded composite lookup"), "/developer/tokens/{address}",
		pathParameter("address", ParameterAddress)),
	developerRead("listDeveloperTokenHolders", usage("token", "tokenholderlist", 5, "paged records or large artifact"), "/developer/tokens/{address}/holders",
		pathParameter("address", ParameterAddress), cursorParameter(), holderLimitParameter(), holderReleaseParameter()),
	developerRead("getDeveloperTokenHolderCount", usage("token", "tokenholdercount", 1, "single record or published aggregate"), "/developer/tokens/{address}/holders/count",
		pathParameter("address", ParameterAddress), holderReleaseParameter()),
	developerRead("listDeveloperERC20Holdings", usage("account", "addresstokenbalance", 100, "asset candidates and batch state reconciliation"), "/developer/addresses/{address}/erc20-holdings",
		pathParameter("address", ParameterAddress), cursorParameter(), limitParameter("25")),
	developerRead("listDeveloperERC721Holdings", usage("account", "addresstokennftbalance", 100, "asset candidates and batch state reconciliation"), "/developer/addresses/{address}/erc721-holdings",
		pathParameter("address", ParameterAddress), cursorParameter(), limitParameter("25")),
	developerRead("listDeveloperERC721Inventory", usage("account", "addresstokennftinventory", 100, "asset candidates and batch state reconciliation"), "/developer/addresses/{address}/erc721-holdings/{contract}/inventory",
		pathParameter("address", ParameterAddress), pathParameter("contract", ParameterAddress), cursorParameter(), limitParameter("25")),
	developerRead("getDeveloperBalance", usage("account", "balance", 2, "exact state or bounded composite lookup"), "/developer/addresses/{address}/balance",
		pathParameter("address", ParameterAddress), boundedTextParameter("tag", false, 1, 66, false)),
	developerRead("getDeveloperBalances", usage("account", "balancemulti", 40, "up to 20 exact account balances"), "/developer/balances",
		boundedTextParameter("addresses", true, 0, 859, false)),
	developerRead("getDeveloperTokenBalance", usage("account", "tokenbalance", 2, "exact state or bounded composite lookup"), "/developer/tokens/{address}/balances/{owner}",
		pathParameter("address", ParameterAddress), pathParameter("owner", ParameterAddress)),
	developerRead("getDeveloperTokenSupply", usage("stats", "tokensupply", 2, "exact state or bounded composite lookup"), "/developer/tokens/{address}/supply",
		pathParameter("address", ParameterAddress)),
	developerRead("getDeveloperBlobContent", usage("blob", "getblob", 5, "fixed-size large blob artifact with archive integrity validation"), "/developer/blocks/{hash}/blobs/{index}/content",
		pathParameter("hash", ParameterHash), pathParameter("index", ParameterUint256)),
	developerRead("getDeveloperBlockByTime", usage("block", "getblocknobytime", 2, "exact state or bounded composite lookup"), "/developer/blocks/by-time",
		requiredQueryParameter("closest", ParameterText), requiredQueryParameter("timestamp", ParameterUint256)),
	developerRead("listDeveloperBeneficiaryBlocks", usage("account", "getminedblocks", 5, "paged records or large artifact"), "/developer/addresses/{address}/blocks",
		pathParameter("address", ParameterAddress), cursorParameter(), limitParameter("25"), ParameterSpec{Name: "sort", In: ParameterQuery, Type: ParameterText, Repetition: RepetitionReject, HasDefault: true, DefaultValue: "desc"}),
	developerRead("getDeveloperBlockCounts", usage("block", "getblocktxnscount", 1, "single record or published aggregate"), "/developer/stats/blocks/{number}/counts",
		pathParameter("number", ParameterUint256)),
	developerRead("getDeveloperBlockCountdown", usage("block", "getblockcountdown", 2, "exact state or bounded composite lookup"), "/developer/stats/blocks/{target}/countdown",
		pathParameter("target", ParameterUint256)),
	spec("getBrowserBlobContent", "GET", "/blocks/{hash}/blobs/{index}/content", false, pathParameter("hash", ParameterHash), pathParameter("index", ParameterUint256)),
	spec("listBlocks", "GET", "/blocks", true,
		cursorParameter(), limitParameter("25")),
	spec("getBlock", "GET", "/blocks/{id}", true,
		pathParameter("id", ParameterBlockIdentifier)),
	spec("listBlockTransactions", "GET", "/blocks/{id}/transactions", true,
		pathParameter("id", ParameterBlockIdentifier),
		cursorParameter(), limitParameter("25")),
	spec("listTransactions", "GET", "/transactions", true,
		cursorParameter(), limitParameter("25")),
	spec("listUserOperations", "GET", "/user-operations", true,
		cursorParameter(), limitParameter("25")),
	spec("getUserOperation", "GET", "/user-operations/{hash}", true,
		pathParameter("hash", ParameterHash)),
	spec("getTransaction", "GET", "/transactions/{hash}", true,
		pathParameter("hash", ParameterHash)),
	spec("getTransactionCalldata", "GET", "/transactions/{hash}/calldata", true,
		pathParameter("hash", ParameterHash)),
	spec("getTransactionFailure", "GET", "/transactions/{hash}/failure", true,
		pathParameter("hash", ParameterHash)),
	spec("listPendingTransactions", "GET", "/pending", true,
		cursorParameter(), limitParameter("25")),
	spec("getTransactionTrace", "GET", "/transactions/{hash}/trace", true,
		pathParameter("hash", ParameterHash)),
	spec("listTransactionUserOperations", "GET", "/transactions/{hash}/user-operations", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("listTransactionInternalTransactions", "GET", "/transactions/{hash}/internal-transactions", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("listTransactionTokenTransfers", "GET", "/transactions/{hash}/token-transfers", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("listTransactionLogs", "GET", "/transactions/{hash}/logs", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("listTransactionStateChanges", "GET", "/transactions/{hash}/state-changes", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("listTransactionAuthorizations", "GET", "/transactions/{hash}/authorizations", true,
		pathParameter("hash", ParameterHash),
		cursorParameter(), limitParameter("25")),
	spec("getAddressBalance", "GET", "/addresses/{address}/balance", false,
		pathParameter("address", ParameterAddress),
		queryParameter("block_hash", ParameterHash), queryParameter("block_number", ParameterUint256)),
	spec("getAddress", "GET", "/addresses/{address}", true,
		pathParameter("address", ParameterAddress)),
	spec("getName", "GET", "/names/{name}", true, nameParameter()),
	spec("listNameHistory", "GET", "/names/{name}/history", true, nameParameter(), cursorParameter(), limitParameter("25")),
	spec("listNameHistoryEvents", "GET", "/names/{name}/history/{transactionHash}/events", true, nameParameter(), pathParameter("transactionHash", ParameterHash), requiredQueryParameter("block_hash", ParameterHash), cursorParameter(), limitParameter("50"), requiredHistorySnapshot()),

	spec("listAddressNames", "GET", "/address-names", true,
		boundedTextParameter("addresses", true, 42, 4299, false),
		snapshotParameter()),
	spec("getAddressDelegation", "GET", "/addresses/{address}/delegation", true,
		pathParameter("address", ParameterAddress)),
	spec("listAddressDelegations", "GET", "/addresses/{address}/delegations", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressTransactions", "GET", "/addresses/{address}/transactions", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressUserOperations", "GET", "/addresses/{address}/user-operations", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressWithdrawals", "GET", "/addresses/{address}/withdrawals", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressInternalTransactions", "GET", "/addresses/{address}/internal-transactions", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressERC20Transfers", "GET", "/addresses/{address}/erc20-transfers", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressNFTTransfers", "GET", "/addresses/{address}/nft-transfers", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressLogs", "GET", "/addresses/{address}/logs", true,
		pathParameter("address", ParameterAddress), cursorParameter(), queryParameter("event_id", ParameterHash), boundedTextParameter("event_signature", false, 0, 4096, false), queryParameter("from_block", ParameterUint256), limitParameter("25"), queryParameter("to_block", ParameterUint256), queryParameter("topic0", ParameterHash), queryParameter("topic1", ParameterHash), queryParameter("topic2", ParameterHash), queryParameter("topic3", ParameterHash)),
	spec("listAddressLogEvents", "GET", "/addresses/{address}/log-events", true,
		pathParameter("address", ParameterAddress), cursorParameter(), queryParameter("event_id", ParameterHash), queryParameter("from_block", ParameterUint256), limitParameter("25"), boundedTextParameter("name", false, 0, 128, false), queryParameter("to_block", ParameterUint256)),
	spec("listAddressNFTBalances", "GET", "/addresses/{address}/nfts", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listAddressDeFiPositions", "GET", "/addresses/{address}/defi-positions", true,
		pathParameter("address", ParameterAddress), cursorParameter(), queryParameter("filter", ParameterText), limitParameter("25"), queryParameter("protocol", ParameterText)),
	spec("listAddressERC20Balances", "GET", "/addresses/{address}/erc20-balances", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listTokens", "GET", "/tokens", true,
		cursorParameter(), limitParameter("25")),
	spec("getToken", "GET", "/tokens/{address}", true,
		pathParameter("address", ParameterAddress)),
	spec("listTokenTransfers", "GET", "/tokens/{address}/transfers", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("25")),
	spec("listTokenHolders", "GET", "/tokens/{address}/holders", true,
		pathParameter("address", ParameterAddress),
		cursorParameter(), holderLimitParameter(), holderReleaseParameter()),
	spec("getTokenHolderCount", "GET", "/tokens/{address}/holders/count", true,
		pathParameter("address", ParameterAddress), holderReleaseParameter()),
	spec("getNFTOwner", "GET", "/nfts/{address}/{token_id}", true,
		pathParameter("address", ParameterAddress),
		pathParameter("token_id", ParameterUint256)),
	spec("getNFTMetadata", "GET", "/nfts/{address}/{token_id}/metadata", true,
		pathParameter("address", ParameterAddress),
		pathParameter("token_id", ParameterUint256)),
	spec("getNFTMedia", "GET", "/nfts/{address}/{token_id}/media", false,
		pathParameter("address", ParameterAddress),
		pathParameter("token_id", ParameterUint256)),
	spec("getBlockStats", "GET", "/stats/blocks", true,
		requiredQueryParameter("from_block", ParameterUint256),
		requiredQueryParameter("to_block", ParameterUint256)),
	spec("getAggregateStats", "GET", "/stats/summary", true,
		requiredQueryParameter("from_block", ParameterUint256),
		requiredQueryParameter("to_block", ParameterUint256)),
	spec("getChartOverview", "GET", "/stats/charts/overview", true),
	spec("getChartMetric", "GET", "/stats/charts/{metric}", true,
		pathParameter("metric", ParameterText),
		requiredQueryParameter("from_time", ParameterRFC3339),
		chartIntervalParameter(),
		requiredQueryParameter("to_time", ParameterRFC3339)),
	spec("search", "GET", "/search", true,
		searchLimitParameter(),
		boundedTextParameter("q", true, 1, 256, true)),
	spec("streamHeadEvents", "GET", "/events", false),
	spec("getHomeSnapshot", "GET", "/home", false, boundedTextParameter("min_event_id", false, 0, 56, false)),
	spec("getVerifierJob", "GET", "/verifier/jobs/{id}", true,
		pathParameter("id", ParameterUUID)),
	spec("getVerifiedContract", "GET", "/contracts/{address}/verification", false,
		pathParameter("address", ParameterAddress)),
	spec("getContractProxy", "GET", "/contracts/{address}/proxy", false,
		pathParameter("address", ParameterAddress)),
	spec("listContractProxyUpgrades", "GET", "/contracts/{address}/proxy/upgrades", false,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("20")),
	spec("listContractProxyInitializations", "GET", "/contracts/{address}/proxy/initializations", false,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("20")),
	spec("listContractDiamondCuts", "GET", "/contracts/{address}/proxy/diamond-cuts", false,
		pathParameter("address", ParameterAddress),
		cursorParameter(), limitParameter("20")),
	spec("submitAddressVerification", "POST", "/contracts/{address}/verification", false,
		pathParameter("address", ParameterAddress)),
	spec("submitProxyVerification", "POST", "/contracts/{address}/proxy/verification", false,
		pathParameter("address", ParameterAddress)),
	spec("importSourcifyContract", "POST", "/contracts/{address}/verification/sourcify", false,
		pathParameter("address", ParameterAddress)),
	spec("verifyVyperMultipart", "POST", "/verifier/vyper/multipart", false),
	spec("verifyVyperStandardJson", "POST", "/verifier/vyper/standard-json", false),
	spec("verifySolidityMultipart", "POST", "/verifier/solidity/multipart", false),
	spec("verifySolidityStandardJson", "POST", "/verifier/solidity/standard-json", false),
	spec("batchVerifySolidityMultipart", "POST", "/verifier/solidity/batch/multipart", false),
	spec("batchVerifySolidityStandardJson", "POST", "/verifier/solidity/batch/standard-json", false),
	spec("listVerifierCompilers", "GET", "/verifier/compilers", false,
		requiredQueryParameter("language", ParameterText)),
	spec("lookupVerifierMethods", "POST", "/verifier/lookup-methods", false),
	spec("submitSourcifyVerification", "POST", "/verifier/sourcify", false),
	spec("submitSourcifyFromEtherscan", "POST", "/verifier/sourcify/from-etherscan", false),
}

func spec(
	id, method, path string,
	eligible bool,
	parameters ...ParameterSpec,
) Spec {
	maximum := int64(0)
	if eligible {
		maximum = DefaultBillableResponseBytes
	}
	return Spec{
		ID: ID(id), Method: method, OpenAPIPath: path,
		MuxPattern:      method + " /api/v1" + path,
		Parameters:      slices.Clone(parameters),
		BillingEligible: eligible, MaxResponseBytes: maximum,
	}
}

func activityParameters(filters ...ParameterSpec) []ParameterSpec {
	params := []ParameterSpec{queryParameter("from_block", ParameterUint256), queryParameter("to_block", ParameterUint256), queryParameter("address", ParameterAddress)}
	params = append(params, filters...)
	params = append(params, ParameterSpec{Name: "sort", In: ParameterQuery, Type: ParameterText, Repetition: RepetitionReject, HasDefault: true, DefaultValue: "desc"}, cursorParameter(), limitParameter("25"))
	slices.SortFunc(params, func(a, b ParameterSpec) int { return strings.Compare(a.Name, b.Name) })
	return params
}

func developerRead(id string, read Usage, path string, parameters ...ParameterSpec) Spec {
	operation := spec(id, "GET", path, false, parameters...)
	operation.Usage = read
	return operation
}

func pathParameter(name string, parameterType ParameterType) ParameterSpec {
	return ParameterSpec{
		Name: name, In: ParameterPath, Type: parameterType,
		Required: true, Repetition: RepetitionReject,
	}
}

func queryParameter(name string, parameterType ParameterType) ParameterSpec {
	return ParameterSpec{
		Name: name, In: ParameterQuery, Type: parameterType,
		Repetition: RepetitionReject,
	}
}

func requiredQueryParameter(name string, parameterType ParameterType) ParameterSpec {
	parameter := queryParameter(name, parameterType)
	parameter.Required = true
	return parameter
}

func cursorParameter() ParameterSpec {
	parameter := queryParameter("cursor", ParameterOpaqueCursor)
	parameter.MinimumBytes = 1
	parameter.MaximumBytes = 1024
	return parameter
}

func snapshotParameter() ParameterSpec {
	parameter := cursorParameter()
	parameter.Name = "snapshot"
	return parameter
}

func limitParameter(defaultValue string) ParameterSpec {
	parameter := queryParameter("limit", ParameterInteger)
	parameter.HasDefault = true
	parameter.DefaultValue = defaultValue
	parameter.HasMinimum = true
	parameter.Minimum = 1
	parameter.HasMaximum = true
	parameter.Maximum = 100
	return parameter
}

func holderReleaseParameter() ParameterSpec {
	p := queryParameter("release_id", ParameterText)
	p.MaximumBytes = 19
	return p
}

const MaxSearchSuggestions = 20

func searchLimitParameter() ParameterSpec {
	parameter := limitParameter("20")
	parameter.Maximum = MaxSearchSuggestions
	return parameter
}

func holderLimitParameter() ParameterSpec {
	parameter := limitParameter("50")
	parameter.Maximum = 200
	return parameter
}

func chartIntervalParameter() ParameterSpec {
	parameter := queryParameter("interval", ParameterText)
	parameter.HasDefault = true
	parameter.DefaultValue = "auto"
	parameter.MinimumBytes = 3
	parameter.MaximumBytes = 5
	return parameter
}

func networkParameter() ParameterSpec {
	parameter := queryParameter("network", ParameterEVMNetwork)
	parameter.MaximumBytes = 96
	return parameter
}

func boundedTextParameter(
	name string,
	required bool,
	minimumBytes, maximumBytes int,
	trimSpace bool,
) ParameterSpec {
	parameter := queryParameter(name, ParameterText)
	parameter.Required = required
	parameter.MinimumBytes = minimumBytes
	parameter.MaximumBytes = maximumBytes
	parameter.TrimSpace = trimSpace
	return parameter
}

func All() []Spec {
	result := make([]Spec, len(catalog))
	for index := range catalog {
		result[index] = cloneSpec(catalog[index])
	}
	return result
}

func Lookup(id string) (Spec, bool) {
	for _, operation := range catalog {
		if string(operation.ID) == id {
			return cloneSpec(operation), true
		}
	}
	return Spec{}, false
}

func cloneSpec(operation Spec) Spec {
	operation.Parameters = slices.Clone(operation.Parameters)
	return operation
}

func EligibleIDs() []string {
	var result []string
	for _, operation := range catalog {
		if operation.BillingEligible {
			result = append(result, string(operation.ID))
		}
	}
	return result
}

func watchResourceIDParameter() ParameterSpec {
	p := pathParameter("id", ParameterText)
	p.MaximumBytes = 64
	return p
}

func nameParameter() ParameterSpec {
	p := pathParameter("name", ParameterText)
	p.MinimumBytes = 1
	p.MaximumBytes = 255
	return p
}

func requiredHistorySnapshot() ParameterSpec { p := snapshotParameter(); p.Required = true; return p }
