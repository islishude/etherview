# Native Balance Index V2

The [indexing pipeline](indexing.md#native-balance-publication) uses
`native_balance@2` on a fresh database. The [implementation plan](../../PLAN.md#current-work)
tracks acceptance separately from the runtime contract.

Given an authenticated complete Genesis allocation and uninterrupted canonical
coverage from block 1 through H, PostgreSQL must answer the end-of-block ETH
balance of **any address at H**, including addresses never seen. Historical
construction may need archive RPC. Historical queries must work after all
execution RPC endpoints are disconnected.

- [Roles and inputs](#roles-and-inputs)
- [Sources and calculation](#sources-and-calculation)
- [PostgreSQL schema](#postgresql-schema)
- [Publication state machine](#publication-state-machine)
- [Historical query contract](#historical-query-contract)
- [Coverage and recovery](#coverage-and-recovery)

## Roles and inputs

**D1, D2, D17.** Enrich always schedules `native_balance@2` for ordinary
canonical blocks. Block zero belongs to the Genesis importer. Independent
`features.trace` and `features.state_diff` select which jobs the outbox
dispatches, which inputs Sync claims and which processors the existing trace
role registers. The new boolean defaults to false and maps to
`ETHERVIEW_FEATURE_STATE_DIFF`. Set it explicitly for full history. BAL
availability never suppresses enabled State Diff work. There is no balance
feature flag, source selector, retention timer, new role or extra pool.

| Trace | State Diff | Sync acquisitions for these features | Trace worker pool |
| ----- | ---------- | ------------------------------------ | ----------------- |
| Off   | Off        | None                                 | Idle role         |
| On    | Off        | Call tree                            | `trace@4`         |
| Off   | On         | Diff and necessary full prestate     | `state_diff@3`    |
| On    | On         | Both input sets                      | Both processors   |

[Input scheduling](indexing.md#durable-chain-inputs) runs in Sync even while the dispatcher and
processors are stopped. Sync can retain a verified BAL projection and the
enabled execution responses before the first computation lease. Publication
still requires a current lease, attachment, bundle revision and any selected
State Diff dependency. A missing BAL commitment creates no BAL request.

Sync alone owns RPC, including BAL and exact state acquisition. Reuse
`PurposeTrace`. Report Trace, State Diff and historical state independently.
A Parity trace module, a working call tracer or a generic debug method probe
cannot prove support for `prestateTracer` in diff mode at a historical hash.
Track configuration, endpoint capability and the actual per-block outcome
separately. A disabled feature stops new work and preserves valid historical
publications. Both layouts use identical persistence, enabled claim filters,
manifest, NATS wake subscriptions, polling fallback, readiness and shutdown.

State Diff completion and withdrawal reach Native Balance, Trace, Proxy and
ABI directly. Trace is replayed for execution identity changes. Withdrawing
a State Diff with no execution identities preserves the existing call tree,
including when Trace is disabled. Trace still supplies its own
evidence to Proxy and ABI. Deduplicate repeated paths by origin job, generation
and event. With Trace off, State Diff must still update code, proxy slot and
execution identity consumers. Proxy history still needs both required sources
for complete coverage. Preserve the [State Diff validation rules](contract-intelligence.md)
and same-endpoint supplementary prestate.

## Sources and calculation

**D3, D5, D9, D12, D13, D20.** Authenticate the stored Core block against
chain identity, height and hash. Resolve one complete candidate set per block.
Its keys are changed addresses and its values are absolute uint256 Wei balances
at block end. Keep the address even if two transactions cancel each other.
A change that reverses inside one transaction is invisible at this boundary,
as specified by [EIP-7928](https://eips.ethereum.org/EIPS/eip-7928).
Exclude reads, code/nonce/storage-only changes and zero-to-zero transitions.
Keep genuine changes to zero. Transaction detail stays in State Diff.

Only the full BAL can be checked against the header commitment. State Diff
and exact balances rely on the configured execution endpoint for correctness.
Identity and completeness checks cannot authenticate their contents against
the BAL hash. Compare sources in acceptance and on explicit refresh. Do not
automatically re-fetch BAL for every successful fallback when access returns.

```mermaid
flowchart TD
    C[Canonical Core block above zero] --> H{BAL commitment present?}
    H -->|Yes| B[Sync fetches and authenticates BAL]
    H -->|No| T{Any transactions?}
    B -->|Valid| P[Last post-balance per changed address]
    B -->|Unavailable| T
    B -->|Invalid| F[Reject input and report failure]
    T -->|Yes| D[Exact published State Diff]
    T -->|No| S[Protocol changes only]
    D --> W[Apply protocol changes and exact reads]
    S --> W
    P --> A[Publish complete block atomically]
    W --> A
```

1. **`bal`.** Only a header containing `BlockAccessListHash` enables BAL
   acquisition. Try `eth_getBlockAccessListRaw` by hash, then JSON
   `eth_getBlockAccessList` only for method-not-found. Try healthy alternatives
   for missing bodies or transport failures at the same hash. Bound retries.
   Pruning, unsupported methods and exhausted transport retries allow fallback.
   Invalid JSON-RPC envelopes, mismatched response IDs, over-budget bodies,
   invalid encoding, protocol violations and commitment mismatch fail explicitly.
   Verify the entire list before projection. Use each nonempty balance list's
   last post-balance, including post-execution changes. Never add rewards or
   withdrawals again. A valid empty BAL proves an empty set.
2. **`state_diff`.** Without a usable BAL, a nonempty transaction list requires
   the current complete `state_diff@3` publication for that exact block.
   Read publication identity and `transaction_state_changes` in one snapshot.
   Require all Core inclusions in order with matching hashes, successful results,
   complete normalization and no truncation or budget overrun. Rely on the
   upstream validation and published transaction count, since unchanged
   transactions can have no balance rows. Select canonical `field_kind='balance'`
   rows by address and descending transaction index. Keep the final value for
   every address with a real change. An omitted post field on an existing
   account is unchanged. Only a post-only account starts at zero.
   Reject an existing account with no pre-balance if the post reports a
   balance or the post account is missing. Keep a missing post account
   distinct from a zero post-balance. Geth can omit an account
   after a reverted SELFDESTRUCT, even if its caller caught the revert and
   the receipt reports success. Use the next transaction pre-balance for
   that address or require its exact final balance at this hash. Include
   the address if that proves a change, an earlier transaction changed
   it or another protocol effect requires it. Otherwise keep the exact
   observation without indexed membership. Reject out-of-range evidence. Compare the query plan before
   adding a partial index. Do not request the trace again.
3. **`protocol_only`.** A transaction-free block without usable BAL needs no
   trace. Complete the same protocol processing as the State Diff path. An
   empty set is valid only when all applicable protocol rules are known.

Consume a retained valid State Diff even if new acquisition is disabled. If
the enabled producer is queued or leased, release the balance lease without
charging the failure budget. Retain this generation's BAL outcome. Wake on
completion with bounded polling fallback. Missing unscheduled inputs with no
producer, disabled acquisition with no evidence and terminal unavailability
must not wait forever. Report dependency failure separately from unavailability.
A later successful publication wakes affected missing balances. When
projection rejects a discontinuity, a withdrawal overflows or a required
exact balance is unavailable, record the State Diff generation that
triggered the failure. Check both at failure commit
and at upstream publication. Only a different effective generation can
wake this failure, including when the correction commits first.
A State Diff reindex gets new primary and supplemental inputs for the new
generation. Sync checks the ordered transaction identities and errors before
retaining the response. Validate the HTTP JSON-RPC envelope before
classifying method support. Require exactly one result or well-formed
error. Reject duplicate members and unexpected fields in the envelope,
error, BAL and typed transaction evidence, including case aliases.
Enrich also rejects ambiguous account evidence. A repair can switch
providers and must obtain fresh inputs after rejection. An effective
BAL publication has no ongoing dependency on State Diff.

### Protocol changes and exact reads

Each block must stand alone even during reverse backfill. Never consult parent
balance observations, wait for a predecessor or propagate calculated balances
from one block into another. Query-time carry-forward is separate.

| Input                                                  | Rule for non-BAL candidates                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| ------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [Withdrawals](https://eips.ethereum.org/EIPS/eip-4895) | Validate Core withdrawal identity and root. Group by address and sum Gwei × 1,000,000,000 with checked Wei arithmetic. Add once to the last transaction post-balance. Without that value, obtain the exact block-end balance. It must cover the aggregate credit for this address.                                                                                                                                                                                                             |
| PoW issuance                                           | Require an exact Mainnet or Sepolia chain ID and Genesis hash before applying Ethash issuance. Deduplicate the block beneficiary and all validated uncle beneficiaries. Obtain final balances at this hash, including fees and rewards. Replace intermediate transaction values for these addresses.                                                                                                                                                                                           |
| Post-Merge fees                                        | Use actual transaction changes. No PoW reward supplement after the [transition](https://eips.ethereum.org/EIPS/eip-3675).                                                                                                                                                                                                                                                                                                                                                                      |
| Special transitions                                    | Bind rules to chain ID, Genesis hash and activation. Include the [Mainnet DAO transition](https://eips.ethereum.org/EIPS/eip-779) at 1,920,000, including affected accounts and refund contract before transactions. The hash-bound `dao_fork_balances.json` witness records the 116 pre-fork account balances and identifies 64 funded addresses. Check the refund amount and preserve later transaction changes. Unsupported system transfers, rewards or incomplete membership leave a gap. |

Transaction traces exclude system calls. Identify Mainnet, Sepolia and
Hoodi by both chain ID and Genesis hash. For other PoS chains with Ethereum
fork semantics, verify the active system contracts before accepting fallback,
even on an empty block. Use the header to select the Cancun beacon roots
contract, Prague history storage and withdrawal and consolidation queues,
and Amsterdam builder deposit and exit queues. Require standard bytecode
or no code at each address. The post-Cancun rules preserve pre-existing
contract code across SELFDESTRUCT. Up to six same-hash `eth_getCode` calls
use the same pinned group as balance reads. Unknown code or unavailable
evidence leaves a gap. This check does not support arbitrary private fork
rules. An authenticated BAL needs no such probes.

Reuse independent exact evidence at the **same hash** when available. A final
RPC value already includes all protocol effects. Never add another credit.
Check agreement where a final value can also be computed. Reject overflow,
missing required recipients or partial input. Do not infer changes from logs.

`chaininput.Session` and Sync's `StateInputCollector` support `balance`
requests in `state_input_groups` and `stage_state_inputs`. Deduplicate and bound
the address set to 256 distinct recipients across withdrawals, issuance and
ambiguous deletions. Count the union of submitted and newly required reads
for the entire balance generation, including after source replacement.
On overflow, drain existing requests without issuing more and leave a gap.
Use one endpoint per group, `eth_getBalance` with
`{blockHash, requireCanonical: true}` and an exact unsigned value (zero and
missing are distinct). No height or latest fallback. Enrich submits missing
inputs, releases its lease and holds no snapshot during RPC. Retain successful
independent observations as `rpc_exact`. For a possible deletion with no
other evidence of change, keep the original pre-balance in the temporary
request. If a replacement Diff or BAL omits the account, an equal exact
answer proves it unchanged. A different amount disputes the omission.
The history API cannot enqueue work.
Resume every submitted exact request for the current generation, including
when an independent query populated an observation, a replacement State
Diff includes the address or a same-hash refresh obtains BAL. Compare the
independent and computed amounts under the publication lock. A missing
answer prevents publication of the set. A confirmed contradiction in a
different answer still requires quarantine. Group creation requires an
unexpired matching lease. Replay retires a queued generation's group and its
requests together and excludes the live lease until handoff.

A balance generation retains every terminal answer until cleanup, including
when other inputs outlive the ordinary failure TTL. A non-null
`stage_state_inputs.balance_diff_generation` records the State Diff generation
at first submission, or zero if no Diff was used. Other consumers retain their
normal expiry behavior. Drain submitted balance requests even if a replacement
source fails. Compare every known final amount, excluding intermediate values
still awaiting exact reads. Incomplete sets cannot establish membership or
coverage. Commit successful, undisputed `rpc_exact` observations with
the failed attempt under the same lease, even when another answer is
missing or disputed. These observations can answer address-specific queries.
They grant no membership and leave any prior membership intact. Apply this
rule even when an explicit repair cannot resolve another address. Discard
new exact answers below their aggregate withdrawal credit, including when
draining requests after source replacement. Quarantine a cached proof below
that floor so it cannot serve as an independent baseline. A failed
refresh preserves a valid publication unless independent evidence contradicts it.

## PostgreSQL schema

**D4, D6.3, D11, D17, D19, D24.** Use the fresh database baseline. Recreate
development databases and deploy matching binaries together. No upgrade
adapter, startup backfill or V1 readiness path. Retire `native_balance_blocks`
and `native_balance_changes` with their partitions, indexes, triggers, SQL,
journal entries, reorg/cleanup writes, partition registry and raw replay path.
Keep the header commitment in Core.

### Balance observations

One row per chain, block and address in `native_balance_observations`.
The observation and publication tables use range partitions on `block_number`, a
default and initial range, and the standard partition lifecycle. Both have
a composite FK to `blocks(chain_id, number, hash)`. All fields below are
required unless marked nullable.

| Field                      | PostgreSQL type   | Constraint or meaning                                        |
| -------------------------- | ----------------- | ------------------------------------------------------------ |
| `chain_id`, `block_number` | `numeric(78,0)`   | Bound chain and nonnegative height                           |
| `block_hash`, `address`    | `bytea`           | Exactly 32 and 20 bytes respectively                         |
| `balance`                  | `numeric(78,0)`   | Integer Wei with `0 <= balance < 2^256`                      |
| `indexed_generation`       | `bigint` nullable | Positive membership in this block's balance job generation   |
| `rpc_exact`                | `boolean`         | Defaults to false, independent exact evidence                |
| `acquisition_endpoint`     | `text` nullable   | Controlled endpoint identifier established with RPC evidence |

Primary key `(chain_id, block_number, block_hash, address)`. The index on
`(chain_id, address, block_number DESC)` covers all branches. Match the
chain, height and hash against `canonical_blocks` before selecting the
latest eligible observation. Detaching a block withdraws its publication
without changing any address row. If the same hash returns, an undisputed
exact RPC observation is usable again. Indexed membership still requires
a matching effective publication.

Require `indexed_generation IS NOT NULL OR rpc_exact`. A query-only
baseline has NULL membership. A row may carry both proofs. Only matching effective
membership contributes to a block's changed-address set. Never count RPC-only
rows, even when their block has a publication.

Keep identity and value immutable. Permit fenced membership changes
and acquisition of matching RPC evidence. Ordinary writes
cannot clear independent proof, rewrite its provenance or overwrite a
disagreement. Withdrawn generations cannot authorize reads. Preserve orphan
facts. When retiring membership keep any independent proof. The balance
job identity is stable for the exact chain/block/stage/version. Check it via
the effective reference before matching generation numbers.

### Effective publication

`native_balance_publications` has primary key `(chain_id, block_number, block_hash)`
with the same block column constraints. It selects at most one serving generation.

| Additional fields                            | Type and constraints                                                                                                 |
| -------------------------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| `job_id`, `published_generation`             | Required positive `bigint` pair referencing `durable_stage_publications(job_id, job_generation)`                     |
| `source`                                     | Required `text` in `bal`, `state_diff`, `protocol_only`                                                              |
| `state_diff_job_id`, `state_diff_generation` | Nullable positive `bigint` pair with the same ledger FK. Both required exactly for `state_diff`, both NULL otherwise |
| `address_count`                              | Nonnegative `integer`, exact size of the published change set                                                        |
| `published_at`                               | `timestamptz` defaulting to `clock_timestamp()`                                                                      |

The append-only ledger proves successful publication history. FKs alone cannot
prove current validity. Check the exact chain, number, hash, job, stage, version,
generation, successful indexed outcome, source, matching journal, completed
Core attachment and canonical mapping. Check the referenced State Diff against
its **current** publication through `effective_balance_state_diffs`, shared
by the serving view, final dependency check and recovery wake-up. Keep latest attempt status in `durable_jobs`
and `block_stage_results`. Do not duplicate it on the pointer.

### Temporary input and control records

**D18.** Keep `bal_acquisitions` keyed by exact chain, height and hash with
positive request generation, endpoint identifier, attempts, lease deadline,
`claim_token uuid` and `code`. PostgreSQL generates a new UUID on every
claim. Core can delete and recreate a handoff with the same generation
and attempt, so a finisher must also match this token.
Only `ready` has non-NULL `observations bytea`. Each record is
20 raw address bytes followed by 32 unsigned big-endian Wei bytes. Require
strictly increasing addresses, length divisible by 52 and bounded address
count and total bytes under the existing protocol and input budgets. Reject
duplicates, disorder, truncation and oversize before use. Empty bytes mean a
validated empty result. NULL means no projection.

Sync authenticates the raw BAL in memory and discards it. Persist only the
projection. Enrich trusts the Sync validation and fenced handoff. The
projection cannot reproduce the commitment. `pending` can become `ready`,
`unavailable` or `invalid` only for the matching unexpired claim, attempt
and request generation. A stale response cannot replace newer work. Retain
results across restarts until consumed. Delete the exact generation in its
terminal transaction, including successful publication. Bound cleanup of
abandoned records and exclude live consumers. Reindex reacquires inputs.

`sync_capabilities` records independent `state_diff` availability and
`repair_requests` has `only_missing boolean NOT NULL DEFAULT false` restricted
to native balance reindex. Keep durable conflict evidence as specified below.

The generation and dependency columns on the serving reference are authoritative
for membership. The audit result records `outcome=indexed`, `source`,
`addresses` and the source generation pair when applicable. For example, a
balance publication at generation 5 can depend on State Diff generation 3.
Only withdrawal of that exact source identity invalidates this dependency.

## Publication state machine

**D6, D6.3, D12, D21, D22.** Keep one durable job per immutable block and
stage version. The job advances from queued to leased, then retries, succeeds,
fails or yields to a newer generation. `unavailable` is a stage result on a
failed job. Execution and visibility advance independently. The balance branch
of `published_block_stage_results` resolves the serving reference once per
block. It must never expose the latest failed attempt alongside a retained
success. All other stages retain the [normal publication rules](publication.md).

| Event                                                                       | Latest attempt                                                     | Serving result after commit                                     |
| --------------------------------------------------------------------------- | ------------------------------------------------------------------ | --------------------------------------------------------------- |
| Initial success, including a proven empty set                               | `complete/indexed`                                                 | Install new generation                                          |
| Initial failure or absent capability                                        | `failed` or `unavailable`                                          | Missing, no coverage                                            |
| Refresh G6 starts with G5 active                                            | Queued, leased or waiting                                          | G5 stays visible                                                |
| Timeout, unavailable input, invalid new BAL or repeated acquisition failure | Record classified outcome, never silently downgrade an invalid BAL | Keep G5 while its own proof remains sound                       |
| Consistent replacement, including State Diff to BAL                         | `complete/indexed`                                                 | G6 atomically replaces G5 and its dependencies                  |
| G5 BAL, G6 consistent State Diff                                            | `complete/verified_existing`                                       | Keep G5, its journal, address membership and coverage           |
| Changed set differs or trusted final balances disagree                      | `failed/integrity_conflict`                                        | Quarantine the disputed evidence and withdraw affected coverage |
| Referenced State Diff withdrawn                                             | Invalidate and arrange rebuild                                     | Immediately remove only dependent publications                  |
| Detach, superseding attachment, missing proof or incompatible rules         | Invalidate                                                         | No old coverage, even on same-hash reattach until republished   |
| Old, expired or superseded worker finishes                                  | Reject or record supersession                                      | No candidate output becomes visible                             |
| Explicit repair proves consistency                                          | Fresh fenced success                                               | Clear applicable quarantine and republish together              |

### Transaction boundaries

1. Prepare the entire bounded candidate outside the publishing transaction.
   Capture exact source generations. Close all snapshots before external work.
   No partial publication if any required address is unknown.
2. Begin the existing publication protocol. Acquire required State Diff
   publication lock before the balance job lock, then canonical identity,
   then observation rows in address order. Locate peer jobs by their unique
   chain, kind and idempotency key. Use the locked balance job ID for wake-up
   and failure checks. Recheck after locking. If a
   newly discovered dependency would invert the order, restart preparation.
   The first State Diff publisher takes the balance peer lock before any
   canonical lock, including when the balance worker began before the Diff
   job existed. Replay uses a non-key-changing job row lock so that a late
   writer can still record a conflict referencing that identity.
   Upstream invalidation takes the balance lock before deleting the
   dependent pointer. This prevents a cycle through an explicit repair
   waiting on a late writer's canonical lock. Preserve independent heartbeats.
3. Under the lease and output savepoint recheck requested, claimed and leased
   generations, token, expiry, Core attach generation, canonical hash, current
   serving identity and upstream validity. Compare **both directions** of the
   changed-address set and every value against any valid same-rules publication.
   Compare independent exact values separately. No count-only equivalence.
4. For replacement, write all members with the new generation. Preserve
   independent RPC proofs and exclude stale members. Write the latest result,
   perform the final unexpired lease CAS and append the durable audit record.
   Install the effective pointer only after its referenced proof exists.
   Replace the single effective `native_balance@2` journal, clean up temporary
   input and refresh coverage in the same transaction. No multi-version
   address copies. Readers see the full old or full new set.
5. On supersession roll back candidate writes before consuming pending replay.
   A lost lease cannot publish or quarantine. On ambiguous commit check the
   exact immutable job/generation outcome. Never blindly retry a commit.
   Ordinary refresh failures record their own result without clearing the old
   journal or pointer. Cover retries, expired lease reclaim and exhaustion too.

**Verification without replacement.** For exact agreement with an active BAL
when only State Diff is available, store `outcome=verified_existing`,
`source=state_diff`, `retained_source=bal`, `retained_generation` and address
count on the new result and ledger. Validate the retained complete same-block
BAL proof and matching journal at commit. Only this successful verification
may reference the earlier journal instead of writing one for the new attempt.
It creates no continuing State Diff dependency. Never search backwards for
the last successful generation after an invalidation.

**Quarantine.** Distinguish an unusable new input from disagreement between
complete results. A conflict needs a fenced terminal transaction. Discard
candidate writes, persist the reason and disputed identities, withdraw the
effective reference and coverage, then commit failure. Returning an error
that rolls back the withdrawal would leave disputed data visible. Keep a
durable block-level conflict record keyed by chain, height and hash, with
disputed job/generation identities and the affected RPC addresses where
applicable. Preserve observations for investigation. Suppress disputed
`rpc_exact` baselines in all readers, preserve unrelated exact evidence and
prevent automatic replay from clearing quarantine. An explicit reindex authorizes only its next generation in
`native_balance_conflicts.repair_generation`. It must obtain a new candidate
without using disputed RPC observations. A missing or still contradictory
disputed value leaves the block quarantined. If another repair identifies a new disputed address, add it to the
existing set and consume the repair authorization. The ledger retains the original
failure and, when present, the disputed generation after repair.

A withdrawn, index-only observation can be retired and reconstructed in
the explicitly authorized repair transaction. Record the retired identity
and value for audit. Never change the value in place, retire a current
publication or discard an independent RPC proof. Roll back retirement
with the candidate on any failure. A Core refresh at the same block hash
preserves quarantine and independent evidence. Resuming a maintenance
request cannot authorize another generation for the same job. Key the
maintenance replay by job, kind and request ID. A request coalesced with a
queued or leased job records a receipt with a null `requested_generation`.
That receipt grants no repair authority, including after a restart. Only a
new explicit request can authorize another attempt. An operator reindex
can also retire a withdrawn index-only value when the previous dependency
was invalidated before any conflict was recorded. A pre-only account
proved unchanged by a fresh, agreeing exact answer can be repaired as an
independent observation without adding a member. Simply omitting a disputed
address from a new set cannot resolve it.

During explicit repair, use the conflict's `previous_generation` to read
the withdrawn members from `native_balance_observations`. Account for every
one of them, including when the new source repeats an earlier omission.
An omitted member needs a pre-only balance and a matching exact end balance
to establish that it was unchanged. Membership disagreement alone leaves
independent RPC amounts usable. Only disputes over the amounts themselves
belong in `disputed_addresses`.

`native_balance_retirements` records the job, retired generation, repair
generation, address and prior Wei amount for each correction. Both generations
reference the immutable publication ledger. Only the new FK is deferred until
the repair commits. Retired rows cannot supply observations or coverage.

**Late exact reads.** A conflicting RPC writer holds the canonical mapping
exclusively until withdrawal and quarantine commit. The conflict references
the withdrawn generation, when present. Two independent reads can disagree
before the first publication, so the original job and generation are nullable.
For an indexed-only value the first contradictory exact amount and endpoint
are retained in `native_balance_conflicts.late_exact`, keyed by address.
The next authorized candidate must independently prove that amount before
the index-only value can be retired and the matching RPC proof promoted.
An existing independent proof remains immutable. The original waiter and
subsequent requests report the conflict. Latest balance waiters track
the shared acquisition by its database ID until Sync retires it. An
overlapping cache fill cannot complete that wait. Re-read the whole batch
at the pinned hash and request any new misses after a same-hash withdrawal.
Historical reads never enter this path. Repeated reads do not renew a
repair grant. Never add an unchanged account to the changed set to force a
repair. Missing disputed evidence keeps the block quarantined.

**Coverage.** Keep `browsing_blocks` and `browsing_coverage` on stage
`native_balance` version 2 with empty configuration digest. Recompute from
effective identity, including pointer changes, journal changes, upstream
State Diff validity, jobs, results, Core outbox and canonical switches.
Use the deferred publication refresh order in the committing transaction.
No transient gap on refresh or revision change solely for verification.
If a dependency disappears, withdraw the point immediately. Later independent
block facts survive. Consumers must prove continuity across the gap.

## Historical query contract

**D7, D8.1, D8.2, D10, D11, D15.** The Native API operation is
`GET /api/v1/addresses/{address}/balance` with exactly one of `block_number`
(canonical unsigned decimal uint64, including zero) or `block_hash` (32 bytes).
Require a valid 20-byte address. Reject duplicates and implicit latest.
Use the standard response envelope with this example data object.

```json
{
  "chain_id": "1",
  "address": "0x1234567890123456789012345678901234567890",
  "block_number": "19000000",
  "block_hash": "0x0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "balance": "1250000000000000000"
}
```

Resolve the selector, canonical block, observation, effective publication and
coverage in one read-only repeatable-read snapshot on the PostgreSQL writer.
Return the exact number and hash from that snapshot. Expose no job IDs,
endpoint details or nested errors. The historical reader has no RPC pool,
acquisition submitter or cache writer. A miss cannot generate work. Current
[developer reads](api.md#developer-reads) use the local proof
and Sync acquisition path. The API waits for missing observations at the
selected hash, then checks the whole batch again. A failed developer
batch can report current proof status at that hash without any amounts. The account summary cache stores nonce and code separately from
balance. Every summary resolves the current proof for its exact canonical
hash, including after a cache hit. The historical endpoint accepts a single address.

1. Find the most recent canonical observation B at or before H with matching
   effective index membership or undisputed `rpc_exact` evidence. An independent
   RPC value alone can establish a baseline but cannot establish block coverage.
2. Return it if B equals H or `covered` contains `[B+1,H+1)`. Use numeric range
   arithmetic and a single multirange containment check. Never cross a gap.
3. Without an observation, trust only a complete Genesis import matching the
   bound canonical block zero and verified state root. Use the allocation or
   zero for an absent address. Require `[1,H+1)` for H above zero. Genesis
   itself needs no ordinary block publication.
4. A newer independent observation can restart the proof. With a gap at 101
   and coverage 102–104, A observed at 102 is answerable at 104. B last
   observed at 100 remains unknown. Only complete Genesis and continuous
   coverage guarantee answers for every address.

Serialize block-zero RPC writes and authenticated Genesis import with the
same transaction advisory lock at READ COMMITTED. After acquiring the lock,
reconcile all existing block-zero exact observations on import and only the
incoming addresses on a later write. Check absent allocations against zero.
Keep both proofs and quarantine disagreements in either order. Repeating a
stored amount cannot clear a dispute. Exclude both disputed sources at height
zero, including fallback to implicit zero. Affected requests return
`balance_integrity_conflict` until a later independent baseline applies.
Other addresses retain valid proofs. Any such conflict clears
`genesis_complete`, `indexed_through` and `coverage_complete`. Ordinary gap
counts still cover only heights one through the tip.

| Condition                                           | HTTP | Public code and controlled details                          |
| --------------------------------------------------- | ---- | ----------------------------------------------------------- |
| Known balance including zero                        | 200  | Decimal Wei string                                          |
| Missing, ambiguous or malformed selector or address | 422  | `invalid_query`                                             |
| Unknown or orphan block                             | 404  | `not_found`                                                 |
| Required input still pending                        | 503  | `not_ready`                                                 |
| No trusted baseline                                 | 503  | `capability_unavailable` with `balance_baseline_missing`    |
| Required coverage gap                               | 503  | `capability_unavailable` with `balance_coverage_incomplete` |
| Disputed proof prevents an answer                   | 503  | `capability_unavailable` with `balance_integrity_conflict`  |

Use `details.code` for the last three cases. A proven answer wins over an
unrelated pending job. An applicable conflict takes precedence over a generic
gap. For the first missing ordinary block, only a queued or leased
`native_balance@2` job for its canonical hash indicates pending work. A
disabled State Diff worker may have old jobs, and an abandoned BAL
acquisition does not promise a publication. Do not guess zero or serve
the last known stale amount.

## Coverage and recovery

**D14, D16, D23.** Expose `native_balance` in status independently of Core
readiness, Trace and archive RPC availability. At a single canonical snapshot
derive the following from Genesis and the existing coverage multirange.

| Field                     | Meaning                                                                                                             |
| ------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| `genesis_complete`        | Complete authenticated canonical allocation                                                                         |
| `indexed_through`         | Highest uninterrupted height starting at Genesis, null without Genesis, "0" if only Genesis is continuous           |
| `highest_indexed_block`   | Highest complete ordinary block, null if none                                                                       |
| `coverage_complete`       | Genesis complete and no ordinary gaps through local canonical tip                                                   |
| `first_gap`, `gap_ranges` | First missing height or null, and count of disjoint missing ranges in [1, tip], even for deployments starting later |

Encode public heights and counts as decimal strings. Expose latest requested
generation, serving generation, refresh outcome and stable error separately
to operators. Never derive coverage from the latest attempt or highest block.

| Metric                                               | Type and collection boundary                                                       |
| ---------------------------------------------------- | ---------------------------------------------------------------------------------- |
| `etherview_native_balance_indexed_through`           | Gauge of continuous height at status collection, absent without a Genesis baseline |
| `etherview_native_balance_coverage_gaps`             | Gauge of missing range count from the same snapshot                                |
| `etherview_native_balance_publications_total`        | Counter per committed installation by `source`                                     |
| `etherview_native_balance_refresh_total`             | Counter per terminal refresh by `result`, including verification                   |
| `etherview_native_balance_integrity_conflicts_total` | Counter per committed conflict                                                     |
| `etherview_native_balance_history_queries_total`     | Counter per historical request by `result`                                         |

Collect publication events at Enrich and query outcomes at API. Sync adds
one integrity conflict per committed exact batch with new disputes. A repeated
dispute, rollback or deferred acquisition adds no event. Late conflicts do
not count as refreshes. Use bounded
source and result enums only. Never label by address, block, RPC URL or raw
error. Coalesced waits and retries do not count as additional publications.

Wake on newly available evidence or reattachment. Use bounded retries and
explicit range maintenance for persistent gaps. Ordinary balance reindex
refreshes valid blocks. `--only-missing` selects canonical blocks lacking a
valid effective publication, rechecking under ownership. Deduplicate busy
jobs, preserve quarantine and never implicitly reindex terminal State Diff
jobs or start an unbounded scanner. Maintenance completion reports scheduling.
Use actual effective coverage for acceptance. The [operations guide](../operations/chain-data.md#amsterdam-protocol-data)
describes missing-only scheduling and explicit dependency repair.
