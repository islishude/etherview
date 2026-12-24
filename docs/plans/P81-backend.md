# P81 — Backend rewrite

Status: `in_progress`

## Outcome

Implement the approved product boundary on a fresh database. Serve a single
continuous chain as soon as recent facts are available. Give each business
answer its own target, evidence and publication conditions. Replace the
production path at each step, without a second runtime or legacy schema.

## References

- [Session handoff](../architecture/p81/handoff.md) maps each work item to
  the relevant design sections and explains how to resume from the evidence below.
- [Approved backend design](../architecture/p81/backend.md) covers chain
  identity, backfill, live sync, reorgs, business inputs and publication.
- [Approved product scope](../architecture/p81/product-scope.md) defines the
  138 capabilities, 52 adjustments and 36 Etherscan V2 action transitions.

Use the guides below for current behavior and verification.

- [Chain indexing](../architecture/indexing.md)
- [Publication](../architecture/publication.md)
- [Verification](../testing.md)

## Work Items

| ID      | Status      | Depends on       | Deliverable                                                                                                                | Verification                                                                                    |
| ------- | ----------- | ---------------- | -------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| P81-T01 | done        | P00              | Continuous recent window, adjacent backfill, bounded forward catch-up, overlap-first fork choice and independent readiness | Cold start, missing input, restart, reorg, finality, concurrent history and PostgreSQL reads    |
| P81-T02 | done        | P81-T01          | Durable prepared facts, attachment history and writer takeover                                                             | Crash before attachment, A to B to A, stale owner, live reads during incomplete history         |
| P81-T03 | done        | P81-T02          | Independent execution and balance evidence, coverage, correction and fixed-target publication                              | Late and absent inputs, offline balances, first funding, concurrent detach and same-hash repair |
| P81-T04 | done        | P81-T03          | Token and NFT facts, confirmed Holder releases and versioned reads                                                         | Eligibility, zero changes, supply reconciliation, withdrawal, stable paging and read plans      |
| P81-T05 | done        | P81-T03          | Deployment, ABI, verification, ENS, ERC-4337, six DeFi models, consensus, Blob and 18 chart metrics                        | Intra-block changes, delayed evidence, per-product invalidation and independent versions        |
| P81-T06 | done        | P81-T04, P81-T05 | Native API and shared refresh hints, Foundry and Hardhat verification adapter                                              | Scope mapping, generated client, cursor invalidation, tool workflows and browser checks         |
| P81-T07 | done        | P81-T06          | Notification, export, billing and independent payment intents                                                              | Authorization, confirmed ranges, unknown outcomes, idempotent recovery and reconciliation       |
| P81-T08 | in_progress | P81-T07          | Full-history load, recovery and production topology acceptance                                                             | Net catch-up rate, storage growth, branch switch cost, hot reads and all/split parity           |

## Product coverage

The [per-decision audit](#product-audit) tracks all 138 entries.
The groups below identify where each definition must be exercised. A working chain window alone does not
establish completeness for a business result.

| Inventory                 | Acceptance owners  | Scope                                                                                              |
| ------------------------- | ------------------ | -------------------------------------------------------------------------------------------------- |
| A01–A11                   | T01, T06           | Recent reads during backfill, search, labels, pagination and shared refresh hints                  |
| B01–B11                   | T01, T02, T05      | Blocks, withdrawals, Genesis, orphan history, consensus, execution requests and Blob bodies        |
| C01–C14, D01–D13          | T03, T04, T05      | Transactions, pending replacements, logs, calls, changes, delegation, balances and address history |
| E01–E11                   | T04                | Token facts, balances, Holder releases, NFT ownership and metadata                                 |
| F01–F12, G01–G12          | T05, T06           | Contract identities, proxies, interaction, source discovery, verification and tool adapters        |
| H01–H07, I01–I07, J01–J05 | T05                | ENS, protocol positions, recent chain metrics and historical series                                |
| K01–K11, M01–M07          | T07                | Identity, access, administration, watchlists, export, billing, settlement and x402                 |
| L01–L11                   | T06                | Native public API, generated client, Foundry and Hardhat verification                              |
| N01–N06                   | T01, T02, T03, T08 | Sync, fork choice, input acquisition, repair, diagnostics, recovery and deployment                 |

Replace the dedicated home stream only after shared refresh works (A04).
Batch Holder publication while preserving input coverage (E07). Register
reviewed discovery rules by chain, token and runtime code hash, including
additional initial allocations where required. Keep browsing and exact
single-address queries available without registration. The [T06 cutover](#t06-verification-adapter-cutover) retires the unused
ETH quote service (L10).
Keep unsupported supply and uncle queries out of the public contract (L11).
Preserve existing financial obligations and reconciliation evidence across
cutover (M07).

## Acceptance

- [x] Every published height is connected. A failed fetch leaves the adjacent verified interval readable. Fork depth is independent of forward lag.
- [x] Finality conflicts halt publication. Lost leases and stale attachments cannot publish.
- [ ] Missing evidence never becomes a definitive zero, absence or first occurrence.
- [x] Required members and summaries share a release. Index replay never creates a user command.
- [ ] All approved product definitions have an exercised owner in both runtime layouts.

## Current Blockers

The project owner confirmed that this code has not launched in production.
There are no external query clients to support and no service contracts.
The [T06 cutover](#t06-verification-adapter-cutover) required no production
migration window or external usage report.

P81-T08 is in progress. The [external checks](#external-acceptance-checks)
leave five open rows. Closed-page push did not reach the operator.
The [history experiments](#p81-t08) use disposable
databases and bounded sources. Sustained history acceptance needs a
representative archive workload with an agreed provider budget and
concurrent live traffic. Disaster cutover needs a separate failure domain,
an independently trusted finality anchor, a complete database and
archive restore and independent reconciliation records. Keep outstanding acceptance
items open until the product evidence has been checked in both layouts.

P30 and P70 retain their existing external acceptance and release conditions.

## Evidence

### P81-T01

P81-T01 uses the production sync component and a fresh PostgreSQL schema.
The first verified head is a one-block window. Both runtime layouts use
the same segment commits. A history lease is consumed by its last write.
A verified finalized marker is checked before accepting a conflicting
observation.

Focused tests cover a missing block, competing leases, partial recovery,
left-edge and right-edge interleaving, shorter heads, a fork before L,
head disagreement, finality conflicts, session loss and recent queries
before full history.

- `make generate-check openapi-check lint-go test-go test-race` passed.
- The managed PostgreSQL 19 integration runner passed all four CI shards
  (`go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`).
  The logs contain 688 top-level passes and three conditional skips for
  the subprocess fixture, rendered Helm test and Vyper matrix. Eight
  focused PostgreSQL cases also passed with `-race`.
- `make deployment-check`, `make docker-build` and
  `make test-schema-e2e-prebuilt` passed.
- The same image passed `make test-runtime-e2e-prebuilt` in both runtime
  layouts, including reorg, restart, RPC and database recovery, browser
  verification, Trace, State Diff and local x402. The local network used
  `X402_LOCAL_IPV4_SUBNET=10.241.73.0/24` to avoid a host subnet conflict.
  Sustained catch-up and capacity measurements remain T08.
- `make docs-check plan-check format-check` and `git diff --check` passed.

### P81-T02

Preparation commits a complete revision before selection. Restart can use
that revision after confirming its endpoint. A conflict preserves the first
payload and the conflicting evidence. Explicit repair supersedes the proof
without changing the attachment. A detached block remains readable by hash.
Returning to the same hash requires a new attachment and fresh publication.

Sync uses one renewable writer term for both edges, fork choice, finality
and runtime status. On takeover the next term can replace a live history
claim left by its predecessor. Expiry during deferred work rolls back the
entire selection while preserving prepared data.

- The managed PostgreSQL 19 runner passed 23 focused cases with `-race`.
  They include restart without a body source, a conflicting bundle, repair,
  A → B → A with delayed append, branch change and publication, retained
  orphan details, and two writers competing across a term change.
- All four PostgreSQL 19 shards passed with
  `go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`.
  The 692 top-level passes include all 23 focused cases. The rendered Helm
  test, deadlock subprocess fixture and Vyper matrix skipped conditionally.
- `make generate-check lint-go test-go test-race` passed.
- `make deployment-check`, `make docker-build docker-image-check` and
  `make test-schema-e2e-prebuilt` passed.
- The same production image passed `make test-runtime-e2e-prebuilt` in both
  layouts. The suite compared durable state and public API output after a
  reorg and exercised restart, RPC and database recovery, offline replay,
  TLS, browser verification, Trace, State Diff, NATS and local x402.
- `make docs-check plan-check format-check` and `git diff --check` passed.
  Full-history throughput and storage measurements remain P81-T08.

### P81-T03

Sync schedules enabled execution inputs from the canonical outbox even when
Enrich is stopped. Trace, State Diff and BAL can progress separately. Core
repair keeps the attachment, replaces the bundle revision, archives retired
execution responses and rejects old acquisitions and publications. A raw
response never establishes coverage. Native address origin and `fundedby`
share a Genesis-through-observation proof and an ordered transfer lookup.

- The PostgreSQL 19 runner passed 19 focused cases with `-race`, including
  work before dispatch, head and backlog selection, reattachment, a stale
  same-hash reply, State Diff replacement, a missing last Trace, numeric
  call ordering, funding withdrawal and offline balances.
- On PostgreSQL 19, `EXPLAIN (ANALYZE, BUFFERS)` of `QueryFirstFunding` with
  30,000 synthetic calls to distinct recipients used the partial funding
  indexes. This checks the access path, without asserting production latency.
- `make generate-check lint-go test-go test-race`, `make deployment-check`,
  `make docker-build docker-image-check` and `make test-schema-e2e-prebuilt`
  passed.
- `make test-preview-metadata-prebuilt` passed with isolated Reth chains.
  Per layout, 48 independent samples matched all 96 offline height and hash
  reads. No execution RPC attempts or committed input or balance writes
  occurred. The returned block required a new generation. The suite also
  exercised pruning, repair, failed refresh, NFT and IPFS.
- The same image passed `make test-runtime-e2e-prebuilt` with
  `X402_LOCAL_IPV4_SUBNET=10.241.73.0/24` in both runtime layouts.
- All four PostgreSQL 19 shards passed with
  `go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`.
  There were 695 distinct top-level passes and three conditional skips
  (subprocess fixture, rendered Helm and optional Vyper matrix). Two ENS
  worker fence checks failed on the first run of shard 2. Both passed in
  isolation and the unchanged shard passed on retry. Cause unconfirmed.
- `make docs-check plan-check format-check` and `git diff --check` passed.
  T08 owns sustained throughput and full-history capacity.

### P81-T04

Reviewed Holder rules use continuous Core history and a fixed finalized
hash. Every address is rechecked. Members, exact supply and count publish
together. The two native reads accept the same decimal release ID. Native
asset pages identify unverified ERC-20 and NFT candidates separately from
verified zeroes. An audited Holder replay coalesces by asset.

- The four `TestReviewedHolder` PostgreSQL cases passed with `-race`.
  They exercised missing genesis coverage, initial allocations, malformed
  logs, quiet audits, empty supply, zero crossings, lost claims, cancellation,
  code and supply mismatches, immutable releases and same-hash withdrawal.
  The focused Token and NFT suite also passed with `-race`, including cache
  reuse after a partial response, reorgs and delayed metadata.
- `make generate-check openapi-check lint test-go test-race`,
  `make web-test web-lint`, `make deployment-check`,
  `make docker-build docker-image-check` and `make test-schema-e2e-prebuilt`
  passed. Frontend coverage included 1,050 Vitest cases.
- `go test -count=1 -tags=runtimee2e ./e2e/runtime -run '^TestProductionReviewedHolder$'`
  passed in both layouts. Anvil finalized block 2 behind tip 4. With no
  Transfer events, a reviewed allocation produced one positive member.
  CLI refresh produced a second release at the same hash and both remained
  readable by ID. The first split fixture omitted the expected genesis hash.
  Restoring it preserved the topology's chain identity assertion.
- All four PostgreSQL 19 shards passed with
  `go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`.
  The logs show 698 distinct top-level passes and three conditional skips
  for the subprocess fixture, rendered Helm and optional Vyper matrix.
- After a separate diagnostic run could not obtain the initial deadlock
  baseline, the unchanged managed runner passed `-run '^TestReviewedHolder.*$'`.
  At 8,193 retained releases and 20,000 members the count plan read one
  release through the current index. Both the first and deep address pages
  sought 51 rows. For 25 in-process HTTP requests per dataset, count medians
  were 0.357 ms with one empty release and 0.283 ms with the larger dataset.
  Checking code, supply and 201 balances across two pages took 411 ms with local RPC.
  These are fixture diagnostics. T08 owns sustained load and storage growth.
- `make test-runtime-e2e-prebuilt` passed with
  `X402_LOCAL_IPV4_SUBNET=10.241.73.0/24`, including empty registration,
  reorg, restart, Trace and State Diff combinations and local x402. The
  positive Holder case above ran separately on the same production image.
- `make test-preview-metadata-prebuilt` passed for balance history in both
  layouts, local NFT metadata, IPFS and authenticated holdings. All 284
  Chromium cases passed with `make test-e2e`. The integration and runtime
  packages passed tagged `go vet`. `make docs-check plan-check format-check`
  and `git diff --check` passed.

### P81-T05

The following publication boundaries have focused PostgreSQL 19 coverage
with `-race`.

- `TestHistoricalAnalyticsFinalityAndIndependentSources` replaces a branch,
  publishes an hour only after a finalized successor, proves a blockless
  hour and delays Token. Replaying Token leaves fees readable. A different
  ERC-20 rule in an interior hour leaves 17 other metrics visible. Repair
  preserves the fee generation. Three timed transactions over 10,800
  seconds yield a weighted TPS of 0.000277777777777778.
  `TestHistoricalAnalyticsTenYearHourlyRollupQueryStaysBounded` aggregated
  ten years of hourly execution fees into monthly results. The slowest
  of five local reads was 62.707 ms against the 500 ms fixture bound.
- `TestDeFiPortfolioPinsOneTargetAcrossProtocols` publishes all six
  protocols. With Lido one block behind, summary, lending filter and
  pagination retain a common hash. A Uniswap V2 query sees the newer
  block. A pinned page survives Lido's later publication. Replacement,
  reattachment and a repair inside discovery withdraw affected runs.
- `TestDeFiWorkerIsolatesMissingOwnerInput` holds one balance in Sync.
  Another owner receives 100 units and a third has a proven empty set.
  Failing the held request makes only its owner partial. The other owner's
  summary and publication time remain unchanged.
  `TestDeFiPublicationCursorAndCanonicalFences` withholds five positions
  until the sixth is confirmed closed. It reads page one while the run is
  active and resumes the same summary and cursor after completion.
- `TestENSCollectorCoreCorrectionReplaysFromAffectedBlock` and
  `TestENSSyncRejectsRetiredCoreEvidenceAfterReferenceRefresh` exercise
  a Core repair with retained logs, scan rewind and rejection of late
  responses. `TestERC4337BundleUsesOnlyItsOwnPublication` keeps a bundle
  readable during unrelated gaps and withdraws it on its own replay.
- `TestVerificationPinsCreationAndCodeAcrossIndependentRepairs` separates
  CREATE2 evidence from a later runtime observation. Replacing the trace
  generation or either Core revision rejects the outstanding job. An
  A → B → A reorg also rejects the earlier attachment. A fresh submission
  publishes even with identical bytecode. A second CREATE2 at the same
  address first withholds submission until the new code is observed. The
  old artifact survives as a code-hash reference. Reverification restores
  exact status for the new deployment while the old block retains the
  original job. A same-hash repair withdraws the new binding.
  With a creation transaction hint, the same test rejects the first
  transaction after redeployment, accepts the second and still requires
  the current Trace publication. The HTTP regression rejects malformed
  hashes. The local verification form carries a valid hint through login,
  submission and return to the draft. `TestBrowserVerificationRuntimeE2E`
  accepts a matching receipt through the session and API key endpoints.
  Both layouts reject its reuse at another address with identical runtime
  and accept submission without a hint.
  The Sourcify tests cover keyless submission, rejection of caller credentials,
  local import, concurrent input binding and worker restart.
- `TestFactoryVerificationBackfillsUniquelyMatchedCreatedContract` uses
  the Trace worker for backfill and forward discovery. Queuing a replay
  withdraws the derived address binding. Replacing the same frames keeps
  the artifact readable by code hash. A late match from the previous
  generation is rejected. A new match restores exact status and the child
  list. Both publication lock orders passed.
- `TestABIStageRoutesAcrossUpgradeWithinTransaction` checks identical
  calldata and log bytes on either side of a proxy upgrade. The parent,
  delegate and receipt log identify the correct implementation both before
  and after ABI publication. Conflicting delegates and transformed input
  preserve the parent bytes and report ambiguity. The child still decodes.
  `TestABIProxyRootRequiresCurrentTrace` removes the old method from the
  block-end ABI. Calldata and method lists recover it from the actual
  execution. Replay withdraws it, transformed input cannot restore it and a
  receipt log without its own attribution stays unbound. Exact CWIA clones
  retain independent evidence.

Local acceptance so far includes the following checks.

- All four shards passed. The final run used
  `go run ./e2e/cmd/testintegration -root . -packages "" -race -shard N -shards 4`
  for N from 1 through 3 and
  `make INTEGRATION_SHARD=4 INTEGRATION_SHARDS=4 test-integration-race`.
  The 706 distinct names yielded 703 passes and three conditional skips
  for the deadlock child, rendered Helm and the optional Vyper matrix.
  Existing cases also exercised same-block ABI redelegation, late ABI
  evidence, shared Beacon history, proxy upgrades and Consensus/Blob
  reorg and replay. The reattachment, recent-prefix and six-protocol
  portfolio cases also passed focused race runs.
- `make check` passed, including `security-check`, generation, OpenAPI,
  deployment checks, Go race tests and 1,046 Vitest cases. All 284 Chromium
  cases passed with `make test-e2e`. The chart and Sourcify screens were
  checked at mobile and desktop widths. The verification form passed
  bilingual input and accessibility checks at 390 px. Screenshot review
  also covered 768 and 1440 px across light and dark themes.
  `make test-rustfs test-preview-tools test-hardhat3-provider-compat`
  and the tagged integration and runtime vet checks passed. Rebuilding
  Vyper packages with `node compiler/vyper/wasm/packages.mjs` and running
  `node compiler/vyper/wasm/check-integrity.mjs` verified 566 distribution
  occurrences.
- `make docker-build docker-image-check`, `make test-schema-e2e-prebuilt`
  and `make test-runtime-e2e-prebuilt` passed.
  `TestProductionComposeRuntimeE2E` verified all 18 metrics at
  replacement block 2 with tip 4. Both layouts agreed after service
  outages and restart. Split mode replayed Trace from retained inputs
  with Sync stopped. Browser verification, Trace and State Diff mode
  combinations and local prepaid x402 passed in both layouts.
  `TestProjectPortWaitsForAssignment` covers transient Compose
  port zero and cancellation.
- The client images from `make hardhat3-client-image-build foundry-client-image-build`
  passed both offline compilation checks. `make test-foundry-e2e-prebuilt`
  covered Standard JSON, POST watch, duplicate verification, constructor
  child verification and Geas. Both layouts passed
  `make VERIFICATION_PARALLEL=2 test-vyper-e2e-prebuilt` with six compiler
  versions through both interfaces, twelve jobs per layout.
- A single serial `make test-hardhat3-e2e-prebuilt` invocation passed in
  694 s on image `29a540b9b66d` with the verification form and
  stricter transaction hash parsing. Both layouts used fresh caches, the
  official Solidity 0.8.30 compiler and unchanged download and 180 s
  polling limits.
  `TestBytecodeDBProductionE2E` verified automatic Solidity and Vyper
  source discovery and local compilation in both layouts.
  `TestHardhat3ProductionE2E` passed both layouts and their parity check,
  including compiler cache reuse, constructor-derived ProxyAdmin
  verification, upgrades and rebinding. `TestVerificationTopologyScheduling`
  also passed.
- Earlier in T05, `make test-preview-contracts-prebuilt` exercised ENS and ERC-4337
  publication across restarts and topology changes on an isolated PoS
  chain. `make test-preview-consensus-prebuilt` checked requests against
  Lighthouse and the execution header. Both passed.
- A final PostgreSQL 19 race run passed the deployment repair, ABI upgrade,
  proxy trace, factory verification, BytecodeDB discovery and recovery,
  DeFi isolation and portfolio, analytics, ENS correction and ERC-4337
  bundle cases with no deadlocks.

### P81-T06

See the [final adapter and acceptance](#t06-verification-adapter-cutover)
for the current surface. The checkpoints below record comparisons while
both protocols were available.

The project owner confirmed that no external clients subscribe directly to
`/api/v1/home/stream` or rely on replay of its snapshots. A03 and A04 now
use one public hint stream and one on-demand writer snapshot. The dedicated
route, background feed, queues and generated client operation are gone.

- `TestHomeCursorCannotSkipAnUncommittedReorg` reproduced a committed
  status at ID 2 hiding a later commit of reorg ID 1. With ID allocation
  serialized through commit on each chain, both hints reach the reader
  and an unrelated chain can still advance.
- In PostgreSQL 19, 128 simultaneous requests to an API whose relay had
  missed a reorg used one writer snapshot in the measured run. Every
  response contained the replacement block and transaction. With mixed
  floors, the deterministic HTTP test required one shared read and one
  subsequent read for the waiting client. Tests cover leader cancellation,
  writer timeout, the two-second 503 and per-request metadata.
- `TestPositionCursorsPinCoreRangeAndRevision` covers A09 for blocks,
  transactions, address transactions and withdrawals. A leased backfill
  and an append preserve the page range. Same-hash repair and A → B → A
  require restarting. Both page requests and revision checks use the
  writer. The numeric withdrawal ordering test publishes real segments
  and reorgs.
- F02 and L02 preflight require exact deployment evidence. PostgreSQL
  tests distinguish redeployment, same-code display and clone bindings.
  Priced preflight tests cover scopes and release of unsuccessful reads.
  L11 removed `ethsupply` and the unsupported uncle selector. The matrix then listed
  35 actions, including all 31 priced reads.
- L08 adds `POST /api/v1/contracts/{address}/proxy/verification`.
  `TestProxyVerificationIsDurableIdempotentAndCodeChangeSafe` passed
  with `-race` on PostgreSQL 19. During migration native and V2 requests reused the same
  job and checked the expected implementation. Native polling retained
  the original V2 result after upgrade and reported failure on a stale
  publication. Both extensions were subsequently retired.

Local acceptance for these changes includes the following checks.

- The PostgreSQL 19 runner passed all four shards with the deadlock
  guard enabled. Run
  `go run ./e2e/cmd/testintegration -root . -packages "" -race -shard N -shards 4`
  for N from 1 through 4. Of 708 distinct top-level cases, 705 passed.
  The deadlock subprocess fixture, rendered Helm config and optional
  Vyper matrix were conditional skips. `make test-rustfs` passed.
- `make check` passed, including generated-file checks, Go unit and race
  tests, 1,047 Vitest cases, security checks and deployment checks.
  `make test-e2e` passed all 285 Chromium cases. The browser used one
  shared stream, reread after reconnect and withdrew the old home block
  before a same-height replacement became available following a 503.
- `make generate openapi-check test-hardhat3-provider-compat` and the
  tagged integration and runtime vet checks passed. Comparing
  `internal/etherscanops/catalog.go` with the approved 36-action table
  confirmed that all 31 priced reads retain their operation weights.
- `make docker-build docker-image-check` produced image `0952d37d0de0`.
  `make test-schema-e2e-prebuilt` and `make test-foundry-e2e-prebuilt`
  passed. Both layouts exercised Standard JSON, POST watch, duplicates,
  constructor-derived verification and Geas.
- `make VERIFICATION_PARALLEL=2 test-vyper-e2e-prebuilt` passed in both
  layouts. Each recorded 12 successful native and V2 jobs and results
  across six compiler versions.
- Serial `make test-hardhat3-e2e-prebuilt` passed BytecodeDB, Hardhat
  and scheduling in 706 s. Both layouts verified the second Beacon proxy
  and factory-owned CWIA implementation without `--force`. The bound
  clone returned unverified on both preflight reads. Native submission
  reused the V2 GUID and native polling after rebinding still returned
  the original implementation. Both layouts recorded the same 11 proxy
  jobs, 11 results and 11 bindings.
- `make test-runtime-e2e-prebuilt` passed in both layouts. The home
  snapshot tracked the replacement at height 2 and satisfied the shared
  event floor at tip 4 after restart. The retired route returned 404.
  Browser verification, Holder publication, outage recovery, bounded load,
  Trace and State Diff modes and local prepaid x402 also passed.

Search, position pages and developer reads

- A05 and A06 now use direct lookups and at most 20 prefix suggestions
  from one writer snapshot. The fresh schema drops search history and its
  retention worker. Identity collisions survive a text limit of one.
  PostgreSQL tests cover changing labels, literal prefixes, shared Token
  and NFT symbols, deployment changes, name expiry, UserOperation
  publication and reorgs. `TestSearchSkipsRepeatedObservations` exercises
  generic plans with 20,000 observations, including 16,000 repetitions.
  A local miss read one entry per name and symbol index and a hit read
  20 per index. These counts describe the prefix seeks in this fixture.
- A09 single-block continuations now reject repair, detachment and
  reattachment. `TestBlockTransactionCursorPinsAttachmentAndBundle`
  reproduced five stale reads before the fix and passed with a fresh
  traversal of the retained orphan. Token events, address transfers and
  internal calls froze blocks 1–2 through a backfill of block 0 in
  `TestActivityPositionsExcludeLaterHistoryAndDetectRepair`. The ordinary
  reader stayed empty. Only a refreshed page included block 0 and its
  decimals. An in-range repair invalidated all three traversals.
- B10, L02, L03 and L09 now have native developer reads for exact Blob
  bytes, time boundaries and future-height estimates. The generated
  client exposes all three. The local Preview CLI uses the native Blob
  route. `TestDeveloperReadsShareV2QuotaAndPrepaidLedger` matched each
  native and V2 operation, resource digest and debit on PostgreSQL 19.
  At base price 3 the debits were 15, 6 and 6 per protocol. Four failures
  released their holds. After repricing to 4 the next Blob cost 20,
  leaving 26 available and zero reserved from a credit of 100. The
  129-block fixture exercised a history gap and a 128-block estimate.
- All four PostgreSQL 19 race shards passed with the runner above and
  the deadlock guard enabled. Of 710 distinct top-level cases, 707
  passed with the same three conditional skips. Shard 2 passed a full
  rerun including the ABI directory replay and both ENS worker cases.
  The final Token catalog cleanup also passed focused PostgreSQL race
  tests for state, activity, search, cursor invalidation and billing.
- `make check` passed, including API and SQL generation, the Go unit
  and race suites, all 1,046 Vitest cases and deployment checks. The
  locked jsdom dependency now resolves parse5 8.1.1. The high-severity
  audit gate passed with two moderate findings remaining.
  `make test-e2e` passed all 285 Chromium cases. Search ran at 390,
  768 and 1440 pixels in both languages and themes. `make test-rustfs`
  passed. `make test-preview-contracts-prebuilt` passed with local ENS
  publication. `make test-preview-consensus-prebuilt` passed on the
  split topology, comparing the issued Blob with native bytes, decoded
  V2 bytes and independent Lighthouse readback.
- `make docker-build docker-image-check` produced `9ac9a02d8f61`.
  `make test-schema-e2e-prebuilt` and `make test-runtime-e2e-prebuilt`
  passed. Both production layouts found genesis, estimated a future
  height from five blocks and rejected a past target on local Anvil.
  The two successful reads raised debits from 76 to 80, leaving 120
  available and none reserved. Final top-up credits and the recipient
  balance both reached 600.

Beneficiary blocks, counts and A09 pagination

- L03 adds native developer reads for execution header beneficiaries
  and per-block counts. Both originally shared PostgreSQL queries with V2. The
  beneficiary cursor seeks the next matching height in either order.
  With indexing configured at block 7, a hit reported partial history
  and a miss remained unavailable. The 129-block case skipped a
  different beneficiary at 127 when continuing from 128 to 126.
- The expanded `TestDeveloperReadsShareV2QuotaAndPrepaidLedger` matched
  all five native and V2 operations and resource digests, including the
  first beneficiary page. At base price 3 each beneficiary page cost 15
  and each successful Core count cost 3. Withdrawing Trace omitted the
  internal count while preserving one transaction and a published Token
  zero. At this checkpoint V2 required both stages. Eleven failures released their
  holds. With continuation, partial counts and repricing, a credit of
  150 ended at 128 debited, 22 available and zero reserved.
- A09 now pins the upper hash of a historical address log filter.
  A reorg above the filter preserves the cursor. Global and participant
  UserOperation pages retained blocks 2–3 after backfill to the activation
  block at height 1. Same-hash repair invalidated those pages. Transaction
  receipt logs rejected both repair and reattachment. Empty-reader fixtures
  exercised the writer paths for address logs, transaction logs and Holder
  releases.
- Nine focused PostgreSQL 19 race cases, six related Go packages and
  tagged vet for integration, runtime and x402 passed. All four race
  shards passed with the same runner and deadlock guard. Of 712 distinct
  top-level cases, 709 passed with the same three conditional skips.
  Concurrent runs encountered migration timeouts and lost enrichment
  leases. The reruns used at most two shards, with managed PostgreSQL
  for 1–2 and disposable PostgreSQL 19 on tmpfs for 3–4. Three ENS worker
  cases also lost publication fences and passed unchanged both together
  and in their full shards. The cause remains unconfirmed.
- `make check` passed including 1,046 Vitest cases. The dependency audit
  reported two moderate findings. `make test-e2e` passed all 285 Chromium
  cases. `make test-rustfs` passed. The production image `37f5682583f9`
  passed `make docker-build docker-image-check` and
  `make test-schema-e2e-prebuilt`.
- `X402_LOCAL_IPV4_SUBNET=10.241.73.0/24 make test-runtime-e2e-prebuilt`
  passed. Both production layouts matched the beneficiary and single
  transaction at height 4 against Anvil by hash. Four successful reads
  raised debits from 76 to 86. Rejecting a past target left no hold.
  The account had 114 available before further top-ups. Final credits
  and the recipient balance both reached 600.

Delegation history, asset directories and current balances

- A09 and D12 now read applied EIP-7702 changes on the writer. The fresh
  schema stores the exact prior delegate from ordered authorization
  execution. Both the summary and list require published State Diff.
  In PostgreSQL 19, backfill at 8 and an append at 12 preserved pages
  for 9–11. Withdrawing 10 invalidated the cursor. A fresh page kept
  the true predecessor at 11 despite the gap. The UI shows partial
  coverage through forward and backward navigation.
- A09 also rechecks the Core and Token revisions after external asset
  and owner reads. With the hash unchanged, withdrawing a candidate
  while its directory was being reconciled forced a first-page retry
  and invalidated a continuation. A fresh request returned the single
  remaining candidate and partial coverage.
- L04 adds [current developer reads](../architecture/api.md#developer-reads)
  for single and batch ETH balances, ERC-20 balance and total supply.
  Sync fills missing inputs at the selected hash. Tests exercised
  duplicates, 20 and 21 positions, true zero and maximum uint256.
  Missing and quarantined inputs report item status without values.
  The V2 comparison used whole-batch failure and the two Token aliases.
- `TestDeveloperReadsShareV2QuotaAndPrepaidLedger` matched resource
  digests and charges for nine native operations and V2. At base price
  3 the four current operations cost 6, 120, 6 and 6. The expanded
  fixture released 13 holds and ended with 416 debited, 34 available
  and zero reserved from 450 credited. Focused race tests and tagged
  vet passed for the integration and runtime changes.
- The writer paths for proxy and ENS history already use their own
  publication identities. `TestProxyPublicQueryHistoryCursorReplacementAndClone`
  kept the snapshot through an append and rejected a replay within it.
  `TestENSHistoryGroupingPaginationAndReorg` preserved the original event
  snapshot through a new head and rejected it after reorg before collection.
  The extended `TestENSV2RealContractsDiscoveryAndSharedPaths` passed
  separately with `-race`. Repairing a missing `Linked` association at the
  same hash invalidated only the alias snapshot. Refresh returned the
  link before the original subregistry event. The other name sharing
  the transaction and resolver kept its snapshot.
- All four PostgreSQL 19 race shards passed with the runner above. Of
  713 distinct top-level cases, 710 passed with the same three conditional
  skips. `make test-rustfs` passed. The production image `bbc18368aff1`
  passed `make docker-build docker-image-check` and
  `make test-schema-e2e-prebuilt`.
- The full `^TestENS` PostgreSQL race suite and all 285 Chromium cases
  in `make test-e2e` passed. `make test-runtime-e2e-prebuilt` passed
  in both production layouts. The local x402 fixture compared all four
  current reads with Anvil at each layout's block 4 hash. The four
  block reads and four current reads raised debits from 76 to 132.
  Of 200 credits, 68 remained available and none reserved. Further
  top-ups brought both ledger credits and the recipient balance to 600.
- `make check` passed, including generation, Go unit and race suites,
  1,046 Vitest cases, security and deployment checks. The dependency
  audit reported two moderate findings.

Filtered activity, global logs and contract evidence

- L05 adds six [activity reads](../architecture/api.md#activity-and-logs).
  Transactions, calls and ERC-20/721/1155 transfers support directional
  selectors and range-only reads. Calls also support a transaction hash.
  Withdrawals keep the global index and gwei. The native limit is 10,000
  blocks. Tests exercise ERC-1155 batch positions, receipt status and
  withdrawal of Trace publication.
- L06 uses the same log positions with or without an emitter, up to
  100,000 blocks and 2,048 candidate evaluations per page.
  `TestDeveloperSparseLogsResumeAtScanLimit` found the sole match at
  index 2,048 among 4,097 logs in both directions. The first empty page
  continued, the final empty page stopped. A tip append preserved a
  cursor and same-hash Core repair invalidated it.
- L07 adds [exact ABI, source and creation evidence](../architecture/api.md#contract-evidence).
  The ordered batch accepts one to five distinct addresses. A published
  CREATE2 survived partial history with an explicit coverage flag.
  Publishing the missing block proved absence for the other address.
  Withdrawing Trace removed the factory evidence from both protocols.
  In `TestVerificationPinsCreationAndCodeAcrossIndependentRepairs`, native
  source distinguished creation at 0 from observation at 1. Redeployment
  of identical code at 2 required fresh verification and returned the
  new creation block, transaction index and trace path.
- `TestDeveloperReadsShareV2QuotaAndPrepaidLedger` matched all ten
  first-page resource digests, operation IDs and prices against V2.
  At base price 3 the ten pairs added 696 to the previous 416 in debits.
  Of 1,450 credited, 338 remained available and none reserved. Empty
  log pages released their holds. Incomplete creation batches withheld
  bytecode.
- `make generate`, `make check` and `make test-rustfs` passed, including
  1,046 Vitest cases. The dependency audit reported two moderate
  findings. Tagged vet passed for integration and x402.
- Image `d225ef4f7f49` passed `make docker-build docker-image-check`,
  `make test-schema-e2e-prebuilt` and `make test-runtime-e2e-prebuilt`.
  In both layouts the x402 fixture matched creation bytecode, sender
  and the global mint log to the Anvil deployment at block 1. These
  three reads raised debits from 132 to 197, leaving 3 available and
  zero reserved. Final credits and the recipient balance reached 600.
- All four PostgreSQL 19 race shards passed with the runner above and
  the deadlock guard enabled. Of 714 distinct top-level cases, 711 passed.
  The deadlock child fixture, rendered Helm config and optional Vyper
  matrix skipped. The extended redeployment assertions passed separately
  in the focused integration race run. `make test-e2e` passed all 285
  Chromium cases.

Funding, receipts, verified assets and caller migration

- Nine more [developer reads](../architecture/api.md#funding-execution-and-assets)
  bring the direct mappings to 28. The first funding proof includes the
  EOA observation, the originating block and the call position. The two
  status reads share a canonical receipt. Withdrawal of the failed root
  Trace removed its explanation without turning failure into absence.
  A pre-status receipt returned 422. An unknown transaction returned 503
  before backfill and 404 after coverage reached genesis.
- On PostgreSQL 19 with `-race`, `TestDeveloperFundingReceiptsAndAssets`
  matched nine operation IDs, first-page digests and amounts against
  V2. At base price 3, 18 successful reads debited 1,920 of 3,000.
  The free and operator reads added no debit. Six unsuccessful or empty
  results released their reservations. The test preserved proven zero
  supply, omitted stale supply, invalidated withdrawn Holder selectors
  and cursors and returned ERC-721 IDs 7 then 10 across a head append.
  Same-hash Token withdrawal invalidated the continuation.
- `TestDeveloperHoldingsRequireWholeCollection` withheld the last of
  201 candidates. Both protocols released the hold despite a page size
  of one. With exact evidence, two batches yielded 200 positive IDs and
  a reorg invalidated the inventory cursor. The 1,001-candidate fixture
  fails before reconciliation. `TestAssetDirectoryRejectsReplayDuringExactRead`
  withdrew a candidate during the state call and rejected the result.
  [Free candidate pages](../architecture/tokens.md#exact-balances-holders-and-ownership)
  still report unresolved observations separately.
- L10 removed the sole ETH quote endpoint and its private fetch and
  cache code, deployment settings and feature flag. Shared adapter
  storage, expiry maintenance, API base pricing and payment settlement
  remain. The handler rejected GET and POST without dispatch or
  reservation even with a stale quote price. OpenAPI and the published
  price list now cover 30 operations.
- The runtime and x402 fixtures use keyed native reads. Both runtime
  layouts checked filtered transactions, funding and failed receipts,
  Anvil block counts, ERC-721 observations, inventory and the same two
  finalized Holder releases through public and developer routes.
  Preview uses native NFT pages and binary Blob downloads with the
  independent Lighthouse comparison.
- L08 moved the Preview tool and explicit Hardhat proxy calls to native
  submission and polling. The Preview tool saved the job before an
  interrupted poll and reused it after reopening the run. The focused
  test observed one submission and two polls. All 39 Preview tool tests
  and `make test-hardhat3-provider-compat` passed.
- Reconciled the 36-action inventory with the catalog, developer routes
  and OpenAPI. All 28 native paths and operation IDs matched. All 30
  pre-cutover read weights matched, including the two Token aliases.
  Only the paired developer reads and the historical proxy GUID test
  still exercised retiring actions at that point.
- `make generate`, `make check`, `make test-rustfs` and `make test-e2e`
  passed, including 1,046 Vitest and 285 Chromium cases. The package
  audit reported two moderate findings. All four PostgreSQL 19 race
  shards passed with the runner above. Of 715 distinct top-level cases,
  712 passed. The subprocess fixture, rendered Helm config and optional
  Vyper matrix skipped. The separate Helm check passed.
- After the shard run, 16 proxy and five read cases passed with
  `-race` on PostgreSQL 19 after switching their fixtures to native
  requests. They cover negative evidence, management and UUPS replay,
  A → B → A binding identity, cross-chain gaps, factory CREATE2,
  ERC-20 cache isolation and Holder release selection.
- Image `8862b22f8a68` passed `make docker-build docker-image-check`
  and the prebuilt schema and runtime gates. In both x402 layouts the
  developer reads left 197 debited, 3 available and zero reserved.
  After the final top-ups the recipient balance matched 600 credited.
- `make test-foundry-e2e-prebuilt` and
  `make test-hardhat3-e2e-prebuilt VERIFICATION_PARALLEL=2` passed on
  local ARM64 in both layouts. Each Hardhat run recorded 11 proxy jobs,
  11 results and 11 bindings. Restart reused the job. Upgrade required
  a new binding and retained the prior job outcome.
- The prebuilt Preview metadata, consensus, contracts, tools and x402
  gates passed. The user key spent 200 on NFT reads and the operator
  key left credit unchanged. The
  [focused proxy scenario](../../preview/docs/testing.md#manual-scenario-tool-acceptance)
  passed in both layouts, including browser checks, lifecycle resume,
  upgrade and a read-only check after restart.

#### T06 verification adapter cutover

Reconciled the [36-action inventory](../architecture/p81/product-scope.md#disposition-of-36-v2-actions)
with the [native developer catalog](../architecture/api.md#developer-reads)
and the [source verification adapter](../architecture/etherscan-v2-compatibility.md).
After the earlier L10 and L11 removals, the last 28 query actions and two
proxy extensions left `/v2/api`. The 26 distinct queries and two shared
preflight reads account for all 28 native prices. New token point reads
use `account.tokenbalance` and `stats.tokensupply`. Historical charges keep
their original alias and amount. Submission and polling have no price.

- `TestRetiredActionsCannotDispatchOrCharge` first reproduced
  `blob.getblob` reaching parameter validation. With stale prices supplied,
  GET and POST now reject all 32 retired actions before dispatch or
  reservation. Source preflights retain `api:read` and weights 1 and 5
  under billing. Submission and polling require `contract:verify`.
- Focused PostgreSQL 19 race tests exercised native resource digests,
  quotas, repricing, historical Token charges, operator exemptions and
  release on missing evidence or a stale cursor. One collection crossed
  the 200-item batch boundary. A 1,001st candidate stopped the read
  before state acquisition. Native proxy submission reused a persisted
  job and polling retained its original evidence across an upgrade.
  Query plans exercised the beneficiary, timestamp and topic-zero indexes.
- Compared the table against `internal/apiops`, OpenAPI, the generated
  SDK, API guide and rejection cases. All 28 native identities, weights,
  paths and client operations matched. `TestDeveloperReadsSharePreflightQuotaAndPrepaidLedger`
  left 599 debited and 851 available, including two historical charges of
  6 each. The nine funding, receipt and asset reads left 960 debited and
  2,040 available. Both checks found zero reserved.
- `make generate`, `make test-rustfs`, `make test-hardhat3-provider-compat`
  and tagged integration and runtime vet checks passed.
  `make docker-build docker-image-check` produced local ARM64 image
  `7786cc24987f`. `make test-schema-e2e-prebuilt` passed.
- `make test-hardhat3-e2e-prebuilt VERIFICATION_PARALLEL=2` passed
  BytecodeDB, Hardhat 3 and topology scheduling. Both layouts recorded
  11 proxy jobs, results and bindings each. The native proxy workflow
  reused the job after restart and rebound after an upgrade.
- `make test-foundry-e2e-prebuilt` passed in both layouts, including
  Forge ABI preflight, Standard JSON, POST watch, repeat verification
  and Geas. Hardhat used source preflight and GET polling.
  `make test-vyper-e2e-prebuilt VERIFICATION_PARALLEL=2` verified
  six versions over native and tool routes. All 12 jobs and results
  succeeded per layout. These are local ARM64 application checks.
- `X402_LOCAL_IPV4_SUBNET=10.241.73.0/24 make test-runtime-e2e-prebuilt`
  passed in both layouts. After developer reads the local x402 account
  had 197 debited, 3 available and zero reserved. The final 600 credited
  matched the recipient balance. Preview x402 exercised EIP-3009,
  Permit2, restarts, an outage and paused-chain recovery.
- `make check` passed generation, OpenAPI, unit and race tests, 1,046
  Vitest cases, security checks, Helm rendering and deployment checks.
  The package audit reported two moderate findings. `make lint-go format-check`
  passed on the final source. `make test-e2e` passed all 285 Chromium
  cases, including traversal beyond 1,000 rows, reorg invalidation,
  removal of an orphan before replacement and recovery of the shared
  event stream after cursor expiry.
- The prebuilt Preview metadata, consensus, x402, tools and contracts
  suites passed. The local x402 and Preview runs exercise fixture funds.
  They establish neither live Sepolia settlement nor release capacity.
- The PostgreSQL 19 race runner above passed shards 1–4 with the
  database-wide deadlock guard enabled. Shard 3 initially could not
  acquire the baseline before migration. It passed unchanged on a fresh
  managed database. Of 714 distinct top-level cases, 711 passed.
  The deadlock child fixture, standalone Helm configuration and optional
  compiler matrix skipped conditionally. The separate Helm render test
  and Vyper application suite passed.
- `TestPreviewProxyVerification` passed in both layouts with
  `previewmetadatae2e` and the same production image. It exercised
  native UUPS binding and upgrade, browser checks, lifecycle resume
  and read-only verification after restart.

### P81-T07

- K01–K11 retain separate SIWE, scoped key, quota and administrator
  checks. The writer records operator grants and authenticated role,
  status and session changes with their actors and timestamps.
  [Watch and export behavior](../architecture/web.md#private-watchlists-and-bounded-exports)
  keeps notification progress separate from the public event stream.
- `TestWatchlistFanoutExcludesEnrollmentHeightReplacement` enrolled 33
  owners in both device/watch orders. No intent covered the replacement
  at the enrollment height. The next finalized block reached all 33
  in two batches. Restart resumes unclaimed work.
  `TestPushLosingLeaderCancelsSendWithoutSnapshot` acquired the worker's
  query connection during a blocked send and checked that it retained
  no snapshot. Losing leadership cancelled HTTP and left one unknown
  attempt. Restart did not repeat it.
- `TestWatchlistFinalizedGapAndWithdrawal` activated after block 1.
  A missing Token result at 2 allowed both transaction reminders and
  a complete block 3 export with 516 activities. The combined range
  reported 2 until repair. Closing the gap produced 520 Token intents.
  A pause cancelled a queued send. Same-hash repair, Token withdrawal
  and session revocation each stopped an in-flight file before delivery.
- M01–M07 use the [account and payment ledgers](../architecture/billing.md#prepaid-credit-and-top-up-identity).
  `TestPrepaidRequestRecovery` raced two requests for one reservation.
  After a price change the rotated key recovered the original debit
  and weight. Changed inputs conflicted. A repeat blob request
  returned the recorded debit without another archive read.
  Adjustments retained the administrator and executed once. The personal
  history distinguishes charged and released requests across pages.
- `TestTopupSurvivesExplorerReorg` detached the original transaction
  while settlement was pending. Independent confirmation credited 50
  units once, even after reattachment and another detach. A second
  payment network could reuse a transaction hash. The original network
  could not credit a second intent with it. Recovery after expiry
  retained the submitted hash and the separately proven payment hash.

Local acceptance included both production runtime layouts.

- `make check` passed generation, OpenAPI, lint, Go unit and race tests,
  1,048 Vitest cases, security checks and deployment checks. The package
  audit reported two moderate findings. `make lint-go web-lint format-check`,
  tagged integration and runtime vet checks and `make test-rustfs` passed.
- The managed PostgreSQL 19 runner passed all four shards with and
  without `-race` using
  `go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`.
  Normal shard 2 ran through `make test-integration INTEGRATION_SHARD=2 INTEGRATION_SHARDS=4`.
  Each mode passed 714 of 717 distinct top-level cases with the database
  deadlock check enabled. The runner waits for TCP readiness after
  initialization. The deadlock child fixture, standalone Helm test and
  optional Vyper matrix skipped conditionally. The deadlock parent and
  separate Helm render passed. The blocked-send regression also passed
  focused runs in both modes.
- `make test-e2e` passed all 285 Chromium cases. Focused reruns of
  `web/e2e/account-billing.spec.ts` and `web/e2e/watchlist.spec.ts`
  passed all 15 cases with the added assertions. They covered keyboard
  access to a 128-character request ID at 390, 768 and 1440 px in both
  languages and themes, pending and active watches and the CSV cutoff.
- `make docker-build docker-image-check` and
  `make test-schema-e2e-prebuilt` passed. The runtime and final builds
  shared all 22 filesystem layers.
- `make test-runtime-e2e-prebuilt` passed. Before finality there were
  no intents or pushes. A local HTTPS receiver decrypted one creation
  notification for replacement block 2. Restart left the count at one.
  The CSV identified that block by number, hash and UTC cutoff and
  excluded the orphan. Priced reads debited 197 of 200 units with no
  hold. After EIP-3009 and Permit2 recovery the recipient and account
  both showed 600 units credited.
- `make test-preview-gateway` and `make test-preview-x402-prebuilt`
  passed through the Reth gateway. Four payment options added 606 units
  and reads debited two per layout. With mining paused, the original
  transaction remained pending. Mining resumed and reconciliation
  credited it once. Replay, exact approvals, recreation and an isolated
  payment network outage passed.
- `make test-rustack-x402-prebuilt` passed with Rustack v0.0.2 and
  two Anvil networks. Both layouts recovered an uncertain broadcast
  with its original hash and nonce. Independent receipts, transfers
  and journals matched eight unique credits totaling 800, one debit
  of two and no outstanding hold per layout. Both methods passed on
  each chain, including KMS recovery and facilitator restart.
  `go test -race ./internal/facilitator ./cmd/x402facilitator` and
  `node --test preview/reth/test.mjs` passed.

The local funds, emulated signing service and controlled push receiver
do not establish live Sepolia settlement, AWS IAM enforcement or
closed-page delivery through a real browser provider.

### P81-T08

The [second review repairs](#second-review-repairs) close the local
finality and lease counterexamples against `053e1ede`. T08 remains in
progress. The five external checks and deployment-scale measurements
below still need independent evidence.

Both production layouts passed the 48 outstanding local checks in the
[product audit](#product-audit). Five decisions still require independent
infrastructure or records. The [remaining acceptance](#remaining-acceptance)
also covers sustained throughput, storage and recovery at deployment scale.

Run the [history and recovery procedures](../testing/performance.md#history-and-recovery)
from the repository root. Measurements below use the P81 working tree
and PostgreSQL 19. Use the same `IMAGE` for the build and all prebuilt
gates. The asset regression compares the same fixtures before
and after each membership change.

#### Second review repairs

Fresh PostgreSQL 19, an isolated chain, synthetic archives and simulated
external services were used throughout. The following evidence supersedes
earlier results for these cases.

- **P0.1, P0.6 · N-R01, N-R08, N-R09.** With H=1, N=4 and a conflicting
  parent at F=3, both two- and eight-block windows retained H=1 and wrote
  neither marker. Adjacent conflicting Safe and F behind N=7 also stopped
  the first prefix. PostgreSQL retained four sealed blocks, two selected
  blocks and one view change through the same adjacent conflict.
  `TestSafetyHaltRequiresOperatorRecovery` exercised
  a second owner, restart, expiry and failed status persistence. Neither
  readiness nor watch finality returned. An active dataset pin and the
  wrong term both blocked offline recovery. The CLI accepted the correct
  term exactly once and wrote one audit row. A blocked final writer lock
  crossed the database deadline and rolled back the mapping, attachment,
  checkpoint, changes and outbox. Lost commit replies on append and
  prepend left exactly two attachments, changes and canonical events.
- **P0.2–3 · N-R10.** UserOperation detail, search, block, transaction
  and block transactions returned unavailable across a known head gap,
  restored leases and an unsuccessful first poll. An established hit
  remained readable. Block counts with only height 7 selected and an
  older observation of 5 treated 6 as unknown and returned the known
  counts for 7. A missing observation could not establish 8 as future.
  Verified absence still requires complete coverage.
  ERC-4337 correction and recovery, stale cursors and NFT revert cases
  passed. The single-address `account.balance` route now accepts a
  canonical tag with the original weight of two. Developer reads tested
  identity, billing, invalid tags and local proof gaps.
- **P0.4, P1.8 · N-R02, N-R07.** The injected test provider passed the
  browser's exact call and block parameters to Anvil. Both layouts read
  1, withheld the read during an unavailable inclusion lookup, then read
  2 at the receipt hash. Generic ProxyAdmin calls verified the proxy
  argument, owner, management identity and independent confirmation.
  Cancellation, changed ownership and changed bindings stopped the send.
  Dedicated Beacon and UUPS paths also exercised authority and simulation.
- **P0.5, P1.5 · N-R03, N-R04.** A late acknowledgement survived final
  claim expiry, an unknown outcome, input cleanup and worker restart.
  Disabled and different services skipped it. Only the original service
  received one status GET. The public summary retained the chain, target
  and ticket under the same job ID. Independent principals, shared
  artifacts and both orderings of factory repair and dispatch passed.
- **P1.1–4, P1.6–7.** Name expiry, replay, reverse proxy publication order,
  verified Genesis origin, pre-status receipts, six Amsterdam boundary
  cases, Holder release pagination, optional Blob bodies, consensus
  snapshots, resolver and chart rules passed locally. Allocation,
  ReviewedHolder, NameHistory, Product, Charts, Routes and MixedRepair
  passed in both layouts. A frozen reader saw neither of two replacements
  while current API reads tracked the writer and the same-hash repair.
- **P2.1–3, P2.5 · N-R05, N-R06, N-R11.** DeFi yielded to Core at the
  origin row and retried with both identities checked. ENS and deferred
  proxy, chart and browsing contention tests passed. Unavailable Lido
  observations omitted both requested and settled quantities. Interrupted
  acquisition reused 200 of 201 balances only with matching evidence.
  Supply conflict quarantined the attempt and the retry read all 201.
  A 1,537-address seed and retired cleanup spanned four bounded pages.
  A separate run seeded 4,096 distinct addresses with zero and large
  nonzero balances. Exact-hash fixture RPC read one code, one supply
  and 4,096 balances per release, yielding 3,856 positive members.
  Discovery took 113 and 171 ms. Acquisition took 37.40 and 36.53 s.
  Final pages including publication took 6.50 and 5.78 ms. Same-hash
  invalidation and old-cursor rejection took 57 ms. Both complete
  membership versions remained on disk. Two synthetic million-member
  versions used 177,053,696 then 354,050,048 cumulative relation bytes.
  This measures storage and paging only. Real archive acquisition, long
  retention and reclamation under continued arrivals remain open.
- **P2.2, P2.4, P2.6.** Batches retained per-height revisions and
  withdrawal semantics. Ordinary log arguments were materialized on
  demand for an indexed 508-log fixture. With a verified ERC-20 ABI,
  deferring formatting for a transfer call reduced allocations
  from 17 to 7 and bytes from 1,528 to 1,072. For a Transfer log the
  corresponding figures were 30 to 16 and 2,548 to 1,867 bytes per
  operation across three benchmark runs. Diamond execution routes and
  shared compilation units remained readable. The dependency guard
  rejected 100,001 existing journals before detaching. Failure in block
  65 kept the first 64 private. A retry switched once. The admission
  estimate is separate from peak heap and WAL measurements.

A cleanup run started with 51,200 never-published, retired balances
older than seven days. With the production scheduler, 512-row batches
drained in 25.80 s (1,985 rows/s). During cleanup, appends every 150 ms
after the preceding work and same-hash repairs of the first block
completed together. The 145 appends and 144 repairs had P95 of 21.76
and 14.45 ms, maxima of 42.46 and 32.65 ms. All 146 canonical heights
remained selected. The combined WAL delta was 8,090,840 bytes. This
short run measures transaction time, including any lock waits.

Local cost comparisons used the same input on `053e1ede` and the repair
tree. The switch replaced one selected block with 65, with either zero
or 20,000 synthetic journal records on the old block. The median of
three runs fell from 185 to 130 ms and from 3,452 to 330 ms respectively.
In the latter case median WAL was 11.19 and 11.22 MB. Sampled Go heap
growth in the repair trials was 4.48–4.80 MB. Full-history heap, lock
waits and WAL for complex business withdrawals remain unmeasured.

**P2.7.** For 2,000 events the single-device scan took 302 then 281 ms,
and the 16-device scan took 4,316 then 525 ms.
For 256 empty heights the single-device scan took 243 then 30 ms.
Single-device CSV took 259 then 246 ms for 2,000 events and 45.3 then
44.8 ms for 256 empty heights. The six fixed-time exports across both
device layouts matched byte for byte at 50, 500 and 2,000 events.
Confirmed CSV remained available with a stale observation or expired
writer. A safety halt, missing input, withdrawal or revoked session
prevented delivery. One-, five- and ten-year hourly query P95 in the
repair run was 30, 41 and 55 ms over five reads per span. These timings
describe local samples with concurrent tests.

The history gate replaced the crashed writer service in isolation and
verified a higher term before publishing. Each layout closed a 32-block
gap during four live arrivals, recorded 74 inputs and served 1,200 hot
requests in 30 seconds with zero errors and final lag zero.

| History and recovery                 |       All roles |    Split roles |
| ------------------------------------ | --------------: | -------------: |
| Net catch-up in blocks per second    |           30.35 |          30.00 |
| Drain time in seconds                |            9.30 |          10.30 |
| Requests per second                  |           40.02 |          40.01 |
| P95 / P99 in ms                      | 203.10 / 257.55 | 35.13 / 139.25 |
| Database growth in bytes             |      15,998,976 |     16,449,536 |
| WAL in bytes                         |      21,427,240 |     22,965,208 |
| Writer replacement in seconds        |           25.50 |          25.09 |
| Verified dump and restore in seconds |            2.19 |           7.18 |
| Restored H / F                       |         40 / 38 |        40 / 38 |

At depth one, withdrawing one or 200 transfers touched 64 monitored
rows in each layout. A separate local exercise restored a PostgreSQL
dump and a RustFS object into empty services. Three references resolved
to one 131,072-byte body. Wrong anchor, old dataset identity, absent
object and corrupt bytes were rejected. All services shared one host.

Local gates included `make check`, `make test-e2e` (286 Chromium
tests), four isolated PostgreSQL shards in normal and race modes,
`make test-rustfs` and `make test-vyper-matrix` (25 compiler releases).
The finality, recovery, count, worker and Holder regressions also ran
individually with the race detector. Production image identity, schema,
runtime, Hardhat 3, Foundry, Vyper, Browser Verification and local
Rustack gates passed. The dual-chain test restored pending and credited
snapshots in each layout, reconciling eight credits totalling 800 and a
single debit of two. Independent evidence beyond a backup cutoff
remains necessary.

A separate short run scheduled 30,000 requests per layout over 60 s
at 500 RPS, using the same four hot reads during history recovery.
The 512-worker samples used a five-second timeout and the reference
rate, P95, error and lag thresholds. The first 128-worker trial stopped
after the all-roles layout achieved 332.42 RPS with 9,618 errors and
730.93 ms P95. The repeats below kept both layouts running even when
one missed a threshold. Final lag was zero throughout.

| Short trial                    | All roles RPS | Split roles RPS | All roles P95 (ms) | Split roles P95 (ms) | Errors (all / split) |
| ------------------------------ | ------------: | --------------: | -----------------: | -------------------: | -------------------: |
| 128 workers                    |        490.33 |          483.36 |             291.82 |               360.55 |            226 / 705 |
| 512 workers during other gates |        409.92 |          499.45 |             226.25 |                65.45 |            5,402 / 0 |
| 512 workers after the gates    |        499.57 |          499.58 |              42.97 |                53.73 |                0 / 0 |

The earlier failures lacked an HTTP status. The original driver groups
admission drops and transport failures together, so those results cannot
identify the cause. A repeat that distinguished client errors observed
only HTTP 200 responses in both layouts. The short fixture lacks the
reference data, topology, concurrent Holder and ENS work, independent
resource samples and 30-minute observation required for P70-T04.

#### Acceptance repairs

T08 remains in progress. The following checks use the repair working tree
based on `2aebaa41`, fresh PostgreSQL 19 and isolated services. The
[remaining acceptance](#remaining-acceptance) requires independent evidence.
Never repeat an operation whose delivery is unknown.

- **S01, S02, R05.** The sync tests rejected inconsistent intermediate
  headers and markers before publishing a prefix. PostgreSQL kept [4,5]
  intact when the conflicting marker was the common ancestor below L.
  A rejected status write left a stored success but removed both live
  readiness and watch finality on writer release. A forced failure at
  replacement 65 kept the first 64 sealed blocks private. Retry switched
  once. The store and sync tests cover exact limits, oversized blocks and
  a terminal halt on budget exhaustion.
- **X01, R01, P08, R06.** Missing prefixes and observed head gaps withheld
  negative answers, including transaction resources. A known pending or
  replaced transaction remained readable. Legacy signatures and root-only
  or dual-field receipts preserved the unknown execution outcome.
  Authenticated Genesis code produced a creation with no creator or
  transaction. Funding alone did not. The Amsterdam writer passed six
  boundary cases. Both runtime layouts rejected a different schedule
  without updating the stored capability.
- **S03–S05, P05–P07, P10, R03, R07.** Two corrected heights withdrew
  ERC-4337 coverage. Verification failure, Token, ENS and Holder tests held
  writes until the original deadline and observed rollback. ENS withdrew
  its projection on scan rewind, resumed at coverage and yielded to the
  conflicting Core lock. Proxy withdrawal invalidated history and wallet
  eligibility before a replacement job was scheduled. The correction
  contract includes outbox replay.
- **P01–P04, R02.** Routes held the next observation while the browser
  tried the old target. No stale send reached the wallet. UUPS tests
  simulated the exact operation and required separate confirmation.
  PostgreSQL recovered the same external UUID across address case and
  metadata ordering, preserved distinct large integers and returned the
  same failed job after input cleanup. An expired last claim preserved
  an unknown intent or allowed one GET-only recovery for a known ticket.
  Product checked one unknown and one acknowledged dispatch in each layout.
- **X06, C05, P11, P12.** The creation hint test drove a failed acquisition
  through retry, trace publication, separate code acquisition, verification
  and public constructor decoding. A failed input after operator replay
  allowed one retry per attachment and bundle revision. ABI tests read
  arguments and reverts after publication and reconstructed calls after
  an expired lease.
  Product exercised factory reuse and Charts compared rule versions
  between overview and detail.
- **P09, R04, X03.** Four Lido snapshots queried 2, 1, 1 and 2 requests.
  Duplicate receipts removed the payment details. Holder recovery read
  200 balances before interruption, one more at the same endpoint or
  all 201 again at a replacement endpoint. Correction required 201 new
  reads. Cleanup left zero eligible unpublished balances and retained
  all 402 previously published rows, including retired releases.
  These are fixture counts, with no production size estimate.
- **P2.1–P2.6.** `TestDeferredBrowsingAndProxyCoverageShareLockOrder`
  and `TestProxyInteractionCoverageBatchReplayLockOrder` exercised the
  common publication order. A transaction drains the affected heights
  together and takes each stage lock once per chain. Per-height revisions,
  ordered publication locks and exact Holder balance checks remain.
  Reorg preparation caps each batch at 64 blocks, 16 MiB and 16,384
  estimated rows. The two paths together allow 128 MiB and 100,000 rows.
  The final switch has a one-minute deadline. The input limits do not
  bound process memory or the number of dependent rows invalidated.
- **P2.7.** A focused `go test -race -tags=integration -count=1 -v
  ./internal/integration` run selected `TestWatchlistScanAndExportGrowth`,
  `TestWatchlistEmptyHistoryGrowth` and
  `TestHistoricalAnalyticsTenYearHourlyRollupQueryStaysBounded`. For one
  watch and 50, 500 and 2,000 events, 1, 8 and 32 pages took 21, 166 and
  456 ms. CSV took 89, 158 and 553 ms. At 4, 32 and 256 empty heights
  scans took 107, 90 and 1,017 ms. CSV retained its 231-byte header.
  P95 over five reads at 1, 5 and 10 years was 35, 45 and 65 ms.
  Other tests were active. These measurements establish no capacity limit.
- **Local recovery and P3.** `make test-history-load-prebuilt` checked
  32 initially missing heights with four live arrivals, 74 execution inputs
  and 1,200 hot reads per layout. The all/split net rates were 28.62/6.25
  heights per second. P95 was 209/388 ms with final lag zero. Measured
  database growth was 15,990,784/16,277,504 bytes and WAL was
  21,137,280/21,688,344 bytes. Switching out one or 200 transactions at
  depth one recorded 60 writes in each run. Both restored writers reached
  40 with F at 38. Concurrent tests limit comparisons. The local RustFS
  and Rustack dual-chain checks passed. Independent M07 evidence and
  off-host recovery remain open. K04 stays paused.
- **Local gates.** `make docs-check plan-check openapi-check generate-check
  lint test test-race deployment-check`, `make test-preview-tools`,
  `make test-rustfs`, `make benchmark benchmark-integration BENCHTIME=3x`
  and `make test-e2e` passed with prepared dependencies. Web tests
  passed 1,070 cases in 86 files. Chromium passed 286 cases.
  `make test-integration` and `make test-integration-race` each used
  two shards. Including a focused rerun for the late addition
  `TestVerificationTraceRetryAfterOperatorReplayIsBounded`, each mode
  covered 735 top-level names. There were 732 direct passes. The remaining
  three run in the managed deadlock subprocess, rendered Helm acceptance
  and the separate native Vyper matrix. These checks passed. After the
  last code change, 33 focused integration cases passed again in both
  modes against separate databases. PostgreSQL advisory locks on job IDs
  span schemas within a database.
  The aggregate `make check` and `make security-check` remain outstanding.
- **Production layouts.** The prebuilt schema, runtime, Hardhat 3,
  Bytecode DB, Foundry and Vyper checks passed. Hardhat and Vyper used
  separate output storage to preserve prior results. The product suite
  compared Allocation, MixedRepair, NameHistory, Product, Charts and
  Routes in both layouts. Checks used successive builds. The final build
  repeated MixedRepair and Product with `go test -count=1 -timeout=45m
  -tags=runtimee2e,producte2e -run '^TestProduction(MixedRepair|Product)$'
  ./e2e/runtime` and the selected `IMAGE`. Both passed.

**P2.7 comparison.** Run the same three named tests above with
`go test -tags=integration -count=1 -v` on a dedicated PostgreSQL 19
database. For `710b54b6`, copy the two growth tests into a disposable
checkout, use its repository and finality fixture helpers and carry over
the three query spans. Production sources stayed at each revision.
Running the three versions serially in all six orders yielded 54 passes.
Each cell shows the median time in milliseconds over six runs for
each of the three input sizes. The chart row uses the median of six
five-read p95 values.

| Workload                            | `710b54b6`          | `2aebaa41`          | Repair working tree |
| ----------------------------------- | ------------------- | ------------------- | ------------------- |
| Scan 50 / 500 / 2,000 events        | 14.3 / 76.0 / 291.9 | 14.6 / 73.8 / 272.4 | 14.5 / 74.2 / 272.7 |
| Export those events                 | 43.3 / 48.7 / 241.6 | 53.9 / 56.8 / 249.4 | 54.3 / 57.4 / 250.5 |
| Scan 4 / 32 / 256 empty heights     | 43.2 / 35.5 / 215.2 | 46.6 / 37.5 / 237.5 | 46.7 / 37.5 / 229.2 |
| Export those empty ranges           | 24.4 / 22.9 / 35.0  | 32.8 / 30.6 / 42.1  | 33.9 / 30.8 / 42.8  |
| Hourly detail over 1 / 5 / 10 years | 31.4 / 42.7 / 54.9  | 31.8 / 42.6 / 54.7  | 32.1 / 42.4 / 54.5  |

All 2,000-event exports contained 781,193 bytes. CSV medians increased
from the original baseline at every size. The change was already visible
in `2aebaa41`. The measurements do not isolate its cause. Empty scans
still advance height by height. This experiment used one watch and one
device without delivering notifications.

The earlier repair samples below cover T01–T07 and predate this recheck.

- A conflicting advancing F leaves H unchanged. A compatible replacement
  advances. Same-height replacement, lease expiry, old terms and stale polls
  remove readiness. Window gaps and unknown NFT owners stay unverified.
  `TestUserOperationPagesPinConnectedRange` exercises withdrawal and repeated
  same-hash corrections. PostgreSQL lease tests force waits past the original
  task deadline while the chain writer stays live.
- Browser tests stop stale writes before wallet submission and require
  independent management confirmation. The local HTTPS fixture drops a POST
  acknowledgement. The worker preserves dispatch identity across restarts.
  Two authenticated callers retain distinct proxy jobs for one public binding.
  Current-target lookup, worker revalidation and source attribution share the
  same code and publication predicates.
- Integration tests cover zero-address pagination, ENS history revision,
  out-of-order proxy commits, release-pinned Holder pages and correction,
  exact creation evidence and the Amsterdam activation boundary. Public reads
  stay on the writer until replay through the required revision is provable.
- The `runtimee2e,producte2e` tests for Allocation, ReviewedHolder,
  NameHistory, Product, Charts, Routes and MixedRepair passed in both layouts.
  Product comparisons include normalized transactions, operation identities
  and business results. After two replacements and a same-hash correction
  the mixed fixture passed the database deadlock check. Publication uses
  one lock for the directory and history version. In a second run both
  layouts kept a connected reader frozen on the first branch at height 4.
  Each replacement served matching blocks, transactions and first funding
  from the writer. Repair of height 2 changed the Holder release and pool
  publication despite the reader retaining the same block hash.
- The legacy creation transaction returns unknown status and no successful
  contract address for a root-only receipt. `TestStatsPreserveUnknownReceiptOutcome`
  keeps total transactions but withholds failed and created counts.
  `TestDiamondProxyHistoryReorgAndHistoricalABI` requires successful
  creation evidence even with an uninterrupted directory interval.
- `make check`, `make source-check`, `make docs-check plan-check` and
  `git diff --check` passed. The web suite passed 1,059 tests. The two
  SolcJS cancellation fixtures now wait for a complete line from the child
  and passed 20 repetitions with the race detector. The subsequent
  `make -o web-build -o compiler-install lint-go test-go test-race` and
  the affected integration race shard passed. Compiler limits and
  timeouts are unchanged.
- Two PostgreSQL 19 shards passed `make test-integration` and four passed
  `make test-integration-race` with the installed compilers and built web
  assets. The final ABI reuse and empty-height scan cases also passed a
  focused race run. `make test-rustfs` and all 286 `make test-e2e` browser
  cases passed.
- After `make docker-build`, the prebuilt schema, runtime, Foundry,
  Hardhat 3, Vyper, Preview metadata and Preview consensus targets passed.
  `make test-hardhat3-provider-compat` passed. These gates used local builds
  across the repairs. Product, Routes, Hardhat 3 and Foundry exercised
  the shared proxy and ABI lookups. Schema and Routes ran again on the
  build with the final root-only receipt checks. Both Reth layouts exercised
  the Amsterdam transition and an automatic same-hash rebuild. A locked
  observation held the new balance generation pending, the cold address
  returned `503 not_ready`, and releasing it allowed fresh BAL publication.
- `TestReviewedHolderRecovery` counted 200 balance reads before interruption
  and one on resume, each with one code and supply read. A same-hash correction
  required 201 fresh balances. The prior 201 rows used 11,655 tuple bytes,
  excluding indexes and WAL. `TestReviewedHolderReadPlans` measured median
  in-process count reads of 333 and 236 µs over 25 samples with 0 and
  20,000 members. These runs do not establish population-independent latency.
- `TestWatchlistScanAndExportGrowth` used one watch and device with no
  delivery attempts. At 50, 500 and 2,000 events, 1, 8 and 32 scan pages
  took 15.54, 81.74 and 320.84 ms. CSV output of 20,018, 195,443 and
  781,193 bytes took 56.11, 55.36 and 248.49 ms. In a separate concurrent
  run, 4, 32 and 256 empty heights took 77, 91 and 765 ms to scan and
  50, 63 and 61 ms for a header-only 231-byte CSV. The empty scan still
  advances once per height. Export checks every version twice.
- `TestHistoricalAnalyticsTenYearHourlyRollupQueryStaysBounded` measured
  1, 5 and 10 years of hourly inputs. The slowest of five samples at each
  size took 26.96, 43.28 and 53.09 ms. The local measurements are neither
  capacity thresholds nor a comparison against the baseline commit.

The repair run of `make test-history-load-prebuilt` used the Prague workload
below. Both layouts served 1,200 requests at 40 RPS for 30 seconds with no
errors or final lag. The restored copy advanced to 40 with finalized 38.
Other checks were running on the same host. These samples do not rank the
layouts or establish reference capacity.

| Measurement                                     |                     All |                   Split |
| ----------------------------------------------- | ----------------------: | ----------------------: |
| P95 / P99 (ms)                                  |         183.78 / 209.17 |          55.30 / 275.25 |
| Core net recovery (blocks/s)                    |                   48.13 |                   45.41 |
| All execution inputs / jobs drained (s)         |             3.17 / 8.32 |             3.22 / 7.85 |
| Database / WAL growth (bytes)                   | 15,810,560 / 21,625,328 | 16,875,520 / 23,509,432 |
| Switch writes for 1 / 200 detached transfers    |                 60 / 60 |                 60 / 60 |
| Switch time for 1 / 200 detached transfers (ms) |           22.56 / 47.51 |           62.16 / 82.82 |
| Dump through verified restore (s)               |                    2.07 |                    7.82 |

#### Continuous history under load

`make test-history-load-prebuilt` exercised the production image with
`serve --roles=all` and 13 processes across seven split roles. A fixed
Prague fixture had 20 transfers per block through height 32, with 200
every eighth block. The first 32 blocks spanned the UTC day starting at Unix time
1,789,948,800. The source withheld height 31. After SIGKILL of all
writers, the next term advanced from 1 to 2 and served exactly [32, 33].
The source then released history while four new blocks and 1,200 reads
per layout arrived. Independent suites were also running. These samples
describe the experiment and cannot rank deployment performance.

| Measurement                                   |             All |           Split |
| --------------------------------------------- | --------------: | --------------: |
| Crash to visible block 33                     |         25.24 s |         24.76 s |
| Continuous [0, 37]                            |         1.810 s |         1.019 s |
| Net backlog cleared, heights/s                |           17.68 |           31.39 |
| All 74 Trace and State Diff inputs            |         7.608 s |         3.533 s |
| Execution jobs drained                        |        17.020 s |        10.963 s |
| Database growth, bytes                        |      16,883,712 |      17,530,880 |
| WAL advance, bytes                            |      22,198,552 |      23,810,776 |
| Successful RPS over 30 s                      |           40.01 |           39.91 |
| p95 / p99, ms                                 | 197.59 / 278.22 | 202.07 / 530.80 |
| Errors / final Core lag                       |           0 / 0 |           0 / 0 |
| Dump size, bytes                              |       2,859,841 |       2,897,112 |
| Dump through verified restore                 |         3.424 s |         4.819 s |
| Takeover through append after source shutdown |          229 ms |        1,153 ms |

For D02–D03, an exact-hash RPC read confirmed a positive balance for
an untouched address at block 33. Without a local baseline, both layouts
returned HTTP 503 with `balance_baseline_missing` before gap repair and
again offline after full backfill. After two replacements, disconnecting
Anvil left 156 reads per layout equal to the independently captured
values for two accounts at heights 1–39 by number and hash. No balance
RPC or monitored writes were observed. An orphan balance returned 404.

For D06–D07, block 32 contained transfers to the target during the gap.
Both layouts returned HTTP 503 with `stage_unavailable` for first funding
and `creation_unavailable` for the creation batch. With coverage through
37 the first funding resolved to one wei at block 1, transaction index
zero. The creation miss became HTTP 404 with `not_found`.

For J02–J03, the two layouts agreed on all 17 daily values for the
first complete UTC day. The cutoff included Genesis through block 32,
1,360 transactions and 28,560,000 gas. Token and NFT transfers, Blob
gas and Blob fees burned were zero. The eighteenth metric, average Blob
base fee, had no price samples, point or current value. No metric
reported a prior-day comparison.

For N02 and N05, each custom dump went to a fresh PostgreSQL cluster
on the same host with a separate volume and network. Timing starts once
the target is ready. Schema and Genesis checks passed. The selected
hashes, two orphans, finalized block 37, 78 input digests and a page of
20 transaction hashes matched across copies and layouts. After exporting
block 40 and stopping the source database, each copy acquired a higher
writer term, rejected an orphan at 38, accepted the finalized hash
recorded from Anvil, refused regression to 37 and appended block 40
against the restored attachment. Both tip and finality matched.

#### Restored dataset identity

For N02 and N05 the [offline command](../operations/recovery.md#restore-a-backup)
compares the backup UUID, chain ID and Genesis hash. One PostgreSQL
transaction checks the canonical finalized anchor, rotates the UUID,
withdraws copied live readiness and expires work leases. Ordinary restarts
retain the UUID. Shared writer session locks exclude rotation during
service and replacement connections check the original dataset.

`TestRestoredDatasetFencesCopiedWork` checked rollback on a conflicting
anchor, rejection of an earlier anchor, rotation at unchanged finality
and rejection of a repeated request. The prior writer could no longer
append. The enrichment queue reclaimed the same job with a different
token and rejected the original worker's renewal and late result.
`TestReadDatabaseStartupValidation` checked the live session interlock,
a mismatched reader and a reconnect to a different dataset.

The production image passed `make test-history-load-prebuilt` in both
source layouts. After shutdown the command and first append took 872 ms
for the all-role dump and 697 ms for the split dump. These timings exclude
the dump, transfer, source shutdown and API startup. Each copy finalized
38 and reached 40. With only the API running, readiness returned 503.
The block 32 continuation, home floor and SSE replay ID from the source
all returned 400. A new continuation returned the same second transaction
and a fresh home read showed block 40.

For K and M, `TestPushRestartsFromFinalizedProgressAndExpiresGoneEndpoint`
resumed after rotation without repeating an earlier send. The timeout case
of `TestPaymentRequestBudgetAndRecovery` rotated with an unresolved top-up.
One result lookup preserved the transaction hash and produced one credit.
Both passed with and without the race detector using local test services.

#### Branch selection

The fresh schema derives membership from the selected chain, height and
hash. The 28 relations cover execution, tokens, balance and code, proxy
evidence, ABI, EIP-7702, ERC-4337, consensus, blobs, requests, statistics
and address activities. Detaching a block withdraws its indexed balance
publication. Reattachment can reuse undisputed exact balances and code
bytes. Serving a result still requires its publication and deployment
checks.

- `TestAssetBranchSwitch` kept one transaction at one detached height.
  It varied contracts and recipients from one to 200. Each comparison
  used the working tree immediately before removing that group's flags.
  Counts below are retained rows whose PostgreSQL version changed on
  detach. The final run also checked reattachment.

  | Rows per asset                                    | Before, 1 asset | Before, 200 assets | After, either size |
  | ------------------------------------------------- | --------------: | -----------------: | -----------------: |
  | One token event and two deltas                    |               3 |                600 |                  0 |
  | Native balance and contract code                  |               2 |                400 |                  0 |
  | Proxy observation, ABI decoding and authorization |               3 |                600 |                  0 |

  The last five rows per asset are synthetic projections. The test
  verifies branch selection independently of ABI and proxy processing.

- `TestERC4337StagePublishesCanonicalAPIsAndWithdrawsOnReorg` published
  one operation with an event and five participants. Previously all
  seven rows changed on detach. All seven now retain their versions
  through reattachment before replay. A duplicate selected inclusion
  failed and the same hash on a competing branch resolved to that branch.
- `TestAddressLogsPublishedDirectoryAndReplay` retained all 254 event
  log rows for the detached hash. After reattachment only the other
  block's 254 entries were eligible until ABI replay restored all 508.
  `TestABIStageBindsPriorityRangeAndForkIdentity` rejected a definition
  known only on the orphan. The factory backfill test preserved a matched
  attempt's row version while withdrawing the child's public verification.
- Each one-block replacement with one or 200 native transfers issued
  65 row operations on application tables in both layouts. The probe
  counted zero writes across the 28 relations, the three address event
  indexes and factory verification attempts.
  Instrumented transaction times were 50.3 and 49.6 ms in all roles,
  144.9 and 117.7 ms split. Row triggers counted changes by transaction
  ID through the deferred probe, excluding commit flush. This replaces
  the earlier totals from `pg_stat_xact_user_tables`. On PostgreSQL 19
  a new transaction on the same connection could still report five
  inserts from an earlier transaction.
- `TestHistoricalNativeBalancePartitionPlan` retained address index scans
  at heights 999,999 and 1,000,001. Verification cases detached the
  selected position while keeping the code, including during compilation
  and while a publisher waited for the proxy job lock.
- `TestDerivedJournalTracksSingleAndMultiBlockReorgs` checked one and two
  detached heights, old branch retention, canonical aggregates and replay.
  The focused integration and race runs also covered partition rotation,
  NFT metadata, exact balances, independent analytics and watch exports.

#### Historical inputs and Holder releases

- `BenchmarkMainnetHistory` fetched 26,683,756–26,683,759 by hash ending
  at `0xaedf96ddfd7fbedb264e1d362fbf1b8ac35f8781f63d97411beea20967b1038a`.
  Both runs used a two-request/s client limit and the same 812 transactions.
  Before removing observation flags, Core reached 0.8139 blocks/s and
  the combined rate reached 0.3284 blocks/s including
  eight Trace and State Diff inputs over 12.179 s. Database size grew by
  29,122,560 bytes and WAL advanced by 30,814,552 bytes. Before the token
  change the rates were 0.7914 and 0.4106 blocks/s. These short runs include
  network time and establish no relative performance claim. They measure
  acquisition and persistence without downstream processing or live arrivals.
- `TestReviewedHolderRecovery` used 513 logs and 201 candidates. After a
  page interruption it refused a partial count. The local RPC and database
  pass over balances, code and supply took 544 ms. Same-hash Core correction
  invalidated the release within 210 ms and the replacement was readable
  after 612 ms total. The withdrawn release retained 201 balance tuples
  totaling 11,655 bytes before indexes and page overhead.
- `TestReviewedHolderReadPlans` measured 25 in-process HTTP count reads per
  case. Median latency was 345 µs for an empty release and 321 µs with
  8,193 releases and 20,000 current members. The count avoided membership
  and history scans. The first 51 rows and a seek past member 19,000 took
  one index search each with four and five shared buffer hits respectively.

#### Deployment bounds

The reference Helm profile renders three fixed pairs plus 3–8 API
and 2–6 enrich Pods. With 11–20 Pods the maximum steady writer budget
is 240 connections. A same-sized API reader pool brings the total to 336.
The [capacity runbook](../operations/capacity.md) covers rollout overlap
and failure domains.

#### Coverage and identity checks

- `make docker-build docker-image-check test-schema-e2e-prebuilt`
  and `make test-runtime-e2e-prebuilt` passed with the same production image.
  Tagged vet checks passed for the integration, runtime and local x402 packages.
- `TestPositionCursorsPinCoreRangeAndRevision` checks that backfill and
  new heads preserve a partial interval while a fresh page includes both
  edges. In-range correction and reattachment invalidate that cursor.
  `TestAddressWithdrawalsUseNumericIndexOrderingAcrossStablePages`
  matches a replacement block to the recipient and keeps the complete
  configured interval 10–12 after appending 13. Both passed on managed
  PostgreSQL 19 with and without `-race`. The focused audit reran
  58 distinct cases in each mode, including every PG anchor below.
  Reproduce the two cursor cases with
  `go run ./e2e/cmd/testintegration -root . -packages ./internal/integration -run '^Test(PositionCursorsPinCoreRangeAndRevision|AddressWithdrawalsUseNumericIndexOrderingAcrossStablePages)$'`
  and repeat with `-race`.
- `make test-history-load-prebuilt` exercises partial and complete pages
  under [the same outage](../testing/performance.md#history-and-recovery).
  Neither layout exposed a first funder with block 31 missing. Position
  lists reported 32–33, candidate directories reported partial 0–33 and
  all seven strict developer reads refused 0–33. The untouched account
  returned empty arrays for covered 32–33. Repair proved the first funder,
  enabled complete 0–33 reads and preserved the old partial cursors.
  Each layout served all 1,200 requests at 40.01 RPS with zero final lag.
  The observed p95 was 388.19 ms in all roles and 23.91 ms split.
  Other suites ran concurrently. These are threshold checks only.
- `TestProductionComposeRuntimeE2E` compared the retained orphan and
  replacement at height 2, equal operator labels before and after deletion,
  and public funding and creation origins. The transaction, token and
  recipient views agreed on the ERC-721 mint. Statistics over blocks 2–4
  counted one NFT transfer and zero ERC-20 transfers, excluding ENS setup.
- `TestX402LocalPrepaidRuntime` checked all eight facilitator routes
  including progress and result against the same settled transaction.
  After rotation, revocation and removal, usage retained the original
  key subtotals of 179 and 18. Six deposits matched 600 credited units.
  Retired price, supply and uncle requests left the balance unchanged.
  Logout ended access to the statement. Both runtime cases passed in
  all and split layouts with local services.
- I01–I07 passed the [focused DeFi gate](../../preview/docs/testing.md#defi-demonstration-acceptance)
  after the proxy and ABI membership changes. With the same production
  image and Preview dependencies, run
  `go test -count=1 -v -timeout=20m -tags=previewmetadatae2e -run '^TestPreviewDeFi$' ./e2e/previewmetadata`
  with `IMAGE` exported. The case took 985.67 seconds. All roles and split
  each verified six protocols at a single hash per report. Initial reports
  held nine positions at blocks 28 and 15 respectively. After activity,
  finalization and restart, each held 12 at blocks 74 and 60. Reusing the
  wallet preserved the original 20 transaction identities and verified
  12 positions at blocks 120 and 107. Both layouts checked the Aave filter
  and withdrawal lifecycle in English and Chinese across both themes.
  This covers demonstration contracts only. P30-T158 remains separate.
- `make check`, `make web-lint` and `CI=true make test-e2e` passed with
  1,049 Web unit tests and 286 browser cases. The dependency audit
  reported two moderate findings. The new Core case in
  `web/e2e/partial-browsing.spec.ts` distinguishes partial rows, an
  empty suffix and an empty complete history.

#### Verification

The following earlier gates establish the baseline for the audit.
The [coverage checks](#coverage-and-identity-checks) record the reruns
for the changed behavior.

- `make check`, `make web-lint`, `make test-rustfs` and tagged `go vet`
  on the runtime, Preview metadata and integration packages passed.
  The Helm render gate checks role counts, autoscaling limits and writer
  pool size. All 1,049 Web unit tests and 285 `make test-e2e` cases
  passed. The home tests cover a lower event number after a dataset
  change and a rejected floor. Browser coverage includes removal of a
  stale EventSource cursor and same-height replacement.
- All four managed PostgreSQL 19 shards passed in normal and race modes.
  Run `go run ./e2e/cmd/testintegration -root . -packages "" -shard N -shards 4`
  with and without `-race`. Each mode recorded 716 distinct top-level
  passes and three conditional skips for the deadlock subprocess,
  optional Vyper matrix and rendered
  Helm fixture. Both modes checked retained row versions, visibility
  after reattachment, ABI replay, competing UserOperation inclusions
  and deployment identity.
- `make docker-build docker-image-check test-schema-e2e-prebuilt` and
  `make test-history-load-prebuilt` passed. Both source and recovery
  clusters ran with deadlock monitoring. The probe takes the complete
  table lock set without waiting before installing or removing triggers.
- `make test-runtime-e2e-prebuilt` passed with the same image, including
  both layouts, RPC and database outages, restart, offline replay,
  Trace and State Diff modes, NATS wakeup, TLS and local x402 recovery.
  For J02, a partial day produced no points or current values for any
  of the 18 metrics.
- `make test-preview-consensus-full-prebuilt` passed. For B06–B10,
  Reth and Lighthouse provided execution requests, Beacon identities
  and Blob data. Both layouts published and recovered through an archive
  outage. The run verified independent object readback, read-only access
  restrictions and a nonzero finalized epoch. With Lighthouse and the
  validator stopped, a fresh RustFS volume returned `503` with
  `blob_storage_unavailable` for a published manifest. Restoring the saved
  S2 object under its original key recovered all 131,072 bytes through
  the developer API. They matched the submitted Blob before restarting
  Lighthouse and again after switching to the all-role process.
- `make test-preview-metadata-prebuilt` passed independent Reth balance
  history in both layouts and the NFT, Kubo and browser checks.
- `make test-foundry-e2e-prebuilt`, `make test-hardhat3-e2e-prebuilt`
  and `make test-vyper-e2e-prebuilt` passed both layouts with the same
  image. Hardhat and Vyper used `VERIFICATION_PARALLEL=2` and an isolated
  source copy for exclusive evidence creation.
- `make web-lint test-preview-tools` and `make docs-check plan-check format-check`
  passed.

#### Local product acceptance

Reproduce the local rows from the root with an exported `IMAGE` tag,
the installed workspace and Preview contract dependencies, local Chrome
(or `PLAYWRIGHT_USE_BUNDLED=1`), Docker and the fixture images in cache.
The opt-in product tests use a fresh project and PostgreSQL database per
layout. Run each group to completion before reusing its bridge addresses.

```sh
make docker-build docker-image-check test-schema-e2e-prebuilt
ETHERVIEW_BROWSER_SMOKE=1 make test-runtime-e2e-prebuilt
go test -tags=runtimee2e,producte2e -count=1 -v -timeout 40m \
  -run '^TestProduction(Allocation|Product|Charts|NameHistory|Routes|MixedRepair)$' ./e2e/runtime
```

The six opt-in tests passed in both layouts in focused invocations.
The audit shortens their names to Allocation, Product, Charts, Names,
Routes and Mixed Repair in the same order as the command. The local
fixtures exercise these boundaries.

- Runtime uses real sessions and the embedded SPA. The opt-in browser
  receives the disposable cookies over stdin. The injected wallet records
  the network request without installing a network. Paid uses local
  settlement and reconciles the user ledger with administrator filters,
  retries and conflicts.
- Allocation uses geth to build Shanghai Genesis and two withdrawal blocks.
  Its immutable RPC fixture resolves state by hash. The service independently
  imports the allocation and exposes the two pages and the predeploy origin.
- Product uses the installed solc-js 0.8.30, an ephemeral HTTPS catalog
  and a controlled Sourcify service. Deployment, compiler checks, job
  publication and the ABI repair run through production owners. The
  injected provider forwards the selected Child calls to Anvil. A separate
  internal HTTPS origin serves the metadata and PNG. Browser navigation
  after consent is intercepted locally.
- Charts mines two complete UTC days followed by a partial day. The
  successor proves the intervening empty hours. Its transactions belong
  to the next day. CSV rows after zoom match the complete series, including
  the overview's previous and current values. Live TPS uses three
  transactions in 20 seconds. Home utilization uses the displayed blocks.
- Names uses the pinned registrar, wrapper, migration contracts and
  Universal Resolver. A controlled unavailable CCIP target leaves the
  registrant visible. A new profile publication after CLI import, restart
  and replay, a replaced migration branch and two expiry boundaries are
  checked through the API.
- Routes verifies both implementations and the OpenZeppelin 5.6.1
  beacon and proxy. One-wei fees make the called implementations visible
  in transaction state differences. The test re-reads historical calls
  after selector replacement and removal. The proxy form checks the
  published binding again after the upgrade and stops before sending.
  A separate ERC-1967 call invokes both implementations with identical
  calldata. The ambiguous parent retains its bytes and has no attributed
  output. The event directory and filtered pages show two uint256 logs
  and one bytes32 log, then one uint256 log on branch replacement.
- Mixed Repair keeps the same confirmed Holder release at height 2
  while two replacements at height 4 invalidate the old DeFi runs and
  change the reserve from 4 to 5 to 6. A reviewed Core repair at height
  2 then withdraws both releases in the shared coverage range. New
  releases must agree with the original finalized hash, one holder
  and the surviving reserve of 6.

The media regression originally returned HTTP 200 after an accepted
ERC-4906 update. Image selection and its final recheck now follow the
same newest canonical signal as the metadata page. The key cannot
authorize stale bytes. Method lookup originally rejected a compiled
factory when a metadata byte looked like a truncated PUSH. It now
decodes only instructions covered by the source map and still rejects a
truncated mapped instruction. The focused regressions are
`TestPostgresNFTMetadataDisplayReaderSelectsOnlyNewestCanonicalObservation`,
`TestPostgresNFTMediaSourceRequiresCurrentCanonicalAvailableDocument`
and `TestLookupMethodsSeparatesMappedCodeFromCompilerData`.

The first PostgreSQL shards exposed intermittent ENS publication failures.
A temporary Go overlay advanced the worker clock by 250 ms. The late-log,
negative-record and standard-refresh cases all lost the publication fence
before the fix and passed with the same offset afterward. Resolver and
profile results now sample PostgreSQL time at the job check. Projection
reuse samples it with the prior evidence. The database still rejects a
future observation under a valid lease in
`TestENSSyncPublicationLeaseReplayAndProjectionFences`.

The production image, image checks, fresh schema and full prebuilt
runtime gate passed. The runtime gate included the browser smoke and
local prepaid suite. `make check` passed with 1,049 Web unit tests and
two moderate package audit findings below the high-severity threshold.
`CI=true make web-lint test-e2e` passed all 286 browser cases. Tagged
Go vet and lint passed for both runtime test packages. The two focused
PostgreSQL media regressions passed normally and under the race detector.

All four managed PostgreSQL 19 shards passed in each mode. After
`make web-build compiler-install`, run
`go run ./e2e/cmd/testintegration -root . -packages '' -shard N -shards 4`
for N from 1 to 4, then repeat with `-race`. Each mode recorded the same
717 top-level passes, including all 20 PG references below. The three
conditional skips were the deadlock subprocess, rendered Helm configuration
and Vyper runtime matrix. The unsharded package exceeded 15 minutes.
Run shards separately on a shared host. Concurrent heavy suites exposed
short lease losses in address log replay and 128-block analytics.
`make test-integration INTEGRATION_SHARD=2 INTEGRATION_SHARDS=4` passed
in isolation with the original leases and timeouts.

#### External acceptance checks

The [remaining acceptance](#remaining-acceptance) lists the release limits.
These checks distinguish usable inputs from the independent evidence
still needed for each decision.

**K04.** The Preview VAPID identity passed `make preview-env` without
rotation. `make preview-cert-check`, certificate trust for the app and
Compose validation passed. Preview verified all 47 Genesis contracts,
including three reused results. API and maintenance shared the public key.
Only maintenance received the private key. The earlier
[P60 confirmation](P60-user-auth-billing.md#private-watches-and-browser-push)
predates the new finality and delivery path.

The operator enabled a browser subscription in the split Preview, retained
the session and closed the site and DevTools. A new incoming transaction
in block 179 followed both start boundaries. There was no delivery at
finalized height 175. At 183 there was exactly one attempt with outcome
`unknown`. The operator reported no notification. A subsequent DNS check in the sender network
resolved the provider to the special-purpose range `198.18.0.0/15`,
which the default sender rejects. Provider acceptance and a browser cause
are both unconfirmed. Testing stopped without retry or network policy
changes. K04 remains open.

A new Preview execution node did not yet expose finality at startup.
After the node finalized block 31, the writer still had no marker until
a restart. `TestFinalityAppearsAfterHeadStartup` reproduced the stalled
marker with an unchanged head. The writer now probes missing tags again
without weakening canonical or finality checks. With a fresh network
bundle and the rebuilt image, start PostgreSQL, NATS, migration, execution,
Lighthouse, validator and sync before Genesis. The same sync process
advanced from no marker through finalized heights 15 and 23 with zero
restarts. The hash at 23 matched execution. The focused sync and RPC
race suites and managed race tests for finality, writer fencing and
delayed heads passed.

**M07.** `make test-rustack-x402-prebuilt` restored two PostgreSQL 19
backups per layout with Rustack v0.0.2 and two separate Anvil chains.
Neither copy ran workers. After the original service recovered a dropped
broadcast acknowledgement, the earlier copy still held its signed bytes,
hash, nonce and pending authorization, 700 credited and two debited.
The later copy matched eight distinct credits against the original intent,
payment, settlement journal, receipts and transfer logs. The two payment
networks accounted for 600 and 200 units. The account had 798 available
and no hold. The [prior live acceptance](P60-user-auth-billing.md#final-live-payment-and-api-debit-acceptance)
retains no databases or receipts for a restore comparison. These new
receipts belong to controlled payment networks.

**N01 and N03.** The available execution endpoint matched chain 1 and
Mainnet Genesis. The [fixed sample](../testing/performance.md#history-and-recovery)
ran once against a fresh PostgreSQL 19 database at two requests per second.
At 26,683,756–26,683,759 it validated 812 transactions and all eight Trace
and State Diff inputs. Core reached 0.6465 blocks/s and serial acquisition
including Core reached 0.1769 blocks/s over 22.62 seconds. Database growth
was 29,345,776 bytes and WAL advanced 31,672,336 bytes. There were no live
arrivals or downstream jobs.

At the [same ending hash](#historical-inputs-and-holder-releases), use
`requireCanonical=true` with `eth_getCode` and `eth_call` on
`0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2`. Code was 3,124 bytes.
Both `totalSupply()` and `balanceOf(address)` with the token itself as
argument returned a 32-byte word. This is a state access sample only.
No Holder rule was registered and no sustained provider budget was assumed.

**N05.** On a fresh Preview chain, `make preview-tool ARGS='run blob'`
produced one single-blob and one two-blob transaction. After finalization,
take a custom-format PostgreSQL dump and copy the entire Preview bucket
with RustFS CLI. Restore with `pg_restore --exit-on-error` into an empty
PostgreSQL 19 database and populate a fresh RustFS 1.0.7 bucket in a
separate Compose project. Keep all serving roles and outbound workers off.
Compare the source identity, finalized hash, canonical membership and
nonempty `blob_manifests` before [offline rotation](../operations/recovery.md#restore-a-backup).

The restored database contained 55 canonical heights. Its finalized hash
at height 31 matched the source. Three references resolved to two distinct
S2 objects. Reading the new bucket back matched both stored objects byte
for byte. Each decoded body had 131,072 bytes and matched its manifest
SHA-256 and original Preview input. Migration status was compatible.
Rotation changed only the copy's dataset identity and retained its chain
and Genesis. Both projects used one host and the same source of finality.

After the finality fix, `make check`, `make docker-build docker-image-check`
and `ETHERVIEW_BROWSER_SMOKE=1 make test-runtime-e2e-prebuilt` passed.
The latter covered both layouts, including the local prepaid suite.
The Rustack test package passed vet and lint with
`runtimee2e,rustacke2e` enabled.

#### Product audit

The [second edition](../architecture/p81/product-scope.md#all-138-product-decisions)
and [architecture inventory](../architecture/p81/backend.md#22-architecture-mapping-for-all-138-product-decisions)
have the same 138 unique IDs in the order below. Each row identifies
the strongest relevant check and the next gap identified in this review.
A gap identifies missing evidence. It does not imply the feature failed.

- **Both** (133) records an exercised owner in both production layouts
  for the stated behavior. It does not certify every permutation or load profile.
- **External** (5) requires independent evidence beyond the controlled
  runs. Live payment and target-network release conditions remain separate.

Use the [local runs](#local-product-acceptance), [coverage checks](#coverage-and-identity-checks), the earlier
[verification runs](#verification) and T05–T07 for the test conditions.
History, Runtime, Verify, Modes and Holder refer respectively to
`TestProductionHistoryLoad`, `TestProductionComposeRuntimeE2E`,
`TestBrowserVerificationRuntimeE2E`, `TestProductionTraceAndStateDiffModes`
and `TestProductionReviewedHolder`. Paid is `TestX402LocalPrepaidRuntime`.
Beacon, Metadata and Demo refer to the Preview consensus-full, metadata
and DeFi runs. Foundry and Hardhat are the production client suites.
PG names identify cases in the managed integration run, including its
package-level tests. Unit and PG names omit the `Test` prefix. Web names
identify Playwright specs or named Web test files.

##### Explorer and assets

| ID  | Capability                        | Evidence                                                                                                         | Coverage or next check |
| --- | --------------------------------- | ---------------------------------------------------------------------------------------------------------------- | ---------------------- |
| A01 | Recent blocks and transactions    | Runtime home tip and restart, PG HomeSnapshotIsWriterAuthoritativeBoundedAndReorgConsistent                      | Both                   |
| A02 | Public progress                   | History live head above the gap and restored readiness, Web home-indexing                                        | Both                   |
| A03 | Shared updates                    | Runtime validateSSE, Web event-recovery and manual-refresh                                                       | Both                   |
| A04 | Dedicated stream retired          | T06 cutover and Runtime shared stream                                                                            | Both                   |
| A05 | Exact search                      | Runtime assertExplorer, assertENS and assertUserOperation, canonical height and retained hash                    | Both                   |
| A06 | Suggestions                       | Runtime two equal labels, exact NFT, ENS and PG SearchSuggestionsBoundLiteralPrefixesAndReflectLabelChanges      | Both                   |
| A07 | Operator labels                   | Runtime assertPublicLabels set and delete during reads, PG CLIOperatorLabelsAreCanonicalChainScopedAndSearchable | Both                   |
| A08 | Cold browsing                     | History connected suffix and empty address with a missing prefix                                                 | Both                   |
| A09 | Paging and refresh                | History pinned continuations, PG PositionCursorsPinCoreRangeAndRevision, Web partial-browsing                    | Both                   |
| A10 | Language, appearance and sharing  | Runtime Chrome transaction hash clipboard, deep link and persisted language and theme                            | Both                   |
| A11 | Chain identity and features       | Runtime local brand image, test genesis excludes Mainnet icons and disabled billing                              | Both                   |
| B01 | Blocks and included transactions  | History pages and Runtime replacement block transactions                                                         | Both                   |
| B02 | Canonical, orphan and finality    | Runtime orphan lookup and search, History rejected finality regression                                           | Both                   |
| B03 | Withdrawals                       | Allocation two distinct geth withdrawal roots and matching recipient, validator, amount and index                | Both                   |
| B04 | Genesis allocations               | Allocation two authenticated Genesis pages, exact balances, predeploy nonce and code hash                        | Both                   |
| B05 | Fork rules and protocol transfers | Beacon assertAmsterdam slot, BAL and EIP-7708, PG AmsterdamStatisticsSeparateGrossAndChargedGas                  | Both                   |
| B06 | Beacon linkage                    | Beacon execution and consensus identities                                                                        | Both                   |
| B07 | Consensus overview                | Beacon finalized epoch and Web consensus                                                                         | Both                   |
| B08 | Execution requests                | Beacon requests and Web requests                                                                                 | Both                   |
| B09 | Blob identities                   | Beacon transaction, index and versioned hash                                                                     | Both                   |
| B10 | Blob bodies                       | Beacon archive outage, restored object and byte comparison                                                       | Both                   |
| B11 | Block shortcut                    | Runtime Chrome height alias preserves the tab and fragment                                                       | Both                   |
| C01 | Transaction pages and receipts    | History pages and Runtime failed receipt versus Anvil                                                            | Both                   |
| C02 | Fees, access list and Blob fields | Runtime type 2 storage key and receipt gas, base fee, effective price, burn and fee                              | Both                   |
| C03 | Action and method                 | Runtime native method and Hardhat historical method                                                              | Both                   |
| C04 | Input and logs                    | Runtime captureAPI raw calls and EntryPoint logs                                                                 | Both                   |
| C05 | Execution-time decoding           | Routes same calldata across ERC-1967 upgrade, ambiguous output retains raw bytes without attribution             | Both                   |
| C06 | Failures                          | Runtime failed calldata and revert details, Web explorer                                                         | Both                   |
| C07 | Trace and calls                   | Runtime native trace and Modes enabled and unavailable paths                                                     | Both                   |
| C08 | State changes                     | Modes independent Trace and State Diff combinations                                                              | Both                   |
| C09 | Authorization tuples              | Runtime captureEIP7702API including skipped authorization                                                        | Both                   |
| C10 | Pending and queued                | Runtime pending and queued nonces across an expired snapshot cursor                                              | Both                   |
| C11 | Replacement history               | Runtime waitReplacedAndPending and inclusion, PG MempoolReplacementObservationsAreDirectAndEvidenceBound         | Both                   |
| C12 | Operation details                 | Runtime assertUserOperation transaction projection                                                               | Both                   |
| C13 | Operation discovery               | Runtime list, address and hash lookup, PG UserOperationPagesPinConnectedRange                                    | Both                   |
| C14 | Token events in a transaction     | Product ERC-20 mint, approval and burn, ERC-1155 batch and operator approval                                     | Both                   |
| D01 | Current account state             | Runtime account and contract reads, Paid exact Anvil balances                                                    | Both                   |
| D02 | Historical native balance         | History offline exact values and missing baseline, Metadata Reth oracle                                          | Both                   |
| D03 | Offline limits                    | History untouched funded account unavailable even after full replay                                              | Both                   |
| D04 | Address activity                  | Runtime one-row pages preserve self-send, failed call and creation directions                                    | Both                   |
| D05 | Internal activity                 | Product one-row internal pages recover three distinct creation frames in order                                   | Both                   |
| D06 | First funding                     | History missing prefix then block 1 index 0, Runtime public and developer origins                                | Both                   |
| D07 | Creation origin                   | Allocation predeploy without a creation transaction and Product three internal creations                         | Both                   |
| D08 | Address logs                      | Runtime captureAPI range and combined topics, Web address-logs                                                   | Both                   |
| D09 | Event filters                     | Runtime signature and indexed values, PG AddressLogsSolidityIndexedDefinitions                                   | Both                   |
| D10 | Historical event directory        | Routes two historical Recorded definitions with counts 2 and 1, only one old log survives replacement            | Both                   |
| D11 | Current delegation                | Runtime assertCurrentDelegation and target code after clearing                                                   | Both                   |
| D12 | Delegation history                | Runtime assertCanonicalDelegationHistory across replacement, redelegation and clearing                           | Both                   |
| D13 | Address transfers                 | Product nonempty coin and NFT pages, descending batch sub-indices 2, 1, 0                                        | Both                   |
| E01 | Token directory                   | Runtime ERC-721 classification, PG TokenDirectoryOrdersLatestObservationsAndFencesSnapshot                       | Both                   |
| E02 | Token details                     | Paid exact supply, Runtime omitted NFT supply, T06 stale observation checks                                      | Both                   |
| E03 | Token timeline                    | Product ordered mint, approval and burn identities across transaction and token views                            | Both                   |
| E04 | Point balance                     | Paid balanceOf comparison at the selected block                                                                  | Both                   |
| E05 | Asset candidates                  | Product two verified NFT balances and one explicitly unverified candidate                                        | Both                   |
| E06 | Holder release                    | Holder public and developer reads, PG ReviewedHolderCoverageAndEmptySupply and ReviewedHolderRecovery            | Both                   |
| E07 | Batched eligibility               | Runtime assertUnregisteredHolder, Holder finalized release and PG ReviewedHolderReleases                         | Both                   |
| E08 | NFT owner and quantity            | Product ERC-1155 balances 17 and 15, failed call for ID 13 excluded from balances                                | Both                   |
| E09 | NFT document and media            | Product stale display keeps original content identity, browser requires explicit external consent                | Both                   |
| E10 | Metadata updates                  | Product ERC-4906 refresh, same-height replacement restores prior observation                                     | Both                   |
| E11 | Keyed media                       | Product authenticated PNG bytes, pending and withdrawn documents refuse media                                    | Both                   |

##### Contracts, names, positions and statistics

| ID  | Capability                    | Evidence                                                                                            | Coverage or next check |
| --- | ----------------------------- | --------------------------------------------------------------------------------------------------- | ---------------------- |
| F01 | Source and ABI                | Foundry published source and ABI preflight, Hardhat compiler and code evidence                      | Both                   |
| F02 | Same code references          | Hardhat CWIA code-hash source, PG VerifiedArtifactResolvesSameCodeWithoutChangingSourceIdentity     | Both                   |
| F03 | Wallet network                | Runtime Chrome EIP-6963 provider receives the configured chain ID, currency and RPC hint            | Both                   |
| F04 | Direct interaction            | Product deployed Child form reads 1, sends bump, checks receipt and reads 2                         | Both                   |
| F05 | Current proxy                 | Hardhat native verification and rebinding after upgrade                                             | Both                   |
| F06 | Proxy and delegated calls     | Routes change a BeaconProxy implementation after preview, browser rechecks and sends no wallet call | Both                   |
| F07 | Upgrade and initialization    | Hardhat upgrade, Beacon and initializer history and pagination                                      | Both                   |
| F08 | Management panel              | Routes exact OpenZeppelin 5.6.1 upgradeTo action, API and browser withdraw management after upgrade | Both                   |
| F09 | Clones and CWIA               | Hardhat immutable arguments and implementation identity                                             | Both                   |
| F10 | Safe singleton                | Hardhat Safe 1.4.1 and PG ProxyReaderAdapterPublishesSafeWithoutInteractionAuthority                | Both                   |
| F11 | Current facets                | Hardhat two-facet selector mapping                                                                  | Both                   |
| F12 | Diamond history               | Routes add, replace and remove a selector, re-read both historical delegate outputs and ABI sources | Both                   |
| G01 | Local verification            | Verify session job and Foundry deployment binding                                                   | Both                   |
| G02 | Geas                          | Verify runtime and deployment targets and Foundry pinned Geas                                       | Both                   |
| G03 | Job authorization             | Verify session versus key and polling, T06 compiler matrix                                          | Both                   |
| G04 | Single match                  | Product standalone Factory match without publication, wrong deployment hint refused                 | Both                   |
| G05 | Solidity batch                | Product ordered match and mismatch for standard JSON and multipart                                  | Both                   |
| G06 | Method locations              | Product published Factory source map returns create() and omits unknown()                           | Both                   |
| G07 | Direct import                 | Product direct Coin import with local solc-js recompilation and deployed hash                       | Both                   |
| G08 | Consented publication         | Product controlled lost metadata acknowledgement, status, Batch reimport and local verification     | Both                   |
| G09 | Keyless handoff               | Product rejected credential field before an empty upstream handoff and status check                 | Both                   |
| G10 | Bytecode discovery            | Hardhat BytecodeDB, PG BytecodeDBAutomaticPublicationPreservesSubmittedSource                       | Both                   |
| G11 | Automatic children            | Product child provenance before and after parent publication                                        | Both                   |
| G12 | Targeted factory verification | Product valid internal creation hint accepted and sibling transaction refused                       | Both                   |
| H01 | Exact names                   | Runtime assertENS exact search, detail and unknown name                                             | Both                   |
| H02 | Primary names                 | Runtime reverse lookup and ENS withdrawal                                                           | Both                   |
| H03 | Registration                  | Names registered and unsupported resolver, grace and expiry without prior owner                     | Both                   |
| H04 | Offchain records              | Names EIP-3668 failure retains independent on-chain registration                                    | Both                   |
| H05 | Directory refresh             | Names CLI import, worker restart and new publication from bounded replay                            | Both                   |
| H06 | Grouped history               | Runtime assertENS transaction expansion and Web name-history                                        | Both                   |
| H07 | Cross-generation relations    | Names wrapped migration transaction removed on replacement, manager restored                        | Both                   |
| I01 | Portfolio                     | Demo nine to twelve positions and Aave filter, PG DeFiPortfolioPinsOneTargetAcrossProtocols         | Both                   |
| I02 | Uniswap V2                    | Demo pool share                                                                                     | Both                   |
| I03 | Uniswap V3                    | Demo concentrated position                                                                          | Both                   |
| I04 | Uniswap V4                    | Demo pool and position                                                                              | Both                   |
| I05 | Aave V3                       | Demo account and protocol filter                                                                    | Both                   |
| I06 | Curve                         | Demo liquidity positions                                                                            | Both                   |
| I07 | Lido                          | Demo pending to claimable and restart                                                               | Both                   |
| J01 | Block and range statistics    | Runtime assertMint per-block and summary range from replacement block 2 through 4                   | Both                   |
| J02 | Eighteen charts               | History completed day with zeros and absent Blob price, Runtime incomplete day                      | Both                   |
| J03 | Token accounting              | Charts reconciles repeated ERC-20 mint and burn, ERC-1155 batch and zero-activity day               | Both                   |
| J04 | Time filters and export       | Charts exact UTC buckets, overview comparison and CSV after zoom                                    | Both                   |
| J05 | Window boundaries             | Charts live TPS and home gas ratio past the last complete UTC bucket                                | Both                   |

##### Accounts, interfaces, payments and operations

| ID  | Capability                    | Evidence                                                                                                                      | Coverage or next check                                                             |
| --- | ----------------------------- | ----------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| K01 | SIWE lifecycle                | Verify SIWE and Paid logout, session state and subsequent denial of billing access                                            | Both                                                                               |
| K02 | Account and sessions          | Runtime two SIWE sessions revoked together with an independent admin unaffected                                               | Both                                                                               |
| K03 | Private watches               | Runtime assertRuntimeWatch, PG WatchlistOwnershipReorgAndExport                                                               | Both                                                                               |
| K04 | Device push                   | Runtime decrypted one finalized notification and suppressed replay. Preview closed-page attempt unknown, no receipt           | External – real browser provider and closed-page delivery                          |
| K05 | Activity CSV                  | Runtime assertRuntimeCSV cutoff and orphan exclusion, PG WatchlistFinalizedGapAndWithdrawal                                   | Both                                                                               |
| K06 | Human verification            | Verify assertTurnstileProtection and Web turnstile                                                                            | Both                                                                               |
| K07 | Personal keys                 | Paid rotation, revocation, removal and attribution to original prefixes                                                       | Both                                                                               |
| K08 | Operator keys                 | Paid verification-only denial, one-request burst and independent exempt read                                                  | Both                                                                               |
| K09 | User administration           | Runtime live promotion, demotion and session revocation via the admin API                                                     | Both                                                                               |
| K10 | Private diagnostics           | Runtime privileged height 4 status withheld from both demoted sessions                                                        | Both                                                                               |
| K11 | Admin navigation              | Runtime Chrome direct users and billing aliases, ordinary status entry without a private read                                 | Both                                                                               |
| L01 | Native contract               | Runtime config and API snapshots, T06 generated client and OpenAPI checks                                                     | Both                                                                               |
| L02 | Verification adapter          | T06 action inventory, Foundry and Hardhat preflight, submit and poll                                                          | Both                                                                               |
| L03 | Time, beneficiary and counts  | Paid Anvil time and beneficiary, Runtime fixture counts                                                                       | Both                                                                               |
| L04 | Balances and supply           | Paid Anvil native and token point reads including supply                                                                      | Both                                                                               |
| L05 | Activity filters              | Runtime directional transactions, History strict ranges and PG DeveloperCoreCoverageDistinguishesGapsFromAuthoritativeResults | Both                                                                               |
| L06 | Global logs                   | Paid emitter-free topic intersection, History gap and PG DeveloperSparseLogsResumeAtScanLimit                                 | Both                                                                               |
| L07 | Source, ABI and creation      | Product native ABI, source and creation identity before and after published ABI replay                                        | Both                                                                               |
| L08 | Native proxy jobs             | Hardhat repeated job, expected implementation and rebind                                                                      | Both                                                                               |
| L09 | Future estimate               | Paid countdown sample and past-height refusal                                                                                 | Both                                                                               |
| L10 | Quote retired                 | Paid rejected stats.ethprice without charge, Unit RetiredActionsCannotDispatchOrCharge                                        | Both                                                                               |
| L11 | Supply and uncle placeholders | Paid rejected ethsupply and the retired mined-block uncle mode without charge                                                 | Both                                                                               |
| M01 | Reservation and debit         | Paid priced reads and releases, T07 concurrent settlement                                                                     | Both                                                                               |
| M02 | Account statements            | Paid paged statements against six credits and two key prefixes, Web account-billing                                           | Both                                                                               |
| M03 | Multi-network top-ups         | T07 Rustack two chains with EIP-3009 and Permit2                                                                              | Both                                                                               |
| M04 | Recovery and expiry           | T07 paused mining, outage and once-only recovery, PG PostgresBillingFailureAndExpiryAreTerminal                               | Both                                                                               |
| M05 | Billing administration        | Paid six filtered settlements, one seven-unit credit after a retry and a conflicting amount                                   | Both                                                                               |
| M06 | Standalone facilitator        | Paid health, readiness, supported, verify, settle, progress, result and metrics                                               | Both                                                                               |
| M07 | Existing obligations          | Restored pending and credited Rustack ledgers, two local payment chains                                                       | External – reconcile a restored ledger against independent payment records         |
| N01 | Backfill and live head        | History crash, four live arrivals and bounded Mainnet acquisition                                                             | External – representative workload, sustained net rate and archive quota           |
| N02 | Forks and finality            | History replacement and rejection below finality, T08 branch selection                                                        | Both                                                                               |
| N03 | Evidence acquisition          | History 74 inputs, eight Mainnet inputs and exact-hash state reads                                                            | External – measure sustained acquisition and Holder rebuilds under provider limits |
| N04 | Repair and rebuild            | Mixed Repair repeated forks, shared Core repair invalidates both releases and both republish                                  | Both                                                                               |
| N05 | Health and recovery           | History and Preview PostgreSQL plus full local bucket restore and dataset rotation                                            | External – joint restore in another failure domain against trusted finality        |
| N06 | Deployment parity             | Runtime restart and role comparison, History recovery, T08 deployment bounds                                                  | Both                                                                               |

#### Remaining acceptance

- **K04** is paused at the operator's request. A future run needs a
  [provider route allowed by the sender](../operations/accounts.md#private-watches-notifications-and-csv-exports),
  a signed-in test browser with notification permission, a new matching
  event after the page closes and operator confirmation of receipt.
  Keep the build, layout, browser, OS and permission state with the result.
  Never replay the uncertain delivery.
- **M07** needs a consistent ledger backup and independently retained
  payment evidence covering the backup cutoff and subsequent outcomes.
  Match network, intent and authorization, transaction, payer, asset,
  recipient, amount, receipt and transfer to each reservation and credit.
  Include outstanding or uncertain attempts. A designated test deployment
  can supply the records without initiating new payments.
- **N01 and N03** need the target chain and representative history range,
  live observation window, sustained request and concurrency limits,
  tracing and historical state allowances and the total cost or request
  ceiling. Supply any separate head, archive, Trace, state or Beacon
  sources needed by the workload. For N03 supply the
  [reviewed Holder rules](../operations/recovery.md#holder-reconciliation)
  and full or segmented rebuild targets. No eligible asset can be inferred
  from a successful RPC call.
- Verify sustained net throughput and storage amplification under a
  representative archive quota with live arrivals, large contract calls
  and a range of hot addresses. The fixture covers its complete history.
  The four-block mainnet sample cannot establish a Genesis build time.
  Compare the first complete answer against an authenticated checkpoint
  where the product supports one. Measure full and segmented Holder
  rebuilds over longer histories under a real state provider budget.
- The transfer workload populates only part of the 32 monitored tables.
  The mixed repair covers one pool, one holder and two tip replacements.
  Measure mixed workloads with large bundles, concurrent publications,
  many affected Holder and DeFi releases, and repeated forks with distinct
  event signatures. Release invalidation and scanning inactive directory
  keys can still vary with history. These runs establish no general
  bound on switch time or read cost.
- **N05** needs an empty, isolated target in a separate failure domain,
  a matched database and object archive backup, source chain, Genesis
  and dataset identities, an independently trusted finalized height and
  full hash, and any intervening history. Retain delivery records and M07
  evidence separately from the backup. The Anvil run used its own
  reference hash and a block exported before shutdown. The
  [joint Preview restore](#external-acceptance-checks) used one host.
  Follow the [restore procedure](../operations/recovery.md#restore-a-backup)
  with operational sends and payments disabled on the copy.
- For any unresolved Sourcify dispatch, follow the
  [read-only reconciliation procedure](../operations/verification.md#sourcify-operations).
  Preserve the original identity and unresolved outcome if the service
  cannot confirm the result. Never issue a replacement POST as a probe.
- [P30-T158](P30-contract-verification.md) requires independent position
  reconciliation against six deployed protocols in both layouts.
  [P70-T04](P70-release.md) requires the named reference deployment,
  representative data and independent resource measurements. Run
  [the soak](../testing/performance.md#commands) for 30 minutes at
  500 RPS with Holder and ENS work active. Require at least 495
  successful RPS, p95 below 500 ms, errors below 0.1% and final lag
  at most two blocks.
