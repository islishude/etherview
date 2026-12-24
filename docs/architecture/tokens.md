# Token observations and NFT metadata

[Architecture overview](overview.md).

This topic owns exact asset observations and hostile metadata boundaries.
See [operator procedures](../operations/chain-data.md) and
[acceptance requirements](../testing/integration.md) for execution and validation.

- [Exact balances, holders and ownership](#exact-balances-holders-and-ownership)
- [Confirmed Holder releases](#confirmed-holder-releases)
- [NFT metadata and media boundaries](#nft-metadata-and-media-boundaries)

## Exact balances, holders and ownership

- Native ETH balances first use authenticated BAL publication with continuous
  coverage or an exact saved baseline; missing proof falls back to EIP-1898.
  ERC-20 `balanceOf`/`totalSupply` observations use an
  EIP-1898 canonical block-hash selector and recheck that hash after the RPC
  response. Address ERC-20 holdings bulk-read permanent exact observations by
  owner, token, and block hash, batch only cache misses, persist zero as well
  as positive balances, and reject conflicting concurrent observations;
  developer address-holding pages reuse that exact cache inside
  their fixed candidate bound, while single-token balance and supply reads
  remain uncached.

- Free explorer inventories page over distinct discovered candidates. The
  cursor carries the owner, cutoff hash, browsing revision and last candidate,
  even when the last result was zero. Successful observations survive an
  individual failed call. `data` contains verified positive quantities and
  `unverified` identifies unresolved contracts and NFT IDs without a quantity.
  A failed batch or invalidated snapshot cannot produce a successful page.
  Orphan cache rows are retained but cannot satisfy a canonical lookup. Token
  classifications are retained per observed block hash, so a reorg can fall
  back to an older canonical observation even when the runtime code hash did
  not change. Event-derived NFT deltas only discover candidates;
  ERC-721 owners and ERC-1155 balances require exact `ownerOf`/`balanceOf`
  observations at the same fixed canonical block, carry `rpc_exact`
  confidence, and may be reused only while that block hash remains canonical.
  An ERC-721 revert leaves the candidate unverified. It cannot prove
  absence or justify filtering the candidate as an exact zero.
  These exact NFT rows are write-once: identical concurrent writes preserve the
  original audit timestamp, while disagreement returns a typed integrity error
  instead of overwriting a block fact. Token and proxy exact-state calls share
  one sanitized capability classifier, so unsupported or pruned EIP-1898 state
  is `unavailable` and transient transport failures remain retryable.

- [Developer holding pages](api.md#funding-execution-and-assets)
  enumerate the entire genesis-covered candidate set at one writer
  snapshot. A 1,001st candidate fails the read before any state call.
  After closing the snapshot, reconcile batches of up to 200. Every
  candidate needs an exact observation, including zeros. Recheck Core
  and Token revisions through the selected hash before excluding zeros
  and aggregating ERC-721 by contract. ERC-1155 IDs never enter these
  counts. A missing observation makes even the first page unavailable.
  A cursor pins the owner, collection, operation, block and directory
  revision. A newer head preserves the traversal. Detachment or repair
  within the frozen interval invalidates it.

## Confirmed Holder releases

The roster is available for reviewed direct ERC-20 deployments. Each rule
binds the chain, token address, runtime code hash, review reference and sorted
initial allocation addresses. The review establishes that these accounts and
the nonzero endpoints of canonical Transfer logs enumerate every potentially
positive balance. Supply equality alone cannot establish this property.
Contracts with mutable implementations, silent allocations outside this set,
or incompatible supply accounting are outside this model. Token browsing,
account balances and NFT processing are independent of registration.

1. Enrich admits one release per active rule at the finalized hash once Core
   covers block zero through that target. It records the attachment and bundle
   revision. Transfer activity can trigger the next release after five minutes.
   Quiet assets receive a daily audit when finality advances. An explicit
   [refresh](../operations/recovery.md#holder-reconciliation) can select the
   same finalized target again.
2. A worker processes at most 512 raw canonical events in execution order per
   scan. Before the first scan, reviewed allocations and any eligible
   prior membership are seeded in separate keyset pages of at most 512. Malformed Transfer
   events fail discovery. The checkpoint and deduplicated candidates commit
   together. An eligible earlier release supplies the complete candidate set,
   including zero balances, in keyset pages of at most 512. Follow-up scans
   read only later blocks. A corrected input invalidates the base. Reviewed
   initial allocations can establish discovery even with no transfer logs.
   This path has no dependency on Token, Proxy or NFT processing.
3. Sync acquires code, total supply and batches of at most 200 exact balances
   on one endpoint using the target hash with `requireCanonical`. Every new
   block requires fresh verification of all candidates, including previous
   zeroes. On interrupted acquisition, the same rule, block, attachment,
   revision, endpoint and supply allow reuse of proven balances. A retained code and
   supply response keeps the endpoint pinned between pages. Consumed balance
   inputs are deleted with the checkpoint. A supply contradiction on the
   same endpoint quarantines that attempt as `holder_supply_conflict`.
   After five minutes a new attempt can reuse discovery and must verify
   the entire balance set again. A terminal transition retires the
   remaining input group.
4. Each page must still own its unexpired claim. The final transaction checks
   the rule, target identity, finality and Core coverage. It publishes the
   reconciled sum, positive count and ordered members together only when every
   candidate has a result and the sum equals supply. A fully verified empty
   roster may publish zero. Missing evidence keeps the prior release readable.
   PostgreSQL freezes recorded amounts and rejects edits to a closed summary
   or membership set. Bulk changes check the parent release once per statement.
5. A canonical correction withdraws affected releases and in-flight work in
   the same transaction. A review change withdraws the old rule's releases.
   The latest valid release is selected by height and then release ID. An
   address cursor keeps its chosen release until withdrawal. Counts read only
   the rule and the indexed release summary. Pages seek by release and address.
   The UI keeps totals, supply and both pagination directions on the same
   `release_id`. A withdrawn cursor requires restarting the traversal.
6. Failed membership rows become reclaimable after seven days only when
   superseded and unused by active acquisition. Each cleanup removes at most
   512 addresses from one release. During backlog the next cleanup becomes
   eligible after 250 ms. An idle pass waits a minute. These intervals
   do not guarantee a deletion deadline. Summaries, valid cursor targets, withdrawn
   publications and audit evidence remain durable.

## NFT metadata and media boundaries

- NFT media is never an arbitrary URL proxy. The server first resolves an
  `image` URI from an available metadata document bound to a canonical NFT
  observation, releases the database query, then applies DNS/IP/redirect
  policy, byte limits, MIME and image signature checks. Before returning bytes
  it rechecks that the same exact block-hash observation is still the newest
  canonical version. Both checks use the latest canonical metadata signal,
  including accepted update logs and pending source discovery. Stale content
  remains available for display only. Metadata source discovery requests persisted contract-call
  inputs. Sync pins each observation to one endpoint and an EIP-1898 block hash. Exact source and terminal
  document facts are immutable and retained across reorgs. Media success and
  every early authentication or rate-limit error use no-store, restrictive CSP,
  nosniff, and same-origin resource headers.

- The metadata role additionally scans canonical logs for exact ERC-4906
  single/batch and ERC-1155 URI update signals. It retains accepted and
  malformed log facts by block hash, treats event payloads only as triggers,
  and reuses the one-endpoint EIP-1898 source discovery boundary at the event
  block. Batch ranges yield only already discovered IDs one at a time. No
  periodic, manual, browser-triggered, or request-time refresh exists.

- NFT metadata display is a separate canonical PostgreSQL projection. It
  returns bounded inert text and scalar traits plus, when syntactically safe, an
  unverified HTTPS navigation target derived from `image` (with `ipfs://`
  converted through the configured HTTPS gateway). The default-empty
  `metadata.image_navigation_allowed_origins` list permits exact HTTPS origins
  to bypass only the navigation localhost/non-public-IP check. It does not enter
  the metadata or media fetch policy. The embedded SPA never
  renders or prefetches that target and requires a bilingual confirmation before
  each opener-free, no-referrer external navigation. The authenticated media
  proxy remains the only server-side image retrieval path.
  A newer pending or failed event refresh may retain the previous canonical
  available document only with explicit latest/content observations and a
  stale marker; reorg automatically removes orphan update influence.
