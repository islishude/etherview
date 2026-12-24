# Backend product audit

The [coverage table](#product-audit) records 133 decisions exercised in both
production layouts and five requiring independent evidence. The
[capability plans](../plans/index.md#consolidated-capability-ownership)
own the implementations. [Release acceptance](../plans/P70-release.md#backend-release-acceptance)
tracks the open checks and deployment-scale measurements.

## Local history and recovery

In `make test-history-load`, each layout replaced a crashed writer, verified
a higher term, closed a 32-block gap during four live arrivals and served
1,200 hot requests in 30 seconds with zero errors and zero final lag.

| Measurement                   |       All roles |    Split roles |
| ----------------------------- | --------------: | -------------: |
| Net catch-up (blocks/s)       |           30.35 |          30.00 |
| P95 / P99 (ms)                | 203.10 / 257.55 | 35.13 / 139.25 |
| Database growth (bytes)       |      15,998,976 |     16,449,536 |
| WAL (bytes)                   |      21,427,240 |     22,965,208 |
| Writer replacement (s)        |           25.50 |          25.09 |
| Verified dump and restore (s) |            2.19 |           7.18 |
| Restored head / finalized     |         40 / 38 |        40 / 38 |

At depth one, withdrawing one or 200 transfers touched 64 monitored rows
in each layout. A separate 60-second trial at 500 RPS initially saw 9,618
errors in all roles. A 128-worker repeat saw 226 and 705 errors respectively.
With 512 workers during other gates the counts were 5,402 and zero.
Admission drops and transport failures were indistinguishable. After the
gates, both layouts returned zero errors at 499.57 and 499.58 RPS. These
short fixture runs leave the P70-T04 reference soak open.

## Historical inputs and Holder releases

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

## Local product acceptance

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

## External acceptance checks

The [release plan](../plans/P70-release.md#backend-release-acceptance) lists the release limits.
These checks distinguish usable inputs from the independent evidence
still needed for each decision.

**K04.** The Preview VAPID identity passed `make preview-env` without
rotation. `make preview-cert-check`, certificate trust for the app and
Compose validation passed. Preview verified all 47 Genesis contracts,
including three reused results. API and maintenance shared the public key.
Only maintenance received the private key. The earlier
[P60 confirmation](../plans/P60-user-auth-billing.md#private-watches-and-browser-push)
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
and no hold. The [prior live acceptance](../plans/P60-user-auth-billing.md#final-live-payment-and-api-debit-acceptance)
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

## Product audit

The [second edition](../architecture/product-scope.md#all-138-product-decisions)
and [architecture inventory](../architecture/backend.md#22-architecture-mapping-for-all-138-product-decisions)
have the same 138 unique IDs in the order below. Each row identifies
the strongest relevant check and the next gap identified in this review.
A gap identifies missing evidence. It does not imply the feature failed.

- **Both** (133) records an exercised owner in both production layouts
  for the stated behavior. It does not certify every permutation or load profile.
- **External** (5) requires independent evidence beyond the controlled
  runs. Live payment and target-network release conditions remain separate.

See [local product acceptance](#local-product-acceptance) for the test commands.
API and Billing refer to the [API](../plans/P40-api.md#evidence) and
[billing](../plans/P60-user-auth-billing.md#evidence) checks.
History, Runtime, Verify, Modes and Holder refer respectively to
`TestProductionHistoryLoad`, `TestProductionComposeRuntimeE2E`,
`TestBrowserVerificationRuntimeE2E`, `TestProductionTraceAndStateDiffModes`
and `TestProductionReviewedHolder`. Paid is `TestX402LocalPrepaidRuntime`.
Beacon, Metadata and Demo refer to the Preview consensus-full, metadata
and DeFi runs. Foundry and Hardhat are the production client suites.
PG names identify cases in the managed integration run, including its
package-level tests. Unit and PG names omit the `Test` prefix. Web names
identify Playwright specs or named Web test files.

### Explorer and assets

| ID  | Capability                        | Evidence                                                                                                         | Coverage or next check |
| --- | --------------------------------- | ---------------------------------------------------------------------------------------------------------------- | ---------------------- |
| A01 | Recent blocks and transactions    | Runtime home tip and restart, PG HomeSnapshotIsWriterAuthoritativeBoundedAndReorgConsistent                      | Both                   |
| A02 | Public progress                   | History live head above the gap and restored readiness, Web home-indexing                                        | Both                   |
| A03 | Shared updates                    | Runtime validateSSE, Web event-recovery and manual-refresh                                                       | Both                   |
| A04 | Dedicated stream retired          | API cutover and Runtime shared stream                                                                            | Both                   |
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
| E02 | Token details                     | Paid exact supply, Runtime omitted NFT supply, API stale observation checks                                      | Both                   |
| E03 | Token timeline                    | Product ordered mint, approval and burn identities across transaction and token views                            | Both                   |
| E04 | Point balance                     | Paid balanceOf comparison at the selected block                                                                  | Both                   |
| E05 | Asset candidates                  | Product two verified NFT balances and one explicitly unverified candidate                                        | Both                   |
| E06 | Holder release                    | Holder public and developer reads, PG ReviewedHolderCoverageAndEmptySupply and ReviewedHolderRecovery            | Both                   |
| E07 | Batched eligibility               | Runtime assertUnregisteredHolder, Holder finalized release and PG ReviewedHolderReleases                         | Both                   |
| E08 | NFT owner and quantity            | Product ERC-1155 balances 17 and 15, failed call for ID 13 excluded from balances                                | Both                   |
| E09 | NFT document and media            | Product stale display keeps original content identity, browser requires explicit external consent                | Both                   |
| E10 | Metadata updates                  | Product ERC-4906 refresh, same-height replacement restores prior observation                                     | Both                   |
| E11 | Keyed media                       | Product authenticated PNG bytes, pending and withdrawn documents refuse media                                    | Both                   |

### Contracts, names, positions and statistics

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
| G03 | Job authorization             | Verify session versus key and polling, API compiler matrix                                          | Both                   |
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

### Accounts, interfaces, payments and operations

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
| L01 | Native contract               | Runtime config and API snapshots, API generated client and OpenAPI checks                                                     | Both                                                                               |
| L02 | Verification adapter          | API action inventory, Foundry and Hardhat preflight, submit and poll                                                          | Both                                                                               |
| L03 | Time, beneficiary and counts  | Paid Anvil time and beneficiary, Runtime fixture counts                                                                       | Both                                                                               |
| L04 | Balances and supply           | Paid Anvil native and token point reads including supply                                                                      | Both                                                                               |
| L05 | Activity filters              | Runtime directional transactions, History strict ranges and PG DeveloperCoreCoverageDistinguishesGapsFromAuthoritativeResults | Both                                                                               |
| L06 | Global logs                   | Paid emitter-free topic intersection, History gap and PG DeveloperSparseLogsResumeAtScanLimit                                 | Both                                                                               |
| L07 | Source, ABI and creation      | Product native ABI, source and creation identity before and after published ABI replay                                        | Both                                                                               |
| L08 | Native proxy jobs             | Hardhat repeated job, expected implementation and rebind                                                                      | Both                                                                               |
| L09 | Future estimate               | Paid countdown sample and past-height refusal                                                                                 | Both                                                                               |
| L10 | Quote retired                 | Paid rejected stats.ethprice without charge, Unit RetiredActionsCannotDispatchOrCharge                                        | Both                                                                               |
| L11 | Supply and uncle placeholders | Paid rejected ethsupply and the retired mined-block uncle mode without charge                                                 | Both                                                                               |
| M01 | Reservation and debit         | Paid priced reads and releases, Billing concurrent settlement                                                                 | Both                                                                               |
| M02 | Account statements            | Paid paged statements against six credits and two key prefixes, Web account-billing                                           | Both                                                                               |
| M03 | Multi-network top-ups         | Billing Rustack two chains with EIP-3009 and Permit2                                                                          | Both                                                                               |
| M04 | Recovery and expiry           | Billing paused mining, outage and once-only recovery, PG PostgresBillingFailureAndExpiryAreTerminal                           | Both                                                                               |
| M05 | Billing administration        | Paid six filtered settlements, one seven-unit credit after a retry and a conflicting amount                                   | Both                                                                               |
| M06 | Standalone facilitator        | Paid health, readiness, supported, verify, settle, progress, result and metrics                                               | Both                                                                               |
| M07 | Existing obligations          | Restored pending and credited Rustack ledgers, two local payment chains                                                       | External – reconcile a restored ledger against independent payment records         |
| N01 | Backfill and live head        | History crash, four live arrivals and bounded Mainnet acquisition                                                             | External – representative workload, sustained net rate and archive quota           |
| N02 | Forks and finality            | History replacement and rejection below finality, History branch selection                                                    | Both                                                                               |
| N03 | Evidence acquisition          | History 74 inputs, eight Mainnet inputs and exact-hash state reads                                                            | External – measure sustained acquisition and Holder rebuilds under provider limits |
| N04 | Repair and rebuild            | Mixed Repair repeated forks, shared Core repair invalidates both releases and both republish                                  | Both                                                                               |
| N05 | Health and recovery           | History and Preview PostgreSQL plus full local bucket restore and dataset rotation                                            | External – joint restore in another failure domain against trusted finality        |
| N06 | Deployment parity             | Runtime restart and role comparison, History recovery, History deployment bounds                                              | Both                                                                               |

## Evidence limits

- The fixture covers its complete history.
  The four-block mainnet sample cannot establish a Genesis build time.
- The transfer workload populates only part of the 32 monitored tables.
  The mixed repair covers one pool, one holder and two tip replacements.
  These runs establish no general bound on switch time or read cost.
- The Anvil run used its own
  reference hash and a block exported before shutdown. The
  [joint Preview restore](#external-acceptance-checks) used one host.
