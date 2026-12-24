# P10 — Indexing

Status: `done`

## Outcome

The explorer ingests standard execution-layer history from a configured start
block through the live head, maintains canonical/safe/finalized state, retains
orphan facts, survives restarts, and repairs gaps without depending on optional
enrichment. Traversal, backfill, and persistence use explicit work budgets
and retain raw-first input, exact block identity, and atomic publication.

## References

- [Architecture](../architecture/overview.md)
- [Testing](../testing.md)

## Work Items

| ID      | Status | Depends on       | Deliverable                                                                                                                                                                         | Verification                                                                                                                                       |
| ------- | ------ | ---------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- |
| P10-T01 | done   | P00              | Purpose-aware RPC pool, chain/genesis/capability probes, and cancellation-safe rate reservations                                                                                    | fake-RPC contracts and deterministic cancellation/rate tests                                                                                       |
| P10-T02 | done   | P00              | Hash-keyed core schema, canonical mapping, range partitions, checkpoints                                                                                                            | PostgreSQL integration tests                                                                                                                       |
| P10-T03 | done   | P10-T01, P10-T02 | Sticky-endpoint ingestion, one owned immutable validated bundle, bounded relation-batch persistence, authenticated Genesis import, protocol compatibility, and atomic checkpointing | hostile wire/storage, source-mutation/race, block fixtures/fallback, generated SQL, conflict/reorg/partition, benchmarks, and runtime parity tests |
| P10-T04 | done   | P10-T03          | Parallel backfill with aggregate raw-byte/row budgets, recoverable subsegments under one range lease, live-head priority, polling reconciliation, and coverage status               | restart/gap, cancellation, lease-expiry, partial-progress, race, and PostgreSQL tests                                                              |
| P10-T05 | done   | P10-T03          | Bounded common-ancestor reorg, pre-work depth/finality rejection, finality ancestry, orphan retention, and rollback journal                                                         | counting-source/repository, single/multi/finalized reorg, race, and PostgreSQL tests                                                               |
| P10-T06 | done   | P10-T04, P10-T05 | Repair/reindex tooling, history-pruning detection, audit records                                                                                                                    | CLI integration tests                                                                                                                              |
| P10-T08 | done   | P10-T03          | Sync-owned execution and Beacon acquisition with durable, hash-pinned processor inputs                                                                                              | Split-role isolation, offline replay, fenced retry and all/split Preview                                                                           |

## Acceptance

- [x] Genesis/configured-start to head has no canonical height gaps.
- [x] Transaction and receipt counts/hashes/indexes are validated before commit.
- [x] WebSocket loss, timeout, throttling, stale endpoints, and receipt fallback
      have deterministic recovery.
- [x] Type 0–4 transactions, withdrawals, blob-era fields, EIP-7702, and
      fully authenticated historical PoW fields remain ingestible; transaction
      types unsupported by the selected go-ethereum version fail permanently
      and atomically before persistence or coverage advancement.
- [x] Reorgs roll back derived journals; a finalized-crossing reorg stops and
      alerts instead of silently rewriting history.
- [x] Over-depth or finalized-crossing forks are rejected before further parent
      RPC, canonical-row traversal, or attacker-sized branch allocation.
- [x] Backfill bounds aggregate raw bytes and relational rows; committed
      subsegments remain restart-safe under the same durable range lease.
- [x] Persistence owns one fully decoded and authenticated immutable bundle;
      later source mutation cannot change accepted facts or force repeated decoding.
- [x] Bounded batches cover identities, inclusions, receipts, logs, withdrawals,
      canonical mappings, and outbox rows without changing chain-lock, coverage,
      checkpoint, or publication atomicity.
- [x] Canceled RPC waiters cannot reserve future rate slots or delay later work.

- [x] Authenticated local/remote Genesis import matches both the canonical
      block-zero hash and state root, publishes allocation/predeploy observations
      atomically, and distinguishes unavailable input from a proven empty allocation.
- [x] Reviewed go-ethereum protocol types preserve raw-input, persistence and
      public-contract boundaries. Amsterdam slot/BAL-hash presence, receipt/header
      gas and contract-size compatibility preserve hostile-input bounds;
      no BAL body fetch or Engine API dependency is introduced.

- [x] Only sync receives node configuration. Both layouts publish from persisted
      inputs, and split workers replay a completed trace while sync is stopped.

## Current Blockers

None. P70 retains final release gates.

## Evidence

P10-T01 through P10-T05 share RPC error classification and validate
receipt continuity against the block's first log index. Sealed facts survive
detachment and reattachment. The writer extends one recent interval by
adjacent backfill or bounded forward progress, checks overlapping forks
before advancing and fences publication by lease. PostgreSQL tests covered
A → B → A, lost commit replies, lease expiry and conflicting finality.
Both layouts closed a 32-block gap during four arrivals with 74 inputs
and zero final lag. [History measurements](../reviews/backend-product-audit.md#local-history-and-recovery)
cover a bounded fixture. P70-T04 owns sustained throughput and storage.

P10-T08 passed production all/split parity, including node request counts,
offline trace replay and a bounded cache miss. PostgreSQL regressions cover
lease takeover, endpoint failure, oversized inputs and reorgs during waits.
Real Reth/Lighthouse Preview verified first reads, repair, DeFi, execution
requests, blob archive permissions, restart and finality in both layouts.

P10-T01/P10-T02/P10-T03/P10-T04/P10-T05/P10-T06 passed
RPC/indexer/store/syncer/maintenance unit and race tests and PostgreSQL 18
integration at delivery. Coverage includes atomic hash-keyed ingestion,
gaps/restart, finality/orphans, partitions and real CLI repair/reindex. Hostile
wire and immutable-bundle mutation tests, counting-source traversal, bounded
backfill, lease expiry, canceled rate reservations and batched-write regressions
passed with generation/source and production-parity checks.

Genesis import authenticated block-zero/state roots. Amsterdam header/gas
compatibility passed protocol, PostgreSQL/race and real-Geth Preview checks;
P30-T35 owns shared production evidence. Decode/allocation/core-write benchmarks
are local regression baselines, not P70-T04 reference capacity.
