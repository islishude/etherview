# P30 — Contract Platform & Runtime Operations

Status: `in_progress`

This is the canonical plan for contract verification, contract intelligence,
and the shared runtime/operations platform. Final release gates belong to P70.

## Outcome

Etherview provides fail-closed contract verification and contract intelligence
over exact chain, address, runtime, block, and generation identities. It supports
the maintained Solidity/Yul, pinned Geas and pinned Vyper verification paths, authenticated
artifact reuse, standard/Safe/Diamond/CWIA proxy evidence, trace-bound ABI and
failure decoding, EIP-7702 execution identity, factory-derived verification,
and the PostgreSQL-authoritative monolith/split runtime, deployment, telemetry,
and disposable accelerator boundaries. Optional eth-bytecode-db discovery uses
external source candidates only after local compilation and verification.

Runtime operations also owns the real Lighthouse PoS Preview and role-scoped
durable blob archive deployment. Optional Beacon/archive failures remain isolated
from execution readiness; PostgreSQL owns manifests while the separate archive
bucket durably stores bodies. Explicit Preview lifecycle commands provision the
archive outside application startup dependencies. Local Kubo, the independent
HTTPS gateway and streaming IPFS CLI provide reproducible metadata acceptance.
Generated genesis contracts, a separately scoped Bundler and management CLI
provide ERC-4337 v0.9 and local .test ENS without external ENS sources. Bundler
availability does not gate core readiness.

## References

- [Native Balance Index V2](../architecture/native-balances.md)
- [Architecture](../architecture/overview.md)
- [Proxy deployment review template](../reviews/proxy-detection-deployment-review-template.md)
- [Testing](../testing.md)

## Work Items

| ID       | Status | Depends on                                                    | Deliverable                                                                                                                                                                                                             | Verification                                                                                                                                                            |
| -------- | ------ | ------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| P30-T157 | done   | P30-T138                                                      | Reth/Lighthouse primary Preview chain and real BAL all/split acceptance                                                                                                                                                 | Reth/Lighthouse finality/restart, BAL, contracts/tools/x402, gateway, fresh schema, runtime and browser acceptance                                                      |
| P30-T10  | done   | P10, P20                                                      | Dual compilation, automatic candidates, transformations, batch/blueprint/method lookup, asynchronous REST/Etherscan/Sourcify workflows, and lease-safe verification workers                                             | compiler/matcher fixtures, API/PostgreSQL, heartbeat/lease-loss/fatal-error race and production parity tests                                                            |
| P30-T14  | done   | P30-T10                                                       | API-owned architecture-neutral solc-js executor, compiler catalog, checksum-addressed shared cache, Node SEA packaging, and exact provenance                                                                            | catalog/provenance, cache concurrency/restart, image, and production compiler regressions                                                                               |
| P30-T15  | done   | P20-T13, P30-T14, P30-T64                                     | Exact/same-code artifacts and selectors, canonical Genesis runtime-only verification, immutable proxy/implementation binding and identity-fenced interaction                                                            | Publication/ABI, Genesis provenance, wallet authorization, PostgreSQL/reorg, browser and Hardhat tests                                                                  |
| P30-T20  | done   | P20-T05, P20-T13, P30-T15                                     | Persisted-first bounded log/call ABI decoding, trace-bound attribution, canonical failure decoding and Solidity/custom errors with generated APIs and Web disclosure                                                    | codec/budget, catalog, trace, generation, PostgreSQL/race, browser and production parity tests                                                                          |
| P30-T24  | done   | P20-T13                                                       | Unified block-pinned proxy detector/resolver, generated Safe manifests and exact evidence, memoized bounded RPC, public projections, metrics/runbook and bounded backfill without generation flags or shadow comparison | baseline differential, unit/fuzz, adversarial exact-block RPC, Safe factory discovery, authorization/reorg, PostgreSQL/race, browser and production gates               |
| P30-T33  | done   | P00                                                           | Typed role/subsystem builders, independent executable component manifest, shared lifecycle/readiness, bounded HTTP/pool shutdown, optional native API TLS and fail-closed startup                                       | configuration/graph, HTTP/1.1/HTTP/2 cancellation, stuck-borrower, deployment and monolith/split parity tests                                                           |
| P30-T34  | done   | P20, P30-T33                                                  | PostgreSQL job/outbox authority, optional NATS/Redis/S3 accelerators, AWS SDK credential discovery and role-scoped workload identity, and isolated RustFS service acceptance                                            | outage/fallback, credential refresh/redaction/redirect, S3 unit/race, real RustFS and deployment tests                                                                  |
| P30-T35  | done   | P00, P10, P40, P50                                            | Non-root production images, native healthchecks and Compose topologies, streaming single-file IPFS CLI, and local Kubo Preview with an HTTPS gateway                                                                    | image/schema/runtime, CLI/gateway unit/race, TLS isolation, offline roundtrip, exact metadata/restart and native architecture gates                                     |
| P30-T36  | done   | P30-T33, P30-T34                                              | Helm role deployments, HPA, migration job, secrets, network policy                                                                                                                                                      | Helm lint/render tests                                                                                                                                                  |
| P30-T37  | done   | P10, P20, P40                                                 | Configurable structured logs, fenced progress/outcome reporting, OpenTelemetry, bounded Go-runtime/native writer-reader pool metrics, alerts, admin/repair and domain tuning baselines                                  | metric contracts, outage/failover and bounded benchmarks; reference capacity remains P70-T04                                                                            |
| P30-T43  | done   | P20-T11, P20-T13, P30-T15, P30-T20                            | Exact transaction-time EIP-7702 execution identity, state/trace/ABI and constructor provenance, delegated-account interaction and calldata semantics                                                                    | same-transaction delegation, same-block redelegation, clearing, immutable raw evidence, reorg/replay, PostgreSQL, browser and real runtime tests                        |
| P30-T59  | done   | P30-T24, P30-T15, P30-T20                                     | Selector-scoped Diamond detection, Loupe validation, ordered DiamondCut history, reconciliation, historical ABI, collision-safe facet interaction and API/Web projections                                               | bounded hostile RPC/fuzz, add/replace/remove/reorg ordering, PostgreSQL/race, generation, browser and monolith/split tests                                              |
| P30-T64  | done   | P30-T14                                                       | Pinned Geas v0.3.3 virtual-filesystem helper, exact runtime/optional creation matching, language-aware lease-fenced queue/provenance and native/Etherscan/Web workflows                                                 | compiler/process/security, availability, PostgreSQL/race, generation, browser, license and production image tests                                                       |
| P30-T68  | done   | P30-T24, P30-T15                                              | Legacy LibCWIA exact parser/evidence, immutable argument persistence, bounded Solady Solidity-AST decoding and exact-address/same-code ABI reads with separate write authority                                          | parser/fuzz, PostgreSQL/reorg, query/verifier, dynamic bytes/arrays, generation, browser and production Hardhat tests                                                   |
| P30-T79  | done   | P30-T15, P30-T20                                              | Authenticated compilation units and candidates, historical CREATE/CREATE2 unique creation/runtime matching, transitive forward discovery, exact-epoch provenance, bounded backfill and generated API/Web                | generation/heartbeat fences, short publication transactions, fork rewind, retry/pagination, A-to-B-to-A and direct-child provenance, PostgreSQL/race and topology tests |
| P30-T97  | done   | P30-T14, P30-T79                                              | Native/Etherscan/Web Vyper verification, dual Pyodide runtime routing, application-locked PyPI archives/recipe provenance, supported-version policy and reviewed updater                                                | package equivalence/isolation, fresh-process version matrices, PostgreSQL, identity-bound aggregation, native AMD64/ARM64 and monolith/split acceptance                 |
| P30-T138 | done   | P20-T19, P20-T20, P40-T22, P50-T75, P30-T35, P30-T36, P30-T34 | Real Lighthouse PoS Preview, Caddy HTTPS for app/IPFS/RPC/Beacon, explicit archive initialization and role-scoped durable archive deployment                                                                            | TLS/origin/streaming, finality/readback/restart/outage, schema/runtime and all/split acceptance; writer IAM remains deferred                                            |
| P30-T139 | done   | P30-T10, P30-T14, P30-T15, P30-T97                            | Bounded remote eth-bytecode-db discovery, durable scheduling and locally verified source publication with provenance and role parity                                                                                    | Protocol/PG race, creation fallback/Yul, source provenance, common/browser/schema/runtime gates and production Solidity/Vyper topology parity                           |
| P30-T141 | done   | P30-T10                                                       | Sourcify source import through local verification, independent post-publication import, encrypted optional Etherscan credentials and bilingual browser workflows                                                        | Authorization, credential identity/redaction/restart, hostile source/publication, PostgreSQL and browser regressions                                                    |
| P30-T144 | done   | P20-T17, P30-T138, P30-T14                                    | Reproducible Preview ERC-4337/local ENS genesis, pinned Rundler, management CLI and ordinary-verifier publication of all genesis contracts                                                                              | Allocation/source integrity, runtime-only provenance, real PoS submission/rejection/restart and split/all parity                                                        |
| P30-T150 | done   | P20-T27, P40-T27, P50-T81                                     | ENS under enrich with current-chain configuration and shared deployment/lifecycle; real-contract production-image local acceptance                                                                                      | Fresh schema, credential isolation, autonomous discovery/publication, reorg/restart/outage and all/split browser gates                                                  |
| P30-T151 | done   | P30-T150                                                      | Representative Mainnet core-to-publication acceptance and independent reconciliation                                                                                                                                    | Pinned image/manifest/blocks, event and imported candidate provenance, independent RPC comparisons                                                                      |
| P30-T152 | done   | P30-T144, P30-T150                                            | Preview manual scenarios, resumable transaction journal, reports, proxy families and EIP-7702 lifecycle controls                                                                                                        | Tool regressions, isolated split/all Preview CLI and browser acceptance                                                                                                 |
| P30-T153 | done   | P30-T10, P30-T141                                             | Independent verification role, optional NATS wake and PostgreSQL claims, fully asynchronous Sourcify import                                                                                                             | Multi-instance lease/recovery, immutable import input, all/split parity and production deployment gates                                                                 |
| P30-T154 | done   | P30-T153                                                      | Session-owned polling and publication for live sync, maintenance, NFT source discovery, mempool and compiler catalogs; safe concurrent compiler-cache startup                                                           | PostgreSQL contention, lost-session takeover, stale-write and Docker cold-start regressions, common and production parity gates                                         |
| P30-T155 | done   | P30-T154                                                      | Database-wide deadlock gates for managed integration and both runtime layouts, bounded diagnostics and cross-domain concurrency regressions                                                                             | Detector self-tests, PostgreSQL/race, runtime parity and generated/source/documentation gates                                                                           |
| P30-T156 | done   | P30-T10, P30-T153                                             | Compact verification inputs, durable admission budgets, lightweight status and bounded input retention                                                                                                                  | Input boundaries, multi-replica quotas, retention, compiler and all/split acceptance                                                                                    |
| P30-T158 | todo   | P20-T35, P40-T36, P50-T90                                     | DeFi production all/split parity and independent deployed-protocol reconciliation                                                                                                                                       | Pinned real-contract runtime fixtures and separate live coverage evidence                                                                                               |
| P30-T159 | done   | P20-T35, P40-T36, P50-T90                                     | Custom-chain DeFi manifest examples and six-protocol Preview demonstration assets                                                                                                                                       | Deterministic genesis identities, resumable CLI and split/all browser acceptance; local demonstrations only                                                             |
| P30-T160 | done   | P40-T37, P30-T37                                              | M6 Balance coverage, operational metrics and missing-only reindex                                                                                                                                                       | F01–F10 including bounded recovery                                                                                                                                      |
| P30-T161 | done   | P30-T160, P30-T157                                            | M7 Offline balance acceptance in both production layouts                                                                                                                                                                | Independent per-address references, outages and Mainnet samples                                                                                                         |

## Acceptance

### Balance operations

**M6 / P30-T160.** Implement the [coverage and recovery contract](../architecture/native-balances.md#coverage-and-recovery)
alongside P40-T37. Accept it after M5. Derive status on one canonical snapshot. Update OpenAPI and
generated clients, `internal/observability` metrics and the operational guide.
Carry `--only-missing` from `internal/app/backend.go` through Admin Store,
`repair_requests`, `internal/maintenance` validation, claim and range execution.
Preserve the existing `--from`, `--to`, mandatory `--reason` and explicit
`--allow-finalized` rules. Document refresh, recovery of failed inputs,
quarantine and audited repair in the [runbook](../operations/chain-data.md)
when delivered. Verify CLI, worker restart and API behavior together.

- [x] F01 With complete Genesis and gap-free coverage, continuous height equals canonical tip. Test Genesis-only and missing-Genesis boundaries too.
- [x] F02 Create disjoint gaps and check highest height, first gap and range count separately.
- [x] F03 Fill a middle gap and verify automatic continuous-height advancement.
- [x] F04 Persist and resume a missing-only request. Schedule only uncovered canonical blocks, without implicit terminal State Diff reindex.
- [x] F05 Duplicate repair submissions coalesce without duplicate effective work, lease theft or quarantine bypass.
- [x] F06 Successful State Diff republication wakes waiting or unavailable balance work. No perpetual scanner is required.
- [x] F07 Reject the flag for other stages and operations at admission and execution. Retain finalized-range checks.
- [x] F08 Report the latest failed refresh and the earlier serving generation separately while users can still query.
- [x] F09 Loss of balance coverage leaves Core readiness unchanged.
- [x] F10 Verify all six metric types, units and collection boundaries against actual outcomes. Check label cardinality and redaction in metrics and logs.

### Offline balance acceptance

**M7 / P30-T161.** Run the same production image as `serve --roles=all` and
as split roles on equivalent fresh data. Extend `e2e/previewmetadata/amsterdam_test.go`
and production runtime fixtures. Preserve real Reth raw/JSON authentication
and exact balance parity. Require explicit effective source and matching
observation generation so a saved RPC row cannot satisfy a BAL assertion.

1. Before cutting off RPC, save an independent reference fixture from exact
   block-hash reads with a separate client. Record chain and Genesis hash,
   client/image versions, ordered canonical heights and hashes, address set,
   expected Wei strings and sampling method. Never ask the tested API to
   populate the oracle or pre-seed its RPC baselines.
2. Exercise allocated and unseen accounts, transfers, internal calls, failed
   transactions and gas, intra-block reversals, zero balances, withdrawals,
   empty blocks, reorg and reattach. Build from Genesis through a State Diff
   range, a BAL range, a forced missing/pruned BAL range with real State Diff,
   and restored BAL availability. Check actual source identities and full
   coverage. Record controlled pruning separately from natural retention.
3. Isolate every execution RPC endpoint while keeping API and PostgreSQL
   available. Use cold readers and previously unqueried addresses. Query
   every fixture block by both selectors. Count attempted network calls
   as well as successful calls, and compare relevant input and observation
   state before and after. Include a deliberate gap and a detached branch
   as negative controls, separately from the full-coverage run.
4. Exercise ordinary refresh during concurrent reads, including loss of both
   new sources. Check coverage and values across the whole refresh window.
   Save a per-layout report with denominators, mismatches, call counters,
   write deltas and source distribution. Record test commands, artifact paths
   and unresolved limits in Evidence before marking the task done.

- [x] Each layout covers 100% of the canonical test range with the expected source transitions.
- [x] Both selectors match 100% of independent reference balances, including previously unseen addresses, with zero erroneous answers.
- [x] Offline history causes zero execution RPC attempts, zero acquisition submissions and zero balance writes.
- [x] No raw BAL persists, no orphan value is served and ordinary refresh causes zero interruptions to valid coverage.
- [x] Keep separate independent Mainnet samples for PoW with uncles, DAO Fork, Merge and Shanghai. Record network identity, exact blocks and outcomes. Samples cannot establish full Mainnet backfill or clear P70.

Run focused regressions first, then `make check`, `make test-integration`,
`make test-integration-race`, `make test-schema-e2e`, `make test-runtime-e2e`
and `make test-preview-metadata`, plus each affected overlay under the
[production testing rules](../testing/runtime.md). Keep missing external
evidence open. Existing V1 parity results do not satisfy M7.

### Previously accepted runtime work

- [x] Primary Preview uses pinned Reth/Lighthouse PoS with header-gated BAL;
      native balances, contracts, safe Bundler validation, payments and role
      parity pass using isolated network material and volumes.

- [x] Compact verification inputs, principal/global admission, source-free status
      and bounded retention pass large-input, concurrent PostgreSQL/race and
      real Hardhat/Foundry/Vyper all/split acceptance.

- [x] Managed PostgreSQL integration and both runtime layouts reject new database
      deadlocks even when retries succeed, retain bounded diagnostics and reject
      incomplete shutdown; cross-domain concurrency and detector self-tests pass.

- [x] Multi-instance observation and publication reject stale owners after session
      loss; concurrent NFT admission and fresh compiler-cache startup pass real
      PostgreSQL race and production all/split regressions.
- [x] Compiler/helper identity, dual compilation, exact matching, immutable
      provenance and canonical lease-fenced publication pass each language's gates.
- [x] Vyper uses application-locked archives and fresh dual-Pyodide SEA execution;
      native architecture and all/split acceptance remain independently required.
- [x] Safe, Diamond, CWIA, EIP-7702 and factory-derived provenance remain distinct;
      ABI reads and wallet writes enforce their own identity and authority fences.
- [x] Sourcify/discovery sources become local evidence only after local verification;
      credentials are encrypted and local/external outcomes remain separate.
- [x] Shared builders and the independent manifest preserve role parity,
      fail-closed startup, readiness, bounded cancellation/shutdown and persistence.
- [x] Optional accelerators retain PostgreSQL authority and bounded fallback;
      role-scoped deployment, native API TLS, telemetry and repair controls pass.
- [x] Caddy, Kubo, real Lighthouse and durable archive Preview preserve origin,
      network/object identity, finality, outage/restart and all/split behavior.
- [x] Preview genesis contracts, Rundler and verifier publication are reproducible;
      authenticated runtime-only verification fabricates no creation evidence.
- [x] Manual scenario tools retain bounded lifecycle actions and durable recovery;
      provider delivery and human visual acceptance remain separately scoped.
- [x] ENS runtime under enrich passed local production tests and independent
      representative Mainnet reconciliation; full directory coverage is not claimed.
- [x] Schema, deployment, feature-aware E2E overlays and native acceptance passed
      at delivery. Local results do not establish public retention, production
      backup/restore, deferred writer IAM or final release capacity/security.

## Current Blockers

The current-chain ENS feature and representative-publication milestones are
complete with [new acceptance evidence](../reviews/ens-current-chain-acceptance.md).
Full directory coverage remains separately reported deployment progress; P70
retains its release security, capacity, recovery and other existing gates.

The following pre-existing deferred deployment limitation remains explicit
and is not cleared by CI.

Preview storage-enforced conditional-write IAM permissions are deferred by
operator decision pending policy evaluation against the pinned RustFS 1.0.5
image. The image upgrade does not enable writer-policy enforcement; application
conditional writes and API read-only access remain active. The
[runbook](../../preview/docs/operations.md#preview-archive-iam-limitation) owns the issue details.
Clearing this requires a fixed release containing upstream
[PR #8615](https://github.com/rustfs/rustfs/pull/8615) and real-container rejection
of unconditional writes and overwrites, with unchanged stored bytes after denial.
The 1.0.5 pin is an evaluation baseline, not evidence of IAM enforcement.
This is a retained deployment limitation
of P30-T138; its completed local acceptance does not establish writer IAM enforcement.
P70 release gates remain independent.

## Evidence

P30-T15, P30-T20 and P30-T24 bind verification and ABI attribution to
deployment and execution identity. PostgreSQL race tests exercised
redeployment, ABI upgrades, proxy traces and factory repair. Hardhat 3,
Foundry, Vyper and automatic source discovery passed in both layouts.
P30-T33 retains an independent component manifest alongside shared role
parsing and halt classification. P30-T154 verified writer replacement
with a higher term and persistent safety halts across restart. See the
[local product runs](../reviews/backend-product-audit.md#local-product-acceptance)
for topology coverage. P30-T158 retains independent DeFi reconciliation.

### Balance operations and offline reference tests, 2026-12-17

**P30-T160 / M6.** Reopened and verified F01 and F04–F06. Reproduce F01–F10 with the PostgreSQL normal and race
[commands in P20](P20-enrichment.md#native-balances-2026-12-17)
and `go test -race ./internal/app ./internal/adminstore ./internal/maintenance ./internal/observability ./internal/httpapi`.

- F01–F03, F09. `TestHistoricalNativeBalanceOfflineProofs` compared status
  with actual historical responses. It covered missing and invalid Genesis,
  Genesis alone and gaps at 2 and 4 with highest indexed block 3 and first
  gap 2. The continuous height and gap count moved from 1/2 to 4/0 after
  repair, then 2/1 on withdrawal. Core stayed ready. A block-zero conflict
  cleared continuous coverage and the indexed-through metric without
  creating a height-one gap. Unaffected addresses were still readable.
- F04–F05, F07. `TestCLIMissingNativeBalanceReindexSurvivesRestart` and
  `TestCLIReindexRequiresAuditedFinalizedOverride` exercised persisted scope,
  stage validation and finalized-range approval. `TestNativeBalanceAuditedCorrection`
  and `TestNativeBalanceSummaryAndCoreRepairRespectQuarantine` reconstructed
  maintenance executors, protected active leases and kept a repeated request,
  missing-only repair and same-hash Core rebuild from granting a new repair.
  Explicit requests first seen while queued or leased could not authorize
  a subsequent dispute on restart. A fresh request could repair it.
- F06, F08. `TestNativeBalanceStateDiffReacquisition` and
  `TestStateDiffStageCompletePrestatePublishesNativeTransferProjection`
  recovered from invalid primary and supplemental inputs with new acquisition
  generations. `TestNativeBalanceRecoveryAfterMissingDiff` and
  `TestNativeBalanceFencedRefresh` checked automatic wake-up, failed attempts
  and the distinct earlier serving generation.
  `TestNativeBalanceCorrectedWithdrawalDiff` expired the failure TTL on
  exhausted inputs. Neither exact failure nor withdrawal overflow retried
  against the same Diff. A new publication before or after failure recovered
  3,000,000,007 Wei without an operator balance replay. The production CLI exercised
  refresh failure during continuous historical reads in both layouts.
  `TestNativeBalanceCorrectedDiff` rejected a discontinuous 1→2, 3→4
  sequence without retrying the same publication. Correcting only State
  Diff to 1→2, 2→4 woke balance generation 2 and published 4 Wei.
  `TestProductionTraceAndStateDiffModes` recovered a capability outage
  in both layouts through provider restoration, restart and upstream CLI
  reindex. The runbook query was executed against PostgreSQL 19 at height
  1 before and after a reorg. It returned one canonical row for a serving
  job, a dispute without a job and the same dispute after enqueue. The
  orphaned job at the same height never appeared.
- F10. `TestNativeBalanceSyncConflictCount` measured one committed event for
  a batch with new disputes and none for a duplicate. The original waiter
  and later reads reported conflict. `TestNativeBalanceWaiterConflict`
  forced a competing cache fill before Sync returned the conflicting value. The history, publication and snapshot
  tests compared all six metric types and observed outcomes, including
  retained gauges. Unit tests cover bounded labels and redacted logs.

**P30-T161 / M7.** Rebuilt the production image with
`make IMAGE=etherview:nb287-r2 docker-build docker-image-check`. Reused this
image for all production gates. The command
`make -o docker-build IMAGE=etherview:nb287-r2 test-preview-metadata`
passed `TestPreviewBalanceHistory` and the Lighthouse/Kubo Preview smoke.
The [offline comparison](../reviews/native-balance-offline.json) retains
the production image digest, chain 48815, Genesis and all canonical hashes,
addresses, expected and actual decimal Wei amounts, sources and counters.
Each layout used its own fresh database and Reth v2.12.1-749867f node.
The two independent `eth_getBalance` reference captures agreed on all
48 (hash, address) pairs. Both required canonical hashes.

| Layout    | Heights | BAL / State Diff / protocol only | Offline matches | Replacement / failed refresh reads | Execution RPC attempts | Committed writes |
| --------- | ------- | -------------------------------- | --------------- | ---------------------------------- | ---------------------- | ---------------- |
| Split     | 0–7     | 3 / 2 / 2                        | 96/96           | 64 / 32                            | 0                      | 0                |
| All roles | 0–7     | 3 / 2 / 2                        | 96/96           | 40 / 48                            | 0                      | 0                |

Across 192 selector requests the offline mismatch count was zero. All
184 additional reads during successful and failed refreshes remained
available. The image digest in both oracle files matched the local
production image. The retained report reproduces all four answers
per height and address, covering both selectors in each layout.

At 1 and 4 an internal transfer and return changed a contract balance
from 17 to 0 and back to 17 Wei. A reverted transaction consumed gas.
Blocks 2 and 3 isolated withdrawal-only and empty cases. BAL activated at 4.
Block 5 detached and reattached with generation 1 replaced by 2. A controlled
null BAL at 6 used real State Diff. BAL returned at 7 with Trace and State
Diff disabled. The raw-body scan found no stored BAL. A deliberate Core
gap returned HTTP 503 `balance_coverage_incomplete` before repair.

Each serving process restarted after refresh. Split stopped Sync. All roles
paused the background head poll. The proxy blocked and counted all methods
during the offline sweep. Each of eight heights had six addresses and both
selectors, including a funded address and an unseen address reserved for the
offline API. The orphan hash returned 404. In both layouts the before/after
counts for observations, exact acquisitions, BAL acquisitions and sampled
account inputs stayed at `15/0/0/0`. The database write monitor also covered
retirements. No request submitted work. The target emits
`{distributed,monolith}-balance-{oracle,responses,offline}.json` in its
diagnostics. The linked comparison groups those six reports by block.

`make -o docker-build IMAGE=etherview:nb287-r2 test-runtime-e2e` passed with both
Anvil layouts, the Trace and State Diff matrix and both x402 layouts.
`TestProductionComposeRuntimeE2E` compared both selectors with execution
paused, rejected the detached hash and recovered after database and process
restarts. Reth separately covered Genesis allocation and absence.

**Limits.** The [Mainnet samples](../reviews/native-balance-mainnet-samples.md)
cover PoW blocks 1005 and 1010, DAO Fork 1920000, Merge and Shanghai.
The [independent rerun](../reviews/native-balance-mainnet-samples.md#independent-acceptance-rerun)
verified 10 canonical hashes, two uncles, 250 exact balances and ordered
traces for 536 transactions through the public dRPC endpoint. The samples
do not establish continuous Mainnet coverage or clear P70. The Reth fixture
models BAL loss with a controlled response. Natural retention expiry was
not measured. A changed-address index cannot resolve independent RPC
disagreement at Genesis or a disputed omission with no independent evidence.
The [recovery procedure](../operations/chain-data.md) keeps those disputes
quarantined.

P30-T159 completed locally on 2026-11-14 in the ARM64/Docker Desktop worktree
based on `09623327`, using Reth v2.11.0 and Lighthouse v8.3.2. The complete tool
catalog passed all/split acceptance: 19 initial scenarios and 42 lifecycle
actions per layout, exact-block DeFi quantities, restart, repeated-wallet
reconciliation and bilingual desktop/mobile light/dark browser checks. Both
layouts retain the clearing transaction's explicit empty post-code evidence;
omitted or contradictory code and nonce evidence still fails closed.
Deterministic network/contracts, 33 tool regressions, deployment, Go lint/race,
dependency, docs and plan checks passed. Local demonstration evidence does not
complete P30-T158 or independent human review.

P30-T157 completed locally on 2026-11-12 in the working tree based on `ddacb5a5`.
Reth v2.9.0/Lighthouse v8.3.2 passed metadata, full consensus/finality/restart,
contracts, tools and x402 prebuilt gates, plus gateway, fresh-schema and runtime
acceptance. `make preview-network-check preview-contracts-check`,
`make test-rustfs` and all 270 `make test-e2e` browser cases passed. Rundler
retains safe validation with zero private-chain priority floor and bounded
factory-deployment gas. Tests used isolated macOS/Docker resources; existing
operator volumes were preserved and public-network/remote-CI claims remain separate.

P30-T156 passed 3 MiB Standard JSON and 1.5 MiB multipart reconstruction,
concurrent deduplication/quota/release, unknown-input reservation and binding,
lease takeover, bounded retention, source-free successful status and native
result compatibility. Complete PostgreSQL integration/race, schema/runtime,
Hardhat, Foundry, Vyper and browser gates passed locally. The
[review completion report](../reviews/review-fixes-2026-11-11.md) retains commands,
configuration defaults and measured-source evidence; P70's named reference
environment and 500 RPS / 30-minute acceptance remain separate blockers.

P30-T155 local acceptance completed on 2026-11-06 in the worktree based on
`66fd3974`. `make test-integration`, the [focused PostgreSQL race command](../testing/integration.md#database-wide-deadlock-gate),
and `make test-runtime-e2e-prebuilt` passed with the locally rebuilt production
image. Shared consumers passed `make test-hardhat3-e2e-prebuilt`,
`make test-foundry-e2e-prebuilt` and `make test-vyper-e2e-prebuilt` in both layouts.
`make lint-go`, `make generate-check`, `make docs-check` and `make plan-check`
passed. Real deadlock,
synthetic abort, statistics reset, bounded borrower cleanup and swallowed-error
runner regressions establish the gate independently of business success.
This covers executed schedules, not exhaustive lock-order proof or P70 soak.

P30-T154 local acceptance passed on 2026-11-03 in the worktree based on
`4197eb3adb047770ba64a38e3a1343c11b52f4e0`. Real PostgreSQL 18 race regressions
cover contention, connection termination, takeover, rejected stale writes,
identical NFT admission, session cleanup and snapshot boundaries. Three fresh
compiler-cache volumes each passed eight concurrent container creations.
`make check`, `make test-integration-race`, and the schema/runtime, Preview
metadata and Hardhat prebuilt targets passed; Hardhat used
`VERIFICATION_PARALLEL=2`. Production split tests use two sync, enrich, API,
verification, metadata and maintenance replicas. The final local Linux ARM64
image `etherview:multiinstance-fix` is
`sha256:176bf78e9fd67ae408395e51b5051e8279fb48bb2ec4c039c24db80606702f45`.
This macOS-hosted working-tree acceptance does not establish native Linux,
AMD64, clean-release, capacity or security closure in P70.

P30-T153 local acceptance passed: independent API admission, eight concurrent
PostgreSQL claimers, immutable input races/restart, canonical and stale-lease
fences, and production topologies with two API and two verification instances.
Real NATS delivery/reconnect, outage polling and killed-worker takeover passed.
`make check`, generation/lint/docs/plan/deployment gates, PostgreSQL integration
race, schema and runtime E2E, 234 browser cases, Hardhat/Vyper and affected
Preview contract/metadata/x402 suites passed. These local production-image
results do not establish native release, capacity or security closure in P70.

P30-T10/P30-T14/P30-T15/P30-T20 passed matching, compiler/Genesis
provenance, ABI/proxy/trace decoding and canonical publication unit/fuzz/race and PostgreSQL regressions at delivery.
P30-T43/P30-T59/P30-T64/P30-T68/P30-T79 passed Hardhat, Foundry, browser
and production all/split gates for EIP-7702, Diamond, Geas, CWIA and
factory-derived verification. P30-T24's unified detector
also passed immutable baseline comparisons and exact-block adversarial tests;
independent deployment review is still required.

P30-T141 passed encrypted credentials, queue/restart/deduplication, hostile
source import, compiler mismatch/reorg and bilingual browser checks on the
worktree based on `d6da23b`. Local HTTPS/compiler fixtures and a public response
shape check do not establish live Sourcify publication or service availability.
P30-T139 passed controlled HTTPS discovery and real Solidity/Vyper compilation
in both local ARM64/Docker topologies. Public search returned HTTP 403 on
2026-10-25; public coverage was not established.

P30-T97's application-locked dual-runtime acceptance passed native Linux
AMD64/ARM64 compiler matrices and both production layouts in
[run 38539515561 attempt 2](https://github.com/islishude/etherview/actions/runs/38539515561/attempts/2)
and [attempt 3](https://github.com/islishude/etherview/actions/runs/38539515561/attempts/3).
The records cover 25 versions / 352 inputs per architecture and bind reused
artifacts where applicable. See the [Vyper distribution guide](../../compiler/vyper/README.md)
for current version and release requirements. The runs cover only the tested versions.

### Production acceptance boundaries

P30-T33/P30-T34/P30-T35/P30-T36/P30-T37 passed component/startup/readiness,
HTTP/SSE cancellation, bounded shutdown, pgx locks/transactions, telemetry,
Compose/Helm, accelerator outage/fallback and role-scoped credentials checks.
Schema/runtime and native architecture acceptance also covered UserOperations,
holders, private tools, Genesis and Amsterdam projections. Local Kubo tests
proved two canonical metadata versions and restart persistence. These checks
do not prove public IPFS availability or P70-T04 reference capacity.

P30-T138 passed Caddy TLS/origins/streaming, local RustFS, full schema/runtime,
metadata and real Geth/Lighthouse consensus gates. Private PoS acceptance
verified blob/KZG readback, finality advancement, API read-only denial,
network/object retention and all/split outage/restart recovery. Local results
prove neither public retention nor production database/archive backup/restore.
Storage-side writer IAM remains deferred under Current Blockers.

P30-T144 passed reproducible genesis, Rundler safe validation, standard RPC,
submission/rejection/restart, ENS and billing in real PoS split/all Preview.
[CI run 40681596433](https://github.com/islishude/etherview/actions/runs/40681596433)
passed all 31 jobs at `562b42fcd0cbf2e1446bb000e48254403ff080e1`, including
native AMD64/ARM64 acceptance. Local genesis verification on 2026-10-28 published
all 24 code-bearing allocations through the ordinary verifier, reused them after
restart and fabricated no creation evidence. Neither result clears writer IAM.

P30-T152 passed 24 tool regressions and isolated production runs: each layout
published 17 initial scenarios and completed 38 lifecycle actions. Bilingual
desktop/mobile checks covered manual refresh and initial/final state. See
[tool acceptance](../../preview/docs/tools.md#acceptance) for environment and
limits. Wallet-provider actions, live payments and final human visual review
remain separate manual evidence.

### Current-chain ENS acceptance

P30-T150 passed shared enrich configuration/component parity, secret scoping,
real-contract discovery/migration/reorg/restart/outage, PostgreSQL race,
`make check`, schema/runtime, Preview contracts and 155 browser tests locally.
P30-T151's [report](../reviews/ens-current-chain-acceptance.md) pins image,
manifest and Mainnet block 26299443: 766 independently matched stored logs and
seven imported v1/v2/CCIP/primary samples passed publication, database-only reads,
restart and independent reconciliation. Event-discovered live samples are zero.
Full directory coverage and P70 release security/capacity/soak remain separate.
