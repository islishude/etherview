# P20 — Enrichment & Durable Archives

Status: `done`

## Outcome

Core facts are asynchronously enriched with ABI decoding, contract/proxy
versions, ERC-20/721/1155 activity, normalized call traces, state reconciliation,
search documents, and rollup statistics without delaying core readiness.

The enrichment domain also owns configured ERC-4337 UserOperations,
authoritative ERC-20 holder snapshots, optional Beacon observations,
verified execution request sets, and
independently enabled durable blob archives. PostgreSQL owns identity and
publication; immutable blob bodies live in a separate durable object bucket.
Consensus observations never drive execution canonicality, finality, or readiness.

UserOperation support covers explicitly configured EntryPoint v0.6-v0.9
using exact stored bundles without external RPC.
Pending Bundler mempools, submission/simulation, wallet-specific call/signature
interpretation, automatic EntryPoint discovery, and nested EntryPoint calls
remain outside scope. Holder enumeration is exact current ERC-20 state, with
no historical/balance-ranked holder pages or approximate event-delta balances.

ENS consumes current-chain core facts under enrich. Exact resolver observations
can publish before directory coverage completes; event-derived results require
complete relevant history. NFT metadata retains its own refresh boundary.

## References

- [Native Balance Index V2](../architecture/native-balances.md)
- [Architecture](../architecture/overview.md)
- [Testing](../testing.md)

## Work Items

| ID      | Status | Depends on                     | Deliverable                                                                                                                                                                    | Verification                                                                                                                     |
| ------- | ------ | ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------- |
| P20-T34 | done   | P20-T01                        | Header-gated BAL native balance indexing, continuous publication coverage and exact RPC baselines                                                                              | Header gate, authenticated raw/JSON, exact baselines, coverage/replay/reorg, PostgreSQL race and real PoS parity                 |
| P20-T01 | done   | P10                            | Durable bounded stages, retry budgets, reattach-safe generations and lease-fenced atomic output/journal/job publication                                                        | Crash/replay, stale-worker, publication-window, lease and retry regressions                                                      |
| P20-T02 | done   | P20-T01                        | ABI selector/event/error decoding, confidence, and global ABI/Trace resource budgets including builtin and large-batch boundaries                                              | ABI/trace fixture/fuzz and adversarial-budget tests                                                                              |
| P20-T04 | done   | P20-T01                        | ERC-20/721/1155 discovery, transfers, ownership, balances, supply and exclusion of EIP-7708 protocol events                                                                    | standard/nonstandard token tests                                                                                                 |
| P20-T05 | done   | P20-T01                        | Geth callTracer and trace_* normalization, block-hash-batched call/state-difference tracing, and bounded envelopes without per-transaction debug fallback                      | trace/revert, envelope/fallback/budget, PostgreSQL, race and production parity tests                                             |
| P20-T06 | done   | P20-T13, P20-T04, P20-T05      | Snapshot search, exact historical analytics/rollups and price adapters                                                                                                         | Unicode/config/security, exact-block and fallback, PostgreSQL generation/snapshot/reorg, race and runtime tests                  |
| P20-T09 | done   | P20-T04                        | Immutable exact NFT/ERC-20 state, cache-miss-only balance batches, typed capability failures, and metadata-role discovery and canonical event-driven NFT refresh               | conflict/cache/reorg, parser/schema, exact RPC, known-ID batch, concurrency and Preview tests                                    |
| P20-T11 | done   | P20-T05, P20-T01               | Exact bounded transaction state differences with independent capability state                                                                                                  | malformed, limit, replay, and reorg tests                                                                                        |
| P20-T13 | done   | P20-T01, P20-T02, P20-T11      | Contract creation and block-pinned proxy@2 / abi@2 observations, standard/Beacon proxy versions, canonical upgrade facts and immutable binding provenance                      | Proxy/ABI fixtures, PostgreSQL race, replay/reorg and binding-source regressions                                                 |
| P20-T17 | done   | P10, P20-T01                   | Configuration-digest-bound EntryPoint v0.6-v0.9 decoding, `userop@1`, durable operations/events/participants, continuous coverage, and explicit reindex                        | decoder/configuration, PostgreSQL normal/race, malformed bundle, replay/reorg, and real-Anvil regressions                        |
| P20-T18 | done   | P10, P20-T04, P20-T01, P20-T09 | Always-scheduled `holder@1`, genesis-covered exact-state reconciliation, immutable observations, incremental publication, and bounded reindex                                  | state/RPC, migration, PostgreSQL, supply/balance, lease/replay/reorg, race, and generation tests                                 |
| P20-T19 | done   | P10, P20-T01                   | Optional Beacon network identity, bounded authenticated ingestion, durable overview, and `consensus@1`                                                                         | fork/body-root, PostgreSQL, unavailable capability, lease/reorg, and discovery-generation regressions                            |
| P20-T20 | done   | P20-T19                        | Independent blob@1 archives: KZG-authenticated S2 bodies, immutable manifests, bounded decode, verified retained-object replay and repair                                      | Integrity/bounds, object-store readback, crash/reorg/repair, PostgreSQL race and Lighthouse acceptance                           |
| P20-T21 | done   | P10, P20-T19                   | Authenticated five-type execution requests, independent requests@1 publication and replay                                                                                      | protocol/SSZ, PostgreSQL race, replay/fencing and real Preview role parity                                                       |
| P20-T27 | done   | P10, P20-T01                   | Current-chain ENS v1/v2 core-backed discovery, lifecycle/recovery, independent resolution and registration profiles, canonical name directory and event-time operation history | Pinned protocol fixtures, coverage/expiry/lease/publication fences and PostgreSQL race; separate runtime/Mainnet evidence in P30 |
| P20-T33 | done   | P20-T06                        | Incremental analytics source/hour completeness, constant-work idle progress and bounded reconciliation                                                                         | Publication/reorg/replay, PostgreSQL concurrency and representative query plans                                                  |
| P20-T35 | done   | P10, P20-T09                   | Current-chain DeFi deployment identity, autonomous discovery, six protocol adapters and exact lease-fenced publications                                                        | Protocol arithmetic, coverage, restart, reorg and PostgreSQL race tests                                                          |
| P20-T36 | done   | P20-T05, P20-T11               | M1 Independent State Diff configuration, inputs and consumers                                                                                                                  | C01–C08 including all/split parity                                                                                               |
| P20-T37 | done   | P20-T36, P20-T34               | M2 Fresh balance schema and temporary BAL handoff                                                                                                                              | A01–A10 including restart and stale claims                                                                                       |
| P20-T38 | done   | P20-T37                        | M3 Block-local native balances from BAL, State Diff or protocol changes                                                                                                        | B01–B18 including independent reference results                                                                                  |
| P20-T39 | done   | P20-T38, P20-T01               | M4 Effective native_balance@2 publication and refresh without coverage loss                                                                                                    | D01–D18 including PostgreSQL race and reorg                                                                                      |
| P20-T40 | done   | P20-T04, P20-T39               | Decode EIP-7708 directly from authenticated receipt logs and retire the dedicated transfer stage, storage, endpoints and tabs. Preserve Native Balance Index V2.               | PostgreSQL reorg and log decoding, generated contracts, browser and production acceptance                                        |

## Acceptance

### Balance implementation

The [V2 contract](../architecture/native-balances.md) supersedes V1 at rollout.
The approved schema and publication contract allow parallel implementation.
Accept M1–M4 in order, with integration evidence for each handoff. Keep M2–M4
together for deployment so an incomplete publisher never serves the new schema.
The A–F case IDs below and in P40/P30 are acceptance cases, distinct from
the D1–D24 design decisions. Record each result or outstanding limit with its
owning milestone. The existing P20-T34 evidence applies only to V1.

1. **M1 / P20-T36.** Split feature flags, environment mapping, capability
   persistence and recovery probes. Update `internal/app` dispatch, sync/trace
   builders, claim filters, NATS subscriptions, idle roles and independent
   manifest. Adjust `internal/enrich/trace_inputs.go`, direct consumer replay
   and evidence withdrawal. Set explicit flags in deployments and E2E profiles
   that use State Diff. Verify startup, shutdown, readiness and work actually
   executed in both layouts, including disabled and downgraded capabilities.
2. **M2 / P20-T37.** Update the fresh baseline in `internal/store/migrations`
   (runtime 0002, balances 0014, bindings 0017, browsing 0018, inputs 0020).
   Change `partition.go`, `core_write.sql`, `store_static.sql`, `journal.go`
   and `bal_acquisition.sql` together. Remove the V1 body/change lifecycle.
   Share the bounded 52-byte codec below Sync and Enrich. Keep BAL validation
   in `internal/ethrpc` and handoff in `internal/syncer/bal_acquisition.go`.
   Exercise `TestAcquisitionRejectsMismatchedStoredBlock` and real partitions.
3. **M3 / P20-T38.** Implement source selection in `native_balance_processor.go`,
   projection and protocol handling in `internal/enrich`. Add typed SQL to
   `internal/db/queries/native_balances.sql` and `stage_state_inputs.sql`.
   Extend `internal/chaininput/session.go` and `internal/syncer/state_inputs.go`.
   Reuse published `state_diff@3`, existing block-item failure tests and
   independent exact RPC fixtures. Check plans for representative block sizes.
4. **M4 / P20-T39.** Wire `native_balance@2` through stage contracts, readers,
   queue, publication, journal and all coverage paths. Implement the
   [transaction and invalidation rules](../architecture/native-balances.md#publication-state-machine)
   in `internal/enrich` and PostgreSQL. Extend `internal/integration/native_balance_test.go`
   and `replay_generation_test.go` with deterministic concurrent sessions.
   Replace V1 assumptions about retained raw replay and immediate loss on
   ordinary refresh. Preserve immediate withdrawal tests for actual invalidation.

Run focused Go and managed PostgreSQL race tests first. Regenerate sqlc outputs
from query sources. Apply `make generate-check`, `make lint-go`, `make test`,
`make test-race`, `make test-integration`, `make test-integration-race` and
`make test-schema-e2e` as applicable. Run `make test-runtime-e2e` for role
changes and every affected overlay per [runtime gates](../testing/runtime.md).
Retain exact commands, inputs, observed results and limits in Evidence.

#### M1 configuration and roles

- [x] C01 Both features enabled dispatch and consume both stages.
- [x] C02 Trace alone produces call trees without State Diff or full prestate jobs.
- [x] C03 State Diff alone indexes pre-BAL history without call tree requests.
- [x] C04 Both off leave trace inputs idle and BAL processing operational.
- [x] C05 Disabling new State Diff work retains earlier valid publications and balances.
- [x] C06 A Parity-only endpoint never reports working State Diff capability.
- [x] C07 With Trace off, relevant State Diff completion and withdrawal reach Proxy and ABI. Partial evidence cannot prove full history.
- [x] C08 All four configurations match in all/split roles, including manifest, claim filters, wake, readiness, shutdown and data.

#### M2 storage and input

- [x] A01 A fresh schema has the expected keys, constraints and partition lifecycle. No retired tables or indexes remain.
- [x] A02 Import real authenticated BAL data and verify no raw body survives in PostgreSQL, including job and input payloads.
- [x] A03 Several changes for one address produce exactly one block-end value.
- [x] A04 A decrease and reversal in different transactions retain the address at its original balance.
- [x] A05 Reads and nonce, code or storage-only changes produce no balance member.
- [x] A06 Zero and maximum uint256 round-trip without precision loss.
- [x] A07 Truncated, duplicate, unordered or oversized projections fail without publication. Empty ready and missing input stay distinct.
- [x] A08 Restart between Sync completion and Enrich consumption preserves the exact pending projection.
- [x] A09 Successful commit removes the handoff atomically. A rolled-back publication cannot consume it.
- [x] A10 A mismatched block or late collector with an old claim or generation cannot overwrite the new handoff.

#### M3 block calculation

- [x] B01 Valid raw and JSON BALs win over available State Diff and authenticate against the header.
- [x] B02 Pruned or null BAL after endpoint selection automatically uses State Diff for a transaction block.
- [x] B03 Unsupported methods and exhausted bounded transport retries permit fallback without changing block hash.
- [x] B04 A pre-Amsterdam header causes no BAL call or capability probe.
- [x] B05 Invalid commitment or malformed BAL fails visibly even with complete State Diff.
- [x] B06 Published State Diff is reused with zero duplicate trace requests.
- [x] B07 Pending State Diff releases the lease without spending failure attempts or repeating BAL acquisition.
- [x] B08 Partial, failed, truncated, misordered or wrong-hash transaction results cannot establish coverage.
- [x] B09 Compare transfers, gas on success and revert, internal calls, creation and deletion with independent balances. Omitted unchanged fields never imply deletion.
- [x] B10 Multiple withdrawals to one address sum exactly in Wei and yield one member.
- [x] B11 Transaction plus withdrawal includes the credit once, including the exact end-value path.
- [x] B12 A withdrawal-only address uses exact current-hash evidence. A missing required read blocks the whole set.
- [x] B13 PoW miner and uncle beneficiaries, including overlaps, match independent block-end RPC.
- [x] B14 A known empty block with no rewards or transfers yields full coverage and zero rows without tracing.
- [x] B15 Exercise the Mainnet DAO transition against known evidence. Unknown or incomplete protocol rules leave a gap.
- [x] B16 Remove parent observations and coverage and deny parent state reads. The same child result must still publish.
- [x] B17 Forward, reverse, shuffled and concurrent builds agree on membership and balances.
- [x] B18 For the same real blocks compare independent BAL and State Diff builds in both directions, including all addresses and final values.

#### M4 publication and replay

- [x] D01 Observations, reference, effective journal, ledger, result, job and coverage become visible in one commit.
- [x] D02 Expired or incorrect lease tokens cannot publish or withdraw evidence.
- [x] D03 A newer generation supersedes an active worker and rolls back every candidate write.
- [x] D04 Pause an ordinary refresh and continuously read the previous effective generation and coverage.
- [x] D05 Fail the refresh after BAL expiry with no usable diff. Keep the old result readable.
- [x] D06 Successful replacement exposes only the complete old or new set, with no coverage gap.
- [x] D07 Repeated failed generations and lease exhaustion retain the last valid result.
- [x] D08 Replacing State Diff with matching BAL removes the old dependency.
- [x] D09 Matching State Diff verification retains the BAL pointer and journal. Reject fabricated verification without that proof.
- [x] D10 Withdraw an exact State Diff generation and observe removal of dependent coverage in the same transaction.
- [x] D11 Rebuilding State Diff cannot revoke an independent BAL publication.
- [x] D12 A value conflict commits failure and quarantine together. Disputed RPC evidence cannot answer, unrelated evidence survives, ordinary retries cannot clear it.
- [x] D13 Extra or missing addresses, including equal-size unequal sets, trigger conflict. RPC-only addresses do not count.
- [x] D14 Reorg during refresh immediately hides the old branch, retains orphan facts and fences the stale worker.
- [x] D15 Same-hash reattachment requires a new completed attachment and publication.
- [x] D16 Remove a journal or break a required publication identity and verify loss of coverage even with raw rows present.
- [x] D17 Stop before commit and verify no partial output. Retry after ambiguous completion must not double publish.
- [x] D18 Race upstream replay, refresh and matching exact saves. Verify lock ordering, intact independent evidence, no stale success and no unhandled deadlock.

### Previously accepted enrichment

- [x] P20-T34 (`native_balance@1`) header-gated BAL balances authenticate the full commitment, retain exact
      changes and require continuous publication coverage; request-driven exact
      RPC baselines, replay, reorg and all/split parity pass.

- [x] Incremental analytics source/hour/chain projections preserve reorg/replay and
      prefix completeness; bounded resumable reconciliation and idle query plans
      pass PostgreSQL integration/race and production topology checks.

- [x] Durable stages retain exact block identity, bounded work, immutable observations,
      atomic lease/generation-fenced publication and orphan-safe replay.
- [x] ABI/proxy/trace/state-difference decoding rejects hostile or ambiguous input;
      exact balances and NFT observations never reuse orphan state.
- [x] NFT ERC-4906/ERC-1155 refresh uses exact event blocks and bounded known-ID
      batches; same-URI signals refetch, and absent signals do not create pollers.
- [x] UserOperation publications bind configured EntryPoint ranges and digest;
      malformed or mismatched direct bundles publish no partial operations.
- [x] Holder snapshots prove continuous genesis-through-snapshot coverage and
      reconcile exact balances/supply before publication. Incremental/audit/code
      changes, replay and reorg preserve complete-state requirements.
- [x] Consensus and five-type requests authenticate network, Beacon body and
      execution identity without driving execution finality or readiness.
- [x] Blob archives use KZG-bound immutable S2 bodies, bounded decoding,
      independent readback, fenced manifests and revalidated retained replay.
- [x] ENS v1/v2 consumes core facts under enrich; exact resolution and registration
      profiles publish independently of directory progress and of each other.
      Canonical directory and event-time history retain expiry/reorg/lease fences.
- [x] Analytics use exact amounts and generation-fenced rollups. Token and ABI
      processing exclude authenticated EIP-7708 protocol logs.
- [x] Optional feature failures never corrupt core readiness. Historical replay
      uses explicit bounded reindex; startup performs no unbounded backfill.

## Current Blockers

The current-chain ENS feature and representative-publication milestones are
complete with [new acceptance evidence](../reviews/ens-current-chain-acceptance.md).
Full directory coverage remains separately reported deployment progress; P70
retains its release security, capacity, recovery and other existing gates.

## Evidence

P20-T01 binds each result to its own evidence and target. Coverage and
correction tests withheld first funding across gaps, invalidated Holder
cursors on same-hash repair and kept unrelated DeFi partitions readable.
P20-T02 and P30-T20 share `abidecode` across readers, workers and selector
indexing. Corpus, fuzz and PostgreSQL checks covered fork and transaction
isolation, ambiguous layouts, candidate budgets and zero selectors.
The [product audit](../reviews/backend-product-audit.md#product-audit)
also covers NFT ownership, ERC-4337, ENS, Beacon, Blob and 18 chart metrics.
For P20-T18, 4,096 fixture addresses produced 3,856 positive members.
P70-T04 still needs real archive acquisition, retention and reclamation
under continued arrivals.

### P20-T40 receipt log decoding

`internal/integration/amsterdam_test.go` verifies that Core ingestion alone
serves the maximum uint256 amount in transaction and System Address logs.
Both views reject a failed receipt carrying a protocol log. The fixture also
checks pagination, orphan exclusion, cursor invalidation and reattachment.
`web/e2e/protocol-logs.spec.ts` follows the emitter link to the code-less
System Address and verifies the full amount after expanding the log.
`internal/integration/token_heartbeat_test.go` retains the concurrent lease
renewal check during publication using the token stage.

On the local Amsterdam Reth/Lighthouse chain, both production layouts
decoded the expected participants and exactly 9007199254740993 wei in
`e2e/previewmetadata/amsterdam_test.go`. Both raw and JSON BAL authentication
passed. All 192 offline balance comparisons matched by block number and hash
(96 per layout), with zero execution RPC calls and zero monitored writes.
Orphan hash queries returned HTTP 404.

`make check` and `make test-e2e` passed, including all 279 browser cases.
The managed runner passed the review regressions, including
`go run ./e2e/cmd/testintegration -race -packages ./internal/integration -run '^Test(Amsterdam|AddressLogs|TokenHeartbeat|ABIStageBindsPriorityRangeAndForkIdentity|PostgresPartitionLifecycle)'`.
Before review, `make test-integration` and `make test-integration-race` passed with
`INTEGRATION_SHARDS=4 INTEGRATION_SHARD=<n>` for n from 1 to 4. The selected
sets matched across all 687 top-level names. The deadlock child, dynamic
Vyper matrix and rendered Helm helper skip outside their own harnesses.

The initial production build used
`make docker-build preview-images-prebuilt IMAGE=etherview:receipt-7708`.
With that image, `make test-schema-e2e-prebuilt test-runtime-e2e-prebuilt`
and `make test-preview-metadata-prebuilt test-preview-consensus-prebuilt test-preview-tools-e2e-prebuilt`
passed on fresh databases. Build the corresponding clients with
`make hardhat3-client-image-build foundry-client-image-build` using
`HARDHAT3_IMAGE=etherview-hardhat3:receipt-7708` and
`FOUNDRY_IMAGE=etherview-foundry:receipt-7708`. With the same application
and client images, `make test-foundry-e2e-prebuilt test-vyper-e2e-prebuilt`
and `make test-hardhat3-e2e-prebuilt VERIFICATION_PARALLEL=2` passed in both
layouts. After review, the same build targets with
`IMAGE=etherview:receipt-7708-review` passed the schema, runtime, Preview
metadata and tools gates. The transaction scenario checked the exact sender,
recipient and value of the internal call.

### Native balances, 2026-12-17

PR #287 reopened C02/C08, B09/B12/B14/B15 and D05/D07/D12. After
the fixes, `make test-integration` and `make test-integration-race` passed
identical sets of 681 distinct top-level tests (176, 177, 168 and 160),
verified by comparing names across all four shards. Build shared inputs
once with `make web-build compiler-install`, then run each target with
`make -o web-build -o compiler-install <target> INTEGRATION_SHARD=<n> INTEGRATION_SHARDS=4`
for n from 1 to 4. Each shard used a fresh PostgreSQL 19 instance. The
deadlock child, dynamic Vyper matrix and rendered Helm helper skip outside
their own harnesses.

A focused race run of `./internal/integration` with `-tags=integration -count=1`
and `-run '^Test(NativeBalance|HistoricalNativeBalance|GenesisStateImport|StateDiff|ProductionTraceAndStateDiff)'`
passed 31 top-level tests. A separate `-race -count=3` run of
`TestGenesisStateImportReconcilesExactBalances` and the six
`TestNativeBalance` cases for audited correction, corrected withdrawal Diff,
reverted SELFDESTRUCT, Geth fallback, custom system calls and partial
contradiction passed 21/21. Replaying the original review probes against
PostgreSQL and Geth EVM reproduced the corrected outcomes below.

`make check` passed after formatting the reopened plan tables. This
included regenerated contracts, Go unit and race suites, 1,051 web tests,
deployment and security checks. The high-severity dependency gate passed.
The audit still reported two moderate `semver` findings under
`GHSA-rfgr-cjwv-66j6`. The production image passed
`docker-image-check` and `test-schema-e2e`. Build once with
`make IMAGE=etherview:nb287-r2 docker-build`, then reuse that image with
`make -o docker-build IMAGE=etherview:nb287-r2 <target>`. The runtime,
Hardhat and Foundry gates passed in both layouts using these targets.

- `test-runtime-e2e`
- `HARDHAT3_IMAGE=etherview-hardhat3:nb287 VERIFICATION_PARALLEL=2 test-hardhat3-e2e`
- `FOUNDRY_IMAGE=etherview-foundry:nb287 test-foundry-e2e`

The first Hardhat run reached both topology cleanups but could not write
over an existing local `hardhat.json`. Preserved the earlier artifact and
reran the full target with the same image and limits. The new report
covers both layouts and has the same image digest as M7.

The [M7 results](P30-contract-verification.md#balance-operations-and-offline-reference-tests-2026-12-17)
record the separate cold-reader acceptance.

**P20-T36 / M1**

- C01–C05, C08. `TestProductionTraceAndStateDiffModes` ran the four Trace
  and State Diff combinations in both production layouts. It inspected
  durable Trace and State Diff jobs by block hash as well as inputs and
  publications in all eight cases. It retained prior coverage after restarts,
  received job notifications from a real NATS broker and verified clean
  service exits. With the split Trace poll interval set to one hour,
  two successive empty blocks published State Diff within 30 seconds.
  Both layouts rejected an unsupported prestate tracer while call trees
  remained available. After provider recovery and restart, replaying only
  State Diff restored the missing balance with upstream generation 2. Reth block 7 in [M7](P30-contract-verification.md#balance-operations-and-offline-reference-tests-2026-12-17)
  published BAL with both features off and no trace inputs or jobs.
- C06–C07. `TestProbeStateDiffRequiresHistoricalDiffMode` rejected unsupported
  historical diff capability. `TestStateDiffReplaysProxyAndAffectedConsumers`
  and `TestStateDiffReplayPreservesIndependentTrace` checked direct replay
  and withdrawal with Trace disabled and preservation of unaffected call
  trees. The block-item and full-prestate tests rejected partial evidence.

**P20-T37 / M2**

- A01. `make IMAGE=etherview:nb287-schema test-schema-e2e` and
  `TestPostgresPartitionLifecycle*` passed against the fresh schema.
- A02, A08–A09. `TestNativeBalancePublicationCoverageReplayAndReorg`
  authenticated a real RLP handoff, searched persisted inputs and job
  payloads, and resumed in a separate process using only PostgreSQL. The
  exact 52-byte member survived restart. `TestNativeBalanceFencedRefresh`
  verified rollback and atomic cleanup. M7 separately scanned Reth data.
- A03–A06. Reth blocks 1 and 4 retained the same 17 Wei member after two
  opposing changes. `TestNativeBalanceTransactionBoundaries` and the
  `internal/balanceprojection` suite checked omitted unchanged fields,
  non-balance activity, zero and maximum uint256.
- A07, A10. `go test ./internal/balanceprojection ./internal/ethrpc` covered
  malformed, bounded and empty projections. `TestAcquisitionRejectsMismatchedStoredBlock`
  and the fenced refresh test rejected mismatched blocks and stale claims.
  `TestNativeBalanceCollectorAfterCoreRefresh` recreated a handoff at the
  same hash, generation and attempt. The former collector changed zero
  rows and the current collector completed exactly one.

**P20-T38 / M3**

- B01–B07. `TestNativeBalanceGethFallbackAndBAL` exercised raw and JSON
  BAL with a complete alternative, controlled pruning, both methods
  unsupported, reuse and waiting. The publication and fenced refresh tests
  covered bounded transport failure and invalid BAL with a complete diff. `TestBALHeaderGateAndMethodFallback`, `TestBALRejectsInvalidRPCEnvelope`
  and `TestRethBALTransportsAuthenticateIdentically` checked header gating,
  response identity, shape, size and equivalent projections. Invalid data
  did not silently downgrade to State Diff. Real HTTP duplicate results
  and malformed method errors failed on attempt one with the earlier
  State Diff publication still effective.
- B08–B09. `TestNormalizeStateDiffRejectsMalformedAndOverBudgetPayloads`
  covered duplicate fields and malformed results.
  `TestNativeBalanceStateDiffReacquisition` rejected an ambiguous HTTP
  envelope, duplicate transaction hashes and results, and a balance field
  alias. Valid replacement inputs restored the expected observations. The five Geth 1.17.11
  Amsterdam blocks and Anvil Paris deletion fixture in `internal/integration/testdata`
  exercised transaction ordering, omitted fields, creation, deletion,
  transfers, internal calls, gas and reverts against independent balances.
  `TestNativeBalanceRevertedSelfDestruct` used signed Geth 1.17.11 Paris
  transactions in [two EVM captures](../../internal/integration/testdata/geth-reverted-selfdestruct.json).
  The outer revert and caught revert (receipts 0 and 1) both omitted the
  child from the post-state. Both preserved 45,678 Wei in StateDB. A
  canonical hash read established an exact-only observation and offline
  history returned 45,678 Wei. An unavailable read left a gap. Real
  deletion and withdrawal back to the starting amount retained membership.
  The same decoded prestate evidence feeds balance and delegation changes.
- B10–B15. `TestNativeBalanceProtocolCredits`, `TestNativeBalanceProtocolExactInputs`,
  `TestNativeBalanceOverlappingPoWRewards` and `TestNativeBalanceMainnetDAO`
  checked grouped withdrawals, exact inputs, unavailable evidence, unknown
  rules and [Mainnet transitions](../reviews/native-balance-mainnet-samples.md).
  At 1010 one exact read covered a shared miner and uncle beneficiary.
  Supersession removed the old exact-input group. An intervening RPC save
  still required consistency with ready inputs. M7 covered the empty block.
  `TestNativeBalanceIncomingExact` resumed existing requests across both
  State Diff replacement and same-hash BAL recovery. Agreement promoted
  the exact proof. The transaction plus withdrawal case produced
  3,000,000,007 Wei. A mixed batch with one unavailable address never
  published a partial set. A known disagreement still withdrew coverage
  in either response order.
  `TestNativeBalanceCustomSystemCalls` used a private Genesis with chain ID 1
  and an EIP-4788 hook that sends one Wei. Before the fix the empty
  transaction list published. After the fix the job failed with
  `native_balance_protocol_unsupported`, no coverage and no retained input.
  A separate Geth EVM replay moved balances from 1,000/0 to 999/1 Wei.
  Both queries stayed unavailable. Geth fallback verified standard and
  empty code by canonical block hash.
  Forward authenticated BAL published without waiting for code.
- B16–B18. Forward, reverse and shuffled concurrent Geth builds agreed on
  every address and amount without parent state, including independent BAL
  and State Diff runs. `TestNativeBalanceTransactionPlan` used
  `EXPLAIN (ANALYZE, BUFFERS)` against 32,770 changes. Both the 2-row
  and 2,048-row cases used `transaction_state_changes_p_0_1000000_pkey`.

**P20-T39 / M4**

- D01, D06, D12–D13, D17. `TestNativeBalanceAuditedCorrection` observed
  the complete old pair from another connection immediately before commit
  and the new generation afterward. It rejected missing and extra members,
  quarantined a late RPC disagreement and retained unrelated proof. Reclaim
  of the same explicit request could not authorize another attempt. A stop
  before commit retained 43 Wei and no audit. A fresh authorized correction
  published 42 Wei with matching proof and the previous value in
  `native_balance_retirements`. After a same-hash Core withdrawal with no
  open dispute, a new explicit request rebuilt the index-only 9 Wei member
  at 10 Wei. The audit linked both generations and the 42 Wei independent
  proof survived. Lost replies after PostgreSQL commit confirmed terminal
  outcomes without a second publication.
- D02–D05, D07, D09, D13. `TestNativeBalanceFencedRefresh` checked tokens,
  expiry, supersession, rollback, equal-sized different sets, verification
  with a retained BAL journal and failure through retry exhaustion. The M7
  CLI barriers measured continuous reads across replacement and failure.
- D05, D07, D12. `TestNativeBalanceIncomingExact` replaced State Diff with
  a failed generation while an exact request was pending. Both cases left
  the block uncovered. Agreement preserved the independent RPC baseline.
  Disagreement quarantined it and removed it from readers. `TestNativeBalancePartialDiffContradiction` quarantined
  a known final-value conflict while a second recipient lacked an answer.
  `TestNativeBalanceRevertedSelfDestruct` required explicit repair and fresh
  matching evidence to retire an invalidated zero and restore the unchanged
  account as exact-only. The audit retained the previous generation.
- D08, D10–D11, D14–D16. `TestNativeBalanceGethFallbackAndBAL` and
  `TestNativeBalancePublicationCoverageReplayAndReorg` exercised dependency
  removal, withdrawal and republication, loss of journal identity, orphan
  retention and fencing. The dispatcher required a new attachment and
  publication for the original hash. Reth reproduced the reattachment.
- D18. `TestNativeBalanceFirstDiffPublication` used a PostgreSQL lock
  barrier and `pg_blocking_pids` during first State Diff publication.
  The correction and fenced refresh tests raced replay, matching and
  conflicting exact writes, upstream invalidation and replacement.
  Readers saw no stale success or partial candidate.
  `TestNativeBalanceWithdrawalDuringRepair` reproduced SQLSTATE `40P01`
  before the fix. With the same two lock barriers a late exact conflict,
  explicit balance reindex and upstream withdrawal all committed.
  Quarantine remained in place and the effective row was gone.
- D12. `TestNativeBalanceIncomingExact` rolled back a conflict before commit,
  keeping the serving proof and ready input. The retry preserved the
  conflicting amount and endpoint in quarantine while consuming the
  temporary input. A failed grant and an automatic replay could not clear
  the dispute. A fresh authorized correction retained the audit record.

P20-T34 completed locally on 2026-11-12 in the working tree based on `ddacb5a5`.
BAL/state regressions and `make test-integration-race` passed, including partition
maintenance, immutable evidence, missing coverage, outbox/journal withdrawal,
lease fencing, CLI maintenance replay and reorg. RPC regressions cover healthy
endpoint failover without changing the block hash. Real Reth raw/JSON bodies authenticate against
the header and indexed balances equal exact EIP-1898 reads in both Preview
layouts. These private-network results do not establish public BAL retention.

P20-T33 passed complete PostgreSQL integration/race, schema/runtime all/split and
multi-scale publication/query-plan checks on the reviewed working tree. Reconciliation
is capped at 1,000 identities per 15 minutes with a durable cursor. See the
[review completion report](../reviews/review-fixes-2026-11-11.md) for exact commands,
source identities and local performance limits; P70 reference capacity remains blocked.

P20-T01/P20-T02/P20-T04/P20-T05/P20-T06/P20-T11/P20-T13 passed
stage/ABI/proxy/token/trace/state-difference and PostgreSQL normal/race tests covering immutable block identity, bounded decoding/batches, atomic
lease-fenced publication, replay and orphan retention. P20-T09 NFT event refresh passed
bounded known-ID, same-URI, conflict/reorg and local Kubo persistence checks;
this does not establish public IPFS availability.

P20-T17 UserOperation decoder/configuration tests cover EntryPoint v0.6-v0.9; a real
Anvil packed v0.9 transaction passed both layouts. P20-T18 holder reconciliation passed
exact supply/balance, coverage, incremental publication, lease/replay/reorg and
PostgreSQL race tests. API/Web acceptance remains in P40/P50, topology in P30-T35
and reference capacity in P70-T04.

P20-T27 passed core-reference/attachment, pinned v1/v2 lifecycle/discovery,
independent profile/resolution, canonical directory, expiry and temporal history
regressions, PostgreSQL race, generation and fresh-schema checks. See the
[current-chain report](../reviews/ens-current-chain-acceptance.md) and
[profile extension report](../reviews/ens-current-chain-acceptance.md#registration-profile-local-acceptance).
P30-T150/P30-T151 retain separate local and representative Mainnet acceptance;
profile/history fixtures do not extend the Mainnet sample or prove full history.

P20-T19 consensus fixtures authenticate Bellatrix through Gloas, network/execution
identity and generation-fenced reorg recovery. P20-T21 passed all five nonempty
request-type fixtures and publication/replay fences. Real Lighthouse Preview
covered empty Gloas request sets in both layouts; nonempty builder transactions
and public historical retention are not established.

### Blob access and archive update

P20-T20 includes S2 integrity/bounds, conditional writes, independent readback,
upload-before-publication failure, retained replay and repair. Shared archive,
P40-T22 browser/V2, P50-T75 preview/download and P60-T13 billing acceptance passed
`make check`, `make test-integration-race`, `CI=true make test-e2e` (225 tests),
`make test-rustfs`, `make test-schema-e2e`, `make test-runtime-e2e` and
`make test-preview-consensus-full` on macOS arm64/Docker Linux arm64.

The recorded worktree was based on `88c6d576` plus the browser GET and route-test
correction; runtime/Lighthouse image config was
`sha256:532c4f544adb6a56317d97d04425a637a87d28fc207d27e0bbae9d02d3f79258`.
Full acceptance verified archive bytes, read-only API access, outage/recreation,
all/split publication and nonzero finality. Local EIP-3009/Permit2 settlement and
debit passed separately from live payments. These results do not prove public
Beacon retention, production backup/restore or storage-enforced writer IAM;
P30-T138 retains that limitation.

### DeFi implementation

P20-T35 has passed adapter/RPC fixtures, the PostgreSQL race
suite for durable publication and restart, read-only cursor/canonical fences,
and generated OpenAPI clients. Browser acceptance covers 390/768/1440px,
Chinese/English, light/dark, exact quantities, protocol filtering and accessibility.
Publication events preserve manual refresh; reorgs withdraw old snapshots.
Production real-contract all/split and live deployment reconciliation remain
separate P30-T158 acceptance; no production deployment is implicitly enabled.
P30-T159 owns explicitly local Preview demonstration deployments.
