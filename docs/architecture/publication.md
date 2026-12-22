# Durable jobs and publication

[Architecture overview](overview.md).

This topic owns durable jobs, stage visibility and event publication.
See [operator procedures](../operations/observability.md) and
[acceptance requirements](../testing/runtime.md) for execution and validation.

- [Lease-fenced stage publication](#lease-fenced-stage-publication)
- [Runtime events and cache invalidation](#runtime-events-and-cache-invalidation)
- [DeFi observations](#defi-observations)
- [Statistics and UserOperations](#statistics-and-useroperations)

## Lease-fenced stage publication

PostgreSQL records both the selected attachment and the sealed bundle
revision when an enrichment job receives a lease. Renewal preserves both.
Publication locks the position and checks both identities. Detachment ends
the attachment. A same-hash Core repair changes the revision while preserving
the attachment. Either change disqualifies work claimed before it.
The stage view requires the claim to match the current slot. For a detached
hash only, it accepts the most recently closed lifetime so explicit orphan
queries can still read the previous publication. Canonical reads also check
the selected position. After A → B → A, the new slot takes precedence over
all closed lifetimes, even after the outbox drains. Replay takes a new claim.

The browsing coverage for Core, Trace, State Diff and indexed Native Balance
is independent for each chain, rule version and configuration. Only the
effective publication adds a block to a stage's interval set. Empty complete
results count. Acquisition alone leaves the interval open. The transaction
that withdraws a journal, changes a selected block or supersedes a publication
also recomputes the affected coverage. Proofs check only the requested range.

An address's first funding needs Core and Trace from Genesis through the
exact account observation. Both native reads and `fundedby` use this proof
before seeking a candidate by recipient, block, transaction and numeric call
path. Eligible transfers have positive value, distinct addresses and
successful execution. They include call roots, nested calls and self-destruct
transfers. Genesis allocation, withdrawals and fee-recipient roles are
independently labelled. Protocol roles cannot displace an eligible transfer.

The [V2 balance publication rules](native-balances.md#publication-state-machine)
separate the serving generation from the latest refresh attempt. Other stages
keep the lease and replay rules below.

- Proxy/code, ABI, token, statistics, normalized-trace, state-difference, and
  UserOperation production processors atomically persist their block-local
  output, exact durable-job
  generation marker, stage result, one versioned `stage@version` journal, and
  successful lease completion in one PostgreSQL transaction.
  Detachment retains the journal and block facts. The journal's
  `set_canonical` operation describes the resulting membership. Core
  updates the journal and withdraws block publications in the same
  transaction that changes the selected positions.

- Readers resolve membership by joining chain, height and block hash to
  `canonical_blocks` in the read snapshot. This applies to execution,
  token, balance, code, proxy, ABI, authorization, UserOperation,
  consensus, request, activity and statistics facts. Child records such
  as UserOperation events inherit the selected inclusion. The switch
  leaves these rows intact. Serving a stage still requires its exact
  lease-published generation. An explicit creation lookup by hash can
  still report an orphan.

- Factory verification preserves the outcome against its original trace.
  A live attempt locks the matching position against removal. If the
  position is already gone, the worker receives `stale` and the recorded
  outcome remains historical. An explicitly stale verification remains
  stale. Returning to a block can expose its outcome only when the trace,
  deployment and publication checks still hold.

- Durable enrichment delivery uses the same lease fence. The successful
  publisher compare-and-set requires the exact unexpired token and requested,
  claimed, leased, and completed generation relationship; stale worker output
  rolls back. A pending replay discards the writer savepoint, consumes the old
  generation, clears its publication, and queues the new one atomically.
  `failed` and `unavailable` outcomes have no journal but change the job
  terminal state and upsert the exact job/generation result in one transaction.
  `Finish` and `Retry` retry a PostgreSQL-aborted deadlock or serialization
  transaction at most five times with cancellable jittered backoff, rechecking
  the original lease/generation each time. Ambiguous commits and lease loss
  are never retried. These transaction retries do not consume job attempts.
  Retry exhaustion and crash-expired exhaustion use the same result contract, and
  `durable_jobs.max_attempts` is the only attempt limit interpreted by workers.
  Replay reuses the immutable idempotency key and records a unique source key
  against monotonic requested, claimed, leased, and completed generations.
  Unowned jobs are reset immediately. An active lease is never stolen: its
  `Finish`/`Retry` transition consumes the pending generation, or the first
  claim after expiry clears the previous exact result, journal, and ABI output
  in the same transaction before it exposes the new-generation lease.

- Proxy interaction coverage refreshes run as deferred constraint triggers at
  commit, after publication and replay have acquired their per-job locks. This
  keeps coverage atomic with its source rows without holding the chain coverage
  lock while a batch replay waits for another publisher's job lock.

- `published_block_stage_results` defines stage readiness. Fixed-stage lookups
  can read its `current_block_stage_results` branch directly when the stage
  excludes native balances. Transaction lists, Diamond selectors, status,
  consensus reads and enrichment queue dependencies use this branch to keep
  native balance joins out of their query plans.
  Queries that can include native balances must use the combined view or
  `effective_native_balances` because the serving generation can differ from
  the latest attempt.
  The current-generation branch excludes direct fixture rows,
  mismatched or superseded generations, active leases,
  result mismatches, and `stale_canonical_skipped` audit rows. A same-hash
  reattach therefore remains explicitly incomplete until its canonical outbox
  generation is dispatched and successfully republished.

- Core canonical outbox rows also carry a generation. A repeated attach of the
  same block hash increments and reopens the existing outbox identity, so a
  hash that was detached, terminally skipped as stale, and reattached receives
  a new enrichment generation. A delayed orphan wake for the now-canonical
  hash is acknowledged as stale rather than retried forever.

- Derived journal payloads contain only controlled relation-level canonicality
  transitions. They do not contain untrusted RPC data and do not claim storage,
  rollback, or replay of opcode/raw traces; trace journaling covers only the
  normalized call tree.

Verification publication acquires the exact block's proxy job publication
advisory lock before locking canonical or runtime evidence. A non-locking
identity lookup is only preparation: submitted and factory-derived verification
still recheck their complete evidence under the original row locks afterward.
Preparation does not lock an existing durable job row, so lease heartbeats remain
independent. A missing job is created in the same transaction; successful
publication records its first replay source without an extra generation.
Existing jobs retain idempotent replay and lease fences. Results, provenance,
selectors and replay requests commit together, and failed evidence validation
rolls back the prepared job as well. This lock order prevents a verifier holding
a code-observation SHARE lock from waiting on its concurrent proxy publisher.

## Runtime events and cache invalidation

- The upstream head, indexed position, readiness, and bounded head/reorg/status
  replay window are PostgreSQL facts. Sync replicas elect one short-lived
  reporter for aggregate status events, so lagging replicas cannot move the
  snapshot backward and backfill-worker count cannot consume the replay
  window. Each API replica tails that ledger independently.

- All event producers acquire the first per-chain advisory lock used by
  deferred proxy, chart and browsing publication before assigning an ID.
  The transaction holds it through commit. Core can emit a reorg before
  those deferred writes without reversing the lock order. A later commit
  on that chain cannot fall behind a visible cursor. Rollbacks and events
  on other chains can leave gaps. The writer reads the high-water mark,
  status, blocks and transactions in one repeatable-read snapshot.

- A durable subscriber is registered provisionally while PostgreSQL replay and
  cache invalidation run outside the fanout mutex. Live events published during
  replay are buffered and merged by ID before the subscription becomes active;
  bounded overflow returns replay unavailable instead of delaying established
  subscribers.

- If an API query cache is configured, its idempotent invalidator runs before a
  tailed event advances the replica cursor or reaches SSE subscribers. A failed
  invalidation retries the same PostgreSQL event. Without a configured cache,
  API responses are `no-store` and every query reads the authoritative source.
  Optional Redis-backed caches fail over by disabling or bypassing the cache;
  Redis loss is not itself an invalidation failure.

## DeFi observations

Discovery runs bind the reviewed manifest, start, target hash and Core
attachment. A lagging deployment follows the furthest active or completed
target for that manifest. Once caught up it can start at the selected tip.
Each batch locks the target after external work, verifies the source lease
and advances observations and progress in one transaction. The last write
releases a still-live claim. A lost lease also rolls back the publication
event. Detaching or repairing a block inside discovery retires the affected
runs, including incremental work based on earlier candidates. Previous
observations remain stored. A same-hash reattachment needs a fresh run.

## Statistics and UserOperations

- `stats@4` derives intervals only from the exact canonical parent. The exact
  configured indexing start has null interval and TPS; every later block
  requires a positive timestamp delta. The earliest selected block waits for
  its parent when history has yet to reach the configured start. Waiting in
  the durable queue consumes no attempts. The configured start and orphan
  cleanup remain claimable. Aggregate TPS divides
  transactions by total known interval rather than averaging block rates.
  A block without blob transactions has null blob base fee and zero blob burn,
  while receipt blob gas without the required header inputs is a permanent
  inconsistency.

- An hourly rollup requires the canonical parent boundary or Genesis,
  continuous positions and a later UTC hour reached by a finalized
  successor. A finalized marker must match Core. The immediate successor
  proves any intervening hours without blocks. Reads expand only the
  requested portion. The wall clock never closes history.
- The sixteen execution metrics share `stats@4` evidence. The two transfer
  counts share `token@2` and count recognized transfers, mints and burns,
  including each ERC-1155 batch element. These sources publish independently.
  Input changes atomically withdraw only their dependent rollups. A late
  publication schedules that hour again. Each hourly row is keyed by chain,
  metric, rule version and UTC start. It records source version, generation,
  block bounds and successor. The worker reads each required source once
  and writes only missing metric versions. An interior gap withholds only
  the affected series. Larger UTC
  intervals and summaries combine integer numerators and denominators.
  TPS uses transactions with a measured parent interval. Blob fees use
  execution evidence independently of the object archive.
- Feature-gated `userop@1` accepts only direct successful calls to an explicit
  version-and-range-bound EntryPoint registry. It strictly decodes and
  canonically re-encodes `handleOps`/`handleAggregatedOps`, correlates every
  operation with its ordered EntryPoint outcome and lifecycle events, and
  publishes operations, events, participants, and configuration-digest-bound
  continuous coverage atomically. The publisher locks the selected position
  and serializes competing inclusions by chain, configuration and
  `userOpHash`. A matching hash on a detached branch does not conflict.
  Detachment removes coverage. Reattachment requires a new publication
  before those operations can be served.
  Malformed or contradictory bundles publish
  nothing; pending Bundler mempools are outside this boundary.

- Enabled ERC-4337 browsing exposes canonical global, detail, transaction, and
  address UserOperation resources plus exact `userOpHash` search. Pagination
  binds both the canonical snapshot and normalized EntryPoint configuration;
  unavailable coverage is never represented as an authoritative empty result.
  Global and participant pages pin the first connected height at or above
  the registry start. Backfilling an earlier active block leaves those pages
  partial until refresh. Revisions include Core repairs and UserOperation
  publication changes inside the frozen interval.
  Transaction pages scope coverage and revisions to their exact inclusion.
  Replay of the bundle withdraws its operations. Earlier gaps and later
  blocks affect broader lists independently.
