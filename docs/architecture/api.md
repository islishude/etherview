# Public API and query contracts

[Architecture overview](overview.md).

This topic owns public read contracts, query snapshots and browsing semantics.
See [operator procedures](../operations/chain-data.md) and
[acceptance requirements](../testing/chain-data.md) for execution and validation.

- [Public Boundaries](#public-boundaries)
- [Search identities and retention](#search-identities-and-retention)
- [Developer reads](#developer-reads)
- [Etherscan compatibility](#etherscan-compatibility)
- [Partial explorer browsing](#partial-explorer-browsing)
- [Contract event log browsing](#contract-event-log-browsing)

## Public Boundaries

The [historical ETH balance API](native-balances.md#historical-query-contract)
reads only PostgreSQL. Existing latest-balance routes retain their exact RPC fallback.

The native API mux is composed from explicit operations, identity/billing,
native, catalog, analytics, metadata, verification, and external-surface route
modules. Production assembly declares its required capability set, and handler
construction validates every dependency before registering any route. Optional
features keep their stable disabled routes and typed unavailable responses;
enabled production modules never infer dependencies through reader/catalog/Web
type assertions or silently omit a route.

- Native HTTP API lives under `/api/v1`; the source verification adapter lives at
  `/v2/api`; operational endpoints are separate.

- Large integers cross JSON boundaries as strings.

- Compiler execution and metadata retrieval are hostile-input boundaries and
  require resource isolation, network policy, and explicit size/time limits.

- `api/openapi.yaml` is the public HTTP contract. Go server models and SPA
  TypeScript types are generated from that single specification.

- Native JSON success models use `{data,meta}` and every JSON operation declares
  the common `{error:{code,message,details,request_id}}` failure model. Cursor
  parameters and emitted `meta.next_cursor` values share the bounded opaque
  cursor schema. Pagination and ENS history snapshots belong to the
  issuing dataset. Return these tokens unchanged. After a restore,
  `400 invalid_cursor` requires restarting from the first page.

- The SSE `id` and home `event_id` carry the dataset UUID, a dot and a
  decimal event number. Compare numbers only inside one dataset. The
  initial floor is `0`. After rotation, a previous `Last-Event-ID` returns
  `400 invalid_event_cursor` and a previous `min_event_id` returns
  `400 invalid_event_id`. Reconnect without the header and fetch a fresh
  snapshot with the initial floor.

- Optional API capabilities return a typed unavailable error when no fresh,
  authoritative source exists. Optional details use controlled
  `capability`, `state`, and `code` identifiers. Current ETH reads can also
  report per-address status as described below. An empty list only describes
  the available coverage.

## Search identities and retention

Each `GET /api/v1/search` reads one repeatable snapshot on the writer.
The response identifies the source, kind and external key of each match.
These keys are chain-scoped. A label can change without changing the key.

- Exact block heights, hashes and addresses use direct indexes. A height
  selects the canonical block. Only a hash label can describe an orphan.
  A hash may identify a block, transaction and published UserOperation.
  The bundle must have a current publication for the configured EntryPoint
  set. A gap elsewhere does not hide that positive match. An address with
  no published description still links to its address page. A small text
  limit cannot hide conflicting exact identities.
- Text accepts a literal case-insensitive prefix. The default and maximum
  `limit` is 20. The query seeks labels, known ENS names, token names and
  symbols, and verified contracts directly in their indexes. It skips
  repeated observations of a term at the same address. Suggestions check
  recent observations against canonical Token publications and contract
  names against the active deployment. Same-name assets at distinct
  addresses stay separate. Withdrawn or superseded candidates can leave
  fewer results. An empty response describes available matches only.
- Search has no continuation, retained directory generations or totals.
  A new request sees a fresh snapshot. Use the individual directories for
  browsing. Sending a search cursor returns `400 invalid_cursor`.

The maintenance role uses a chain-scoped PostgreSQL advisory lock to
remove bounded batches of expired adapter observations and retained ENS
data at startup and on its configured interval. Both runtime layouts
retry cleanup failures with bounded backoff and a stable redacted code.
Cleanup does not gate readiness.

## Developer reads

The following native GETs require an `X-API-Key` with `api:read`. The
[native pricing catalog](billing.md#prepaid-credit-and-top-up-identity)
prefixes the operation names below with `etherview.`. These identifiers
also appear on historical bills. Only ABI and source preflight are
available through the [tool adapter](#etherscan-compatibility) as well.
Existing public and browser routes keep their original access rules.

For each priced request, supply a unique `X-Request-ID` so you can check
the charge if the response is lost. If you omit it, the server generates
a fresh ID for each call.
Reuse of the same account, ID and canonical inputs returns HTTP 409
`billing_request_replayed` with `X-Usage-Charge`, `X-Usage-State` and
`X-Usage-Amount`. The handler does not execute again. Different inputs
return `billing_request_conflict`. The signed-in owner can also match
`request_id` in `/api/v1/billing/usage`. Use a new ID for another execution.

| Path under `/api/v1/developer`                              | Billing operation                  | Result                                                                                     |
| ----------------------------------------------------------- | ---------------------------------- | ------------------------------------------------------------------------------------------ |
| `/blocks/{hash}/blobs/{index}/content`                      | `blob.getblob`                     | [Verified archive bytes](consensus.md#optional-consensus-observations-and-blob-archives)   |
| `/blocks/by-time?timestamp=…&closest=before` or `after`     | `block.getblocknobytime`           | Number, hash and Unix second of the nearest inclusive match                                |
| `/stats/blocks/{target}/countdown`                          | `block.getblockcountdown`          | Future height, remaining blocks, estimated seconds, sample count and both sample endpoints |
| `/addresses/{address}/blocks`                               | `account.getminedblocks`           | Execution header beneficiary, with a frozen canonical interval and cursor                  |
| `/stats/blocks/{number}/counts`                             | `block.getblocktxnscount`          | Core transactions and independently published Trace and Token counts for one hash          |
| `/addresses/{address}/balance`                              | `account.balance`                  | ETH balance in wei at an optional `tag` as a one-item batch                                |
| `/balances?addresses=…`                                     | `account.balancemulti`             | Current ETH balances in request order, including duplicates                                |
| `/tokens/{address}/balances/{owner}`                        | `account.tokenbalance`             | Exact ERC-20 `balanceOf(owner)` in raw units                                               |
| `/tokens/{address}/supply`                                  | `stats.tokensupply`                | Exact ERC-20 `totalSupply()` in raw units                                                  |
| `/transactions`                                             | `account.txlist`                   | Canonical transactions by position                                                         |
| `/internal-transactions`                                    | `account.txlistinternal`           | Non-root calls in numeric trace order                                                      |
| `/erc20-transfers`                                          | `account.tokentx`                  | Raw amount and receipt status                                                              |
| `/erc721-transfers`                                         | `account.tokennfttx`               | Token ID and receipt status                                                                |
| `/erc1155-transfers`                                        | `account.token1155tx`              | Token ID, amount, batch position and receipt status                                        |
| `/withdrawals`                                              | `account.txsBeaconWithdrawal`      | Withdrawal index and amount in gwei                                                        |
| `/logs`                                                     | `logs.getLogs`                     | Raw logs by block and log index                                                            |
| `/contracts/{address}/abi`                                  | `contract.getabi`                  | Verified ABI for the exact deployment                                                      |
| `/contracts/{address}/source`                               | `contract.getsourcecode`           | Verified sources, settings, compiler and deployment evidence                               |
| `/contracts/creations?addresses=…`                          | `contract.getcontractcreation`     | Ordered creation evidence and history coverage                                             |
| `/addresses/{address}/first-funding`                        | `account.fundedby`                 | First successful positive transfer to a current EOA with its execution position            |
| `/transactions/{hash}/status`                               | `transaction.getstatus`            | Canonical execution result and an optional decoded revert reason                           |
| `/transactions/{hash}/receipt-status`                       | `transaction.gettxreceiptstatus`   | Receipt status bit and exact inclusion                                                     |
| `/tokens/{address}`                                         | `token.tokeninfo`                  | Observed classification and metadata with optional current ERC-20 supply                   |
| `/tokens/{address}/holders`                                 | `token.tokenholderlist`            | Positive balances in address order at one finalized release                                |
| `/tokens/{address}/holders/count`                           | `token.tokenholdercount`           | Positive holder count at the selected release                                              |
| `/addresses/{address}/erc20-holdings`                       | `account.addresstokenbalance`      | Positive balances in contract order                                                        |
| `/addresses/{address}/erc721-holdings`                      | `account.addresstokennftbalance`   | Counts of owned ERC-721 IDs in contract order                                              |
| `/addresses/{address}/erc721-holdings/{contract}/inventory` | `account.addresstokennftinventory` | Owned ERC-721 IDs in numeric order within one collection                                   |

### Funding, execution and assets

First funding checks account code at the selected canonical hash and
accepts ordinary and delegated EOAs. The observed block identifies
the upper bound of continuous Core and Trace publication from genesis.
The transfer block, transaction index and numeric trace path identify
the earliest qualifying call. The root has an empty path. Reverted
calls, self-transfers, genesis allocations and protocol income do not
qualify. A contract returns 422, missing evidence returns 503 and
proven absence returns 404.

Both status reads resolve the same canonical receipt. A miss needs
continuous Core history to return 404. A gap returns 503. Receipts
without a status bit return 422 `receipt_status_unavailable`. A failed
execution is a successful lookup with `failure` or `"0"`. Only a published
direct root revert for that inclusion can supply a decoded
`failure_reason`. Withdrawing Trace removes that explanation while
leaving the receipt readable.

Token metadata carries its original observation. The optional ERC-20
`total_supply` belongs to the exact block in `meta.browsing.snapshot`.
A proven zero is present. Both Holder operations accept `release_id`.
Use the list's release ID to read its matching count and supply. A
withdrawn release invalidates both its selector and its cursor. Lists
default to 50 entries and accept up to 200. [Verified holdings](tokens.md#exact-balances-holders-and-ownership)
default to 25 entries and accept up to 100. Only the latter require
verification of the entire candidate set on each page.

### Activity and logs

Use inclusive `from_block` and `to_block` bounds. The defaults are genesis
and the writer tip. Specify a narrower interval if the range exceeds 10,000
blocks for activity or 100,000 for logs. Use `sort=asc` or `desc` (default)
and `limit` from 1 to 100 (default 25). Omit the address to search the
whole interval.

Transactions, internal calls and transfers accept either `address` on
either side or one or both of `from` and `to` with an explicit
`operator=and` or `or`. Transfers also accept `contract`. Internal calls
can instead take `transaction_hash` alone with pagination and sort.
Withdrawals accept an optional recipient `address`. Transfer pages retain
the receipt status and individual log and batch positions. They do not
change the separate positive-balance holding pages.

For logs, `address` selects the emitter. Supply any of `topic0` through
`topic3`. Combine consecutive supplied positions from left to right with
`and` (default) or `or`. For example, with positions 0 and 2, use
`topic0_2_opr=or`. Each request evaluates at most 2,048 candidate positions
and fetches payloads only for matches on the page. **Follow the next cursor
even on an empty page.** Only an absent next cursor ends the search.

The writer reads coverage, positions and payloads in one repeatable-read
snapshot. Incomplete Core coverage or missing relevant Trace or Token
publication returns 503 on the first page. Repeat the filters with the
cursor. It pins the chain, upper block hash, interval revision and first
unconsumed position. Appends do not extend the interval. Restart after
`invalid_cursor` on changed filters, replacement or in-range repair.
Responses for these lists and contract evidence are capped at 8 MiB.

### Contract evidence

ABI and source require the current canonical code observation and exact
address verification. Missing observation returns 503. Unverified and
same-code references return 404, as does an ABI lookup without an ABI.
The deployment identifies the observed block, code hash, verification
start and creation position when recorded. Source includes an implementation
only for a verified proxy binding. The implementation's artifact never
substitutes for the proxy's own verification. ABI, sources and compiler
settings are JSON strings.

Request one to five unique comma-separated creation addresses. Each
result keeps the input order and the earliest observed successful top-level
or published factory creation, including its transaction position and
creation bytecode. Factory calls include their trace path. Only continuous
Core and Trace from genesis through the snapshot justify
`history_complete=true` and a definitive `not_found`. With incomplete
history, an unresolved address returns 503 and only per-address statuses
in `error.details.batch`. A complete all-miss batch returns 404. A mix of
confirmed misses and hits returns 200.

### Current balances and block queries

Current reads select the writer's canonical tip once. The response includes
its number, hash and source. Only the single-address ETH route accepts
`tag`. Omission and `latest` select the current tip. A canonical block hash,
decimal height, hexadecimal quantity, `earliest` (Genesis), `safe` or
`finalized` resolves against one writer snapshot and uses local balance
history. A missing marker or unresolved coverage returns an unavailable
result. Historical reads never substitute the current balance or enqueue
acquisition. For current reads sync obtains missing state
at the selected hash. A tip advance does not move the request. Loss of
canonicality prevents a successful read. Token calls use `eth_call` directly
against the specified contract, including for owners with zero balance.
They require no prior holding or transfer.

For ETH, supply 1–20 comma-separated addresses. Each successful item has
status `available` and a decimal string balance from `native_balance`.
If a required proof is unavailable and the block remains canonical, HTTP
503 can include `error.details.batch` with the same block and positions.
Each status describes the proof at the final check, including `unavailable`
and `balance_integrity_conflict`. No item contains a balance on failure.
Retry the whole batch. The public historical balance route retains its
local-only coverage rules and original access policy.

Both protocols use `catalog.BlockReader` for block queries. Time
lookup proves continuous Core coverage from genesis through the tip in the same snapshot as the indexed
lookup. A gap returns `503 core_unavailable`. A covered search outside the
requested boundary can return 404.

An estimate needs only the connected range at the tip. One query takes its
last 128 blocks at most, checks the height span and uses the elapsed time
between the first and last samples. Multiply elapsed seconds by remaining
blocks, divide by the number of intervals and round up once. Actual block
times can change. Fewer than two samples or zero elapsed time returns
`503 estimate_unavailable`. A target at or below the tip returns
`422 block_already_passed`.

Beneficiary pages use the header's execution fee recipient. They make no
claim about consensus proposers or rewards. Select `sort=asc` or `desc`
(default), with a limit of 1–100 (default 25). The cursor pins chain,
beneficiary, order, connected bounds, upper hash, Core revision and the next
matching height. The writer uses the beneficiary index in either direction.
An empty lookup requires genesis coverage for 404. A missing prefix returns
503 on a miss and partial browsing metadata on a hit.

A count lookup needs only the selected height. A missing height returns
404 only when it exceeds an observed head at or above the connected tip.
A gap, missing observation or older head returns 503 on a miss. One SQL
statement counts inclusions, non-root calls and transfer, mint and burn events for the
same canonical hash. Only a complete Trace publication supplies
`internal_transactions`. Only a complete Token publication supplies the
three transfer counts. Check `trace_state` and `token_state` before consuming
those fields. A published zero is the string `"0"`.

## Etherscan compatibility

The [source verification adapter](etherscan-v2-compatibility.md) at
`/v2/api` accepts only `contract.getabi`, `contract.getsourcecode`,
`contract.verifysourcecode` and `contract.checkverifystatus`.
The adapter reads the writer and uses the native deployment resolver and
durable job service. Only exact verification of the current deployment
can short-circuit a tool submission. Query and form API keys are confined
to this adapter. Native developer routes require the header.

## Partial explorer browsing

Token transfers, address activity, internal calls, token discovery, address
asset candidates, applied delegations and UserOperation lists return published
canonical records even while other blocks are incomplete.
`meta.browsing` distinguishes complete, partial and pending ranges, binds the
canonical snapshot hash and exposes a publication revision. Empty incomplete
pages do not prove absence. Precise balances, ownership, holder totals and
aggregate statistics retain their authoritative-state requirements.

The fresh baseline's browsing projection is maintained by deferred triggers on
canonical mappings, stage results, jobs, journals and canonical outbox rows.
It stores compressed completed ranges and per-block monotonic revisions. All
reads still join the authoritative published-stage view. Snapshot-range changes
invalidate list cursors, including replay and same-hash reattachment; newer
blocks above the snapshot do not. Publication changes emit existing `status`
events so the single browser SSE connection marks affected snapshots and
blocks stale cursors without requests or page resets. A page refresh button
updates the overview and visible tab and restarts only its visible pagers.
Only home and chain status refresh from events; verification and payment jobs
retain terminal polling. Navigation can load stale queries; focus and network
recovery do not. Exports retain their strict snapshot and coverage contracts.

Block, transaction, address transaction and address withdrawal cursors fix
the connected Core interval from the first page. Every page returns
`meta.browsing` from the same database snapshot as the rows. A fully
published suffix starting above the configured start is `partial`, even on
a continuation after backfill. Only a complete page range advertises
`coverage_start` and `coverage_end`. Each continuation checks
the tip hash, last returned block hash and publication revision over that
same interval in the data snapshot. Backfill below it and new blocks above
it leave the traversal unchanged. An in-range repair, reorg or return to a
previous hash invalidates the cursor. Restart at page one on HTTP 400
`invalid_cursor`, including for older cursors without an interval revision.

Transactions within one block pin only that block's hash, latest attachment,
canonical status and bundle revision. Both height and hash selectors resolve
on the writer in the same snapshot as the page. A repair, detachment or
reattachment requires a restart. A retained orphan remains pageable by hash
while that identity is unchanged. Transaction logs, internal calls, token
events and state changes also bind the inclusion's attachment, canonical
status and bundle revision alongside any required stage generation.

Token events, address transfers, delegation history and address internal
calls freeze the connected lower edge too. Both the query and any event-time decimals
lookup stay inside the interval. The revision combines Core changes with
the relevant Token, State Diff or Trace publication. These revisions
share the same sequence under the chain's transaction lock. Earlier backfill only appears
after refreshing. A page that excludes part of the configured history
remains partial even when every block in its frozen interval has published.

Both native Holder endpoints return a decimal string `meta.release_id` and
accept it as a query parameter. Without a selector they use the latest valid
[confirmed release](tokens.md#confirmed-holder-releases). A list cursor
pins its release and must agree with an explicit selector. Withdrawn,
unknown and cross-token selections require a fresh request. A missing
default release returns `token_holders_unavailable`. The address asset
endpoints return unresolved candidates in `unverified` alongside positive
balances and the page's browsing coverage. After external balance or owner
reads, the writer rechecks the directory's Core and Token revisions through
the selected hash. A changed directory requires retrying the initial read
(503) or restarting a stale continuation (400).

NFT owner, block statistics and historical analytics reads select their latest
completed canonical publications on each request, including manual refresh.
Statistics report their actual completed range. Recent statistics use the
continuous statistics range. Token counts are optional on each block and
on the summary. A missing Token publication omits the counts and sets the
summary's Token completeness flag to false.

Historical chart intervals are half-open in UTC. Each overview preview
carries its own exclusive `to_time`. Current and previous values cover the
preceding 24 hours and the 24 hours before that cutoff when fully covered.
Sparklines use up to seven complete UTC days. The detail range is clipped
to complete intervals. A gap inside it returns pending. A ratio without a
denominator has no point. The chart, exact table and CSV use the same
response. Unfinished suffixes at the chain head do not block published
data. Exact NFT calls stay pinned to
the selected hash. Wallet actions do not inherit unrelated browsing query
invalidation; their wallet, chain and interaction-target checks remain local
to the operation.

### Address DeFi positions

`GET /addresses/{address}/defi-positions` returns decimal-string summary
counts for the selected address and optional protocol across the same
canonical publication runs as the page. A request selects a single block
for the reviewed manifest. Among the latest completed targets of the
requested deployments, the one with the most matching publications wins.
Ties go to the newer target. A protocol filter scopes this choice to the
requested protocol. Deployments without a version at the selected target
remain explicitly pending or unavailable. The cursor fixes the selected
publication IDs across subsequent arrivals. PostgreSQL groups non-closed
observations by position kind and attention condition before keyset pagination.
A single optional `filter` selects a category or attention condition. Empty,
repeated or unknown values return HTTP 400 with `invalid_filter`. Aave supply
and borrow are lending. Only finalized withdrawal requests count as
claimable. Recorded pool amounts can include principal. The original Lido
request is exposed separately as `requested_asset` when available.
Unavailable Lido observations omit both the requested amount and the
claim details, even if discovery supplied an amount hint. Collectors
recheck the origin and target attachments together using nonblocking
share locks. Contention with a Core switch yields the claim for retry.
A transferred withdrawal claim and a completed withdrawal have separate
states. Only a unique canonical `WithdrawalClaimed` event matching the queue,
request and owner identifies the receiver, paid wei and transaction. Missing
or ambiguous events leave settlement details unavailable.

The cursor binds the filter, protocol, address, manifest digest and runs.
Pre-filter cursors return `invalid_cursor` and require restarting at page one.
A missing publication does not prove zero holdings. Interpret the summary with
the deployment coverage on the response.

## Contract event log browsing

Contract address pages offer historical-name and raw-topic input modes, with
dynamic AND conditions on topic positions 0–3. Name mode maps only indexed fields
from a selected historical definition to their exact topic positions. The generated same-origin API reads canonical PostgreSQL data;
raw logs remain available before ABI enrichment. The existing manual refresh
and single SSE flow marks stale pages without automatic history replacement.

Transaction and address log pages use stored ABI decodings only when
`published_block_stage_results` reports a complete `abi@5` generation for
the same chain, block number and hash. Reattachment selects the historical block again.
Until replay publishes the new generation,
those rows contribute neither decoded fields nor bytes to either page.
Read-time ABI decoding, raw logs and EIP-7708 transfers remain available
independently of ABI publication.

`logs.topic0` through `topic3` are stored generated bytea columns from receipt
JSON. Address and address/topic indexes include descending block, transaction
and log positions. Fixed SQL per topic applies all supplied predicates before limiting identities;
raw bodies and shared historical decoding are loaded. A developer log scan can use the global
topic0 index when the filter requires topic zero.

`event_signatures` holds compact IDs, complete signatures and recursive indexed
ABI definitions; digest identity includes names, types, positions and anonymity.
`address_event_logs` indexes signature membership by block hash and log.
`address_event_blocks` stores distinct address and signature pairs per block.
Both use the existing million-block partition lifecycle. A complete ABI
publication replaces only that hash's entries and adds new candidate keys
to `address_event_directory`. Directory prefixes index up to 128 characters
while responses retain complete names and signatures.

Directory keys can survive a withdrawal. Name and definition lookups require
a contribution from a selected block with a complete ABI publication.
Names also respect the requested range. Core and ABI browsing revisions
fence snapshots. This avoids recounting addresses or deleting logs during
a switch at the cost of retaining inactive candidates in the index.

Address-log interval queries reuse the ordered address/topic/signature indexes
and partition bounds. The first page pins the connected portion of the
requested range and anchors it at the lesser of the tip and the selected
upper height. An earlier gap remains visible as partial coverage across
backfill. A suffix change above the anchor leaves the traversal valid.
Raw topic membership depends on Core. Signature filters, event IDs and
the directory also depend on ABI publication in the same interval.
Older cursors without the frozen range require a restart.

The event tab separates draft controls from applied URL filters. Shared recursive
ABI inputs accept original string/bytes, tuple and array values; browser-only
indexed encoding produces the final topics. Raw values never become API parameters.
Saved URLs carry final topics and event definition IDs; hashed values restore in
explicit topic mode. Empty complex values are searchable, and removing a condition
removes its predicate. Form and encoding work share bounded ABI budgets. The name selector
loads paged prefix results inside its popup, while logs change only on explicit
submission. Compact log summaries expand the shared detail renderer; transaction
pages keep their original presentation. Keyboard focus, cancellation, 250 ms
search debounce and manual-refresh pagination apply to the selector as well.
