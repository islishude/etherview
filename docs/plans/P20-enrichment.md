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
| P20-T04 | done   | P20-T01                        | ERC-20/721/1155 discovery, transfers, ownership, balances, supply, and separate EIP-7708 protocol-transfer publication                                                         | standard/nonstandard token tests                                                                                                 |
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
- [x] Analytics use exact amounts and generation-fenced rollups; native_transfer@1
      keeps authenticated EIP-7708 protocol logs separate from ABI/contract events.
- [x] Optional feature failures never corrupt core readiness. Historical replay
      uses explicit bounded reindex; startup performs no unbounded backfill.

## Current Blockers

The current-chain ENS feature and representative-publication milestones are
complete with [new acceptance evidence](../reviews/ens-current-chain-acceptance.md).
Full directory coverage remains separately reported deployment progress; P70
retains its release security, capacity, recovery and other existing gates.

## Evidence

### Native balances, 2026-12-17

The cross-module gate `VITEST_MAX_WORKERS=3 GOMAXPROCS=5 make check` passed
with 1,044 web tests, Go unit and race suites, generated sources, deployment
and security checks. `pnpm audit --audit-level=high` reported two moderate
advisories. `make lint-go` passed again after the fixture changes.
`make test-hardhat3-e2e` and `make test-foundry-e2e` passed in both layouts
with the shared overlay and dedicated local image tags.

The full managed integration run reached its 15-minute package limit.
Using disposable PostgreSQL 19 databases with the repository's four-shard
split, `make test-integration` and `make test-integration-race` each passed
all four shards (`INTEGRATION_SHARDS=4`, `INTEGRATION_SHARD=1…4`). Each
suite logged 662 top-level passes. The managed deadlock child, dynamic
Vyper matrix and rendered Helm helper skip outside their own harnesses.
The first runs exposed missing Proxy replay in ABI tests, a terminal
publication assertion using the wrong view and a late ENS fixture that
lost its earlier canonical hash. Those regressions were fixed and rerun.
After isolated connection and scheduling failures, the affected shards
were repeated in full without changing timeouts.

- P20-T36 (C01–C08). `TestProductionTraceAndStateDiffModes` passed both
  production layouts with all four feature combinations. It checks actual
  inputs, publications and retained balances through restarts. Independent
  capability and routing checks passed in `go test -race ./internal/app
  ./internal/config ./internal/ethrpc ./internal/enrich`. Managed PostgreSQL
  race tests included `TestStateDiffRequeuesProxyOnlyForCodeAndExactERC1967Slots`
  with and without Trace, block-item failure and complete prestate.
- P20-T37 (A01–A10). `make IMAGE=etherview:native-balance-v2 test-schema-e2e`
  passed. `TestPostgresPartitionLifecycle*` passed under `-race`.
  `go test ./internal/balanceprojection ./internal/ethrpc` exercised malformed
  and empty handoffs, exact uint256 boundaries and authenticated Reth inputs.
  `TestAcquisitionRejectsMismatchedStoredBlock`, `TestNativeBalanceFencedRefresh`
  and `TestNativeBalancePublicationCoverageReplayAndReorg` checked restart,
  expiry, rollback, cleanup, commitment-only retention and orphan membership.
- P20-T38 (B01–B18). `TestNativeBalanceGethFallbackAndBAL` used five consecutive
  Geth 1.17.11 Amsterdam blocks, captured BAL, transaction receipts, both
  prestate modes and independent exact values. The reverse, forward and
  shuffled concurrent builds agreed on every member and amount. The fixture
  covers transfers, creation, failed execution, self-destruction and an
  internal call. The null response simulates pruning. `TestNativeBalanceProtocolExactInputs`
  exercised real Mainnet issuance, grouped withdrawals and missing reads.
  `TestNativeBalanceTransactionBoundaries`, `TestNativeBalanceProtocolCredits`,
  `TestNativeBalanceMainnetDAO` and State Diff normalization and budget
  regressions cover cancellation, zero, omitted fields, null input, order,
  identity and overflow. The acquisition regression covers unsupported methods,
  exhausted transport retries and an invalid BAL with a complete alternative.
  See [Mainnet samples](../reviews/native-balance-mainnet-samples.md).
- P20-T39 (D01–D18). `go test -race -tags integration ./internal/integration
  -run 'Test(NativeBalance|HistoricalNativeBalance|AcquisitionRejectsMismatchedStoredBlock)'`
  against disposable PostgreSQL 19 covered lease loss with an output barrier,
  supersession, delayed collectors, wrong tokens, failed refresh, exhausted
  attempts, equal-size membership differences, exact conflicts, quarantine,
  explicit repair and concurrent exact save, replay and BAL replacement.
  The focused race rerun added repeated disputes during incomplete repair,
  stale requeue after a newer dependency was installed, and State Diff
  publication between the balance worker's read and its terminal commit.
  `TestPublicationReplayAndRenewConcurrent` checks unavailable attempts
  against the current result and their absence from effective publications.
  Reattachment dispatch takes producer locks before consumers.
  Verification fails without its retained journal. Removing the source takes
  out only dependent coverage. Reattaching the old hash requires republication.
  `go test -race ./internal/enrich` covers ambiguous commits through the shared
  atomic publisher. Evidence describes local fixtures and separate checks,
  not a full production backfill.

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
