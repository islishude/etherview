# Embedded Web and browser services

[Architecture overview](overview.md).

This topic owns embedded browser delivery and session-bound services.
See [operator procedures](../operations/accounts.md) and
[acceptance requirements](../testing/browser.md) for execution and validation.

- [SPA delivery and query lifecycle](#spa-delivery-and-query-lifecycle)
- [Private watchlists and bounded exports](#private-watchlists-and-bounded-exports)
- [Optional browser human verification](#optional-browser-human-verification)

## SPA delivery and query lifecycle

The SPA keeps route dispatch in `router.tsx`, shared explorer primitives in
`pages/pages.tsx`, and block, transaction, address, token/NFT, verification,
and entity dispatch in separate page modules. English and Chinese resources
are merged from matching domain modules, with Requests and Sourcify resources
loaded by their feature routes, preventing one language from silently acquiring
a different key layout. `make web-lint` checks the Web workspace's TypeScript
project and runs Oxfmt and Oxlint from the repository root. Oxfmt preserves
import order under `web/`. The Oxlint rules for `web/src` cover
hooks, unused code, classic cyclomatic complexity and function/file size.
Oxlint checks static import cycles and prevents shared components from importing
route modules. Vite checks the resolved JavaScript and TypeScript dependencies
under `src/` in each production application and worker build, including lazy
imports. Type-only imports disappear before this runtime check.
Transaction orchestration is separate from calldata, overview, logs, trace,
and secondary panels; contract proxy facts are separate from tab orchestration.
Wallet operation callbacks retain the same session fences in an internal Hook.
Generated API types remain generator-owned and are excluded from both tools.
Search renders one bounded response with each result's source and full
identity. Same-name assets link to their distinct addresses. Name details
follow the same local expiry rules as other pages. Refresh replaces the
list, and users can refine a prefix at the limit.

Route components and feature-heavy editors/charts are lazy chunks; the initial
asset graph explicitly forbids page, ECharts, x402, verified-source, and
CodeMirror chunks. Hashed assets are built with Gzip/Brotli sidecars and a
SHA-256 size manifest. The embedded handler performs representation-aware
conditional delivery while keeping shell nonces, CSP, immutable caching,
HEAD, range, fallback, and reserved-path behavior intact. One
`/api/v1/events` EventSource carries refresh hints for all pages. Ordinary
hints are batched over 250 ms. Reorganizations and name withdrawals take
priority. Browsing snapshots remain under explicit refresh. The block,
transaction, address transaction and withdrawal lists use the page's
[coverage](api.md#partial-explorer-browsing) to label partial results and
scope empty messages to the available data. A reorganization
or a reconnect cancels any pending home request and withdraws cached home
data before fetching the current branch. A closed EventSource recovers with
one cursor-free connection and bounded backoff.

The generated client sends its highest observed event ID as `min_event_id`
to `GET /api/v1/home`. Event numbers are monotone within a dataset. A
new dataset on the stream invalidates the old view even when its number
is lower. A rejected home floor is cleared only if it is still current.
The client rejects late responses below the current floor
and retries `home_snapshot_unavailable` with the latest floor. The API
shares an in-flight writer read per replica. Each request checks its own
floor, freshness and response metadata. A caller behind its floor waits for
the local relay and rereads the writer within a two-second budget. The API
maintains no home feed, idle refresh loop or per-subscriber snapshot queue.

Public query functions pass React Query cancellation signals to the HTTP client.
Cursor requests include the restart generation in their cache identity, so
recovery from an expired cursor obtains a fresh first page. The Blocks list
follows `meta.next_cursor` until the API omits it. Returning to the first page
reuses cached rows so a new head does not shift the list. Reopening the list
or refreshing it requests the latest head. Block, transaction, address
transaction and address withdrawal pages retain their original Core range
across new heads and backfill. The server checks the range revision and
snapshot and boundary hashes on each continuation. A reorg or rejected
cursor requires a fresh first page.
Block-dependent lists use the resolved block hash. Transaction decoding
resources each retain their own bounded identity-recovery state for the complete
transaction identity.

- The SPA uses the public API for explorer data. Contract `eth_call` and
  `eth_sendTransaction` use only an injected wallet provider.
  Refresh the same-origin target and verified artifact before direct
  interaction. Pin reads to the selected block hash with `requireCanonical`.
  A following read waits for canonical inclusion of the submitted hash.
  Management calls require a separate confirmation, a proven authority
  and the intended target. Recheck those bindings before sending and
  repeat the authority check if the selected block has changed. Calls
  needing proxy or beacon context require that context even in a generic
  ABI form. A wallet or target change invalidates an open confirmation.

- Browser verified-ABI parsing normalizes historical Solidity field omissions
  and consistent `constant`/`payable` flags into one immutable modern ABI.
  Explicit mutability conflicts, invalid entry shapes and resource-limit
  violations fail closed. Published artifacts and provenance are not rewritten.

- Explorer requests use operation functions generated by the pinned Hey API
  generator from OpenAPI. Every SDK call requires the project-owned Fetch client
  in `web/src/api/client.ts`; generated default clients are not imported by the
  application. The adapter fixes requests to same-origin `/api/v1`, preserves
  `no-store`/`same-origin` credentials, and owns browser `fetch`, error and envelope
  handling. EventSource retains its existing recovery lifecycle with a generated
  URL type; binary/CSV operations read the raw successful response body.

- Tailwind is compiled by its pinned Vite plugin into the content-hashed CSS
  asset. The existing base stylesheet remains authoritative, so Tailwind
  Preflight is intentionally omitted; theme-backed and responsive utilities
  implement shared layout primitives without a CDN or frontend runtime.

- The embedded file handler serves real files with `GET`/`HEAD`, but a missing
  route receives the SPA shell only for a non-reserved `GET` that accepts HTML.
  API, compatibility, operational, asset-shaped, malformed, HEAD, and mutating
  misses stay distinguishable. The index is `no-store`; exact Vite
  content-hashed assets are immutable with SHA-256 ETags. A `default-src
  'none'` CSP explicitly permits only required same-origin resource types and
  forbids inline/evaluated script. Optional Turnstile adds only its fixed
  script/frame origin to shell responses when enabled.

### Address DeFi portfolio

The DeFi tab reads one generated-client page with a publication-wide summary.
Protocol selection scopes both the counts and results. Category and attention
filters reset pagination and restrict the rows. While an attention filter is
active, moving focus through the category tabs preserves it until activation.
Group counts and order stay page-local even when a publication disables
cursor navigation on the last page. Incomplete coverage cannot establish an
empty portfolio. Counts describe published observations, including unresolved
positions. Receipt tokens and wrapped equivalents describe the same position.

Concentrated liquidity charts use the published half-open tick range for
status. Approximate pool quotes use the squared Q96 square-root price and
both token precisions. The chart falls back to ticks without unambiguous
units. Details retain exact ticks, Q96, addresses, and atomic amounts.

The API enables `features.ethereum_mainnet_token_icons` in public configuration
only for a bound Ethereum Mainnet chain ID and genesis hash. Both all-role and
split API processes use the identity bound in PostgreSQL. Only then may the UI
show local ETH and allowlisted contract marks. Without confirmation, token
addresses remain visible. Symbols never select a logo.

## Private watchlists and bounded exports

Watches, browser devices and CSV exports require a SIWE session. PostgreSQL
serializes enrollment with chain publication. A ready live poll within the
last minute must match the covered tip. Otherwise enrollment waits for the
next reliable observation. Delivery starts strictly above the later watch
and device height, including after a same-height replacement. Changing
filters, pausing or resuming creates a new watch version. Label edits keep
the current version. Replacing device credentials or its session rotates
the subscription identity.

One maintenance sender per chain advances persistent watch/device positions
through finalized Core and complete Token heights independently. Equal
filters and cursor positions can share one matching read. Each device
retains independent progress and delivery identity. A Core page can cross
up to 64 contiguous empty heights, stopping before a gap or activity. Each page
queues intents and advances progress atomically. A missing Token height
blocks only that input. Event identity uses the watch version, device,
block hash, transaction or log and sub-index position, and event type.
Source revisions fence eligibility but never create a second delivery.
Before sending, the writer rechecks canonicality, source, filters, session,
account and device. A claim commits an unknown outcome before network I/O.
Only unclaimed work resumes after a crash. The provider gets one attempt
with TTL 0. The private ledger stores no payload, label or credentials.
Push transport pins checked DNS addresses and requires public HTTPS endpoints.
The default-off `push.unsafe_allow_private_networks` development option bypasses
only the public-IP restriction, allowing Fake-IP, private and loopback addresses.
HTTPS, TLS validation, redirect rejection, DNS bounds, IP pinning, timeouts and
response bounds remain unchanged in both all and split roles.

The SPA retains its public EventSource. Browser notifications use a same-origin
Service Worker and explicit permission/subscribe controls in Watchlist. Session
expiry, logout, revocation and disabled accounts stop new sends. The worker has
no offline cache; notification clicks open a validated transaction path.
A synchronous CSV request pins its exact UTC interval, filter, finalized
hash and continuous Core and selected Token coverage. Within that interval
it pins the maximum revision separately for each stage. Each stage serializes
revision allocation including withdrawals, so any replacement advances
its own maximum. Finalized exports require the canonical anchor and
complete history for the request. They can proceed without a live head
observation or active sync owner. A recorded safety halt blocks exports.
Notification scans still require a fresh observation and an active owner.
Bounded keyset pages read the writer without a long transaction.
A final writer read rechecks those pins, the same active session and the
unexpired admission before any bytes leave. A newer finalized tip may
extend the range. Withdrawal aborts the file. Only admission needs crash
recovery across API replicas. File bytes and private filters remain in memory.

## Optional browser human verification

Runtime `turnstile.enabled` is the single default-off switch for browser
verification, CSV exports and future Turnstile-protected operations. Actions
remain scenario-specific; adding an operation does not add a configuration
switch. Public config exposes only `enabled` and `site_key` while enabled and
omits the `turnstile` object while disabled. API/all read the secret from
environment or file. The HTTP layer validates
single-use tokens after session/Origin/CSRF and capability checks, before parsing
sources or opening export snapshots. Siteverify checks action and configured
hostname through fixed HTTPS with bounded time/response and no redirects or
retries. Failures are typed and redacted, with no readiness dependency. Browser
widgets are form-local, session-fenced and lazy; native API-key clients and
watch operations retain their existing paths.
