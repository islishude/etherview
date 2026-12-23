# Chain ingestion and canonical history

[Architecture overview](overview.md).

This topic owns chain identity, ingestion, coverage and recovery authority.
See [operator procedures](../operations/recovery.md) and
[acceptance requirements](../testing/runtime.md) for execution and validation.

- [Chain identity and genesis](#chain-identity-and-genesis)
- [RPC ingestion and atomic persistence](#rpc-ingestion-and-atomic-persistence)
- [Durable chain inputs](#durable-chain-inputs)
- [Coverage, finality markers and reorgs](#coverage-finality-markers-and-reorgs)
- [Repair and downstream invalidation](#repair-and-downstream-invalidation)
- [Operator Recovery Boundary](#operator-recovery-boundary)
- [Pending transaction snapshots](#pending-transaction-snapshots)

## Chain identity and genesis

- Each deployment serves one configured chain and binds it with chain ID plus
  genesis hash. Every RPC endpoint is verified against both.

- Block-zero RPC ingestion authenticates but cannot enumerate the allocation.
  The sync role can read the authoritative Genesis JSON from one mutually
  exclusive server-only source: an absolute `chain.genesis_file` or a
  `chain.genesis_url`; either requires indexing to start at zero. After bounded
  source validation, go-ethereum `core.Genesis.ToBlock()` is authoritative for
  the allocation root, Genesis header semantics, and block hash. Those values
  must match canonical block zero before balances, nonces, code identity, and
  per-account storage roots are stored atomically. Raw storage slots are
  discarded. Missing input is a typed unavailable capability, not an empty
  allocation.

- Remote Genesis bootstrap is restricted to public HTTPS port 443 with no
  credentials, query, fragment, path traversal, redirect, proxy, or
  private/special-use destination. Only identity-encoded, valid JSON within the
  64 MiB cap is accepted, with a JSON, vendor `+json`, octet-stream, or text
  media type. An optional explicit non-zero lowercase SHA-256 must match the
  exact response bytes.

- Sync replicas hold a per-chain session advisory lock across the remote
  completion check and fetch, while the HTTP request and parsing remain outside
  the atomic import transaction. A completed import is the durable source of
  truth and removes the remote runtime dependency; a configured checksum must
  match its persisted document digest. Failures expose only stable redacted
  unavailable or failed states. This source extension changes neither the
  persistent schema nor the public API.

- Blocks are identified by hash. Canonical height is a mutable mapping and
  orphan facts remain queryable.

- Core readiness means block, transaction, receipt, log, and withdrawal facts
  are durably committed. Enrichment has independent completeness states.

## RPC ingestion and atomic persistence

- Multi-statement canonical and coverage writes use READ COMMITTED while
  holding the chain-scoped transaction advisory lock. Fresh statement
  snapshots after lock waits, targeted row locks, and one atomic transaction
  form the cross-role serialization protocol.

- Execution RPC ingestion is raw-first. The transport bounds and validates the
  JSON-RPC envelope before protocol decoding and preserves each accepted raw
  object independently of its typed projection. Go-ethereum is authoritative
  for matching Ethereum protocol semantics, including transaction types 0
  through 4. Unsupported future transaction types fail permanently and
  atomically before any block write or coverage advance. `blocks.raw` preserves
  the block result's top-level JSON shape. A PoW block stores its full uncle
  headers only in reserved versioned root-level metadata, which
  `DecodeStoredBlock` removes before exposing the raw block. Legacy rows with
  empty uncles decode directly; a legacy row with non-empty uncle hashes but no
  headers fails permanently with `ErrStoredUncleHeadersUnavailable` and
  requires an exact endpoint- and block-identity-bound RPC repair before it can
  become a verified bundle. Typed geth projections are never marshaled over
  stored raw objects or used to discard unknown fields on supported objects.
  Response limits, batch correlation, endpoint pinning, stable error
  classification, redaction, SQL models, and public API models remain explicit
  Etherview adapters.

- Each per-endpoint RPC limiter grants FIFO time slots only to live waiters.
  Canceling a queued request removes it without advancing the next slot, so a
  canceled call cannot delay unrelated later work or poison the provider-rate
  schedule.

- Core persistence takes one root-normalized owned copy of each incoming
  bundle. That single decode both validates caller alignment and isolates the
  stored rows from later source mutation; segment ancestry and row insertion
  consume the owned result without repeating full bundle validation.

- The owned segment is written in foreign-key order through relation-specific
  JSONB record batches. A batch contains at most 512 rows and targets 4 MiB of
  encoded input. A single larger row remains bounded by the input budget.
  Preparation commits the block, transactions, inclusions, receipts, logs,
  withdrawals, bundle seals and ordered range proof without taking the
  chain-selection lock. Only the subsequent selection transaction publishes
  canonical positions, journals, derived visibility and outbox messages.

- Public block, transaction, address-activity and developer reads
  never fan out the complete `blocks.raw` JSONB value. Stored generated columns
  retain the validated miner, gas, base-fee, transaction-count, and withdrawals
  presence/count scalars; relational block identity and timestamp remain the
  query keys. Block responses aggregate normalized withdrawal rows and compare
  normalized transaction/withdrawal counts with the authenticated Raw-derived
  counts. Transaction and receipt validation uses the exact block
  identity plus the narrow base-fee projection. Missing, malformed, or drifting
  projections fail closed rather than silently returning a partial model.

## Durable chain inputs

The sync role owns execution HTTP, WebSocket and Beacon REST connections in
both runtime layouts. Core head ingestion has its own workers. Historical,
interactive and stage acquisitions use separate workers. The chain binding and
exact block hash identify the inputs retained in PostgreSQL.

| Input                               | PostgreSQL ownership                                                                                                                                                                    |
| ----------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Trace, state diff and full prestate | `block_inputs` retains the adapter response and endpoint. Supplementary prestate uses the endpoint that supplied the diff.                                                              |
| Beacon block and execution requests | `block_inputs` retains the network identity, header, root-pinned block and applicable envelope. Enrich verifies and publishes the association. Blob bodies live in the durable archive. |
| BAL projection                      | `bal_acquisitions` holds only the verified end balances until this job generation terminates.                                                                                           |
| Code, storage and contract calls    | `state_input_groups` pins related reads to an endpoint. `stage_state_inputs` retains each result or revert, so a processor can release its lease while an input is missing.             |
| Interactive account and token state | `balance_acquisitions` and `account_inputs` coalesce bounded requests. Waiters release their snapshots and recheck canonicality before returning.                                       |

Core marks each canonical outbox row for input scheduling. Sync reads up to
64 rows from each end of the pending index in one transaction, checks the
current selection and seal, and opens missing requests. It clears that mark
independently of Enrich dispatch. Detaching a block leaves exact observations
available by hash. Reattachment schedules a new check. This path performs
no RPC inside the transaction and never publishes a stage result.

Nonempty blocks request the enabled call tree and State Diff. A BAL commitment
above Genesis requests BAL even on an empty block. Trace and State Diff use
separate polling loops. Each loop and the BAL collector alternate the newest
height and the oldest due request. A worker can also request an absent input
on replay. Supplementary prestate stays on the original endpoint.

Each acquisition uses a fresh claim token. A Core repair at the same hash
retires active execution inputs, saves prior responses in
`execution_input_history` and schedules fresh acquisition. Replacing a
State Diff generation also retires its supplementary prestate. A late reply
cannot match a new request by generation and attempt alone.

Acquisition leases fence writes to the input store. Each processor acquires its
own publication lease and rechecks canonical identity before exposing output.
Cancelling a waiter leaves shared acquisition work intact.

## Coverage, finality markers and reorgs

For each chain, PostgreSQL owns a configured historical start and at most one
public window `[L, H]`. Each height in that interval has one canonical block,
and each child authenticates its parent by hash. Block and receipt coverage
is independent of historical state availability. A fresh database must bind
the chain and set the start before publishing its first window.

| Transition | Required evidence                                                                          | Atomic effect                                                                                 |
| ---------- | ------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------- |
| Start      | Verified block and receipts for the observed head at or above the configured start         | Install the first block with L equal to H                                                     |
| Append     | A connected segment immediately after H                                                    | Advance H, preserve L and publish a head event                                                |
| Prepend    | A live lease and a connected segment ending at L minus one with the exact parent hash of L | Lower L, preserve H and consume the lease on the last segment                                 |
| Replace    | Common ancestor, old selected identities and a verified replacement branch                 | Detach the old suffix, attach the replacement, withdraw affected outputs and record the reorg |
| Shorten    | A selected earlier head above or at the finalized floor within the depth limit             | Detach the suffix and set H to that head                                                      |

The window, selected positions, attachment history and durable changes
commit together. A retried segment cannot move H backwards. The core prefix
checkpoint exists only when L has reached the configured start. The public
status reports L and H directly. `indexed_block` and `highest_covered_block`
both identify H when a window exists. `core_ready` requires a healthy live
observation at H. `backfill_complete` additionally requires a connected path
from the configured start through the observed head. A history failure can
leave recent reads ready. Counts or first occurrences requiring older evidence
keep their own coverage checks.

### Prepared data and selection

`core_bundle_seals` reserves a hash within the preparation transaction.
Validation owns the input and checks the parent path before storage. A
successful seal identifies a complete revision under one rule version.
Concurrent preparations of the same hash compare the stored block and
ordered receipts. A mismatch keeps the original revision, records the first
conflicting payload in `core_bundle_evidence` and rejects the candidate.
An authorized repair archives the old revision, advances the revision of
the selected slot and invalidates obsolete preparation proofs. Its attachment
stays unchanged.

`core_prepared_ranges` identifies the ordered revisions by chain, start and
terminal hash. It records both heights, the first parent, the terminal hash
and the validation version. A restarted owner can reuse an exact segment
after observing its endpoint again. A history endpoint is authenticated
by the parent hash of L. A forward batch pins the attachment of H before
downloading. After a partial flush its successor uses the newly installed
tip. Both fresh and resumed batches recheck revisions and the relevant
attachment under the chain lock. Preparation alone creates no canonical position,
outbox entry or change. Public hash lookups and search require an attachment
record, so only previously selected branches qualify as orphans.

One chain writer owns both live and history work. `chain_writers` records
the owner, monotonically increasing term and expiry on the database clock.
Renewal uses a separate short statement while the two lanes fetch and prepare.
A new term can replace a previous term's history claim. Its own active history
batch stays exclusive and binds the original left attachment. The last
transactional check locks the writer row for the expected owner and term
after deferred work. It reads the database clock after the lock is granted.
Expiry during the wait rolls back the entire view change, including the
history checkpoint, derived coverage, attachment and outbox.
A lost owner cannot reacquire through its scoped repository. Standalone
synchronous mutations take a single-transaction term only on an idle chain.

Every visible selection change has a sequence in `chain_changes`, including
the old and new boundaries, writer term, new tip, marker hashes and any
common ancestor. Sequences may have gaps. A canonical position identifies
its lifetime by height and the sequence that installed it. The corresponding
`canonical_attachments` row closes on detach. Returning to the same hash
opens a new lifetime. Appends, prepends and repeated submissions preserve
unchanged positions. Reorg planning and remote repair pin their target
attachment before doing work and recheck it before publishing.

### Head selection and recovery

WebSocket notifications wake polling. The active writer observes a header,
fetches full bundles by exact hash and uses the same endpoint for the
overlapping header and finality tags. Let N be the upstream height. When N
is well ahead, compare the upstream block at H to the local tip first.
Matching tips permit a bounded append. Divergence triggers fork choice at
the overlap before catching up further. A shorter authoritative head can
truncate or replace the selected suffix. History workers cannot choose a
head. A large forward lag consumes no reorg depth.

Before withdrawing selected blocks, every configured HTTP(S) head endpoint
must agree on the replacement hash at the overlap. For a shorter chain each
must also report that height as its tip. An unavailable or dissenting peer
leaves the selected branch readable and causes a retry with
`head_disagreement`. A single configured head remains authoritative.
History-only endpoints have no vote. Normal appends need no peer checks.

Read parents by hash until the candidate meets the selected branch. When
the common ancestor precedes L, also prove the old path back from L. Only
the common ancestor and the replacement branch enter the new window. The
write rechecks both boundaries and cancels the detached history lease.
A concurrent prepend that changed L invalidates that proof. Old selected
blocks survive by hash as orphans. The old safe marker is cleared if its
block was detached. The verified finalized marker can only advance on the
selected path. A marker outside the window waits for a later observation.

Before selecting even the first prefix, compare each marker with the
original observed head when equal in height or one parent away. Also
check adjacent safe and finalized headers against each other. Truncating
a batch or fetching a replacement overlap must preserve these checks.

A finalized crossing, excessive depth, missing common ancestor at the
configured floor or inconsistent ancestry stops synchronization. The first
fatal worker cancels both lanes. The writer records the reason and time
on `chain_writers` independently of runtime status and event delivery.
The halt prevents acquisition, publication and live readiness across
expiry, restart and failover. The process stays scrapeable with
`etherview_sync_halted{reason}`. Follow [offline recovery](../operations/recovery.md#resume-halted-sync)
to clear the recorded halt. An unavailable parent remains retryable.

### Adjacent history and catch-up

One history owner claims the bounded interval directly below L. Both lanes
download in parallel within a batch and validate from the selected edge.
The left lane walks down by height, then reverses each verified piece for
ascending database insertion. A missing block leaves only the connected
portion visible. The next attempt starts from the persisted boundary.

PostgreSQL checks the owner, range, token and database expiry in the
publication transaction. A partial commit retains the lease. The final
commit deletes it atomically. Loss of ownership rolls back the write. A
crash requires no reconstruction of ranges or scan of the canonical table.
Successful forward batches can run consecutively while H trails N. Each
batch yields the chain lock between commits. See [capacity settings](../operations/capacity.md).

## Repair and downstream invalidation

- The sync role claims operator repair requests and refetches a block through the normal sticky history-RPC path
  and may refresh core rows only when chain, height, hash, and parent still
  match the canonical mapping. The refresh path never invokes normal
  fork-choice `Apply`; it never moves canonicality or checkpoints.

- A core refresh invalidates replayable output directly derived from that
  block. Rebuilding proxy, ABI, token, statistics, trace, state-difference, or
  UserOperation output is an
  explicit, block-hash-scoped reindex operation; active leases are never
  reset. A versioned proxy/ABI cutover is replayed in dependency order,
  `proxy` before `abi`, rather than by an unbounded migration enqueue.

## Operator Recovery Boundary

Repair and reindex intentionally have different authority. `repair --stage
core` can rewrite a known block's core bundle after an RPC refetch, but the
database rechecks canonical identity and finality inside one chain-locked
transaction. Refreshing a finalized height requires an explicit audited
override and still cannot replace its hash or parent. Same-hash Core repair
withdraws the serving balance reference and preserves observations, independent
RPC proofs and existing quarantine. Only an explicit balance reindex can
authorize correction of withdrawn index-only observations.

`reindex --stage requests|consensus|blob|native_balance|proxy|abi|token|stats|trace|state_diff|userop` schedules or
replays immutable block-hash-scoped jobs. Existing queued or leased jobs remain
owned by their current worker; only terminal jobs may be reset. A proxy/ABI
cutover is run in dependency order, `proxy` before `abi`. Repair does not
silently infer the downstream range an operator intends to rebuild.

`reindex --stage holder` requests a [confirmed release](tokens.md#confirmed-holder-releases)
for each active rule. It coalesces requests across the audited input range.
No per-block Holder jobs are created.

## Pending transaction snapshots

- Pending transactions come from validated `txpool_content` responses (pending and
  queued pools) and are published as an immutable, expiring PostgreSQL
  snapshot. A cursor is bound to that snapshot; timeout, method absence, or a
  failed poll is reported as unavailable rather than an empty snapshot.
  Sender/nonce slots must be unique across both pools. Consecutive successful,
  unexpired snapshots from the same endpoint may persist a direct old-hash to
  new-hash replacement observation; endpoint changes, failure gaps, stale
  writes, expiry, and disappearance alone never imply replacement. These
  observations share the configured mempool retention. The writer-backed
  transaction detail lookup gives canonical or orphan inclusion precedence,
  then resolves current pending and retained direct replacement observations
  without a live RPC call.

## Bounded ingestion and publication work

Head polling pins one endpoint for height, lightweight header validation and,
when identity changes, exact-hash bundle retrieval. An unchanged canonical tip
skips bundle and receipt work while safe/finalized markers continue to advance.
On a fresh chain the first checkpoints can arrive after the startup probe.
The writer retries each missing tag on the observed endpoint at most once
per minute. A successful tag read enables normal polling for that endpoint
and tag. Later read failures remain errors. A missing tag never supplies a
height or substitutes for the other marker.
Same-height reorgs and shorter heads still enter canonicalization.

Canonical segment validation locks the mapping and both neighboring boundaries
in one bounded query under the chain lock, then checks parent/hash continuity in
memory. Enrichment claims inspect at most 32 priority-ordered candidates per
attempt, trying publication advisory ownership before nonblocking row ownership.
Busy candidates are skipped, including during exhaustion processing.

Browsing publication triggers compare only publication-relevant fields and merge
transaction-local chain/stage/height work. Canonical inserts and deletes
queue affected slots using statement transition tables. Deferred refresh
groups heights by chain and stage, writes changed per-height revisions as
a set and merges coverage for each affected digest before commit. All deferred projection paths acquire locks in the same order:
proxy interaction coverage, chart source, then browsing stages. This prefix also
applies when an earlier source mutation queues browsing ahead of outbox work.
Heartbeat expiry extensions do not refresh publication; changing
whether the expiry is null still does. Canonical switches cover every stage,
while outbox changes refresh Core and native balance coverage. Revision,
coverage and events remain atomic.

## Native balance publication

`native_balance@2` computes each ordinary canonical block independently.
Sync verifies the full BAL when the header commits to one. Enrich consumes
the last post-balance of each changed address. Pre-BAL blocks and unavailable
bodies use published State Diff and applicable protocol transitions. Invalid
BAL input fails the attempt. A validated empty set still covers a block.

[Calculation and publication](native-balances.md) use a serving generation
that survives ordinary refresh failures. Detaching a block or invalidating
the referenced State Diff removes its coverage. Historical queries require an
exact observation or a baseline with continuous coverage through the target.
Latest reads may additionally acquire exact EIP-1898 state through Sync.
State Diff reindex acquires both prestate modes together for the new
generation as needed, so a repaired provider can replace invalid evidence.
A balance-only reindex reuses any still-valid published State Diff.
See the
[chain-data runbook](../operations/chain-data.md#amsterdam-protocol-data).
