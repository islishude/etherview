# Etherview backend architecture

Historical backfill and live head tracking use the same block bundles. The canonical chain exposes one contiguous range for browsing. Each domain independently establishes which questions it can answer and whether those answers remain valid after a reorg or correction.

This is the agreed P81 target design for a fresh database. It incorporates the architecture review findings and the first set of holder eligibility rules.
[Product scope](product-scope.md) describes user commitments and cutover requirements. The [architecture guides](../overview.md#domain-designs) describe current behavior.
To resume implementation, check progress in the [handoff guide](handoff.md) and [P81 plan](../../plans/P81-backend.md).

- **Shared constraints** [01 Goals, sources of truth and visibility](#01-goals-sources-of-truth-and-visibility) · [02 Module responsibilities, interfaces and dependencies](#02-module-responsibilities-interfaces-and-dependencies) · [03 Canonical chain, block bundles and execution positions](#03-canonical-chain-block-bundles-and-execution-positions) · [04 Evidence, coverage, domain results and commands](#04-evidence-coverage-domain-results-and-commands)
- **Chain sync** [05 Node evidence, prefetching and bundle preparation](#05-node-evidence-prefetching-and-bundle-preparation) · [06 Cold start and historical backfill](#06-cold-start-and-historical-backfill) · [07 Head tracking, finality and recovery](#07-head-tracking-finality-and-recovery) · [08 Reorgs and catch-up after downtime](#08-reorgs-and-catch-up-after-downtime)
- **Computation and publication** [09 Work discovery, range proofs and publication](#09-work-discovery-range-proofs-and-publication) · [10 Publication transactions and concurrency](#10-publication-transactions-and-concurrency) · [11 Same-hash corrections, rebuilds and old versions](#11-same-hash-corrections-rebuilds-and-old-versions)
- **Domain modules** [12 Transactions, addresses, account abstraction and offline balances](#12-transactions-addresses-account-abstraction-and-offline-balances) · [13 Assets, NFTs and holder publication](#13-assets-nfts-and-holder-publication) · [14 Contract identity, proxies, verification and interaction](#14-contract-identity-proxies-verification-and-interaction) · [15 Ordered state for ENS and DeFi](#15-ordered-state-for-ens-and-defi) · [16 Consensus, chain status and 18 charts](#16-consensus-chain-status-and-18-charts)
- **Interfaces and operations** [17 Native queries, pagination and public updates](#17-native-queries-pagination-and-public-updates) · [18 Identity, notifications, exports, usage and payments](#18-identity-notifications-exports-usage-and-payments) · [19 Physical layout, deployment and disaster recovery](#19-physical-layout-deployment-and-disaster-recovery)
- **Walkthrough and acceptance** [20 Walkthrough from cold start to correction of the same block](#20-walkthrough-from-cold-start-to-correction-of-the-same-block) · [21 Design validation, implementation order and costs to measure](#21-design-validation-implementation-order-and-costs-to-measure) · [22 Architecture mapping for all 138 product decisions](#22-architecture-mapping-for-all-138-product-decisions)

## 01 Goals, sources of truth and visibility

> Etherview supports browsing, historical verification, developer tools and account services for one execution chain. The canonical chain determines how much users can browse. Each domain independently checks the evidence for its conclusions.

**Architecture.** A modular backend stores chain selection decisions and published results in the PostgreSQL primary. Each indexed chain has one chain selection writer with support for takeover. Block downloads, preparation, evidence collection and domain computations run in parallel. All changes to selected positions, visible boundaries and verified finality go through that writer. Durable object storage holds blob bodies, with manifests in the database. A separate payment service holds payment network access and signing privileges.

**Product baseline.** The fresh database design covers all 138 IDs in the second edition. It retains full internal transaction history, offline native balances, asset sets, name history, six DeFi categories, verification, subscriptions, exports and billing. Developer interfaces use native capabilities and the agreed Foundry and Hardhat verification adapters. Section 22 lists the input and publication requirements for each product ID.

### Authority and data flow

```text
Trusted execution and consensus sources
  ├─ Chain selection observations ───────────────────┐
  ├─ Bodies and receipts → Verified bundles → Canonical commit → Contiguous range and orphan history
  └─ State, execution and consensus evidence at a specific hash              │
                      └───────────────────────────────┬──────────────────────┘
                                     Select valid facts by identity
                                       ├─ Position indices and range proofs
                                       ├─ Per-object observations and history
                                       └─ Domain versions consistent across rows
                                                     │
Browsers and tools ────────────→ Query API ←──────────┘
Explicit user actions ─────────→ Verification, watchlists, exports, usage and payments
                                   └─ External effects subject to authorization and confirmation
```

Arrows show data or command flow. Synchronization can succeed independently of downstream processing. Verified evidence can be stored for reuse immediately. Publishing it as current requires checking the branch and domain prerequisites. Core denotes the required base block bundle and selected positions. Trace denotes execution evidence sufficient to reconstruct calls and reverts.

### Four common questions

| Query | Earliest answer | Required checks |
| --- | --- | --- |
| Has the transaction been included? | Once the complete bundle is attached | Current inclusion position and receipt. Show finality separately. |
| Who first funded this address? | The account qualifies and both Core and Trace cover genesis through the target | Earliest qualifying position and the full range checked for earlier funding |
| How many holders does a token have? | A qualifying holder list has been published for a finalized block | Members, count, supply, rules and target from one version |
| Why did I receive this notification? | A confirmed event after subscription activation has complete supporting data | Subscription scope, source event, and deduplication records |

### Five invariants

1. In every committed view, each public height has exactly one selected block and parent links are contiguous. Withdrawn branches retain their original identities.
2. Switching nodes, restarting or processing an ordinary reorg cannot roll back verified finality. No confirmation depth can establish finality when it is unknown.
3. Stale attachment IDs, expired leases and invalidated sources cannot publish current results. Revalidate eligibility before reusing stored bytes.
4. Distinguish missing evidence from a verified zero, an empty set or proof that an event never occurred. Each value applies only to its stated range, conditions and version.
5. Historical replay, reorgs and repairs never create user intent. Payments, notifications and external source publication each retain their own operation records.

### Four questions before persisting state

| Decision | Owner | If requirements are unmet |
| --- | --- | --- |
| Is there enough evidence to start computing? | Collection and the relevant domain | Store verified components first and track gaps with deadlines |
| Can this answer a query on the current branch? | Domain publishers and readers | Preserve the original identity and exclude it from current results |
| Can we claim all, none or first? | The domain defining the assertion | Report verified partial facts and identify missing evidence |
| Can this trigger an external side effect? | An executor with the required permissions | Wait until scope, authorization, confirmation and deduplication requirements are met |

If removing a stage still yields bounded answers and does not lose evidence, recovery capability, or operational identity, it is not maintained independently. Therefore, there is no unified, end-to-end domain completion height, per-block work distribution, second copy of cross-block state preparation, per-page dedicated push streams, or a general-purpose engine responsible for rolling back all domain operations.

## 02 Module responsibilities, interfaces and dependencies

> Ownership depends on who can write a result and who can invalidate it. Write rules apply across deployment modes.

The following names express logical interfaces, for defining boundaries during implementation. No separate process or generic framework should be created per line.

| Module | Interface and inputs | Exclusive write responsibility | Call restrictions |
| --- | --- | --- | --- |
| Network and rules | Network, RulesAt(height,time) | network instance, fork rules, protocol deployment, and audited configuration version | Do not infer activation rules based on chain name |
| Node data collection | ObserveHeads, Acquire(blockHash, needs) | Source capability, evidence from fixed endpoints, and recoverable data collection requirements | Unified access to browse chain execution and Beacon nodes, without determining chain selection |
| Bundle preparation | PrepareBlock, PrepareRange | bodies, transactions, receipts, logs, base point lookups, and verified fragment proofs | Do not update public coverage, do not execute cross-block business state. |
| Canonical chain | Bootstrap, Prepend, Append, ReplaceTail, AdvanceFinality | Current chain selection, attachment history, boundaries, write lease, and canonical chain changes | Only accept complete block bundles. During branch switching, truncate limited current-range proofs according to uniform rules without invoking domain computations. |
| Evidence and archival | ReadEvidence, CommitManifest | Content citation, observation conflicts, and external object verification checklist | Separate raw materials from current usage eligibility |
| Execution and address indices | IndexExecution, PublishChanges | Call frame, internal transfers, creation, balance changes, authorization and execution position | Original frames cannot wait for source code and ABI |
| Contracts and routing | IdentifyDeployment, ResolveRoute | Deploy identity, upgrade sequencing, and code routing at specific positions | Identity extraction without equal source code verification, wallet permissions independently verified |
| Assets and protocols | IndexEvents, ResolveAt, FoldRange, PublishSet | their events, actual ownership, required checkpoints, or set of results | Consume verified inputs without authority to alter the canonical chain |
| Consensus and statistics | BindBeacon, ReadWindow, CloseBucket | Consensus linkage, block-by-block metrics, time bucket closure for each metric | Each metric references only the required facts. Statistics do not affect attachment. |
| Contract verification | ResolveTarget, Submit, ReadResult | tasks, compilation materials, verification assertions, and deployment binding | Tool adaptation and native entry share the same target judgment criterion. External uploads require authorization. |
| Queries and public updates | OpenView, ReadAt, Page | Merge query results with disposable cache and emit a public refresh hint | No historical read build task. Current point lookup requires node handoff to the collection module. |
| Accounts and operations | Authorize, Watch, Export, Reserve, Settle | accounts, subscriptions, intents, usage reservations, ledger, reconciliation | Chain browsing switches do not trigger fund settlements. |
| Independent payment execution | VerifyPayment, SettlePayment, Reconcile | Payment network execution, authorization replay protection, settlement logging | Separate privileges from chain data collection and the application ledger |
| Operations and repair | Inspect, Quarantine, Rebuild, Activate | Audits, scope limitations, and controlled repair requests | Business domains still restore eligibility via their own release entry points. |

### Dependency graph

| Producer | Consumer | Clearing reverse dependencies |
| --- | --- | --- |
| Current bundles and positions | blocks, addresses, raw logs, event candidates, real-time metrics | Without consensus details, Trace, Token, Holder, name, or charts |
| Execution frame and precise state | internal transactions, creation, proxy, errors, verification, historical interpretation | There is an original frame first. Explanation does not require becoming a frame-fetching condition. |
| Asset events and eligibility status | Holding, historical statistics, notifications, protocol-level discovery, Holder | Publishing events does not establish a reconciled holder list. A point lookup does not establish candidate completeness. |
| Confirmed boundary and corresponding domain coverage validation | Eligible historical charts, notifications, exports, Holder | The finality progress module is not responsible for declaring completion for any module. |
| User commands and verifiable results | tasks, downloads, outbound deliveries, fee deductions | External services do not participate in canonical chain operations and replay does not generate user commands. |

### Execution order

Database submission order is used to detect changes, on-chain position order is used to restore state, and user effect scope alongside external settlement identity is used to control side effects. The historically submitted block 799 may lag behind the newly submitted block 1,001. The upgrade from block 799 cannot be applied to blocks after 1,001, and must not be treated as a recently occurred user activity.

### Communication between processes

Across processes, producers submit facts along with necessary validity records. Consumers read the committed state and supplement gaps as needed within applicable scopes. The change scope can be sent as a hint, and missing parts can still be recovered from the data itself. Subscriptions for sending, payment, and remote code releases are claimed via their respective persistent intents. They cannot recover from lost, transient hints.

During in-process execution, pure verification and conversion can be directly invoked, with identical database write privileges and submission mechanisms. Modules share network, identity, position, evidence, interval operations, and work ownership, but do not share a unified lifecycle interface required to be implemented for every domain.

## 03 Canonical chain, block bundles and execution positions

> Identify each fact first, then specify when it qualifies as a current canonical fact.

### Notation and basic types

- `net` identifies a network instance by chain ID and genesis hash. Recovery or database replacement assigns a new `dataset` so old cursors and leases cannot revive across instances. All canonical keys below implicitly include net and dataset. User and payment idempotency keys survive dataset recovery.
- `BlockRef = (height, hash)`. Height is compared as a non-negative integer. The hash and address retain fixed-length raw bytes. Branch facts are logically stored by block hash, and physical partitioning may include height. Amounts, fees, and Token ID use precise integers within defined ranges. Publicly exposed integers exceeding safe value bounds are represented as decimal strings.
- `Anchor = (height, hash, attachment)`. Each attachment at a height has a unique ID, which can be derived from the chain selection commit sequence and height. Normal head advancement leaves existing positions intact. After A → B → A, the second A must have a fresh attachment ID.
- All height ranges are closed intervals. The database can implement them as half-open intervals, with boundary validation during conversion. Time buckets are uniformly represented as UTC half-open intervals. Submission timestamps are for audit purposes only and do not determine on-chain sequence.

### Current view

| Field | Meaning | Can it establish domain progress? |
| --- | --- | --- |
| N | Latest head observed by the source, with source identity and observation time | Only for synchronization and diagnostics |
| L, H | Anchors at either end of the public contiguous range. Both are null in a fresh database. | Establish only base bundle completeness |
| F | Locally connected and verified finality anchor, possibly null | Bounds confirmations but cannot establish domain coverage |
| Safe | Verified safe marker, subject to rechecks against the source and branch | Cannot substitute for F |
| Known trust anchor | Accepted external trust constraint, possibly outside the local window | Governs candidate branch acceptance without bypassing publication requirements |

```text
Disconnected staging area     L ├─ Verified finality ─┤ F ├─ Mutable suffix ─┤ H       N
     Gaps allowed                   ← Backfill                 Head tracking →
```

When F is present, L ≤ F ≤ H. Without F, the local window has no confirmation boundary for strict settlement. N and H may differ in hash at the same height. A fault can temporarily put N below H. Never present prepared blocks that have never been attached as canonical or orphaned.

### Canonical chain and preparation records

| Logical record | Key and main fields | Constraints and writer |
| --- | --- | --- |
| Network | net → chain_id, genesis_hash, rule_set, trusted_sources | Binds the network and rules module. Separates rule revisions from network identity. |
| ChainState | net → dataset, L, H, Safe, F, view_seq, mode | The canonical writer increments view_seq only for visible canonical changes. The mode distinguishes startup, service, review and halt. |
| WriterLease | net → owner, term, expires_at | Only the current unexpired generation may write the canonical chain. Takeover must change the term. |
| HeadObservation | source, observed_at → head, safe, finalized, source verification status | Collection module. Separated from ChainState. Observation does not imply acceptance |
| BlockBundle | hash, bundle_rev → height, parent_hash, header, tx_count, receipt_count, root and verified state | All immutable content must be preserved. All required components must be validated before sealing. Error branches retain identity. |
| PreparedRange | range_id → lo, hi, first_parent, last_hash, ordered block bundle references, rule version, completion evidence | Batch preparation only. The count, boundaries, internal parent links and bundle versions can be rechecked. Preparation does not confer visibility. |
| CanonicalSlot | height → hash, attachment, bundle_rev | At most one current record per network and height. Attachments and revocations are managed by canonical chain transactions. |
| AttachmentHistory | height, attachment → hash, attached_seq, detached_seq | Log the lifecycle of each attachment. The current record does not have an exit sequence ID. |
| ChainChange | view_seq → kind, old-new boundary, common ancestor, scope of change | Written in the canonical transaction to locate changes, support audits and wake workers. Domains do not use it as a task list. |

### Lookups within and across blocks

| Fact | Logical identity | Important reverse lookups |
| --- | --- | --- |
| Transactions and receipts | block_hash, tx_index. Also store tx_hash, execution status, type, and fee | tx_hash → all known inclusion positions combined with CanonicalSlot determine the current result |
| Logging and batch asset sub-items | block_hash, tx_index, log_index, item_index | emit_address, topics, assets, participants, and height ordering. Protocol logs use their original position types |
| Withdrawals and execution requests | block_hash, kind, ordinal, alternate protocol sequence number | Beneficiary address or request identifier. Includes, processing result respectively expressed. |
| Call frames and creations | block_hash, tx_index, call_path, execution_index, parent_frame, code_address, context_address, revert, creation_input | Participating address, created address, actual execution order. Cannot deduplicate solely based on transaction hash. |
| Authorization and UserOperation | block_hash, tx_index, authorization or operation sequence number, along with attachment version and related logs | authority, sender, paymaster, operation hash, retain duplicate inclusion |
| Address positions | address, height, block_hash, tx_index, sub_position, role | Fetch a page at an exact position first, then load the main content. Self-rotate to prevent duplicate inclusion of the same transaction. |

Immutable facts can establish indexes in the preparation zone. User-facing reads must be filtered by selected positions or valid domain references. Only queries specifying orphan blocks permit reading from historical attachment records of previous branches.

## 04 Evidence, coverage, domain results and commands

> Persist only what is needed. A point lookup alone requires no range, checkpoint, full publication job or dedicated message stream.

### Evidence and ranges

| Record | Key and main fields | Purpose and constraints |
| --- | --- | --- |
| Evidence | block_hash, kind, subject, full call context, obs_id → source, content or reference, result type, rules, timestamp | The same precise observation can be reused. Distinguish zero, unknown, truncated, unsupported, and conflicting cases. Contradictory results from different sources cannot override one another. |
| BlobManifest | block_hash, blob_index → versioned_hash, commitment, object_key, byte count, content integrity, state | The database determines eligibility for read access to the body. Archived bodies must first be durable, read-verified, and validated. |
| IndexResult | family, height, attachment, rule_rev, output_rev → material citation, actual output, integrity information | Supports independent block-level indexing with publication. Enables batch writes. Even zero-row writes can generate proofs. |
| Coverage | family, scope, rule_rev, lo → hi | Ordered, non-overlapping, and mergeable within the same scope. Records only provably complete ranges. Details and coverage take effect within the same transaction. |
| Checkpoint | model, scope, rule_rev, position → anchor, state_ref, source eligibility | Used exclusively for relationships requiring prior state, with transaction and execution position precision at the block level. |
| SourceGuard | source, scope → revision, restricted scope, valid state | Can protection rely on current input? Used for corrections that undermine existing conclusions and critical empty set judgments. Ordinary, irrelevant additions do not repeatedly increment global version. |

Scope records are established by input category. Each domain first clarifies "what exactly does this scope prove." For example, Trace proves the integrity of required call frames, BalanceChange proves sufficient continuity of block-end balances, and asset event coverage proves only the events identified within a specified rule set. No one category can infer the others. Scope is defined using bounded categories, entry configurations, or protocols, avoiding full-chain coverage records for every address or token.

### Sets and domain versions

| Record | Key and main fields | Constraints |
| --- | --- | --- |
| Release | product, scope, release_id → target_anchor, input basis, rule_rev, config_rev, summary, completion status | Use only in cases where joint effectiveness is required. Input based on the actual source, scope, and version of adoption. The main body, once completed, cannot be altered in place. |
| ReleaseMember | release_id, sort_key, object_id → detail or verified segment reference | Within the same output, the sort key is uniquely and stably ordered. Member pages and summaries point to the same version. |
| ActiveRelease | product, scope → release_id | At most one current selection per scope. Failure prevents read access. Normal releases compare against target and expected prior version. Explicit rollback is required to revert. |
| ReleaseQualification | release_id, source scope → authenticated basis, valid or revoked | Logically decoupled from version content, enabling revalidation of references without altering original results. Old versions cannot be automatically revived upon arrival of new material. |

Small objects can be read and written in a single table row. Logical fields from the upper table can be merged into the business table. The summary only references necessary source eligibility and does not trigger recursive dependency queries at any level.

### Mapping domain records to these structures

The following are logical fields. Network, dataset, and corresponding block or release identities are omitted from index keys. Only results used to publish current conclusions require added eligibility. Original evidence does not carry long-term valid canonical chain markings.

| Domain record | Subject and locator | Main content and access methods |
| --- | --- | --- |
| AccountObservation, BalanceChange | Addresses, blocks, and evidence sources, ordered by address and height in reverse order | Balance, nonce, code identity, and block-end balance changes. Balance queries return the most recent valid value, then verify the interval. |
| ExecutionDelta, ValueTransfer | Transaction position, execution order, address, and fields or call path | Before and after values within the transaction, incoming and outgoing transfers, actual amounts and revert status. Look up the first qualifying position by recipient. |
| PoolObservation | source, sample timestamp, sender, nonce, transaction hash | Pending or queued, comparable previous observation and expiry timestamp |
| Deployment, RouteChange | addresses, creation positions or genesis identity, changed positions and routing keys | Runtime identity, create evidence, implement or facet, valid segment. New deployments do not inherit old address eligibility. |
| BuildArtifact, VerifiedBinding | Compiler identity, standard input, and build settings. Additionally, deployment and version binding. | Outputs, source mappings, code diffs, proof levels, and material authorizations. The two may have different lifecycles. |
| AssetEvent, AssetCandidate | Logging and subitem positions. Candidate located by asset, account, and optional token ID | Standard, original quantity, direction, role, and classification criteria. Candidates have sources and scopes and do not replace actual balances. |
| NftDocument | Assets, IDs, pointer identities, and refresh signals | source block, document version, media citation, validity period, next retry allowed time |
| NameChange, NameRecord | architecture, nodes, paths, positions, or observed blocks | Register, ownership, resolution, and validity are individually logged. History is folded in actual sequence order. |
| PositionMember | Composite release ID, protocol, pool or manager, account, position identifier | Original shares, underlying assets, fees, debt, and state. Filterable summary, effective once. |
| MetricBucket | metrics, rules, granularity, UTC origin, version | Input range, closed proof, mergeable original amounts, denominator and result eligibility |

### Persisting only work that needs recovery

| Record | Key and main fields | Failure and recovery |
| --- | --- | --- |
| Work | kind, scope, target, input_rev → owner, lease_epoch, expires_at, attempt, retry_at, progress | Used for cross-process retries, time-consuming batch operations, and deduplication during data collection. Upon expiration, reacquire. Previous generations lose validity. |
| VerificationJob | job_id → principal, mode, target, input_ref, compiler, status, result and external credential reference | Authorized by the initiator. Retain only credentials eligible for persistence, with input cleaned according to policy. Compiled artifacts and address validation are stored separately. |
| Watch and Delivery | watch_id, effective_version → conditional and scope of effectiveness. Subscribe to version, event position, type → send intent and result | Effectiveness and pause boundaries are clearly defined, with a singular intent. Scan position and intent align with transaction progression. |
| Export | export_id → owner, scope, filtering, referenced_version, deadline, progress, expiry | Read in segments, halt on version expiration, revalidate permissions during download |
| Usage and Ledger | account, operation, request_id → price_rev, reservations, settlement_status and transaction_id | Idempotent request. Append transaction flow. Use new records for reconciliation. Chain rebuild does not alter accounting. |
| TopUp and Payment | intent_id → payment network, account, asset, recipient, amount, expiry, and status. Network, settlement_id is unique | Pending acceptance with unknown outcome retained as unresolved. Verified and credited at most once. |

### Choosing a state model

Can be read directly from immutable facts and canonical chain selection by maintaining only position. Query requires proof of no omissions within a segment before adding coverage. Post-order dependencies on prior state trigger checkpointing. Multiple rows must collectively manifest to form a complete version. Lease contracts are introduced only when long work requires recovery or mutual exclusion. Cross-system operations independently preserve idempotent records. There is no unified sequence of phases experienced by all domains.

## 05 Node evidence, prefetching and bundle preparation

> Prioritize collection by how soon evidence will disappear and computation by when users need an answer. Schedule them independently.

### Scheduling collection and computation separately

| Input | When to collect | Consumers after verification |
| --- | --- | --- |
| head, block body, receipt, withdrawal | Head tracking and historical attachment IDs are required. | Base blocks, transactions, logs, address indices, fees, candidate events |
| Beacon blocks, execution requests, Blob payloads | First identify the source of truth. Proactively retrieve transient content with preservation commitments, independently verify, then publish. | Consensus association, five types of requests, archive preview and program download |
| BAL, Trace, State Diff | Acquire as early as possible within available windows. Supplement historical data with corresponding-capability sources where applicable. | Call position, creation, internal transactions, account changes, proxy and verification |
| balance, code, storage, contract call | Retrieve in bulk for the same target hash when a query or domain batch explicitly requires it. | current account, NFT, proxy, ENS, position, and holder |
| Pending transactions in the pool | Continuous observation per node with bounded retention | Pending, queued, and adjacent snapshot replacement cues |

### A single entry point for node reads

A group of state reads is bound to the same endpoint, network, and a fully deterministic block hash. The request identity includes call context, parameters, block, method, and the rules governing the resulting outcome. Only semantically identical requests are merged. Historical read capabilities are evaluated by endpoint, method, and coverage epoch. For canonical chain state, a hash with `requireCanonical` is used, as specified in [EIP-1898](https://eips.ethereum.org/EIPS/eip-1898). A precise hash at the same endpoint must satisfy canonical chain eligibility. If the method does not support core conditions, a different authoritative source is used and the entire group is reprocessed. If still unavailable, a clear report is issued. Height or latest are not permitted.

Interaction state uses constrained immediate requests. Batch evidence collection uses recoverable persistent requests. Both undergo identical identity and budget validation and do not allow users to wait for historical queues to empty. When conflicting values are derived from the same exact fact, retain both sources and isolate them, without allowing retries to override. Precise hashes resolve target identities, without elevating ordinary RPC return values to consensus proofs.

### Handling different kinds of missing data

Transient failures are retriable. If the method is unsupported or historical data has been pruned, switch sources or mark as a gap. Mismatches in commitments, content conflicts, or incorrect network result in immediate isolation. When data is past its retrieval window and no other archives are available, publish the gap and do not retry indefinitely. After data is supplemented from an independent source, verify it under its original identity.

Blob chain references and body state are decoupled. Availability materials of different forms are processed according to network activation rules and source capabilities. Full body data is marked downloadable only after verification of its relationship with blocks and commitments. Durability objects are first saved and verified, then database manifests and availability status are submitted. Failed or unreferenced objects are retained for recovery. Logged-in users can preview and download. Program reads require key-based permission validation. Hash and block-order lookups are cross-validated. Orphan materials retain their original identity. Protocol context see [EIP-4844](https://eips.ethereum.org/EIPS/eip-4844) and [EIP-7594](https://eips.ethereum.org/EIPS/eip-7594).

### Preserving product guarantees under resource constraints

Node sources will store materials that are trimmed, even if computation temporarily lags, in recoverable storage. For ranges committing to complete historical queries, after trace cache clearance, persistent call facts, execution positions, and necessary original transaction data must remain sufficiently available. Reconstructible display caches are not responsible for these requirements. Deployments lacking appropriate sources or capacity must explicitly disclose actual coverage and cannot claim complete synchronization.

### Preparing a bundle for attachment

1. Discover the head or retrieve the required parent hash from the left boundary. Generate a request containing network identity, expected hash, applicable counting rules, and priority. Concurrently obtain required items and optional items with deadline risks. Failure of optional components does not impede the base attachment.
2. Verify head identity, block transaction ordering, receipts and their ownership, associated commitments, withdrawals, and protocol logs according to network activation rules. Validate original quantities and field boundaries. Chains with errors, root conflicts, or missing receipts are not attachable. Conflicting evidence is retained for different payloads under the same hash.
3. Standardize base position. Generate transaction and receipt mappings, address reverse lookups, log topic positions, withdrawal positions, authorization originals, Blob references, and applicable fee scalars. Distinguish from protocol-originated facts any token candidates that may introduce ambiguity.
4. Batch write immutable content and required indexes. After short transaction validation confirms expected set completeness, mark the BlockBundle as ready. When a process is interrupted, records without completion flags can only be used for resumption or cleanup.
5. Once all block bundles in a range are ready, verify continuous height, no duplicates, correct internal parent-child relationships, accurate endpoint identities, and adherence to respective activation rules for each block. Store as PreparedRange. Small-range appends can directly reference a complete block bundle.
6. Canonical chain writers only verify connections between candidates and the current boundary at submission time. Block bundles from branches that have changed may be retained for material, and are not automatically made public. After successful write, the domain detects available facts based on gaps.

### Request ownership

User current state retrieval proceeds via bounded immediate channel. Historical and bulk computations are handled by background processes, explicitly lacking missing materials. Upon requiring persistent retries, first record the need and release work ownership. Proceed only after receiving materials or periodic revalidation. Do not hold database transactions or long-term compute quotas awaiting remote responses. If a logical state combination switches endpoints mid-process, the entire state must be reacquired. Query failures do not automatically trigger unbounded index work.

## 06 Cold start and historical backfill

> Open the recent view first. Attach historical blocks to the left and compute dependent state forward from each trusted starting point. Maintain a single authoritative domain state.

### Startup sequence

1. **Establish trust.** Verify net, genesis, fork rules, execution and consensus source identities, historical capabilities, and configuration versions. Acquire canonical chain write lease and new generation. The system depends on a deployed authoritative chain selection source and validates consistency of obtained materials. It does not operate consensus independently. Alternate sources cannot automatically become authoritative merely because they report a higher height.
2. **Initialize empty database with first segment.** Fix a candidate head and a trusted anchor, then validate a recent path along the parent chain. Prioritize coverage of verifiable, finalized positions. If trust requirements demand proof of ancestry from a given anchor, a lightweight head chain must first be attached. Only when an authoritative source can independently prove a recent chain selection is the recent complete block bundle permitted to be opened, and F remains empty.
3. **Atomic startup.** Determine the first public bounded window as specified in Section 05, acquire write authority, confirm the database remains empty, attach the window and establish L, H, position, historical records, and change logs in the same submission. Safe and F set only if each individually satisfies local identity criteria. Prior probes may report process liveness, but data is not yet ready.
4. **Parallel work.** New head detection, leftward backfill, ephemeral material evidence collection, and immediate parallel processing of business inputs that are satisfied — if cost is prohibitive, reduce the initial window or segmentally append, without compromising continuity.
5. **Database restart completed.** From the submitted L, H, F, and accepted anchors, first verify the exact identity of H. For long-term offline operation, continue as specified in sections 07–08, and no new publicly accessible orphan islands may be established above the original interval.

### Extending the chain to the left

1. Build a lightweight head chain from the parent hash of L backward to an earlier point, establishing a verifiable segmented endpoint. Candidates for head can be pre-fetched in parallel by height, but can only be adopted after forming a continuous chain of parent hashes connected to an already selected anchor point. Multiple heights of "then-main-chain" cannot be stitched together.
2. Download blocks and receipts in parallel within bounded segments, validate, normalize, and batch-write to immutable data and position indexes. Record completion evidence for complete segments in a single lightweight transaction, including endpoint identities, parent hash of the first block, block count, and input version. Incomplete segments can be resumed or reclaimed.
3. Attach only the complete slice adjacent to L. Writers then verify the lease, current L, and hash of adjacent segments, update the attachment mapping, advance L, and submit change records. Large segments are ingested in bounded small slices. During concurrent downloads, H advances without requiring reprocessing of historical data.
4. When a block fails in the middle of a segment, split and attach the complete portion closer to L first. Earlier data remains invisible. Display the blocked height and reason, limit the number of bytes prepped ahead, prioritize hole recovery. Do not declare full history complete by crossing the gap.

Suppose blocks 600–640 are public and 400–499 are prepared, but range 500–599 lacks block 545. Attach 546–599 first. After repairing 545, attach 500–545 and then 400–499. Block 641 can be appended normally throughout.

### Keeping backfill and live sync independent

- Backfill [a, L−1] compares only the expected attachment identity at L, the current L's parent hash, the right end of the fragment, and internal evidence. Reads the latest view within the lock, adds a left position, and updates only L and necessary change information. If H has advanced, retain the new H. When a different batch of backfill modifies L, validate only the segment that remains connectable.
- On the right side, only compare the current H with the parent hash of the first block in the new fragment. Movement of L does not trigger a re-download. If the selected branch changes, truncate and retain only the valid prefix according to the actual relationship. All other materials remain pending.
- Writes inside are serialized. Preparations are not. Each batch is controlled by byte count, record count, and transaction duration. Real-time submissions can occur between two backfill batches. Historical processing has a minimum budget and cannot suffer permanent starvation.

### When to start historical computations

| Type | Before backfill connects | After attachment |
| --- | --- | --- |
| Block-local data | May first obtain and parse logs, frames, changes, candidates, and block-by-block statistics. Hash retention. | Verify input against current identity, use existing results or recalculate as needed. |
| Reverse lookups and ranges | Build an unpublicized position index, and no conclusions about non-occurrence can be drawn therefrom. | Eligible references and range proofs are jointly valid. Early position supplementation does not require re-playing each address. |
| Ordered state | Store ordered input, retain authenticated reusable checkpoints | Fold forward from genesis, protocol deployment, or trusted checkpoint. Register provable cutpoints. |
| Complete sets | Local evidence may be prepped, but fragments must not be treated as complete lists. | Generates a release after achieving required integrity, objectives, and rules. |

The preparation zone defaults to not running the second-tier cross-block domain operations. Once the protocol deployment block is attached and sufficient to establish a starting point, no wait for genesis is required. If the initial waiting time for a complete protocol result is unacceptable, first measure actual throughput, then introduce a dedicated checkpoint capable of verifying historical state and rules. A single current balance does not constitute proof of history.

## 07 Head tracking, finality and recovery

> Reevaluate the selected path on every notification. Even at the same height, the chain may need a branch switch or finality update.

### Work loop based on durable H

| Observation | Action | Prohibited shortcut |
| --- | --- | --- |
| N and H have the same height and hash. | Verify Safe, F, and source timeliness. Address gaps | Ignore finality if the head has not changed |
| N is a direct child block of H | Preparation, verification, and short-transaction appendage | Based solely on height-adjacent attachments |
| N is higher and contains H | Fixed endpoint, supplement missing paths, batch-wise appendage | Skip missing blocks and directly announce a new head |
| Same height, different hash, or new path not containing H | Lookup common ancestor according to Section 08. | dependent on a height-increasing cursor |
| Authority source confirms shorter canonical chain | After security verification, shortening is permitted. | Treat a single lagging backup node as a rollback instruction |
| source contradictions, anchor conflicts, or unverifiable | Maintain the last valid view, restrict current operations and related outbound deliveries | Continue verification on an uncertain branch |

### Appending a segment

1. Node notifications or periodic checks trigger observation. Pin candidate endpoint b and verify the continuous path from H to b outside the transaction. While b remains on the selected path, the remote head can advance without blocking the commit through b. Handle source changes after verification in the next chain selection round.
2. Prepare block bundles concurrently with bounded batching. First ensure complete attachment of the segment closest to H. When intermediate blocks are missing, prepare subsequent ones but do not disclose them prematurely.
3. Verify write-ahead generation, validity period, attachment ID of original H, parent hash, fragment integrity, and trust constraints within a short transaction. Insert new position and attachment history, modify H, and record the changes in the same transaction. Prohibit node requests and domain traversal.
4. After submission, the original facts become readable. The backend reads the current scope and generates or supplements output based on whether work is pending. When notifications are lost, periodic reconciliation still identifies gaps without relying on receiving each event individually.
5. If the submitted response is lost, first verify the actual outcome using the new H and the attachment record before blindly reassigning an attachment ID. The takeover agent continues from the same source of truth.

### Advancing Safe and F independently

Verify external marks against the hash, ancestry, existing trusted anchors, and source state of the selected path. Retain only pending constraints when marks exceed local H. Marks prior to L and not yet attached cannot directly become local F. Verified F may only monotonically progress along the same ancestral path. Safe must not be used to infer F. When forks and new marks appear simultaneously, evaluate them jointly along the same candidate path. Do not first confirm an old branch before switching.

Once advanced, previously completed transactions can be re-evaluated for confirmation conditions. For example, checks may include the presence of closed time buckets and pending activities, or selection of the next Holder target. Block replication is not performed, full historical message resending is not required, and immediate updates across assets are not mandated. Networks without trusted F still permit browsing of branches and specific timepoints, strictly relying on F's output to pause operations.

**Freshness.** During a single head observation, fix the height, hash, parent hash, and timestamp. Before truncating a block bundle, verify the original head's relationship with the same-height and adjacent markers, as well as the parent-child relationships between adjacent Safe and F nodes. First, validate the current round's verifiable markers on candidate retained prefixes, common ancestors, and replaced suffixes, including the common block that will be attached prior to L. During append, first retrieve the continuous head chain prior to the furthest marker in the bundle, validate the markers and parent-child relationships, then allow reuse of prepared or released prefixes. Any F node contradicting the selected path will halt publication. Historical reads remain available. The homepage returns L, H, verified F nodes, and observation timestamp. Readiness, watchlist notifications, and contract writes require the current writer's generation to be valid, the latest observation no more than one minute old, and the observation hash to match H's hash. Successful cached states cannot extend this period. Safely halt independent writes to PostgreSQL's chain_writers. Even if write operations fail, the term expires, or replicas restart, no other process may reclaim the term. After verifying the reason, chain, genesis, and trusted anchor, follow the [offline recovery steps](../../operations/recovery.md#resume-halted-sync) to specify the dataset and terminate the term, record the reason, and release the stop. Final publication first acquires a writer row lock, then checks the deadline against the database clock. If the period expires, the entire transaction is rolled back. In the absence of observations, it cannot be inferred that all history is covered, including UserOperation lookups by hash.

### Budget for sustained catch-up

| Resource | Priority | Overload response |
| --- | --- | --- |
| Node concurrency and bandwidth | Recent block and finality verification, along with time-limited Blob, BAL, and other materials retention | Retain a separate share for early-terminated data collection. Reduce prefetching and prohibit large Trace blocks from filling the request pool. |
| Primary database and disk | Canonical chain short transactions, withdrawals, and user balances | Concurrent batch reduction and index building. Pause precomputed rebuilds, limit total bytes in preparation zone. |
| Historical and expensive computations | Historical minimum progress, gaps in consecutive range of missing blocks, user-initiated pending tasks | Retain the minimum historical share by cost and wait time rotation. Large tokens carry over across batches. |
| Interactive requests | Published results, limited-state reads by hash | Merge duplicate requests by object count, returned bytes, and time limit. On timeout, display the last valid version with expiration time or mark as unavailable. |

Capacity is calculated by data category. If block arrival rate is λ, and each block contributes an average workload w of work per task class with sustained processing capacity C, then the net throughput of historical work digestion is approximately C − λw. No time-to-catch-up is guaranteed when the net rate is non-positive. Peak loads for large blocks, a single ultra-large asset, and brief network outages should be measured separately. Average blocks per second alone is insufficient.

## 08 Reorgs and catch-up after downtime

> Correct already visible positions before catching up to heights never attached. Both stages reuse evidence for the candidate path.

### Determining the replacement range

Let h be the old head height, n the trusted new head height and P the most recent common ancestor. The alignment point is C = min(h,n). Find P using parent hashes on the new branch and the current mapping. Verify retained F and all trusted anchors. While the authoritative source remains uncertain, mark the view as under review. Never roll back solely because one node temporarily lags.

| Scenario | Old positions removed | New attachments | Follow-up |
| --- | --- | --- | --- |
| Same height, different hash | (P,h] | (P,h] new branch | Check the safe marker and work for the new branch |
| Shorter new head | (P,h] | (P, n], may be empty | Old head can descend, retaining orphan facts |
| New head is longer and has a fork | (P,h] | (P,h] new branch | Handle normal head appending (h,n] |
| Behind with no fork | None | No branch switch required | Append from h+1 |

**Example.** Local h=1,000, trusted n=50,000, P=997. First prove that the new 1,000 is indeed on the canonical path, which may require a lightweight head chain or an authorized precise chain selection evidence. Prepare only the replacement block bundle for 998–1,000 and perform an atomic switch, then gradually append the remaining 49,000 blocks. No need to wait for full remote receipts and domain computations to correct the first three blocks. Target 1,000 remains in the lagging view. Current operations must not be misused.

The current implementation limits the aggregate raw data for two pending preparation paths to 128 MiB and estimates workload to 100,000 rows. Only actual replacement blocks and old-chain proofs outside the window are counted, with shared blocks credited at most once. Each batch may contain up to 64 blocks, 16 MiB, and 16,384 rows, copying only the current preparation batch. Workset is estimated at two copies of raw data plus 2 KiB per row, capped at 384 MiB. After locking the canonical chain mapping, existing derived records, ERC-4337 coverage, and affected Holder versions are verified. Any excess over 100,000 entries triggers rejection of the entire branch switch. Individual block overages beyond batch budget or cumulative limits halt automatic sync and report `reorg_too_deep`. Archived block bundles cannot be directly browsed and are only switched once after full preparation completes. The final switch includes a one-minute timeout covering lock waits, withdrawals, and release. Budget metrics include input and primary records, with process memory also accounting for decoding, indexing, and driver overhead.

### Branch replacement transaction

```text
Before   Verify the trusted path, P, C and finality constraints. Prepare the replacement.
Inside   Protect the writer generation and chain view. Recheck old H, P, candidate endpoints and F.
         Lock current positions by height and record the end of each old attachment.
         Truncate intersecting current range proofs and remove old positions.
         Attach (P,C] with a fresh attachment ID at each height.
         Update H, Safe, verifiable F and operational status.
         Commit one branch change with both the old and new boundaries.
After    Refresh the public view, schedule gaps and recompute affected domain results.
```

Do not individually access Tokens, addresses, contracts, or accounts. For fully merged intervals by type, remove intervals entirely occurring after P, and retain only up to P for cross-P intervals. Prefixes retained must be capable of independently proving completeness. Collections or checkpoints that span blocks and are indivisible must be evaluated as a whole based on the target anchor and source eligibility. They must not be arbitrarily partitioned into separate results.

If P is earlier than local L, first perform backfilling to P within budget at an earlier height. If P is found but outside the window, prove connections from both parent chains to P, and prepare a common point and new path outside of transactions. During a protected switch, remove the entire old window, attach [P,C], and set L to P. Only record exits for actual publicly disclosed old positions. This special path must reverify the original L and H and cannot rely solely on the old H. Proceed only if both automatic processing depth and transaction budget are satisfied. Stop automatic switching if no common ancestor is found, exceeds security depth, reaches and invalidates F, or encounters source conflicts. Retain the last consistent view, prevent outbound delivery and current interactions dependent on contested chains, and enter an audited recovery procedure. Do not split a deep branch switch into multiple publicly concatenated segments.

### Removing results from the current view

| Result | Immediately after the same commit | Next steps |
| --- | --- | --- |
| Blocks, transactions, receipts and raw events | The current mapping shows the new inclusion. The old hash still resolves to the orphan. | Preserve every inclusion. Never overwrite an earlier identity by transaction hash. |
| Traces, state diffs and balance changes | Old attachment references and their completeness proofs become invalid. | Backfill blocks in parallel. Reuse exact evidence and reestablish eligibility for the current attachment. |
| Names, delegations, proxies, verification and DeFi | A result loses current status if its target or a required binding leaves the canonical chain. | Select a still-valid version and show its timestamp. Collect fresh evidence for current operations. |
| Finalized holder sets and closed historical charts | Ordinary reorgs leave finalized targets intact. | A head reorg requires no rebuild for these results. Handle source repairs separately. |
| Subscriptions, exports and payments | Withhold candidates until delivery conditions are met. Reconcile payments against the payment network. | Replay never recreates dispatched intents. A reorg of the indexed chain does not directly roll back the ledger. |

A first attaches with ID 31. B replaces A, then A reattaches with ID 34. A’s original content can be reused. Derived references, work authorization and cursors from attachment 31 do not automatically regain validity. Check anchors when reading active results. Asynchronous cleanup alone cannot guarantee correctness.

## 09 Work discovery, range proofs and publication

> Discover work from available durable inputs. Messages reduce latency. Only durable evidence establishes completion.

### Choosing the next batch

- **Block-local jobs.** Within the applicable selected window, intersect the pre-inputs and valid intervals, then subtract completed ranges, active valid leases, and explicitly unprocessable reasons. Prioritize gaps affecting continuity and recent time-bound inputs. Advance by boundaries, pending items, and changed intervals, with periodic reconciliation—no full historical rescan per round.
- **Ordered jobs.** Starting from the position immediately after the last effective checkpoint, halt at the first necessary input gap encountered. Process only semantically independent objects in parallel. Upon arrival of new material, reevaluate the affected scope. Historical blocks submitted late cannot be appended after the new head for computation.
- **Set jobs.** Calculate current reachable fixed targets by asset, address combination, or metric. New requests are merged into the expected target, and ongoing targets are not canceled upon each new head. Complete the first valid version that remains eligible, then proceed to catch up.
- **External commands.** Operates on explicitly authorized operation records. After failure, verifies if the operation was executed, and decides on retry or manual intervention based on operational capability. Cannot automatically infer user intent from index gaps.

Local operations that can complete quickly are submitted directly. Long-running tasks that require takeover use Work. Expensive resources and transferable leases are released when waiting for dependencies. On restart, recovery occurs from coverage, checkpoints, versions, and real commands. Scheduling state is not made public. Verification, enrichment, holder accounting, and name synchronization validate task identity within transactions, preserving original deadlines. After business writes and delayed checks, final validation occurs using the database clock. On timeout, results and task changes—including failures and retries—are rolled back.

Core records coverage within the scope of connected ranges. Unfinished block-level stages are discovered from actual work and prior input, with initial queuing not requiring pre-written release records for each stage. ENS submits based on target position and its own cursor. Holder selects expiring assets prior to chain lock, with short transactions only verifying the selected rules and target. Each transaction consolidates range changes across chains and stages, and sequentially claims pending tasks. ABI queues unrelated to the proxy directory do not refresh the release catalog. Transactions involving proxy and historical version directories are serialized under the same release lock, with historical cursors compared and incremented based on the version at submission time.

### Four data paths

| Path | From input to public result | Public read requirements |
| --- | --- | --- |
| Position | Establish base positions early within block bundles. Become visible after attachment. | Current selected position, or user-specified historical identity |
| Range | Determine all inputs of a block or a range, write the result, and record coverage. | Precise results are valid, and the required complete interval exists. |
| Observation | Fixed-target calls, record results, conflicts, and validity period | Objectives, sources, rules, validity period, and eligibility remain valid |
| Set | Establish members and digests in the independent candidate version, then perform atomic switch after verification. | The selected version and all necessary evidence are valid. The entire page is version-consistent. |

The common principle is to first verify inputs before permitting reads. The four paths in the table do not require four separate generic release frameworks. Standard details can directly read facts and explain them within the request. Indexes already completed within a block bundle do not generate duplicate downstream completion records.

### Minimal operations on range proofs

| Event | Operation | Invariant |
| --- | --- | --- |
| Received a valid complete result block | Verify this attachment and the selected rules, then merge the resulting reference with adjacent eligible intervals. | A zero result still proves emptiness. Timeout and missing data cannot be registered. |
| New material only covers a portion. | Store independently verified facts, clearly indicating remaining gaps. | A single positive evidence cannot prove the completeness of a full set. |
| A fork begins after block P. | Unified deletion or trimming of old suffixes by coverage | Proof of finality on the new branch without relying on the old branch |
| Same-block correction | Isolate the affected scope and re-register after reconstructing with a new source of truth. | New coverage does not automatically restore previous downstream releases. |
| Query the closed interval [a, b] | Find the merged segment containing a for the specified source and rules. Check whether it reaches b. | No block-by-block traversal, no replacement of interval with the highest completed height. |

If physically segmented storage is used, interval boundaries can be accelerated using local continuous summaries while maintaining logical equivalence. Interval merging must not cross incompatible sources and rules. Blocks without business data may only be merged across segments after full integrity is verified.

**Counterexample.** Trace completes 0–100 and 102–110, missing 101. The call tree for 104 and the list for 102–105 can return a complete result. The strict first funding event at 110 cannot be confirmed. Current balance, fees, and verified BAL are not unconditionally blocked by this single Trace gap.

### Four decisions for the same block

Assume H=1,001, F=990, with a gap at 980 in the trace, and asset event coverage extending to 985. Original transactions can be displayed up to 1,001. If the execution at 1,001 is individually verified, its call tree can still be shown. Strict first funding event cannot cross beyond 980. The eligible roster may target at most 985, provided the asset's own reconciliation is completed. If F subsequently advances to 995, with all other materials unchanged, the upper bound of the roster remains at 985.

When selecting a fixed target, evaluate each required input individually for start, end, and completeness. Only when all inputs originate from the same required start and progress continuously can the minimum value of the continuous endpoints be used for simplification. Taking the minimum of all observed heights cannot be used as a measure of overall progress.

### Routing input changes to the responsible domain

| Input change | Reader and action | Minimum publication unit | Where to resume after a branch switch or correction |
| --- | --- | --- | --- |
| Bundle attachment | Read transactions, raw logs, withdrawals, address relationships, and Blob references directly by position | A consecutive attachment on the canonical chain | Re-select position. Previously published orphan blocks can still be queried by identity. |
| Trace verification | Extract execution position, effective value stream, creation and execution code | A verifiable call tree. The complete block is separately logged with coverage | Old references detach from current view, patch damaged positions, and reevaluate relevant historical assertions. |
| BAL or discrepancy arrives | Calculate per-block balance changes and verify the actual basis of delegated or state transitions. | Changes to facts and their corresponding scopes | Verify only the portion of inputs affected by damage, retaining independent and precise observations. |
| Logs and contract identities are available | Extract events, account abstraction operations, and candidate assets. Verify classification as needed. | Original position and classification results are both readable. | Correction classification followed by verification of directory, roster, statistics, notification eligibility dependencies |
| Code or build output arrives | Verify deployment, runtime, and routing. Supplement explanations and historical directory entries. | Deployment declarations, on-the-spot explanations, and current interaction eligibility are separated. | Reuse built content to revalidate damaged deployments and execution positions |
| Route, register, or protocol state changes | Maintains a strict temporal order for certain fields. All other fields are read independently per block. | Object checkpoints, verified event prefixes, or field observations | Continue from a verifiable state prior to the earliest affected position |
| Required data or configuration becomes available | Verify position and shared pool states discovered by address. | version under the same address combination, target, and configuration | If the target goes off-chain, disable immediately. Select a valid prior version or compute with the new target. |
| Input progression within finality or confirmation | Update relevant registries, close metric buckets, and advance eligible activity scans as needed. | Single asset, single metric bucket, single category scope of effect | Ordinary forks do not impact confirmed targets. During same-block corrections, eligibility is re-evaluated based on affected sources. |
| expiry, active refresh, or user action | Handle name expiration periods, NFT signals, verification or export | Single-object observation or individual operation logs | Re-verify current permissions, sources, and external operation outcomes without reissuing commands |

After a producer submits, it can awaken multiple consumers without requiring individual confirmation of receipt. Each consumer can independently recover its state using its own pending range, expiration time, latest target, differences from the current version, or persistent commands.

## 10 Publication transactions and concurrency

> Normal publication protects fixed target positions and the evidence actually used. Only the chain selection writer modifies the chain-wide view row.

### Minimum protection scope

| Operation | Protect | Do not acquire |
| --- | --- | --- |
| Write immutable raw material | Uniqueness of content and conflict evidence | Current canonical write authority |
| Left attach, append, and finality | Chain selection lease, chain view, boundaries and positions of actual changes | Locks on all domain results |
| Suffix replacement | Chain selection authority, previous suffix position, intersecting limited range proofs | Lock for each address, token, and release object |
| Block or range result | Attachment ID of the block or the end of the selected contiguous range, eligibility of necessary input, corresponding range, and work ownership | Shared read-lock for full-chain view, no domain-specific progress updates |
| Set version switch | target anchor, actual source, candidate integrity, current pointer and task ownership | Irrelevant assets or site-wide counter |
| Same-block repair | compromised source of truth eligibility, impacted coverage, and explicit release scope | Canonical chain positions unaffected by all release sources |
| Current sensitive operations and outbound deliveries | Authorized response, termination conditions, operating identity, and currentness conditions as needed | Database lock during remote calls |

### When checking the end of a fixed range suffices

Given that the initial [a,T] is fully connected, normal chain selection allows only left expansion, right appending, or replacement of a contiguous suffix. If any height previously in [a,T] is replaced, T must either be removed or reattached. Each attachment uses a newly unused attachment ID. Thus, T remains the same Anchor, demonstrating that the **branch selection** within this interval has not changed.

Cannot use inference to prove completeness of materials, absence of corrections, unchanged rules, valid permissions, or that the current head remains the latest. Each case must be independently verified under dynamic H, dynamic starting points, multiple independent networks, unconnected preparation zones, or external timeframes. If future support includes trimming public scope, in-place replacement of intermediate mappings, or dataset swapping, judgment conditions must be expanded accordingly.

### Transaction sequence for publication

1. **Read the plan.** With a short-consensus view fixed network instance, target Anchor, required scope, actual input, revision, rules, previous valid version, and working generation. Record when confirmation is needed, ensuring the target does not exceed the verified F. End database transaction.
2. **Perform the work.** Remote evidence collection and computation do not consume database snapshots. Large results are written to immutable candidate IDs. Readers can only access data via effective references or current direct fact paths and cannot directly query incomplete candidates.
3. **Lock and recheck.** Use short-write transactions. For regular releases, directly protect the target CanonicalSlot, e.g., via shared row locks, and compare hashes with attachment. Then sequentially protect source eligibility, target coverage or object, and required work generation. After locking, re-evaluate dependencies, verify candidate completeness, expected prior version remains unchanged, no previously released update to target, and work retains eligibility.
4. **Publish.** Single-block results are committed together with coverage within the same transaction. A scope pointer is updated during a set switch, recording the current version. Progress and actual results are committed together. On failure, the readable state remains unchanged. Change hints are issued per domain, without requiring full-site sequence updates on each change.
5. **Recheck on read.** Records deemed eligible at release time may still become invalid due to subsequent branch switches, corrections, or expiration. Readers always select the current available basis. Responses already sent can only be updated by version upgrades or expiration hints to clients.

**Reconciliation across batches.** A single query cannot maintain a long-term database snapshot. Each batch reads from a fixed input version, recording in batch logs the target, input version, sort range, and completion status. All batches must collectively and gaplessly, non-redundantly cover the candidate range. When input fixation is not possible, the candidate list must be frozen, or a change affecting the range must be verified absent during the switch period. Comparing only the timestamp of the last query does not constitute proof.

**Work handoff.** Distributions and renewals are governed by database clock and work record timestamps. The final step updates protected records within the same transaction based on owner, generation, and expiration conditions. If no match is found, the entire release is rolled back. The successor increments the generation. Candidate old processes may be revalidated and reused. However, old processes lack switching authority. Chain selection write access and domain work authority are independently verified.

Verification tasks, proxy verification, and backfill preserve the original deadline prior to release or rewrite of leases. After all pending writes and delayed constraints are completed, each entry's eligibility is rechecked against the database clock. A writer's lease validity does not extend a task's lease.

### Convergence under interleaved operations

- At release target 900, either append 1,001 or replace 998–1,000 may occur. Release target 999 and branch switch of 999 must be mutually exclusive. If the old release is submitted first, the branch switch simultaneously invalidates the old reference and coverage. If the branch switch is submitted first, the latecomer cannot be written into the new attachment's eligibility.
- Locking order is fixed. Only chain selection writers first acquire the chain selection lease and chain view, then proceed to protect change positions by height. Regular writers begin from their own required position and no longer request chain views in reverse. Thereafter, all parties adhere to the order of source eligibility, coverage, or output object, and work record, with stable sorting for identical keys. Releases must not first hold interval locks before returning to wait for position. Truncation and adjacent interval merging use identical range protection, wait, then re-read to prevent re-merging across fork points.
- Existing row locks cannot protect conditions such as "no other rows exist." Related empty sets and concurrent insertions must be protected via pre-existing scope records, restrictive unique constraints, or retriable serializable checks. Snapshot mismatches or serialization failures require reselection of inputs. If the lease has been transferred, the old process cannot regain eligibility.
- F's normal progression does not compromise fixed targets that have met confirmation criteria. Stops, permission revocations, or accounting operations undergo separate eligibility checks. No single full-chain lock shall be imposed on all publishers for these rare operations.

Database semantics reference [PostgreSQL explicit locks](https://www.postgresql.org/docs/19/explicit-locking.html) and [transaction isolation](https://www.postgresql.org/docs/19/transaction-iso.html). Specific SQL shall still be subject to concurrent validation based on actual lock ordering.

## 11 Same-hash corrections, rebuilds and old versions

> A branch switch changes the selected block. A correction changes the reliability of evidence or its interpretation. Each has distinct invalidation conditions.

### Classifying changes

| Change | Actions on current result | Follow-up |
| --- | --- | --- |
| Backfill previously unknown inputs | Directly complete, retain other correct conclusions | Expand coverage or enhance explanation. If modifying the previous complete conclusion, upgrade to correction. |
| Detected errors in published inputs or rules | Immediately isolate related eligibility without waiting for new result computation to complete | Valid previous version can be rolled back. Otherwise, it is unusable. |
| New rules add capabilities. Legacy version remains correct | Keep serving the old version | Build only essential product features, switch after verification |
| conflict in root, network, or finality | Isolate and halt any associated chain selection or irreversible operations | Verify the source of truth. Do not mask contradictions with domain-specific recalculation. |

### Controlled repair

1. Fixed for domain, evidence, object scope, position, reason, and expected prior version. Prioritize locating affected entries directly. When scope cannot be proven, conservatively disable the corresponding source category.
2. Add a source revision to each short transaction, record the affected scope, and revoke invalid coverage. Both publication and read operations must verify the actual source or its corresponding validity eligibility. A large volume of published results can be immediately disabled via a shared source limit, followed by individual processing. Asynchronous revocation events alone are insufficient.
3. Confirm a usable prefix or prior version only after explicit verification before rollback. Validate direct facts using the repaired input. Proceed in sequence model from a trusted checkpoint prior to the earliest affected position. Local statistics reconstruct only relevant buckets.
4. After candidate validation, cross-check identity, scope, count, amount, and boundary samples, and re-verify targets, rules, and ownership according to the release protocol. Restoring source coverage only confirms the source is functional. Previous downstream versions still require recomputation or explicit reauthentication.
5. Clean unreferenced candidates and expired cursors. Retain audit logs, old evidence, and irrevocable external operation records. When concurrent repairs occur within the same scope, merge or process sequentially. Do not maintain a general inter-generational inheritance graph.

**Example interleaving.** A job at block 900 reads asset source revision 10. While it runs, a classification correction at block 850 advances the source revision to 11. The old job must fail even though the attachment ID at 900 is unchanged. A later correction at 920 must never restore the incorrect result computed from revision 10 simply because 900 precedes 920. Old versions remain unavailable until revalidated.

Sync the revocation of affected UserOperation facts and interval coverage upon hash correction, and requeue them to the corresponding generation. Before internal gaps are recovered, details, searches, and lists cannot infer completeness from the end of the interval. ENS historical rollbacks also alter cursor versions. Even if the highest number of later events remains unchanged, old cursors become invalid.

### Evidence needed to reject stale results

During correction, protect a record's eligibility by source and controlled scope. A minimal implementation may first suspend all prior revisions within the affected scope, then re-authenticate the unaffected portions. When narrowing the suspended area, preserve the still-relevant damaged intervals along with their revision IDs. The result shall not be used if it predates any intersecting correction and was not re-authenticated. After repair, retain necessary denial evidence until all potential referencing tasks, versions, and cursors have exited.

When repairing only the parsing or indexing of a block bundle, the network, block hash, and attachment identity remain unchanged. Update the corresponding material version and source eligibility, and do not misrepresent it as a reorg. The attachment ID only certifies the branch. If the error involves essential block identity or commitments, disable the affected base view, verify the source before reinstating. Within the public range, no height after a certain point may be pruned and then claim completeness.

### Repair scope by dependency

| Error source | Reassess | Usually retained |
| --- | --- | --- |
| Trace frames | Same-block call, creation, first funding event proof, deployment binding dependent on this frame | original receipt, independent balance evidence, unrelated fees |
| State diffs | Address changes and execution identity dependent on this difference | Independent and verified BAL, exact hash-observed |
| Historical proxy or ABI | Affected addresses, positions, routes, explanations, directories, and interaction eligibility | raw bytes, verification results from other deployments |
| Token categorization | candidate assets, holdings, lists, statistics, and actual dependency protocol results | raw logs, observations and charts not incorporating this input |

Declare only a minimal set of genuine hard dependencies. Any conclusion excluding prior omissions must include eligibility verification across the entire relevant scope, and must not merely record matched lines. When independent sources conflict, record the conflict and isolate it. Do not unconditionally override with the latest observation.

## 12 Transactions, addresses, account abstraction and offline balances

> Publish base positions, execution facts, interpretations and definitive historical conclusions independently. Separate expensive execution evidence collection from presentation at request time.

### Basic transaction and address pages

The selected block bundle supplies transaction positions, deployment or call inputs, receipts, fees, access lists, raw authorizations, logs and withdrawals. The address overview reads balance, nonce and code at one hash, verifies type and delegation, and links a primary name with a validity period. Narrow indices use actual senders, recipients and creation results. Lists locate entries before fetching details. Failed transactions retain the original value and failure status. Count incoming funds only for successful transfers that did not revert. Support combined direction, contract, address and range filters. Distinguish beneficiaries, withdrawal recipients and consensus proposers.

The pending pool maintains its own observation clock. It identifies replacement relationships via the same source, adjacent valid snapshots, identical sender, and nonce, retaining old hash traces within a bounded window. A change in source or observation interruption does not imply transaction cancellation. Queries first verify the current canonical chain inclusion relationships, then combine with pool state and orphan block history. Historical backfill does not reconstruct the transaction pool.

On height-based requests for historical data, returns "range unavailable" if connectivity is lost. Full chain misses are only proven absent when continuous coverage from genesis to the latest known network height is established. For canonical chain misses or incomplete history, transaction details can still be returned for independently observed pending and replaced records. When pool misses, existing gaps are retained. Early signatures without chain ID are restored and sent in original format with sender information. Early receipts with state roots override node-synthesized status. Successful execution requires additionally published traces. Initial deployment evidence only needs coverage up to the point of successful creation, proving no creation occurred beyond that point. Genesis deployment must include genesis code. Batch creation sources provide separate coverage for transactions and execution frames under `history_complete` and genesis allocation proof under `genesis_complete`. Pre-deployed entries verified are marked as `genesis`, omitting transaction and creator details. Missing genesis proof does not preclude a genesis deployment from being present in transaction history. Global transaction index retains transaction identity, with original content read from specific inclusion position. Complete block bundles preserve replay evidence.

### Reusing execution evidence across domains

Store call relationships, execution order, actual code and context addresses, transfers, creation inputs, success and reverts by block. Internal transactions, factory provenance, proxies, failure details, historical decoding and verification reuse these facts. Expand call trees by transaction and use indexed participant positions for address queries. A successful frame can still be reverted by an ancestor. Exclude reverted value transfers from funding.

Transaction state differences are individually collected and verified for completeness. They can supplement execution identity, code, storage, and balance changes, and no trace method is assumed to provide complete state differences. A single state change is interpreted at the time of transaction execution, and the final block state does not directly substitute intermediate values. The authorization list retains its original order, with activation, skipping, and clearance depending on actual execution evidence. See [Geth Tracer](https://geth.ethereum.org/docs/developers/evm-tracing/built-in-tracers) and [EIP-7702](https://eips.ethereum.org/EIPS/eip-7702).

A creator query can report a successful creation as soon as it is located. Claims that a creation was unique, first or absent also require coverage of the applicable genesis, top-level transaction and internal creation ranges. Failure to find an ordinary creation transaction cannot establish a genesis deployment.

### First funding without a separate global state machine

Index qualifying inbound transfers from external transfers and internal calls. For each recipient, select the earlier of the two first positions in execution order. Preserve actual order within a block. Exclude self-transfers, zero amounts, failed and reverted calls, and protocol credits such as genesis allocations, withdrawals and beneficiary rewards. Store and retrieve candidates separately from their proofs.

Select H for the request. Check the account type at H and Core and Trace coverage from genesis through H. Only then report an eligible EOA’s first funding event or confirm its absence. Even a one-block Trace gap prevents a definitive answer, though known incoming transfers remain visible. For an earlier cutoff, label the target explicitly and recheck the account identity there.

### Computing offline balance changes per block and proving reuse at read time

1. Genesis allocates separate verification of the network and state roots. Only when complete and trustworthy, and addresses not included in the allocation may begin from zero. Independent, precise balances provide a new starting point for individual addresses.
2. Identify changed addresses and their end-of-block balances independently for each block. Prefer verifying the complete block access list (BAL) when network rules allow. If that evidence is pruned or unavailable, use complete state diffs supplemented by withdrawals, historical rewards, special protocol changes and any required exact reads at the same hash. Quarantine commitment mismatches. See [EIP-7928](https://eips.ethereum.org/EIPS/eip-7928) for the BAL structure.
3. Account balances cannot be directly assumed to be zero based on transaction prior state. Final values within a block must be determined through multiple state changes, with necessary evidence of changes preserved. Completion of a block cannot be recorded if system changes are unknown and unaccounted for. Block computation does not derive account balances from parent block index balances.
4. Given an address and target T, query the most recent valid observation B in the same database view. If B equals T, return directly. Otherwise, only propagate if the change index fully covers each block from B to T. If no independent observations exist, start from a trusted genesis. Conflicting evidence cannot be used for propagation.
5. Historical queries access only persistent data, with no node calls, no writes, and no automatic task creation. Precise queries for the current account are handled via node data collection. Historical queries across the full range remain available even if all nodes are offline.

**Counterexample.** Change evidence is missing at 101 and complete at 102–104. Address A has an exact observation at 102 of 7 and no later changes, so its balance at 104 is 7. Address B was last observed at 100. Its balance cannot be carried across 101. The gap belongs to the range, but the answer also depends on the address baseline.

### UserOperations and delegated accounts

1. Collect operation bundles and participants from EntryPoint configurations, transactions, and logs at the applicable height. Verify operation order, operation hashes, fees, and state according to entry point version. Individual results may be used initially.
2. Perform full interval confirmation scanning within configuration, atomically publishing globally and by address index. When entry is closed, unknown, or coverage is missing, explicitly indicate the reason. The presence of a known item within a transaction does not prove the entire network is empty.
3. EIP-7702's authorization intent, execution effectiveness, and current delegation serve as three foundational bases. Effective, re-delegation, and historical clearance are established based on authorization order and execution evidence. Prior to current address interaction, a hash-target code reconciliation is performed against the same target. During re-attachment or repair, respective evidence is independently verified.

### Logs and interpretation

Logs are indexed by address, range, and Topic0–3 with boolean combinations, and also support budgeted addressless queries. Event name, signature, and indexed parameter definitions depend on the validity of the ABI at the specified position, preserving ambiguities due to identical or anonymous names. Versioned and position-incremented counters are maintained for definition updates. Transaction and log parameter layouts are validated, retaining ABI bindings, method signatures, and Diamond routing evidence tied to execution position. Ordinary log parameters are formatted only within the request page. Detailed queries decode calldata, constructor parameters, call frames, and reversion data using the actual execution identity, preserving ambiguities and raw bytes. Late ABIs are re-computed only for affected directories and interpretations, without requiring re-fetching of blocks.

## 13 Assets, NFTs and holder publication

> Maintain transfer facts, exact per-address observations and the complete holder list independently. They describe what happened, how much an address holds and who belongs to a particular version of the set.

### From logs to the asset catalog

Extract ERC-20, ERC-721, and ERC-1155 transfer, approval, mint, burn, and batch events by raw log position. Retain original log category. First identify candidate event types, then verify against contract code, proxy patterns, and classification rules if needed. Directory names, symbols, decimals, supply, and trust level are organized by contract identity and observed block. Original values are preserved. Transaction, address, token details, charts, and notifications share event position and do not wait for one another.

### Holdings and NFTs

The address holdings page pins the candidate catalog version and target block and batches calls at the same hash per page. Distinguish zero balances, unknown balances and missing assets. Verification can leave a page partially filled. Dense pagination of positive balances requires a fully verified set at one version. Candidate counts cannot stand in for holdings counts. For ERC-721, query ownerOf for each token. For ERC-1155, query balanceOf by holder and avoid implying exclusive ownership.

NFT documentation determines update requirements based on contract, ID, target block, and source signal. Initial discoveries, ERC-4906, and URI changes can be consolidated, but new signals for the same URI may still trigger a refresh. Documents are stored by source version and observation timestamp. External links and media access are first validated for permissions and bound document sources. External calls are executed outside of transactions and require content verification and confirmation of the most recently valid identity before returning. Arbitrary URL forwarding is prohibited. Old signals, branch switches, and expired responses cannot override new versions.

The ERC-721 `ownerOf` fallback only indicates that the owner query was not verified in this instance. The list retains unverified entries and cannot use them to cache exact zero values.

### Three distinct products

| Query | Evidence | No need to wait for |
| --- | --- | --- |
| How many tokens X does address A hold at time T? | exact balanceOf on T hash | Network-wide candidate and Holder versions |
| Which assets does A hold? | Fixed candidate directory. Verify balance item by item on selected page | All assets now have a Holder version. |
| How many holders are there for X, and who are they? | A complete set of members, counts, and supply volumes that have passed eligibility verification and been accounted for. | The target update is still being computed |

**Cannot directly prove ownership of all holders from a transfer event.** The standard provides transaction events and point lookups for individual addresses, but does not offer a general interface for enumerating all token holders. Events from minting actions cannot serve as absolute guarantees across all implementations, see [ERC-20](https://eips.ethereum.org/EIPS/eip-20). For example, a balance reallocation between two existing accounts with no issuance events may result in incorrect member listings, even if the total supply remains unchanged, as sum validation alone is insufficient.

### Eligibility, targets and computation

**Initial eligibility.** Register discovery rules by chain, token address, and runtime code hash with verified evidence, enabling initial allocation addresses. Verification must confirm that these addresses include all non-zero sender and receiver addresses in compliant Transfer logs from genesis to the target block, thereby fully enumerating all potential holders. The first version is limited to directly deployed ERC-20 tokens that have passed review. Each batch undergoes full candidate validation. Unregistered assets remain accessible for browsing and precise single-address lookups. See [Current Holder Release Rules](../tokens.md#confirmed-holder-releases).

The following process description applies generally. Incremental accounting and special ledger models require additional integrity proofs.

1. Reuses transfer positions, contract identities, and existing candidates from genesis onward, including zeroed historical balance addresses. For initial allocations, no event changes, proxy upgrades, or special bookkeeping, full supported discovery rules and additional sources are required. Unverifiable assets remain viewable, searchable, and transactionally demonstrable, but do not publish exact counts.
2. Select no more than F assets and target T when inputs have been continuously available. Bind code and proxy evolution, candidate coverage, rules, and patch versions. Background scheduling is managed by change, last reconciliation timestamp, and resource budget. Ordinary blocks do not trigger tasks for all tokens.
3. Initial validation performs batch verification of all candidates and supply at the same target hash. Subsequently, only assets that have undergone audit and can prove a complete, consistent change set are processed for incremental updates. All other assets meeting full discovery criteria are fully validated in the selected batch. Special models lacking trustworthy enumeration are unavailable. Upgrades, gaps, and audit anomalies trigger reevaluation.
4. By default, directly preserves version members and digests sorted by address. Only large assets exceeding batch budget are segmented by address prefix, and each version references only completed segments, reusing only segments proven to remain unchanged. Full validation still requires complete read-through, while segmentation addresses only interruption resumption and redundant storage.
5. Compute the positive-balance holder count, sum of nonnegative balances, supply and block identity for one version. Follow the asset’s reconciliation rules. The standard additive model requires the sum of balances to equal supply. Reconciliation supplements complete discovery. If any page fails, withhold the total.

Currently, initial allocations and previous candidate balances are written in batches by address, including members with zero in the previous batch, with a maximum of 512 per batch, followed by scanning subsequent logs. New targets validate up to 200 balances per batch, with each balance precisely computed. After interruption, previously validated balances are reused only if the rules, target, attachment ID, and revision are identical, and the original endpoint and supply can be retained. When an endpoint switches, prior work is discarded and all candidates are revalidated at the new endpoint. If supply changes under the same endpoint, the work is isolated and results can be reused after five minutes, with full revalidation of all balances. On revision change, discovery starts from scratch. Work that is unpublished, revoked, failed and replaced, or whose rules are disabled is retained for seven days, after which up to 512 members are recycled per batch. When recycling progress occurs, the next cleanup is delayed at least 250 milliseconds. Otherwise, checks occur every minute during idle periods. Sources with ongoing replication tasks and previously released versions are retained.

### Queries and withdrawal

```text
Active version    (network, token) → release ID
Release summary   release ID → target block and attachment ID, rules, source version, count, supply, sum of balances
Regular member    release ID + address → exact balance and provenance
Large asset index release ID + address range → ordered member segments
Member segment    segment ID + address → raw balance and underlying observation evidence
```

Before publication, recheck target eligibility, the absence of a newer published version and the work lease. Then switch one reference atomically. A count lookup locates the version and checks a fixed number of validity records. Continue pagination with the selected release ID and last address. To reconcile counts and members, send the same release ID with both requests.

While target 120 is being computed, continue serving valid target 100. If the evidence for 120 proves incorrect, explicitly withdraw it and revert to 100 if eligible. If 100 is also affected, report unavailability. Ordinary publication cannot move backward. Withdrawal is a separate explicit operation. Continue an old cursor only while its version remains valid. Otherwise require a restart.

**Performance constraints.** For a fixed token and query, growing chain history must never force a holder count query to read every block, job or member. The first and subsequent pages access only the selected version, sort keys and required member segments. This requires background reconciliation, version retention and invalidation. Measure reconciliation throughput separately to account for the work moved off the query path.

**Example.** An asset has been reconciled at block 100. Address prefixes partition its members into four segments. At the next target, block 120, only segments 2 and 4 have proven balance changes. The new directory can reuse the other two segments only with proof that they remain valid. Combine their totals with the newly verified segments. If the rules prove only candidate completeness and cannot identify changed balances, read exact balances for every candidate again. Both paths expose the same holder count interface.

**Work boundaries.** Schedule holder work only for eligible assets. Removing mandatory global per-block jobs preserves the completeness requirements for discovery and eligibility evidence. If historical state is unavailable for the target, report insufficient evidence and continue serving any eligible prior version. Never substitute the latest state for missing historical values.

## 14 Contract identity, proxies, verification and interaction

> Execution evidence can precede source availability. Deployments can share source content. Signed interactions and verified addresses always bind to the exact target.

### Contract identity at execution time

The current implementation, the actual execution code of a transaction, the provable ABI at the time, and the target for user interaction are all evaluated. If a transaction first calls the old implementation, upgrades in between, and then calls again, the block-end slot value can only respond to the final moment. Two execution phases—by call frame, logs, and code timing—are interpreted, yet selector resolution cannot uniquely confirm due to retained original inputs and ambiguity.

Current proxy queries verify code, storage, Beacon, or Loupe hashes. Historical routing is established from changed positions and verified states, without excluding silent changes. Clone immutable parameters to the original bytes. Safe's shell and singleton are individually confirmed. Management actions are re-validated against actual targets and chains prior to wallet confirmation. Historical interpretation rights cannot be directly converted into transaction authority.

Source code verification first fixes deployment identity, creates source and target runtimes, compiles and executes within a restricted environment, then revalidates identity and task lease upon matching. Compile materials independent of addresses can be reused. Proxy binding, factory derivation, and address validation are released separately. After contract version upgrades, verification records of prior deployments remain accessible. Only the currently bound proxy can be used for current operations.

### Proxy and upgrade timeline

| Question | Reads and computation | Publication requirements |
| --- | --- | --- |
| Where does it point now? | Compare proxy code, slot, admin, Beacon, or Loupe against the same hash. On-demand identify clones, Transparent, UUPS, Safe, and Diamond. | Provide the target, proof, and timestamp. Separate the Safe singleton from the shell, CWIA base parameters, and definition-encoded parameters. |
| Historical calls executed what? | Successful merge-call frame, initialization, upgrade, slot change, DiamondCut and selector path | Published at actual execution position, retain unknown ranges. The current state or absence of upgrade logs alone cannot prove past state. |
| Is calling or administration allowed? | current chain, wallet, operator permissions, ABI source, target identity, and selector conflicts | Verify before sending. The proxy and authorized account remain the actual call targets. If they change, halt. |

### Wallet interaction

The frontend connects, selects, or adds networks and previews transactions for user signing via allowed wallet interfaces. Querying, source verification, contract identity, and permission hints use the same native API. Inputs are displayed together with type, precision, target address, selector, and expected action. When a contract provides an ABI, the operation address may still be a proxy or authorized account. Action management requires separate confirmation. Identity changes prior to submission halt and trigger a re-preview. Signatures remain in the user's wallet. The backend does not hold user private keys.

Write requirements specify that Core, proxy projection, runtime code, and interaction identifier must remain consistent. Each stage from routing evidence to H must be continuously valid. Immediate rollback updates historical versions, rendering old cursors and old interaction identifiers invalid. Prior to submission, re-read the actual target of direct contracts, proxies, delegates, or Diamonds. Operations are accepted only with supported exact signatures and validated against actual proxy parameters. For transparent proxies and Beacon, verify the `owner()` of the management contract. UUPS simulates upgrades using the actual operator, target, amount, and call data. For regular contracts, reacquire the current target prior to each read, verify code and artifact, then freeze the block hash. Post-write reads also validate the submitted transaction's position on the canonical chain. General ABI entry calls to the management contract must verify actual management privileges and operation parameters. If proxy context is unavailable for validation, the request is rejected. Management actions display the above information for confirmation. Upon confirmation, revalidate the wallet and target, and if the selected block has changed, recheck permissions on the new block.

### Verification by address

1. **Admission.** Browser validates sessions, same-origin, CSRF, mandatory human verification, and rate limits. Programmatic call verifies key scope. Parses network and address, restricts file path, count, byte size, compilation options, and input format. Deduplicates by user and stable request identity. Persists tasks.
2. **Evidence collection.** The verification module directly parses the target deployment, reads the verified genesis, top-level creation, or successful CREATE/CREATE2 frames, creation inputs, and precise runtime. The user-provided transaction serves only as a positional clue. When the selected transaction is precisely matched and tracing is enabled, missing creation frames can be retrieved from the target block. On failure during evidence collection, each attachment ID and block bundle revision is allowed at most one retry triggered by verification cues. If the source or runtime code has not been released, it is reported as unavailable and re-parsed before acceptance. Creation frame extraction does not depend on previously decoded ABI.
3. **Matching.** Use a verified compiler directory and restricted environment to process Solidity, Yul, Vyper, and Geas. Store build settings, sources, construction inputs, runtime, matching levels, verifiable differences, and source mappings. Batch-reuse individual logic with independent per-item results. Provide only bytecode comparisons without entitlement to the address release.
4. **Publication.** Obtain precise code outside of transactions. Within transactions, verify the generation, target attachment identity, code evidence, and deployment version. Match records to the current address binding and process them separately. Retain historical results upon code changes. Prior tasks must not be misattributed to new deployments. Reuse verified artifacts for method localization and source code browsing.
5. **Independent extensions.** Optional external bytecode discovery via code deduplication. Factory-derived consumption leverages existing compiled units and successfully creates evidence. Only a uniquely verifiable match is published. Proxy validation is a standalone native task, verifying the proxy, expected implementation, accurate source code release, and current binding. Post-implementation change, historical success cannot be automatically carried forward.
6. **Remote interaction.** Imports from Sourcify yield only compilation inputs. Public source code release requires separate user authorization and queryable remote operational records. Retains upstream-permitted keyless methods and does not host third-party Etherscan keys. Factory derivation, historical backfill, and revalidation do not inherit outbound consent.

Browser shares tasks under the same user's key. Without a bound key, it incurs and authorizes costs independently. Factory-derived references point to immutable compiled units, file names, and contract names. Source code and ABI are restored only upon document reading. Sourcify outbound delivery first submits intent. After acceptance, it stores service identity and remote ID. During recovery, it retains the ID for lookup, and retains unknown results if acceptance cannot be confirmed. The same entity is identified by actual path and normalized request body. Address casing and metadata filename variations do not create new identities. Operations cease after the final retrieval, and with an ID, a single read-only recovery is permitted. Outbound intents without IDs remain unknown. Late-arriving IDs remain bound to the original task and can still be used for residual read-only recovery after body cleanup. Identity, state, and recovery count are preserved upon capability disablement or service address change.

### Tool interfaces

Native verification, the web app and tools share target selection, compilation, publication and historical results. The agreed Forge and Hardhat 3 source verification workflows retain four actions. Forge uses getabi and Hardhat uses getsourcecode for preliminary checks. Both submit via POST verifysourcecode. checkverifystatus accepts GET and POST. Preserve chainid, form, GUID, queuing, failure and duplicate submission semantics. Preliminary checks must never report borrowed code or proxy references as verification of the address itself. Other queries and proxy jobs use native capabilities. Explicitly define permissions and preliminary lookup prices. See [developer interface cutover requirements](product-scope.md#developer-interface-cutover-requirements) for native proxy jobs, historical GUIDs and billing constraints.

## 15 Ordered state for ENS and DeFi

> Keep checkpoints only for models that depend on prior state. Details and totals share a release version only when they must be computed together.

### Common rules for ordered dependencies

Each model declares a trusted starting point, sorting position, scope, and prerequisite materials. Completed consecutive prefixes can be saved as checkpoints. Upon recovery, verify the identity of the starting point and checkpoints, then read subsequent changes in actual chronological order. When foundational history is insufficient, retain direct facts and independently verifiable current observations. Valid results prior to finalization may be pre-released as needed for product purposes, and must be tied to a specific attachment ID.

When data volume requires it, select a trustworthy checkpoint not later than F, and store recent changes to limit the scope of recalculation. Lightweight models can directly derive from bounded facts without requiring widespread deployment of dual state sets. After a reorg, replay the affected suffix from the still-valid checkpoint. When a source is corrected, reselect the starting point based on the earliest impacted position.

### Three time references for names

Directory facts depend on name discovery, registration records on authority and expiration, and resolution results on target block, forward-backward consistency, and external record validity. Users can first view registration records, then view verifiable resolutions. A name may be discovered without resolution, resolution expired, or unregistered—each representing a distinct state.

Cross-generation registration relationships are established using the registration table and path folding of the time period, preserving the initialization and migration order within the same transaction. Infrequently used names do not need permanent periodic lookup. The background system prioritizes processing active and explicitly required names. Cache display continues to depend on block identity, binding expiration signals, and local expiration times. If the recent interval's binding changes cannot be determined, only time-point observations can be provided and such data cannot be used as a currently trustworthy address.

| Record | How it is produced | When readable, when recalled |
| --- | --- | --- |
| NameDirectory | For protocol configuration validation deployment and registration, discover names from logs or controlled imports. | Do not delete expired directories upon parsing. If off-chain, re-evaluate member eligibility. |
| NameHistory | Fold initialization, registration, migration, encapsulation, parent-child paths, permission, and record changes in transaction order. | Display the covered scope and assigned ownership at a given point. After a historical checkpoint, prior states cannot be assumed. |
| Registration | Verify registrant, management rights, retention, grace period, and expiration dates | Update address parsing separately. Handle field expiration according to its own rules |
| Resolution | Fixed endpoints and hashes, handle restricted gateways and callbacks as needed. Validate canonical chain name consistency in both forward and backward directions. | Source, observation position, and expiration time specified. Unknown treated as unregistered. Failure does not extend previous results. |

API bulk retrieves results from published, limited-page outputs. Background processing is scheduled based on discovery, usage frequency, expiration, and change signals. Expired or explicitly invalidated entries are removed before refresh. Pages do not wait for complete parent history or any external gateway.

ENS renewal triggers re-reading of the resolver and Core logs. If collection progress does not cover the required scope, cancel the current projection, rescan to the target, then resume. Before submitting collection results, verify progress, then attempt to lock required canonical chain positions in sequence. On encountering a branch switch, abandon the current attempt and retry. Known addresses are paginated by non-zero keys. The original resolver address is returned with query results.

### DeFi publication granularity

Select validated protocol configuration, discovery scope, and the same block hash. First discover candidates by position, then batch-read shared state by pool, reserve, or manager. Finally compute based on head position. Preprocess data by fixed-address partitioning, and present results from a single batch together. Protocols do not need to complete computations simultaneously, but details, summaries, filters, and cursors included in the overall view must use the same batch.

Retain six adapter types. Mark as unsupported if identity mismatches or model is unknown. Incomplete findings must not return empty results. Allow display of explicitly labeled partial results, but do not combine amounts derived from each protocol's most recent successful transaction to compute a full total. Legacy versions may still display up to a cutoff position if configuration remains trusted and anchor points are valid. This domain permits recent versions and must not silently switch to waiting only for F.

| Protocol | Inputs for verification and computation | Interpreting results |
| --- | --- | --- |
| Uniswap V2 | Pool identity, LP share, reserves, and total supply | Distinguish between share amounts and corresponding underlying quantities, and the actual redemption outcome. |
| Uniswap V3 | Position and holding relationships, pool and price ranges, liquidity and fees | Display principal, scope, and fees separately, not just NFT quantity |
| Uniswap V4 | Manager, pool, state read, and audited hooks semantics | Locate by pool and position identity. Unknown model marked as not supported |
| Aave V3 | reserves, credentials and their proxy identities, indices, supply, borrowing, and collateral | Debt listed separately. Evidence and underlying entries not duplicated in accounting |
| Curve | Verified pool implementation, LP, and nested expansion relationships | Bound expansion and detection of duplicate relationships. Unsupported pools do not perform inference. |
| Lido | stETH, wstETH, request and claim status | stake, bundle, queue, eligible for withdrawal, already credited, separated |

**Scope of a single release.** Check each address combination, target block and protocol catalog revision together. Confirm discovery coverage, batch shared pool or reserve reads, compute holdings and resolve duplicate claims. Produce the match summary before classification, filtered results and paginated details. Expose only active versions. Recheck configuration, target and actual inputs before publication. A gap for address A must not delay address B. Queries neither compute positions directly on the node nor build a full index on demand for a page visit.

Lido withdrawal claim handoffs and withdrawals are displayed separately. Only the unique `WithdrawalClaimed` event—shared across the same queue, request, and owner—provides the actual recipient, amount, and transaction position. No recipient is inferred when evidence is missing or ambiguous. Requests with confirmed withdrawals from the same source reuse the final state, with each release revalidating the unique withdrawal log. After a handoff, the original claim may be reacquired and ownership rechecked.

## 16 Consensus, chain status and 18 charts

> Block inclusion facts, independent consensus evidence, live windows and historical time buckets each have their own cutoff conditions.

### Consensus and execution requests

Verify the network, root, and execution blocks by referencing a configured Beacon source, storing slot, epoch, proposer, graffiti, operation summary, and source. Provide an overview of independent observation of finalized, justified, synced, and optimistic states with timestamping. Retain basic execution details when indexing is missing. Consensus details arriving late should not alter already verified original transactions.

Verify deposit, withdrawal, exit, merge, and Builder deposit/exit requests by source, sequence, and integrity according to activation rules. List entries are positioned by block and original sequence number. Inclusion does not automatically imply completed execution. Execution-layer withdrawals and beneficiary addresses are queried directly. Network-applicable rules retain Amsterdam slot, BAL commitments, gas rules, and EIP-7708 protocol logs. Integrity and availability of external materials are managed by the evidence collection module.

Consensus state and execution block details share a read snapshot. When the body archive is disabled, blob references within blocks remain queryable. Network configuration `chain.amsterdam_time` fixes the activation duration in seconds, requiring both slot and BAL commitments from that second onward. All roles must match the configuration at registration time.

### Recent and historical data

Block-level statistics are derived from on-chain facts. Real-time TPS is calculated using the total transaction volume within a corresponding time window and the actual time duration. Historical time buckets are organized by UTC half-open intervals and are published only after confirmation boundaries have passed the bucket end and the associated materials are complete. Bucket end determination requires a subsequent time boundary or equivalent completeness evidence and is not based on server time. Buckets with zero blocks also require proof at both ends.

| Metrics and counts | Main evidence | Publication rules |
| --- | --- | --- |
| Total transactions, failed transaction count, average TPS, contract creation count · 4 | transactions, receipts (success or failure), and window time | Track successful top-level creations with new contract addresses in receipts. List internal creations separately, without waiting for full trace. |
| block count, average block time · 2 | Time between consecutively selected blocks and the true parent block | Check the first block’s parent across the segment boundary. Explicitly report an undefined result when no valid denominator exists. |
| Gas usage, gas efficiency, average base fee · 3 | Block fields and applicable fork rules | Store mergeable amounts and weights separately, excluding irrelevant fields |
| Transaction fees, average transaction cost, priority fee, burn fee · 4 | Per-transaction valid price, Gas, and fork rules | Calculate with original precision, differentiating execution and Blob fees |
| Blob Gas usage, average Blob base fee, Blob burn cost · 3 | Blob pricing field corresponding to the block | Not assuming that the Blob payload has been archived |
| ERC-20 transfers, NFT transfers · 2 | events and batch elements that have been verified and meet classification rules | Specify the rule version clearly, defining whether batch elements, minting, or burning are included, and emphasize that they must not be counted as transaction counts. |

Each metric independently computes the affected buckets. Storage key comprises metric, rule version, bucket granularity, and start time, preserving start-to-end block range, input basis, count, mergeable numerator and denominator, and publication time. Hourly to monthly aggregation cannot directly average the hourly bucket averages. Late Token inputs are only supplemented for the relevant two items or affected upper-tier time buckets. Data gaps, uncalculable values, and zeros are explicitly denoted. Trend, year-over-year, detailed, and chart CSV reads use the same versioned bucket. Real-time tail and historical covered portions must not be double-counted.

Snapshots in the historical sequence and overview use a `rule_version`. When only the state root is present and execution evidence is missing, statistical gaps are retained and failure and creation counts must not be zeroed.

## 17 Native queries, pagination and public updates

> Each module on a page can show its actual cutoff. All inputs to a single assertion, list or total must share one target and version.

### Reading published results only

Native REST described via OpenAPI, web usage leverages generated client-side proxy, verification tools operate only at protocol boundary transitions. Public queries first acquire a consistent database read view. A selected network, canonical chain scope, and fixed target are then used to query by domain, position, range, observation, or set. A single page may combine different cutoff points, with values participating in the same formula, same pagination, and same assertion required to share the same target and version. For example, asset details may concurrently display chain head supply and earlier Holder counts, with number verification permitted only using the supply value from the same Holder version.

| Response semantics | Rules |
| --- | --- |
| Canonical view | Provide the selected chain, range boundaries, head, verified finality, and comparable update versions. Publish a concise progress update. Internal node states are retained for the management zone. |
| Domain results | With target height and hash, optionally provide version, range, observation period, integrity, and gaps. Distinguish between complete, partial, pending, missing source, unsupported, and conflicting. |
| Confirmed empty result | Returns only a definite empty set, zero, or non-existence if evidence proves the selected range is complete. Absence of evidence cannot be converted into a regular empty page or explicit 404. |
| Public contract | Large integers use decimal strings. Structured errors provide stable categories, retriable behavior, and well-defined boundaries. Suppress internal exceptions, credentials, address endpoints, and task details. |

**Reads across external calls.** Current precise query first selects a target and closes the database snapshot, then proceeds with rate-limited data collection, and finally initiates a new short transaction to verify the target block and its dependencies. If H has advanced but the original target remains on-chain, it allows returning a clearly labeled observation of the original target. Any request currently bound or about to interact must be rechecked. Upon change, limited retries or termination shall occur.

**Pagination.** Position lists pin the network, filters, range, upper attachment ID, relevant range revisions and last composite position. New blocks and backfill outside the range leave subsequent pages unchanged. Late data within the range requires a refresh if the previous version cannot be preserved. Set cursors pin the release ID. Users can finish paging through a historical version while it remains valid. Reject requests to combine pages when a version is missing, expired or withdrawn. Expensive lists default to cursor-based forward pagination. Existing exact counts still come from the same version’s summary.

**Concurrency.** Change markers advance with the protected current record upon submission. The canonical chain sequence is written only by chain selection proposers. The domain maintains its own version. Merge reads can use either a notified version from a short transaction update or a set of related versions. It is prohibited to treat the maximum sequence number of concurrent transactions as "fully committed prior." Read replicas can only be used when provably at the required release position, initially operating directly on the database. A single request cannot stitch together views from two different replicas.

Current browsing requests use the primary. Replica health, correct chain identity and matching height cannot establish that a particular publication, correction or withdrawal has been replayed. Keep detail, provenance and pagination reads on the primary until the publication position can be verified.

### Logical query structure

```text
View         network, dataset, L, H, F, chain_view_seq, status timestamp
Result       kind, target, coverage, completeness, observed_at, optional release_id
PositionPage fixed filters, [from,to], upper attachment ID, relevant range revisions, last composite position
SetPage      product, scope, filters, release_id, last sort key, expiry
```

Only transmit fields that are meaningful and publicly visible for the result. Cursors are validated or referenced from persisted query context on the server side. Client-provided identity or scope is not trusted. Internal version, leases, and keys are not included in public responses. A committed read snapshot is defined at the consistency timestamp of the request, and no guarantee is provided that the chain has not changed by the time it reaches the browser.

### Typical queries

- **Home page.** A public change stream services all pages. GET homepage may request the minimum seen canonical chain version. Merge concurrent requests of the same version and separately verify waiters' lower bounds. On reconnection, re-read and prioritize branch switch rollback. Upon version lag, implement bounded waiting with explicit retryable timeout. No separate homepage snapshot push channel is maintained. Name expiration and branch switch hints are prioritized.
- **Search and navigation.** Use reverse indices for exact block, transaction, address, contract, asset and UserOperation lookups. Bounded suggestions use available names, labels and catalog versions and show provenance and ambiguity. This avoids maintaining a complete paginated search view for every head. Operators maintain public labels with exact network and object bindings. Legacy short links are simple routes.
- **Developer interfaces.** Support bounded batch balance and code origin, time-based block positioning, beneficiary-based block lookup, withdrawal scope, transaction and internal transaction direction combinations, global log boolean filtering, precise Token state, Holder and programmatic Blob reads. First select a bounded position set, then load large fields. Report completeness of per-source block-level statistical subtotals. Future height estimation uses recent continuous samples with uncertainty marked.
- **Configuration and optional capabilities.** Return network, fork-related capabilities, units, system addresses, and icon identities. Bilingual, theming, copying, and sharing are handled via Web. External ETH pricing is isolated as an optional and independent source with separate timeliness, without affecting synchronization. Native token total supply and uncle lists are not listed as available capabilities for disconnected chains.
- **Errors and expiry.** Out-of-range, materials pending, source unsupported, evidence conflict, cursor expired, quota insufficient, already confirmed non-existent are all assigned to stable types. Status queries provide users with actionable boundaries. Diagnostic details are left to operations.

## 18 Identity, notifications, exports, usage and payments

> Index gaps can be rediscovered. User commands must retain their own identity, authorization scope and outcome. Block replay cannot recover them.

### Identity and authorization boundaries

Browsing is anonymous. Wallet connections, SIWE user sessions, program keys, admin privileges, and payment authorizations are separated. A one-time login challenge binds the site, network, and validity period. Upon successful signature verification, the challenge is consumed and a revocable session is created. A clear prompt is displayed when switching accounts. Program credentials are scoped and authorized, supporting rotation, revocation, and independent limits. Admin actions such as initial setup, role changes, deactivation, session revocation, and reconciliation retain operator identity and timestamp.

Web interface performs session, source, CSRF, and permission validation, with optional human verification and quotas enabled per configuration. Programmatic calls undergo key-based permission checks. Authorization must be re-validated before background execution, ensuring only active and valid grants are honored. Restricted independent roles hold required credentials, while public queries, user task records, and diagnostic logs do not return any credentials.

### Watchlists and notifications

1. Subscribe to account, address, direction, type, private tags, device, and effective version. Recommend using the reliable chain head height observed at intake as the upper bound for exclusion, and begin counting from the next height. Replacement at the same height remains within the exclusion range. If the node is lagging or the head is untrusted, temporarily store the pending entry and display it to the user only after a clear starting point is established. Pause, delete, and re-enable actions are explicitly separated in their effective scopes.
2. For each activity, continuously read events with integrity proofs within the intersection of its effective scope and F, grouped by category and address for batch matching of valid subscriptions without replicating the entire chain per user. New subscriptions, changes, and scan progress must be mutually exclusive or recorded in the same logical order, without skipping newly activated subscriptions.
3. Deduplicate by subscription version, event position and type on-chain, and intent insertion proceeds with transaction completion at the same transactional level. Permanent deduplication of identity does not include release IDs that may change during reconstruction. Pushes are merged at the level of consolidated domain events. Ranges without outbound delivery may also be advanced.
4. Verify version, device, stop conditions, source, and permissions before actual sending. Acquire send authority within the transaction, then invoke the supplier outside the transaction. Upon cancellation, no further authority is acquired. Issued requests cannot be revoked. When the channel supports idempotency, retry using the original identity. Otherwise, timeout records are marked unknown and handled as best-effort delivery. Rebuilding does not reset previously sent records.

### How one gap affects five user operations

Users start watching from height 100. Current F = 106. Regular transactions are fully processed up to 106, token events are completed at 101–102 and 104–106, missing 103. Using global minimum progress would stall regular notifications at 102. Relying solely on F risks missing the token notification at 103.

| User action | How far it can proceed | What to persist |
| --- | --- | --- |
| Independent notification for regular transactions | Can be advanced to 106 | Deduplicate based on watchlist scope and event identity |
| Independent token alerts | Progress continuously to 102. Fix 103 first, then continue. | This input type refers to the contiguous position prior to the effective start point. |
| Export separately the two types of activities for positions 104–106. | Two types with complete scope in request range, exportable | Two versions, confirmation scope, and permissions |
| Merge export 101–106 | Wait for 103 to be filled or explicitly notify the gap | The complete range specified by the user, without silent truncation |
| A notification must include all activities related to this transaction. | Only wait for this merged result with necessary inputs. | Deduplicate based on merge intent, without splitting into multiple erroneous transmissions. |

Identical filtering and scanning positions may share a single match. Delivery eligibility and progress remain independently tracked per device. Consecutive empty blocks can be advanced up to 64 heights at once, pausing upon encountering gaps or activity. At export acceptance, fixed request ranges, final confirmation upper bound, version, filtering criteria, and download permissions are specified. Historical exports with confirmation undergo independent validation of the canonical chain F and scope integrity, independent of current term or latest head, and export halts during safe stop periods. Revision numbers are allocated serially by phase, with separate comparisons of the highest revisions within Core and Token within the interval. Short transactions are segmented for reading, retaining required versions or a fixed set of verifiable positions, with eligibility rechecked prior to task completion. Reversion of older versions immediately terminates the process. Download permissions, validity period, and result eligibility are revalidated during download. Chart CSVs use the selected bucket version directly.

### Usage, payments and outbound delivery

| Operation | Local commit | External calls and recovery |
| --- | --- | --- |
| Paid queries | After authentication, rate limiting, and parameter validation, record price versions and quota reservations based on account, operation, request ID, and request content. | Settle each qualifying success once. Release the reservation on failure and reconcile unknown outcomes first. If a charge succeeds but the response is lost, look up the original request in the ledger. Reject reuse of the same ID with different content. |
| Top-up | Fix payment network, asset, amount, recipient, account, and duration by intent ID. Validate EIP-3009 or Permit2 authorization against supported configurations. | Unknown retention after broadcast. Verify using original execution identity, prohibit initiating a new transaction. Intention expires without erasing accepted payments. |
| Confirmed credit | Verify payment chain settlement and its one-to-one correspondence with intent, ensuring uniqueness of the payment network and settlement identity. Record entries and balance changes align with transactional events. | Duplicate acknowledgments return existing results. Manual corrections append independent transaction records. Users can view balances, invoices, and payment histories. Administrators can filter and verify aggregated data. |
| Publishing verification materials | User explicitly authorizes the target site, materials, and operations, with submission and compilation separated. | Use the original operation query result. If the upstream cannot confirm effectiveness, retain unknown. Prohibit re-outbound delivery via historical replay. |

Free native capabilities, paid developer operations, and tool preliminary lookups and submissions each define permissions and pricing. Operational keys are exempt from credit consumption under policy but remain subject to scope and limits. The ledger retains the price and outcome at the time of transaction execution and does not recompute with new prices.

The independent x402 execution service retains eight entry points. GET endpoints provide `/supported`, `/metrics`, `/healthz`, and `/readyz`. POST endpoints provide `/verify`, `/settle`, `/result`, and `/progress`. The service independently holds payment network connectivity, signing capabilities, authorization usage records, and settlement logs. The browsing chain's F does not replace payment chain confirmation. Even when both point to the same network, browsing chain reorgs cannot directly modify account balances.

## 19 Physical layout, deployment and disaster recovery

> Combined and split deployments share durable data and commit semantics. The runtime can isolate resources. Recovery trusts only committed records.

### Initial physical layout

| Access path | Preferred layout | Avoid |
| --- | --- | --- |
| Continuous interval, block-level details | The fact table is segmented by height, with transactions and sub-position organized within each block. The canonical chain map is uniquely positioned by height. | Each domain maintains its own set of writable canonical chain flags. |
| Direct hash lookup | An independent narrow-positioning table locates all known positions by block hash or transaction hash, then intersects with the canonical chain view. | If the height is unknown, scan all historical partitions or use transaction hash coverage for multiple inclusions. |
| Addresses, contracts, topics, and directions | A narrow reverse lookup index sorted by query subject and composite position. First select a page position, then retrieve the large field. | Deep pagination for popular addresses, copy all receipts and log bodies |
| Historical balances | Lookup most recent evidence by address and reverse-positioned index, with independent indexing to locate coverage interval. | Store the same balance per address per block, or perform forward summation per block. |
| Sets and statistics | Object + release ID locates summary. Members paginated by version and sort key. Statistics aggregated by time bucket. | On request, perform a full historical verification progress scan or aggregate all member data. |
| Large payloads | Core materials and essential execution facts are durably preserved. Optional Blob body is managed jointly by object archiving and database manifests. | Cache expiration results in permanent loss of committed historical capability |

The base table is partitioned by height, but this does not imply that all reverse lookups use height as their first column. Frequent address and global hash queries are independently optimized based on actual access keys. Raw large fields are separated from high-frequency lists. Individual hot contracts are separately validated for read page count, disk amplification, write log volume, and background merge pressure. Partition width and whether further storage splitting occurs are determined by empirical measurement.

### Deployment and fault isolation

Recommend starting with a single codebase and a unified logical database. Common execution groups include query and command attachment, node data collection and canonical chain write, indexing and collection computation, compilation and external data retrieval, background maintenance, and notifications. These can be co-deployed. Compilation and untrusted external inputs remain in a restricted environment. Transaction execution is isolated. No requirement exists for a separate process per domain.

- A single chain selection writer operates at any given time, with a standby writer taking over via database lease generation. All chain selection submissions must be re-validated for generation and validity within a transaction. Both processes believe they are active, and thus no submission is made by a stale writer.
- Parallel computation work with takeover requirements acquires bounded leases by segment, object, or batch. Database operations do not include network waiting. Regular releases begin protection from their own target as specified in Section 10, without acquiring a global chain view lock. Multiple objects of the same type are sorted by stable key.
- Each role obtains only the node permissions, build environment, outbound access rights, and keys it needs. Both aggregated and split deployments use the same submission protocol and data. Cache and notification failures degrade to database polling without affecting correctness.
- Readiness is divided into process liveness, writeable database availability, basic browsability, domain coverage, and external dependencies. Historical data prior to genesis does not block recent reads. When upstream sources are unreliable, retain the last known view and timestamp. Outbound delivery is paused when current interactions and dependencies involve uncertainty.

### Lifecycle and startup requirements

- The same runtime component supports `serve --roles=all` and decomposed deployment. The list, dependencies, database, role permissions, readiness, and exit semantics remain consistent. Payment execution remains isolated. Redis, NATS, and Trace display caches can be cleared. After disconnecting from the notification system, changes can be re-detected from the database.
- Start by validating network instance, database schema, role configuration, and required sources before enabling corresponding capabilities. In the absence of a trusted F, strictly confirm that business operations remain within verifiable boundaries. When no archival sources are available, explicitly document the gap. Previously completed history can still be read offline.
- Exit: first remove readiness and halt order intake, conclude short transactions, save progress for resumption. Only after external requests have settled and operational identities can be verified, return the lease. Abnormal exits rely on expiration and new generation takeover, not on graceful exit execution.
- Exposes only service capabilities and timestamps. Displays management zones by network and domain, showing current responsibilities, source capabilities, effective boundaries, latest version, blocking reasons, pending operations, and audit-tracked remediation entry points.

### Recovery sequence

First, restore database and network binding, then verify the canonical chain endpoint, attachment history, finality, and object list. Next, acquire a new lease, cross-check external payments and outbound delivery records, and resume pending tasks. Finally, rebuild the drop-index and cache. After restoring from historical backups, do not use retroactive F to override existing trusted anchors, nor should old cursors and old leases be reactivated in the new instance. The data set is assigned a new instance identity. Existing writers must be isolated first. Cross-recovery retention includes all prior payments, deduplication, and message identities. Operations remain disabled in the absence of the latest external reconciliation evidence.

Long-term backups include audits and ledgers, irrevocable observations, archival manifests and contents, verification materials, and release justifications. Periodic drills for independent recovery and switchover are required. Before purging old versions, verify ongoing usage by readers, tasks, exports, audits, and archival references.

### Operational metrics

Head-to-attachment distance, earliest public height, block gap age, remaining time to collect input evidence, per-domain continuous coverage and latest effective version, unprocessed work load and net catch-up speed, release rejection reasons, reorg depth and switch duration, query scan row count, write database pressure, pending payments and send results. Aggregate by domain and error category, avoid creating metric series by address or transaction hash.

## 20 Walkthrough from cold start to correction of the same block

> Follow one chain, one holder list and one late Trace job. Each step shows what readers can see.

A and B represent different branches. Blocks 7 and earlier are identical. Assuming the token satisfies complete discovery requirements, the total supply is 100, and balances remain unchanged outside of the transactions listed, except as otherwise noted. Step 1 only knows recent facts. Step 2 fulfills the condition for establishing a complete ledger. Intermediate processing times are omitted.

| Time | Public canonical chain | F | Trace coverage | Holder version | Observable result |
| --- | --- | --- | --- | --- | --- |
| 1 · Recent range opens | 6–9a | 6 | 6–9a | None yet | Blocks 0–3 are ready, but 4–5 are missing. The first funding event since genesis is still unknown. |
| 2 · History connects | 0–9a | 6 | 0–9a | 4 · 2 holders | Backfill and the required historical indices are complete. X holds 40 and Y holds 60. |
| 3 · Append 10a | 0–10a | 6 | 0–9a | 4 · 2 holders | X transfers 10 to Z. The transaction is visible while its trace is pending. The holder list stays unchanged. |
| 4 · Same-height reorg | 0–10b | 6 | 0–7 | 4 · 2 holders | The common ancestor is 7. Blocks 8a–10a leave the canonical chain. Reject any late trace for 10a. In 9b, X transfers 40 to Y instead. |
| 5 · Finality advances | 0–11b | 9b | 0–10b | 4 · 2 holders | Block 9b on the new branch is eligible for post-finality computations. Eligible notifications can go out. A strict first-funding answer still needs the trace for 11b. |
| 6 · New holder list | 0–11b | 9b | 0–11b | 9b · 1 holder | Verification finishes for the new target. Y holds 100. Switch the list, supply and count together. Z never appears on the new branch. |
| 7 · Same-block correction | 0–11b | 9b | 0–11b | Revalidate and revert to 4 · 2 holders | Classification evidence is unreliable from 8b onward. Keep the canonical chain intact and withdraw the 9b list and related metrics. Do not automatically resend messages. |

**Check three points in time.** At step 3, publication of a new transaction can proceed before Trace completes. At step 4, users see different transactions at the same head height. At step 7, domain data must be withdrawn even though the canonical chain and finality remain unchanged. A single progress height would misrepresent at least one of these cases.

**Existing cursors.** At step 4, ordinary position pages confined to 0–7 can still load. Lists covering 10a require a refresh. At step 6, a user who opened the list for target 4 before the switch can finish paging through it. At step 7, reject requests for withdrawn version 9b. Never serve its second page from the list for target 4.

### Database changes across the seven steps

| State | How do key records get modified? | Publications to reject |
| --- | --- | --- |
| Attachment history | 0–3 contain only PreparedRange. To add 4–5 and attach continuously to the left, L can then sequentially descend from 6 to 4 and 0. | Outbound delivery of unattached 0–3, or execution ordering inferred from submission timestamp |
| Append 10a | Assume the Anchor for 10a is (10,a,42). The Trace task records it. The current roster points to R1, with a target of 4. | Updating the R1 count or members from the X→Z log alone |
| Replace 8–10 | Close old attachments, register (8,b,43), (9,b,43), (10,b,43). Here, 43 is the same batch ID, each associated with a height-synthesized attachment identity. Trace coverage extends to 7. | Register the current Trace fully with (10,a,42). Late-origin frames may be retained under identity 10a. |
| Advance finality | Append 11b and advance F to 9b. Select classification revision 12 for target (9,b,43). Write the members and summary for candidate R2 first. | Incomplete candidates, cross-target balances, or lack of complete discovery rule-based precision aggregation |
| Adopt the new version | Reverify target, classify 12, prior version R1 and ownership, switch ActiveRelease to R2. R1 remains readable in currently supported legacy queries. | Reading the count from R2 and the second page from R1 |
| Correct the classification | Revision upgraded to 13, with eligibility criteria effective from 8b onward. R2 immediately loses eligibility. R1, if confirmed unaffected, may be reselected. R3 is generated according to the new criteria post-fix. | A late R2 based on old revision 12, or automatic reinstatement of R2 solely because underlying coverage recovered |

**Three simultaneous answers.** At step 5, an address can query its token balance at 11b. The holder list still shows two members as of block 4. Subscription categories complete through 9b can generate notifications. All three answers are valid, and none establishes the progress of the others.

### When a transaction hash reappears

If a transaction from 10a is later reincluded in 11b, hash reverse lookup will return two positions. The original receipt, call frame, revert, logs, and fees are anchored to the original position. A new execution revalidates the evidence. Current queries are interpreted at the 11b position, while historical queries can still resolve the 10a position. No recompilation of source code under identical conditions is required. The current deployment must be reverified. This behavior is independent of balance changes for example tokens.

## 21 Design validation, implementation order and costs to measure

> Use testable behavior as the acceptance criterion. Existing checks cover simplified models and some lock interleavings. Real workloads, the complete SQL implementation and operational recovery still need independent verification.

### Design validation and limitations

The architecture review ran two groups of in-memory models. The first used 64 fixed seeds and 320 operations per seed for a total of 20,480 operations. Each step checked the canonical chain, attachment identities, completed ranges and selectable versions. Additional checks covered A → B → A and rejection of changes crossing F. The second group enumerated branches, branch switches, coverage, notifications and repairs. Neither group found violations of the conditions tested. Database experiments are listed separately.

- **Database experiment.** Two sessions used an isolated temporary PostgreSQL 19.0 instance with synthetic selected positions 0–1,000, a chain view, input versions and one publication record. The experiment protected either the chain-wide row or specific positions to test mutual exclusion during updates, branch switches and same-hash corrections. It checked only [row lock compatibility](https://www.postgresql.org/docs/19/explicit-locking.html) and specific interleavings. Nonblocking probes do not measure throughput. See [PostgreSQL transaction isolation](https://www.postgresql.org/docs/19/transaction-iso.html) for isolation-level limits.
- **Branch identity.** With initial L ranging from 0–3 and H from 5–9, the review enumerated 94,950 combinations of selected subranges, left extensions, common ancestors, reattachments, shorter chains and returns to the original branch. Checking every attachment ID in the range agreed with checking only the final attachment ID. Checking only hashes incorrectly admitted stale jobs when the original branch returned.
- **Branch replacement and catch-up.** Across 34,580 small-chain configurations, aligning the overlap before appending batches produced the same result as selecting the entire new chain directly. The model assumed verified candidate paths and did not check whether the upstream source selected the correct chain.
- **Coverage.** The review enumerated 8 heights, all combinations of complete and missing data and 36 nonempty subranges, yielding 9,216 cases. Checking only the target position would have incorrectly declared completeness in 2,815 cases. Counting gaps before the query start would have blocked valid answers in 1,291 cases. These counts do not estimate production probabilities.
- **Notifications and repairs.** Across 46,080 combinations of subscription start, finality and category coverage, advancing through contiguous ranges after activation agreed with checking each event. Enumerating two truncations and an earlier publication target at heights 1–12 yielded 1,728 combinations. Retaining only the last truncation incorrectly admitted 286 stale results. This check concerns old results that have yet to be revalidated.

In the two-node experiment, task publication protecting the canonical chain blocked head attachment and left attachment. After modifying to protect the selected position at height 900, head attachment at 1,001, finalization progression, and replacement of 998–1,000 could proceed. Expected mut exclusivity occurs when replacing a protected position or modifying protected inputs. The experiment only covers these intersections. Production load still requires individual validation.

Model assumes candidate paths have been verified. It does not validate node authenticity, transaction isolation interleaving, domain rules, remote retention, or actual throughput. Additionally, it requires testing whether the persistence layer maintains the same behavior under these conditions.

### Acceptance scenarios by stage

The following table categorizes seven acceptance scenarios by design dependency. Task numbers, responsibilities, and dependencies are governed by [P81 work item](../../plans/P81-backend.md#work-items). Actual validation results and constraints are detailed in [Implementation Evidence](../../plans/P81-backend.md#evidence).

| Group | Deliverable | Required behavior |
| --- | --- | --- |
| 1 | Block bundles, canonical chain mapping, and minimal query | Process the same chain in sequence, random order, or with breakpoints and resume transmission to achieve consistent facts. Missing any single block prevents progression. Recent reads remain usable. |
| 2 | Real-time head tracking, finality, orphan blocks, and write attach takeover | High-sync block swaps, shortening, A → B → A, node lag, F conflict, old lease submission. Concurrent reads can only see the complete old or new version. |
| 3 | Continuous evidence collection, interval coverage, Trace, state differences, and offline balance | With materials available, full historical backfill is achieved. Disconnected nodes remain queryable. A single gap affects only the proofs that must traverse it. The first funding event does not appear prematurely. |
| 4 | Token and Holder are released as the first sample set. | Zero-change interval, no event changes, upgrades, batch failures, large asset pagination, same-block corrections. No full historical aggregation for user count queries. |
| 5 | smart contracts, verification, ENS, NFT, account abstraction, DeFi, statistics and blobs | Late materials only affect results that are impacted. Different domains can independently pause and rebuild. All public conclusions include a timestamp and rationale. |
| 6 | Identity, tool APIs, export, notifications, usage and billing | Preliminary lookup and authorization are consistent. No repeated deductions, no unauthorized outbound delivery, even in cases of repeated requests, recovery, timeouts, or unknown external state. |
| 7 | Full historical and recent parallel pressure, two deployment strategies, and disaster recovery | Compare visible outputs from the same input, record the net pursuit speed, write and recovery pressure, number of rows affected by branch switches, and query long-tail performance. |

### Three load experiments

1. **Verify the cost of canonical chain submission.** Under identical suffix lengths, vary address activity count, derived data volume, and published asset count. Verify that records of branch-switch transactions change only with replacement height and minimal metadata coverage. Interleave with processes currently reading, submitting, correcting, and taking over. Ensure shared counting, progress rows, and interval merging do not again block unrelated writes.
2. **Historical verification can catch up.** Measure attachment rate, evidence collection rate, recoverable storage increment, and net digestion speed using representative large blocks, complete traces, state differences, and authentic source-of-truth quotas, with real-time traffic injection. Define capacity and degradation boundaries. Compare the first full answer time for a scenario with only a single block of facts versus one that pre-establishes trusted checkpoints for a specific protocol.
3. **Verifying the set of released evidence incurs write cost.** Fixed target asset. Expand chain historical depth and candidate set size. User count and first-page access plan should remain stable. Quantify the cost of full-scale reconciliation, segmented reuse, error correction, and version retention. If bottlenecks shift to nodes or write libraries, adjust reconciliation frequency and segmentation strategy without reducing evidence requirements.

### Parameters to measure or confirm

Recent launch window, maximum auto-replace depth, resource share allocations, archival retention period, version retention duration, Holder release intervals and per-asset caps require real-world load determination. Operations with no verifiable finality are paused, and fixed confirmation thresholds are not assumed by default. Watchlist notifications are recommended to start from the chain head observed at subscription time. None of the above claims production environment validation.

### Required cross-module scenarios

- When one height is backfilled, positive facts, negative assertions, pagination and outbound delivery in that range change according to their respective guarantees. A complete result with 0 rows can advance coverage. Missing inputs cannot.
- When the canonical chain is handed off to a backup process, interleave the previous publisher, previous writer, and correction transactions. Explicitly verify that irrelevant appends are submittable, conflicting targets are not re-adopted, and old leases cannot take effect.
- Fixes two different starting points consecutively, ensuring old results are not revived due to a later second starting point. The new rule retains the previous correct result when displaying information.
- Restart when candidate writing is incomplete, branch switch submission is complete but response is lost, notification is sent but acknowledgment is not received, or payment is broadcasted but not credited. After recovery, proceed only with the same operation or enter verification. Do not blindly retry outbound delivery.
- Shut down the node and all caches, verify the complete history, uncompleted intervals, active versions, and diagnostic results. Compare identical inputs for merge and split deployments. Business outputs and irreversible operation identities must remain consistent.

## 22 Architecture mapping for all 138 product decisions

> Each approved product ID and definition has an owner, minimum dependencies, publication requirements and dependencies that can be removed.

Lookup by [product definition and adjustment rationale](product-scope.md#all-138-product-decisions) via ID, group by [acceptance ownership](../../plans/P81-backend.md#product-coverage). The main responsibility column points to the implementation section. All features involving branches, permissions, or outbound delivery are subject to general release and authorization rules.

[A Home, search and browsing scope](#a-home-search-and-browsing-scope) · [B Blocks, consensus and blobs](#b-blocks-consensus-and-blobs) · [C Transactions, calls and account abstraction](#c-transactions-calls-and-account-abstraction) · [D Addresses and history](#d-addresses-and-history) · [E Tokens and NFTs](#e-tokens-and-nfts)
[F Contract identity and interaction](#f-contract-identity-and-interaction) · [G Source verification](#g-source-verification) · [H Name services](#h-name-services) · [I DeFi](#i-defi) · [J Statistics and charts](#j-statistics-and-charts)
[K Accounts, subscriptions and administration](#k-accounts-subscriptions-and-administration) · [L Developer interfaces](#l-developer-interfaces) · [M Usage and payments](#m-usage-and-payments) · [N Synchronization and operations](#n-synchronization-and-operations)

### A Home, search and browsing scope

[Product definitions and trade-offs](product-scope.md#a-home-search-and-browsing-scope)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| A01 | **Recent blocks and transactions on the home page** Displays on the homepage the attached head, recent blocks, transactions, fee entry, and last update time. | Queries and public updates · [§17](#17-native-queries-pagination-and-public-updates) | Selected block and base transaction positions | Return under the same read view, re-fetch on hint | All derived calculations completed |
| A02 | **Chain status, node height and sync progress on the home page** Publicly expose the earliest verifiable block, attached head, confirmation position, and update timestamp. Detailed node diagnostics are restricted to administrators. | Canonical chain · [§07](#07-head-tracking-finality-and-recovery) | L, H, F, observation point | Display only available fields without revealing node diagnostics | History attached to genesis |
| A03 | **Live home page updates and the public event stream** The public stream only commits changes via hints. Lost-reconnection immediately reverts to the current view, allowing merging of regular updates. Reorgs and name expiration are prioritized. | Queries and public updates · [§17](#17-native-queries-pagination-and-public-updates) | Submitted changes | Merge-compatible, re-fetch on disconnection. Withdrawal priority. | Site-reliable replay |
| A04 | **Dedicated home page snapshot stream** Retain automatic updates on the homepage. After shared refresh is available and direct dependency validation is confirmed, remove `/home/stream`. Clients shall use public hints and a single query. | Queries and public updates · [§17](#17-native-queries-pagination-and-public-updates) | Public change hints and homepage queries | After removing the dedicated channel, continue using the public stream. | Construct a snapshot by subscriber |
| A05 | **Exact search and direct navigation** Direct to height, block hash, transaction hash, address, contract, asset, and supported UserOp hash. List candidates on conflict. | Search and tags · [§17](#17-native-queries-pagination-and-public-updates) | Precise identity and reverse position lookup | Reach directly or list conflicts based on coverage scope | Link directory complete |
| A06 | **Name, label, token and NFT suggestions** Return only limited candidates with source and address indications. Names and symbols may overlap. | Search and tags · [§17](#17-native-queries-pagination-and-public-updates) | Directory and public labels by version | Limited candidates imply source of truth. | Latest full-network parse |
| A07 | **Public labels and operator maintenance** Retain operational tags, public display, and maintenance. | Label management · [§17](#17-native-queries-pagination-and-public-updates) | maintain permissions, network, objects, and copywriting | Audit passes and is submitted for effect. Revocation operates similarly. | Name, transaction, or verification completed |
| A08 | **Historical browsing, partial coverage and cold starts** Expose a continuously browsable interval. First attach recent branches, expand history to the left, and treat disconnected segments as preparatory only. | Canonical chain · [§06](#06-cold-start-and-historical-backfill) | Complete adjacent block bundle | Atomically move L or H, explicitly specifying a continuous range | Full history and all derived data ready |
| A09 | **Pagination, snapshots, empty results and refresh** Position list fixed within a range and upper bound hash. Dynamic set fixed to a release version. Prioritize next page. Total count already present remains displayed. | Query · [§17](#17-native-queries-pagination-and-public-updates) | Attached interval, filtering, upper-bound attached identity or result version | Revisions within the range must be checked. External additions shall not redraw old pages. | version unrelated to the global chain |
| A10 | **Chinese and English, themes, copying and sharing** retain language, follow system theme, links, precise units, code replication, accessibility and address QR codes. | Web Routing · [§17](#17-native-queries-pagination-and-public-updates) | Public configuration or corresponding link | Front-end presentation or redirection. Read access managed with separate authentication. | Indexing or compatibility query engine |
| A11 | **Chain identity, capability indicators and local icons** Retain chain name, unit, available capabilities, system address, and icon matching by network and contract whitelists. | Public configuration and routing · [§17](#17-native-queries-pagination-and-public-updates) | Network binding, public configuration, and frontend routing | Display based on configuration or permissions | Business indexing task |

### B Blocks, consensus and blobs

[Product definitions and trade-offs](product-scope.md#b-blocks-consensus-and-blobs)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| B01 | **Block lists, details and transactions** Browse head fields, parent chain, position, time, fee recipient, gas, block transactions, and original identity by height or hash. | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | Complete block bundle, base position, and current chain selection | Switching with the canonical chain. Query previously attached orphans by hash. | Trace, Blob payload, ABI, or statistics |
| B02 | **Canonical blocks, orphans and confirmations** Retain the canonical chain, query orphans by hash, Safe, Finalized, and confirmation count. | Canonical chain · [§08](#08-reorgs-and-catch-up-after-downtime) | Current attachment, historical and F, Safe | Distinguish exited and still selected by hash, list confirmation count separately. | Permanently replicate the latest identity |
| B03 | **Withdrawals by block and address** Retain on-chain and address withdrawal lookup queries. | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | Complete block bundle, base position, and current chain selection | Switching with the canonical chain. Query previously attached orphans by hash. | Trace, Blob payload, ABI, or statistics |
| B04 | **Genesis accounts and allocations** Retain browsing and source of truth for verified genesis distribution. | Genesis index · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Genesis identity and complete allocation verification | Independent verification completed, clear usable scope established. | Full historical balance index |
| B05 | **Fork fields, fee rules and protocol transfers** Retain Amsterdam's slot, BAL commitment, applicable gas rules, and EIP-7708 protocol logs. | Bundle preparation · [§05](#05-node-evidence-prefetching-and-bundle-preparation) | Rule version, activation timestamp, and original fields | Base fields follow the block. Full BAL verified separately. | All historical data supports the same fields |
| B06 | **Beacon block links and consensus details** Display for a block with evidence: slot, epoch, proposer, root, graffiti, operation summary, and source. Allow late arrival. | Consensus and Requests · [§16](#16-consensus-chain-status-and-18-charts) | Consensus network, execution identity, and root | Supplement independently after matching | Block execution blocking |
| B07 | **Consensus network overview** Retain the most recent finalized, justified, synchronized, and optimistic observations along with their timestamps. Clearly prompt upon expiration. | Consensus and Requests · [§16](#16-consensus-chain-status-and-18-charts) | Trustworthy source and timestamp | Indicate expiration and observation status item by item | All historical consensus blocks |
| B08 | **Execution request lists and details** Retain deposit, withdrawal or exit, merge, Builder deposit and exit categories, validate by block, distinguish between included and successfully processed. | Consensus and Requests · [§16](#16-consensus-chain-status-and-18-charts) | Effective rules, request order, and block-level evidence | After full verification, list results separated from processing outcomes. | Waiting for all execution results |
| B09 | **Blob transactions, indices and versioned hashes** Retain Blob metadata, versioned hash, and transaction associations. | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | transaction position and versioned hash | Block-attached public disclosure | Archival body |
| B10 | **Blob previews, downloads and archival** Retain verified archival coverage, login preview, and download. Also retain programmatic body retrieval protected by cryptographic keys. | Blob · [§05](#05-node-evidence-prefetching-and-bundle-preparation) | Archival | After list verification, provide access based on session or key-based permissions. | Wait for historical progress before collection |
| B11 | **Block short links** Retain old block links. | Web Routing · [§17](#17-native-queries-pagination-and-public-updates) | Public configuration or corresponding link | Front-end presentation or redirection. Read access managed with separate authentication. | Indexing or compatibility query engine |

### C Transactions, calls and account abstraction

[Product definitions and trade-offs](product-scope.md#c-transactions-execution-and-account-abstraction)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| C01 | **Transaction lists, details and receipts** Retain hash, sender and receiver, amount, position included, nonce, type, status, confirmation, and orphan block annotation. | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | Complete block bundle, base position, and current chain selection | Switching with the canonical chain. Query previously attached orphans by hash. | Trace, Blob payload, ABI, or statistics |
| C02 | **Fee breakdowns, access lists and blob parameters** Retain applicable fields, valid prices, burn, fee cap, and original bytes for Legacy, 2930, 1559, Blob, and authorized transactions. | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | Complete block bundle, base position, and current chain selection | Switching with the canonical chain. Query previously attached orphans by hash. | Trace, Blob payload, ABI, or statistics |
| C03 | **Transaction actions and method summaries** Immediately display external transfers, creations, calls, and observed token events. Method name includes rationale. Insufficient evidence displays selector. | Transaction explanation · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Receipts, inputs, and identified forms | Show determinable actions first, retain original selector | Execute explanation all ready |
| C04 | **Raw input and event logs** retain original input, Topics and log positions | Block bundles and the canonical chain · [§03](#03-canonical-chain-block-bundles-and-execution-positions) | Complete block bundle, base position, and current chain selection | Switching with the canonical chain. Query previously attached orphans by hash. | Trace, Blob payload, ABI, or statistics |
| C05 | **Decoding calldata, event parameters and call results** Indexing generates only precomputed events and positions for filtering. Details are decoded at execution time using the effective ABI, code, and proxy relationships. Ambiguities retain candidates and original values. | Execute explanation · [§14](#14-contract-identity-proxies-verification-and-interaction) | position, raw bytes, execution context, and applicable ABI | Only explain verified fields. Show ambiguity in original text. | Current ABI replaces the previous identity |
| C06 | **Failure reasons, custom errors and revert data** Receipts display results first. Details on errors, rollback data, and custom errors are provided only as needed. Clearly indicate unknown when evidence is insufficient. | Execute explanation · [§14](#14-contract-identity-proxies-verification-and-interaction) | position, raw bytes, execution context, and applicable ABI | Only explain verified fields. Show ambiguity in original text. | Current ABI replaces the previous identity |
| C07 | **Call trees and internal transactions** Transaction details trigger an on-demand call tree expansion. Retain continuous trace collection and indexing with support for historical reverse lookup. | Execute indexing · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | The complete call context and rollback relationship of the transaction | Expand by transaction position | All address indices completed |
| C08 | **Transaction state changes** Display full differences on-demand in the transaction page. Offline balance, execution identity, and proxy-required state changes continue to be pre-fetched. | State diffs · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Complete target divergence and context | After block-level verification, expansion is permitted. | Balance full history and call tree already decoded |
| C09 | **EIP-7702 authorization details** Preserve authorization order, signature status, and effectiveness outcome. | Delegation and Execution · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Original authorization order and execution evidence | Publish intent with the block. Prove its effect separately. | Infer activation directly from signature |
| C10 | **Pending and queued transaction pools** Display per-node pending and queued snapshot entries, sources, and expiration statuses, retaining only recently observed ones. | Transaction pool observation · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | A single-source, once-effective pool observation | At a given point in time, expired entries are removed. | Historical transaction pool replay |
| C11 | **Pending transaction replacement history** Retain replacement, replaced, and original retention windows. | Transaction pool observation · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Same node, adjacent valid observation, sender and nonce | Independent clock and expiration, already includes determination by the canonical chain | Backfill, reorg replay of pool state |
| C12 | **ERC-4337 operation details and breakdown by transaction** Retain support for the EntryPoint and full operation bundle details. | Account Abstraction · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Entry points, transactions, and corresponding logs | Verification of a single transaction is sufficient for display. | Waiting for full-network scan |
| C13 | **UserOperation lists, address pages and search** Supports configured entry points and covered intervals. Global lists and address indices can be deferred. Transaction-level display can be prioritized initially. | Account Abstraction · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Supported entry scope and block-by-block verification operations | Index and list by coverage | Irrelevant entry or full history Trace |
| C14 | **Token transfers and approval events by transaction** Retain transfer, authorization, mint, burn, and batch events. | Asset event · [§13](#13-assets-nfts-and-holder-publication) | original position, form, and classification evidence | Transactions, addresses, and asset pages share the same position. | Holder, metadata |

### D Addresses and history

[Product definitions and trade-offs](product-scope.md#d-addresses-balances-and-event-search)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| D01 | **Address overview and current ETH balance** Retain address type, balance, nonce, code hash, watched blocks, name, and copy. Use the same precise hash for reading. | Precise state read · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | An account, code, and nonce tied to a single endpoint hash | Point lookup indicates the watched position. Name is otherwise specified. | Historical balances, name resolution |
| D02 | **Historical ETH balance lookups** Parse historical balance by block hash, retain local read-only queries and unavailable states. Current balance routes through D01. | Balance change index · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Effective baseline, coverage of changes to target, conflict detection | Local-only read, with chain selection determined by actual evidence used | Node online, full-chain trace, and balance derivation from parent block |
| D03 | **Offline balance guarantees at arbitrary historical heights** Continues to support offline queries within the scope having authenticated baseline and complete change coverage. | Balance change index · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Effective baseline, coverage of changes to target, conflict detection | Local-only read, with chain selection determined by actual evidence used | Node online, full-chain trace, and balance derivation from parent block |
| D04 | **Address transactions, direction and creation relationships** Supports outbound, inbound, self-transfer, creation, and execution result displays with interval and position-based pagination, and transaction jump functionality. | Address and index creation · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Selected transaction position and actual role | Paginate by direction and position. Self-rotate counts only once | All internal calls have been completed. |
| D05 | **Full internal transaction history by address** Retain the ability to look up historical internal transactions by address. | Execute indexing · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | call frame, participating address, valid period | A complete list requires contiguous coverage of the selected range | Reverse requirement: users must first lookup the address. |
| D06 | **First funder and funding transaction** Retain the first funding event, sending address, and source transaction. | Address index · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Valid EOA, Core and Trace from genesis to the same selected H | Look up the earliest eligible record by position and verify the complete scope. | A separate global first-funding pipeline |
| D07 | **Contract creator, creation transaction and genesis origin** Provide evidence of genesis, top-level, or internally generated blocks. Coverage requirements must be met for the first instance, sole source, and any completely unlocated case. | Address and index creation · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Genesis proof, top-level creation, or successful internal frame | First, serve the located. If unique or no result, verify the scope. | Address already has source code |
| D08 | **Address logs, block ranges and topic filters** Retain addresses, start and end heights, Topic0–3, system logs, exact values, save links and original events. | logs · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | position, address, and theme. Scope integrity and scan budget | Raw index pagination, global boolean conditions bounded | ABI, Token Classification |
| D09 | **Filtering by event name and parameters** Retain names, signatures, index parameters, and original topic filters. Preserve filtering by defined ABI evidence when historical ABI evidence exists. | Historical event definition · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | ABI ownership, signature, and matching position at that time | Index by effective definition. Directory count by version | Full-parameter pre-decoding |
| D10 | **Event name catalog across all historical ABI versions** Retain the event catalog and counting rules for cross-history ABI. | Historical event definition · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | ABI ownership, signature, and matching position at that time | Index by effective definition. Directory count by version | Full-parameter pre-decoding |
| D11 | **Current delegated account and target code** Retain current authorization target, code, and interaction eligibility. | Delegation and Execution · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Delegated flags and target code with the same hash | Current point lookup, pre-verification before interaction | Complete authorization history |
| D12 | **Delegation, redelegation and revocation history** Display verified effective records. Can only certify that the submission timestamp matches the authorized record and cannot be construed as a timeline of effective times. | Delegation and Execution · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | Authorization order and actual execution outcome | Timeline of effective times based on effective coverage | Treat original authorization as executed. |
| D13 | **ERC-20 and NFT transfers by address** Retain ERC-20, 721, and 1155 token address transfers and directions. | Asset event · [§13](#13-assets-nfts-and-holder-publication) | original position, form, and classification evidence | Transactions, addresses, and asset pages share the same position. | Holder, metadata |

### E Tokens and NFTs

[Product definitions and trade-offs](product-scope.md#e-tokens-and-nfts)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| E01 | **Token catalog and classification** Retain ERC-20, 721, 1155, and unknown candidates. List discovered contracts with evidence, differentiating inferred from verified. | Assets and Holdings · [§13](#13-assets-nfts-and-holder-publication) | Candidate logs. Verify contract identity when necessary | Separate classification and ambiguity, provide directory ranges. | Verify total balance across all accounts. |
| E02 | **Token details, decimals and supply** Retain basic information, accuracy, supply, and original quantity. | Assets and Holdings · [§13](#13-assets-nfts-and-holder-publication) | Contract observation and availability classification by hash | When displaying by field, show the timestamp and original value. | Number and supply are refreshed simultaneously. |
| E03 | **Event timeline for a single token** Retain transfer, authorization, batch elements, and operator. | Asset event · [§13](#13-assets-nfts-and-holder-publication) | original position, form, and classification evidence | Transactions, addresses, and asset pages share the same position. | Holder, metadata |
| E04 | **Balance for a specific account and token** Retain the exact token balance of a specified address within the selected block. | Assets and Holdings · [§13](#13-assets-nfts-and-holder-publication) | Precise balance call targeting the same destination | Declaration block and result state | Comprehensive registry |
| E05 | **ERC-20 and NFT inventory by address** Paginate by discovered candidate chains, batch verify current page and mark the cutoff block, unverified items, and coverage. Separate missing entries from zero entries. | Assets and Holdings · [§13](#13-assets-nfts-and-holder-publication) | Fixed candidate directory, page-level hash observation | Paginate by candidate. Missing cannot be forged zero | All network balances are verifiable. |
| E06 | **Holder lists, counts and supply reconciliation** Assets that are registered and passed integrity verification are published by finalization block batch, including the number of participants, list, and supply volume, with a cutoff block specified. Unregistered assets retain browsing capabilities and precise address-level lookups. | Ledger accounting · [§13](#13-assets-nfts-and-holder-publication) | Complete discovery, total balance and supply volume verifiable by target validators | Objective no later than F: the list, summary, and reconciliation jointly take effect. | Task assignment per block, request-time revalidation of historical evidence |
| E07 | **Default requirement to update all eligible holder sets every block** Remove global per-block mandatory scheduling. Continue to prove required input coverage block by block, and calculate and publish based on confirmation batches. | Ledger accounting · [§13](#13-assets-nfts-and-holder-publication) | Changes, budget reconciliation, F versus existing version | Disable per-block mandatory assignment. Retain input coverage requirement | Each Token has one task per block |
| E08 | **Individual NFT ownership and quantities** Retain the owner from ERC-721 and the specified account count from ERC-1155. | Assets and Holdings · [§13](#13-assets-nfts-and-holder-publication) | Verify all parties or specified account counts according to standard criteria | Read from the same identity. | Infer ownership from documentation or historical transfers |
| E09 | **NFT names, descriptions, attributes and external images** Retain fetched documents, sources, observation timestamps, expiration status, and access to external links upon verification. Display only bounded-safe content. | NFT · [§13](#13-assets-nfts-and-holder-publication) | Known object, URI, and signal version | Materials have expiration. Update in aggregate by object. | Metadata holds ownership |
| E10 | **NFT metadata discovery and updates** First detected and merged with ERC-4906 and 1155 URI signals by asset, processing only known IDs and the latest required version. | NFT · [§13](#13-assets-nfts-and-holder-publication) | Known object, URI, and signal version | Materials have expiration. Update in aggregate by object. | Metadata holds ownership |
| E11 | **NFT image proxy with API credentials** Retain controlled image retrieval. | NFT · [§13](#13-assets-nfts-and-holder-publication) | Authorized document source and bounded media | Verify source and permissions before reading | Supports forwarding any URL |

### F Contract identity and interaction

[Product definitions and trade-offs](product-scope.md#f-contract-reads-proxies-and-interaction)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| F01 | **Contract source, ABI and compilation details** Preserve file tree, search, copy, configuration, build artifacts, code creation and execution, construction parameters and difference matching. | Smart contracts and compiled artifacts · [§14](#14-contract-identity-proxies-verification-and-interaction) | Compile materials and deploy evidence | Readable reference and address verification are evaluated separately. | Verify all addresses with identical code |
| F02 | **Address verification and identical code references** Distinguish between this address being verified, shared via identical code references, and external clues. | Smart contracts and compiled artifacts · [§14](#14-contract-identity-proxies-verification-and-interaction) | Compile materials and deploy evidence | Readable reference and address verification are evaluated separately. | Verify all addresses with identical code |
| F03 | **Wallet connection, network detection and network addition** Retain wallet selection, switching, and network addition. | wallet · [§14](#14-contract-identity-proxies-verification-and-interaction) | Wallet connection and network configuration | Switch or add based on user selection and verify the network | verified contract |
| F04 | **Standard contract reads, writes, parameters and calldata** Retain typed read/write, preview, copy, error handling, and send. | Wallet interaction · [§14](#14-contract-identity-proxies-verification-and-interaction) | Actual target and chain, ABI, and corresponding read/write permissions | Pre-interaction verification of the latest binding | Borrow historical authorization |
| F05 | **Current proxy detection and implementation address** Verify clones on demand, 1967, Transparent, UUPS, and Beacon bindings as needed. Proactively monitor only for objects with explicit dependencies. | Current route · [§14](#14-contract-identity-proxies-verification-and-interaction) | targeted evidence such as code, slots, Beacon, or Loupe | Block-by-block confirmation, clear vs. Unknown | Global network upgrade history has been completed |
| F06 | **Interaction with proxy implementations and delegated accounts** Retain read-write operations supported by evidence. The target remains a proxy or authorized account. Prior to execution, verify the latest binding. If changed, halt. | Wallet interaction · [§14](#14-contract-identity-proxies-verification-and-interaction) | Actual target and chain, ABI, and corresponding read/write permissions | Pre-interaction verification of the latest binding | Borrow historical authorization |
| F07 | **Upgrade, initialization and beacon history** Retain verifiable upgrades, initializations, Beacon changes, and historically proven bindings. Explicitly unknown in uncovered intervals. | Historical routing · [§14](#14-contract-identity-proxies-verification-and-interaction) | True execution order and verified changes | Fold by related object, retain historical versions | Explain a past transaction using the current value. |
| F08 | **Dedicated proxy administration panel** Retain dedicated management of operations and risk alerts. | Wallet interaction · [§14](#14-contract-identity-proxies-verification-and-interaction) | Current binding, manageable paths, and user permissions | Hand the administrative action to the wallet after rechecking and confirming it | Old identity automatically renewed |
| F09 | **Minimal clones and CWIA immutable arguments** Identify clones by specific code and display fixed implementation and original parameters. Decode only if a trustworthy definition exists. | Current route · [§14](#14-contract-identity-proxies-verification-and-interaction) | Clone bytes and associated parameter definitions | Fixed implementation and parameters interpreted according to evidence | Complete upgrade history |
| F10 | **Safe proxy and singleton detection** Identify Safe by verified fingerprint, differentiate between shell and singleton. | Current route · [§14](#14-contract-identity-proxies-verification-and-interaction) | Shell fingerprint, pointing, and singleton identity | Respectively annotate verification strength | Judging solely on interface similarity |
| F11 | **Current Diamond facets and selectors** Bounded query against current Loupe, displaying mappings, partial results, and verification strength. Explicit operation target is Diamond. | Current route · [§14](#14-contract-identity-proxies-verification-and-interaction) | Current Loupe, selector, and constraints | Explicit section and conflicts, calling target is Diamond | All historical routes |
| F12 | **Full DiamondCut timeline and historical routing** Retain sequential DiamondCut, initialization, and historical routing. | Historical routing · [§14](#14-contract-identity-proxies-verification-and-interaction) | Historical changes, initialization, and actual call sites | Reconstruct in selector and chronological order | Apply current mapping |

### G Source verification

[Product definitions and trade-offs](product-scope.md#g-source-verification-and-external-sources)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| G01 | **Local source verification for a single address** Retain Solidity, Yul, Vyper standard JSON or corresponding source code file inputs, compilation options, and matching results. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Precise deployment, code, compiler, program input, and configuration | Isolate compile matching followed by recheck deployment and ownership | Derive or ABI decoding across the entire network |
| G02 | **Geas verification** Retain Geas and existing matching conditions. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Precise deployment, code, compiler, program input, and configuration | Isolate compile matching followed by recheck deployment and ownership | Derive or ABI decoding across the entire network |
| G03 | **Submission identity, job status, results and compiler catalog** Retain session and key submission, progress, failure reasons, result links, and compiler directory. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Compiler list for identity, task, and verification submission | Query progress, results, and available versions by permission | All tasks successfully completed |
| G04 | **Programmatic matching of individual bytecode and source submissions** Retain individual programmatic verification, converge diverse input encapsulations. Only release to an address if the target address and runtime can be proven. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Given program materials, target bytecode, or specific deployment | Comparison can independently return. Delivery to an address requires separate verification. | Address verification via comparison |
| G05 | **Batch Solidity verification endpoint** Retain batch standard JSON and multi-file validation. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Batch authorization and itemized input | Verify and report item by item | Enforce batch-wide success or failure together |
| G06 | **Mapping methods to source locations** Provide bytecode, ABI, source map, and file number to look up method signature, selector, and corresponding file position. | Smart contracts and compiled artifacts · [§14](#14-contract-identity-proxies-verification-and-interaction) | compile unit, source map, file identifier, selector | A locatable mapping is read-only | Rescan the chain |
| G07 | **Proactive local import from Sourcify** Retain imported from Sourcify to local. | External verification · [§14](#14-contract-identity-proxies-verification-and-interaction) | Specify target and remote materials | Recompile locally and align | Remote direct grant of verification identity |
| G08 | **Publishing source to Sourcify on behalf of users** Retain external code release, polling, and back-delivery after explicit consent is given. | External verification · [§14](#14-contract-identity-proxies-verification-and-interaction) | Explicit consent, documents, site, and operational identity | Outbound delivery independently, query results as per original operation. | Index backfill and re-upload |
| G09 | **Forwarding to Sourcify with Etherscan credentials** Disable optional upstream Etherscan API Key for user-managed accounts. Retain upstream-supported no-key mode and Sourcify direct import. | External verification · [§14](#14-contract-identity-proxies-verification-and-interaction) | Approved keyless method or direct import | Stop receiving user third-party credentials | host upstream keys |
| G10 | **Automatic scans of external bytecode databases** Retain optional automatic discovery of external bytecode libraries. | Derivation verification · [§14](#14-contract-identity-proxies-verification-and-interaction) | External libraries and restricted queries enabled | Materials discovered are for reference only. | Occupies real-time attachment |
| G11 | **Automatic verification of all factory children** Retain backfill and forward derivation for optional factory child contracts. | Derivation verification · [§14](#14-contract-identity-proxies-verification-and-interaction) | Factory compiles materials and successfully creates evidence | Optional position-based backfill. Bind after unique match | Waiting for full network scan to complete |
| G12 | **Targeted verification and provenance for factory deployments** When a user provides location clues, retrieve the input at the exact block and verify the successful path and sub-contract identity. | verify · [§14](#14-contract-identity-proxies-verification-and-interaction) | Locate leads and actual creation paths, inputs, and runtime | Verify the target deployment before independent release | Full factory derivation |

### H Name services

[Product definitions and trade-offs](product-scope.md#h-ens-names)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| H01 | **Exact ENS lookups and name pages** Retain name normalization, source chain, parser, observed block and validity period. Distinguish unset, not included, and unknown. | Name Service · [§15](#15-ordered-state-for-ens-and-defi) | Name, DNS resolution path, precise observation and validity period | Verify fields first, external path constrained | Complete cross-generation history |
| H02 | **Primary names and batch reverse lookups** Display a limited number of addresses per page, showing main names consistently in both forward and backward directions. Remove expired entries first. Missing entries may be supplemented later. | Name Service · [§15](#15-ordered-state-for-ens-and-defi) | Forward and backward record tracking with time validity | Batch by page, revoke failed entries first | Infinite refresh of obscure names |
| H03 | **Registration records, control and expiry** The supported registration system displays verifiable fields such as registrant, manager, retention, grace period, and expiration. No inference is made for unknown paths. | Name Service · [§15](#15-ordered-state-for-ens-and-defi) | Registration system, permission chain, and expiration field | Display by trusted field | Parse out the address |
| H04 | **Offchain resolution and additional records** Only supported parsing tasks are allowed to perform restricted off-chain queries. When verification fails, only on-chain fields with proven evidence are displayed. | Name Service · [§15](#15-ordered-state-for-ens-and-defi) | Name, DNS resolution path, precise observation and validity period | Verify fields first, external path constrained | Complete cross-generation history |
| H05 | **Network-wide name catalog, candidate imports and periodic refresh** Retain directory discovery, import, and periodic refresh. | Name history · [§15](#15-ordered-state-for-ens-and-defi) | Verified discovery signals and import | Directory may take effect prior to parsing | Each name has been resolved |
| H06 | **Name history, transaction grouping and event expansion** Retain event timestamp-provable name ownership, historical text, transaction grouping, and expansion, covering supported cross-generation relationships. | Name history · [§15](#15-ordered-state-for-ens-and-defi) | Discovery, actual path, registration system, and position | Separate directory and history. Migrate in sequence | Search is allowed only after parsing has succeeded. |
| H07 | **Full reconstruction of name relationships across generations** Preserve cross-generation paths, registry, encapsulation, permissions, and record relationships. | Name history · [§15](#15-ordered-state-for-ens-and-defi) | Discovery, actual path, registration system, and position | Separate directory and history. Migrate in sequence | Search is allowed only after parsing has succeeded. |

### I DeFi

[Product definitions and trade-offs](product-scope.md#i-defi-positions)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| I01 | **DeFi position overview and filters by address** Retain optional fields for address position, category, risk hint, summary, and pagination. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | same protocol configuration, objectives, discovery scope, and details | Consolidate, filter, and paginate uniformly. Partial coverage explicitly stated | All addresses undergo a unified version cut |
| I02 | **Uniswap V2 pool shares** Retain Uniswap V2 pool share and reserve splitting. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | Pool identity, LP share, reserve, total supply | Calculate the base layer count under the same target. | Global Holder |
| I03 | **Uniswap V3 concentrated liquidity** Retain Uniswap V3 NFT position, price range, and fees. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | Position, ownership, liquidity, scope, and fee inputs | Separate principal and fee amounts for the same target. | NFT media |
| I04 | **Uniswap V4 pools and positions** Retain the Uniswap V4 Manager, Pool, and supported positions. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | Manager, pool, position, and hooks semantics | Supports only trusted models. Unknown single-column | Supports all extensions |
| I05 | **Aave V3 supply, borrowing and collateral** Retain Aave V3 supply, debt, and collateral states. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | reserves, credential identity, index, and address position | Point supply, liability, and collateral status | Global list of borrowers |
| I06 | **Curve pools and nested positions** Retain Curve's pool share and supported nested expansions. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | Pool implementation and bounded nesting relationships | Unfold verification paths to prevent duplicate counting | All pools are interpretable |
| I07 | **Lido staking, wrapping, withdrawals and claims** Retain Lido staking, packaging, withdrawal queueing, and withdrawable status. | DeFi · [§15](#15-ordered-state-for-ens-and-defi) | Share, bundle, and withdrawal queue statuses | Staking, packaging, waiting, and claiming handled separately | Cross-point accumulation |

### J Statistics and charts

[Product definitions and trade-offs](product-scope.md#j-statistics-and-charts)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| J01 | **Per-block statistics and recent range summaries** Retain block-level statistics and recent interval data. | Recent statistics · [§16](#16-consensus-chain-status-and-18-charts) | bounded continuous blocks and their corresponding scalars | Calculate based on a defined window | Historical bucket and full classification completed simultaneously |
| J02 | **Historical overview and 18 charts** All 18 charts are retained. Historical data is published in time-bucketed intervals based on finality, complete source, and end time. Actual cutoff times, comparison periods, and gaps are specified. | Historical statistics · [§16](#16-consensus-chain-status-and-18-charts) | The true input, complete boundaries, and final confirmation for each metric. | 18 items published independently per counting rule, export and reuse version | Slowest metric blocks fee chart |
| J03 | **Counting rules for token and NFT events** Two transfer metrics are explicitly defined as identified events meeting published rules, specifying the counting rules for batch elements, minting, and burning. | Historical statistics · [§16](#16-consensus-chain-status-and-18-charts) | Verified asset events, categorized versions, and closed confirmation buckets | Publish according to clear batch and minting counting rules | Waiting for Holder |
| J04 | **Time filters, ranges and exports** Retain UTC, comparison, scaling, detail, and chart CSV exports. | Historical statistics · [§16](#16-consensus-chain-status-and-18-charts) | Fixed selected metrics, buckets, and versions | comparative, detailed, download under same counting rules | Add export metrics |
| J05 | **Live metrics and the end of historical coverage** Latest fees, recent TPS, and utilization are provided only for the explicit window. Cross-period accumulations must be supplemented from the actual progress of the domain. | Recent statistics · [§16](#16-consensus-chain-status-and-18-charts) | bounded continuous blocks and their corresponding scalars | Calculate based on a defined window | Historical bucket and full classification completed simultaneously |

### K Accounts, subscriptions and administration

[Product definitions and trade-offs](product-scope.md#k-accounts-watchlists-and-administration)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| K01 | **SIWE login, sessions and logout** Retain SIWE login, logout, and session revocation. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Login challenges, users, and valid sessions | Authorize and revoke based on session lifecycle | Indexing completed |
| K02 | **Account overview and session management** Retain account, switch notifications, session and billing entry points. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Login challenges, users, and valid sessions | Authorize and revoke based on session lifecycle | Indexing completed |
| K03 | **Private address watchlists** Retain private tags, addresses, directions, types, pause, resume, and deletion. | Watchlist and sending · [§18](#18-identity-notifications-exports-usage-and-payments) | All users, watchlist conditions, and effective start time | User actions take effect at commit. Check outbound delivery separately. | History replay |
| K04 | **Browser push and device subscriptions** Retain watchlist subscriptions, cancellation and navigation from notifications. Deliver on a best-effort basis after finality. Exclude history before subscription activation. | Watchlist and sending · [§18](#18-identity-notifications-exports-usage-and-payments) | Subscription effective scope, F, and the full prefix of this class | Generate send intent and mobile progress in the same transaction. | Shared business position. Backfill historical data via outbound delivery |
| K05 | **Address activity CSV** Address activity CSV supports existing transaction and asset filtering, within the scope of complete and finally confirmed intervals, with explicit export cutoff. | Export · [§18](#18-identity-notifications-exports-usage-and-payments) | Within a fixed request interval, the selected category is fully present and confirmed. | Read by authorization and version segment | Other categories, unconfirmed heads, out-of-range gaps |
| K06 | **Human verification and write quotas** Retain human verification, validation, and export quotas as configured. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Operators, authorized permissions, and policies | Change auditing performed with permission and quota enforcement | canonical chain replay |
| K07 | **Personal API keys** Retain personal keys, permissions, rotation, revocation, removal, and limits. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Operators, authorized permissions, and policies | Change auditing performed with permission and quota enforcement | canonical chain replay |
| K08 | **Operator API keys and separate quotas** Retain operational key management, read-write scope, and independent quotas. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Operators, authorized permissions, and policies | Change auditing performed with permission and quota enforcement | canonical chain replay |
| K09 | **User management and administrator privileges** Retain administrator onboarding, user queries, role management, session start/stop, and session cancellation. | Identity and Permissions · [§18](#18-identity-notifications-exports-usage-and-payments) | Operators, authorized permissions, and policies | Change auditing performed with permission and quota enforcement | canonical chain replay |
| K10 | **Administration overview and sync status** Retain user count, synchronization diagnosis, and capability status, consolidate into the management zone. The public homepage displays only a simplified progress indicator. | Operation and management · [§19](#19-physical-layout-deployment-and-disaster-recovery) | Independent status for the node, chain and each domain | Separate diagnosis management from public state exposure | A slow operation will make the entire site unavailable. |
| K11 | **Administration and status shortcuts** User, state, and financial links are redirected to a centralized management zone. The financial entry remains accessible. | Web Routing · [§17](#17-native-queries-pagination-and-public-updates) | Public configuration or corresponding link | Front-end presentation or redirection. Read access managed with separate authentication. | Indexing or compatibility query engine |

### L Developer interfaces

[Product definitions and trade-offs](product-scope.md#l-developer-interfaces-and-compatibility)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| L01 | **Native REST API, generated client and public configuration** Retain native REST, generate client, exact numeric values, and public configuration. | Native API · [§17](#17-native-queries-pagination-and-public-updates) | Same domain definition, permissions, and configuration | Shared goals, errors, and numeric rules | Two domain engines |
| L02 | **Full Etherscan V2 compatibility layer** Native API supports query and proxy validation, retaining Foundry and Hardhat source-level verification. | Developer API · [§14](#14-contract-identity-proxies-verification-and-interaction) | Tool actions and local verification tasks | Only four-action verification adaptation, proxy uses native tasks | Maintain V2 full-action operations |
| L03 | **Block lookup by time, producer queries and block counts** Native query supports time-based positioning, block producer beneficiary address lookup, and transaction count per block. All other category counts are aggregated based on individual coverage and release ID. | Native query · [§17](#17-native-queries-pagination-and-public-updates) | Base position and evidence for a specified category | Describe coverage per item and bound both range and bytes | Wait for all classifications when querying core count |
| L04 | **Multi-address balances, token balances and supply** Natively supports batched balance queries for native assets, token balances, and supply. Shares block hash and source explicitly, returning per-item status. | Node data collection · [§05](#05-node-evidence-prefetching-and-bundle-preparation) | Fixed endpoint, shared block hash, and limited address list | Locate the entire set, return status item by item. | All Holders or cross-point stitching |
| L05 | **Filtering by direction, contract, address and time range** Native query retains filtering by address, direction, contract, range, withdrawal, and internal transaction. Constrained by resource limits and cursor. | Native query · [§17](#17-native-queries-pagination-and-public-updates) | Base position and evidence for a specified category | Describe coverage per item and bound both range and bytes | Wait for all classifications when querying core count |
| L06 | **Network-wide Boolean log queries and multidimensional filters** Retain global logging without addresses and existing topic boolean combinations, scoped by range, resources, and cursor. | logs · [§12](#12-transactions-addresses-account-abstraction-and-offline-balances) | scope, optional address, theme combination, and scan budget | Paginate by bounded position indexing | Provide an address or existing ABI |
| L07 | **Source, ABI and creator lookups by address** Natively integrates verified source code, ABI, and batch creation sources. Clearly defines deployment position, evidence, and coverage. | Developer API · [§14](#14-contract-identity-proxies-verification-and-interaction) | Verified materials and created position | Batch bounded, provide evidence per item | Treat the reference as validation of this address. |
| L08 | **Proxy verification GUID jobs** Native retention of submissions, polling, expected implementations, and traceable verification results. | Developer API · [§14](#14-contract-identity-proxies-verification-and-interaction) | Proxy target, expected outcomes, and precise binding | Native task polling, currentness validation | Tool Protocol Proxy Extension |
| L09 | **Future block countdown** Incorporate future height estimations into native block statistics with clear criteria and acknowledged uncertainty. | Recent statistics · [§16](#16-consensus-chain-status-and-18-charts) | Recent effective samples and target heights | Clear estimation and uncertainty | Historical charts |
| L10 | **External ETH price endpoint** Exit independent ETH market data. Do not provide alternative quotes. | Public capabilities · [§17](#17-native-queries-pagination-and-public-updates) | Project side confirms no external clients or contractual obligations | Remove quote entry and dedicated configuration | impacts API pricing and payment settlement |
| L11 | **Native currency supply and uncle block placeholders** Remove unconnected ethsupply entries and uncle query promises not supported. | Public capabilities · [§17](#17-native-queries-pagination-and-public-updates) | Capability configuration | No longer providing data placeholder entries | Create an empty result index |

### M Usage and payments

[Product definitions and trade-offs](product-scope.md#m-billing-and-payments)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| M01 | **Paid queries, pricing and credit debits** Retain optional fees, reservations, successful deductions, release, and operational exemptions. | Usage and Ledger · [§18](#18-identity-notifications-exports-usage-and-payments) | operational execution, pricing, and idempotent identity | Settlement by authorization, with audit retention | Reaccounting due to chain replay during browsing |
| M02 | **Personal balance, billing and payment history** Retain balance, pricing, consumption details, and payment history. | Usage and Ledger · [§18](#18-identity-notifications-exports-usage-and-payments) | Authorization, submitted ledger, and filtering criteria | Aggregate by submitted transaction flow, adjust accounts and append new records | Current price explanation history |
| M03 | **Top-up intents and payments across networks** Retain multi-network deposits, payment intents, EIP-3009, and Permit2. | Payment execution · [§18](#18-identity-notifications-exports-usage-and-payments) | account, network, amount, recipient, duration, and authorization | Generate persistent intent, independently validate and execute | Chain browsing confirmation |
| M04 | **Top-up progress, expiry and automatic crediting** Retain progress, expiration, settlement reconciliation, and automatic crediting. | Payment execution · [§18](#18-identity-notifications-exports-usage-and-payments) | Payment network and independent settlement identity | Verify by payment chain. If unknown, continue checking | Use browsing chain F as payment confirmation |
| M05 | **Billing administration, filters, summaries and manual adjustments** Retain operations filtering, statistics, balance inquiry, and manual adjustments. | Usage and Ledger · [§18](#18-identity-notifications-exports-usage-and-payments) | Authorization, submitted ledger, and filtering criteria | Aggregate by submitted transaction flow, adjust accounts and append new records | Current price explanation history |
| M06 | **Standalone x402 payment service** Retain independent x402 payment service and eight entry points, including probe operation. | Payment execution · [§18](#18-identity-notifications-exports-usage-and-payments) | Payment configuration, authorization, and independent execution records | Verify, settle, and reconcile by service responsibility | Browser holds payment signing authority |
| M07 | **Existing assets, ledger, unknown payment outcomes and reconciliation obligations** Retain historical assets, unknown settlements, ledger, and reconciliation responsibilities. | Usage and Ledger · [§18](#18-identity-notifications-exports-usage-and-payments) | operational execution, pricing, and idempotent identity | Settlement by authorization, with audit retention | Reaccounting due to chain replay during browsing |

### N Synchronization and operations

[Product definitions and trade-offs](product-scope.md#n-synchronization-recovery-and-operational-boundaries)

| ID | Feature and scope | Owner and section | Minimum inputs | When it takes effect | Unnecessary dependencies or practices |
| --- | --- | --- | --- | --- | --- |
| N01 | **Historical indexing, live head tracking and public readiness** A canonical chain write path. Parallelly prepares recent branches and historical segments, prioritizing recent ones and reserving backfill resources. Expands visible range after verification and connection. | Canonical chain · [§06](#06-cold-start-and-historical-backfill) | Verified block bundle, bilateral boundaries, and write authority | Recheck left extensions and appends separately. Serialize short chain selection transactions. | Heavy-domain operations completed |
| N02 | **Finality checks, reorgs and halting on conflicts** Retain finality verification, orphan blocks, branch switching, and conflict halting. | Canonical chain · [§08](#08-reorgs-and-catch-up-after-downtime) | authority path, ancestors, and accepted trust anchor | Atomic replacement within conflict intervals, followed by batch head tracking | First download all remote outstanding debts |
| N03 | **State collection, evidence retention and expensive work** The sync module uniformly accesses execution and Beacon nodes. Detailed information can be re-fetched as needed, with proactive collection of input data required for easily lost materials and historical commitments. | Node data collection · [§05](#05-node-evidence-prefetching-and-bundle-preparation) | source capability, hash, timeout, requirements, and budget | Urgent material pre-emptive rescue, standard precise read with bounds | Waiting for all historical attachments to be connected |
| N04 | **Repairs, rebuilds and manual operations** Retain audit, in-place repair, scope reconstruction, and progress. Isolate compromised results first, then switch after new version verification. | Fix and recovery · [§11](#11-same-hash-corrections-rebuilds-and-old-versions) | evidence, coverage, reason, revision, and ownership | Post-isolation re-verification, audit recovery | Auto-restore old releases |
| N05 | **Health checks, diagnostics, metrics and recoverability** Retain health, readiness, diagnostics, metrics, backup and recovery. | Operation and management · [§19](#19-physical-layout-deployment-and-disaster-recovery) | Independent status for the node, chain and each domain | Separate diagnosis management from public state exposure | A slow operation will make the entire site unavailable. |
| N06 | **Deployment and background execution** A single logical canonical chain writer enables parallel data collection, computation, restricted compilation, and external access. Supports monolithic and decoupled deployment options. | Operation and management · [§19](#19-physical-layout-deployment-and-disaster-recovery) | Same dependencies, persistent data, and role-based permissions | Deployment form does not alter submission semantics | Each role operates with its own independent logic. |
