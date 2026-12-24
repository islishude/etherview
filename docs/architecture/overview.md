# Architecture Overview

Etherview is a single-chain execution-layer explorer packaged as one Go binary
with an embedded React SPA. PostgreSQL owns chain identity, canonical history,
work scheduling and publication. Optional services extend capabilities without
replacing that authority.

## Runtime Shape

The same component graph runs as `serve --roles=all` or split-role processes.
Typed builders register each role's components; an independent production
manifest and parity tests enforce identical behavior across both layouts.
The shared supervisor owns startup, readiness, cancellation and bounded shutdown.
Operational readiness requires PostgreSQL; API readiness also requires durable
core readiness. See [runtime and component boundaries](runtime.md).

```mermaid
flowchart LR
    RPC[Execution RPC] --> Sync[Sync and canonicalizer]
    Sync --> PG[(PostgreSQL writer)]
    PG --> Jobs[Durable jobs and outbox]
    Jobs --> Workers[Enrich, trace and metadata workers]
    Workers --> PG
    Beacon[Optional Beacon API] --> Sync
    Sync --> Archive[(Durable blob archive)]
    PG --> API[API and event relays]
    Reader[(Optional PostgreSQL reader)] --> API
    Archive --> API
    API --> Web[Embedded React SPA]
    API --> Verify[Durable verification jobs]
    Verify --> Compiler[Verification workers and restricted compilers]
    Compiler --> PG
```

The diagram shows data flow, not independent databases for each role. API
admission, worker leases and publication all use the same PostgreSQL authority.
Public reads use the writer. A configured reader participates in startup
identity validation and readiness. Verification workers own compiler execution; API processes admit
and read jobs. Compiler catalogs, metadata sources and payment facilitators have
separate bounded external-service contracts.

### Companion executables and delivery surfaces

| Entry point                           | Responsibility and direction of dependency                                                                                                                                                                                                                  |
| ------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/etherview`                       | CLI and deployment entry point for the explorer. Role builders assemble the same components for individual roles and `all`. Operator commands use the configured chain and database.                                                                        |
| `cmd/x402facilitator`                 | Separate payment service. Explorer billing calls its authenticated HTTP interface. The facilitator owns its settlement journal, network selection, payment-chain RPC and signer. See [accounts and billing](billing.md#standalone-multi-chain-facilitator). |
| `compiler/`                           | Builds the solc-js and Python WASM executors and Geas helper used by verification workers. Compiler identity, input and output checks belong to [verification](verification.md#compiler-identity-and-isolation).                                            |
| `deploy/`                             | Production packaging, role configuration and service topology. The [runbook](../operations.md) owns operator procedures.                                                                                                                                    |
| `compose.yaml`, `preview/` and `e2e/` | Preview owns its disposable chains and fixtures. E2E runners provision isolated databases or node topologies and exercise public behavior. The [testing guide](../testing.md) routes each property to its acceptance gate.                                  |
| `tools/`                              | The Preview genesis verifier reads its source inventory and publishes genesis sources through the ordinary explorer API. The Safe manifest generator produces the fingerprint data consumed by enrichment. Neither runs in the explorer's request path.     |

## Code dependencies and state ownership

An arrow in this graph means “imports”. The runtime graph above shows the
direction in which data travels. The Go compiler checks package cycles.
Use `go list -tags=integration,runtimee2e -f '{{.ImportPath}} {{join .Imports " "}}' ./...`
to inspect the full Go dependency graph for the current checkout.

```mermaid
flowchart LR
    App[app role builders] --> HTTP[httpapi]
    App --> Query[query]
    App --> State[state]
    HTTP --> Contract[publicquery]
    Query --> Contract
    State --> Contract
    State --> Catalog[catalog]
    Catalog --> Decimal[decimal]
    Query --> Decimal
    Verify[verification workers] --> Poll[polling]
    Sync --> Poll
    Enrich[enrich workers] --> Poll
    Catalog --> ABI[abidecode]
    Enrich --> ABI
    Selectors[verifiedselector] --> ABI
    Query --> Bundle[chainbundle]
    Sync[syncer] --> Bundle
    Sync --> Input[chaininput]
    Enrich --> Input
    Sync --> Events[events]
    Metrics[observability] --> Events
    Page[React routes] --> Component[shared components]
    Page --> Client[browser API modules]
    Client --> Generated[generated same-origin client]
```

| Change surface                        | Owner and permitted consumers                                                                                                                                                                                                                                                   |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Execution facts and state acquisition | Sync pins the execution or Beacon endpoint and block identity. Readers and processors consume PostgreSQL facts and bounded, typed acquisition results. `chainbundle` owns receipt decoding and checks internal consistency.                                                     |
| Publication, jobs and caches          | The PostgreSQL writer commits canonicality, leases, publication and outbox records. Reader projections, Redis, NATS and trace caches consume those facts. PostgreSQL manifests authorize optional durable blob bodies.                                                          |
| SQL and domain values                 | sqlc generates typed requests and rows from `internal/db/queries`. The `internal/db` package owns pgx binding and exact numeric text conversion. Domain readers own nullability, range and integrity errors.                                                                    |
| HTTP and identity                     | OpenAPI generates Go and TypeScript wire contracts. `httpapi` maps domain outcomes to transport responses. `auth` owns API key wire and storage rules, `userauth` owns SIWE/session lifecycle, and `billing` owns prepaid credit and settlement.                                |
| Configuration and network access      | `config` loads defaults, YAML and role-scoped overrides. `components` parses role selections. `netpolicy` owns shared network predicates. Each adapter retains its protocol, credential and retry constraints.                                                                  |
| Errors and observability              | The producer classifies failures. `ethrpc` classifies RPC responses, and `events` owns persisted sync safety codes. The sync loop, writer and metrics consume those codes. Metrics and logs carry bounded diagnostics.                                                          |
| Browser views and state               | Routes compose shared components and domain views. React Query owns request caching, the route owns navigation and cursor history, and the session provider owns browser identity. Shared labels belong to i18n. The design guide and shared UI components govern presentation. |
| Build and verification                | Go embeds the Vite-built SPA. Isolated compilers execute verification jobs. The Makefile selects generation, depguard, Oxlint, Vitest, Playwright and managed PostgreSQL/Compose checks. The testing guide defines what each gate establishes.                                  |

### Shared rules at module boundaries

| When changing                | Implementation and caller responsibilities                                                                                                                                                                                                                                                                            |
| ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Decimal input                | `internal/decimal` owns canonical unsigned text, exact uint64 and EVM word parsing. Each caller selects its width, zero policy and business error. A PostgreSQL NUMERIC(78,0) field can exceed uint256. Query diagnostics, permissive compatibility inputs and hexadecimal RPC quantities retain their own contracts. |
| Worker waiting               | `internal/polling` owns a single cancellable delay or wake. The caller owns its wake channel, backoff, jitter, lease and cancellation result. Periodic heartbeats, reusable timers and compiler teardown retain their distinct lifecycles.                                                                            |
| Compiler subprocesses        | `verify.runCompilerProcess` applies the platform's cancellation and termination policy for solc-js, Geas and Vyper. Each executor owns its arguments, environment, working directory, identity verification and output interpretation.                                                                                |
| JSON and URL inputs          | `jsonstrict` checks text encoding for strict JSON and PostgreSQL-bound metadata. Metadata adds its document limits and PostgreSQL NUL constraint. `netpolicy` checks individual URL segments for fetch adapters. Operator URL configuration retains its recursive decoding policy.                                    |
| Browser state and navigation | The i18n module owns stage labels. The push worker validates transaction navigation both when receiving a summary and when handling a stored notification. Preview browser suites share Chromium host mapping and certificate-key pinning.                                                                            |

Depguard keeps the numeric and polling packages independent of the application's
storage, runtime and transport modules. The [lint gate](../testing/quality.md#commands)
checks the import boundary against both production code and deliberately invalid fixtures.

## Chain Correctness

Each deployment binds chain ID and genesis hash. Blocks retain immutable hash
identity; canonical height is a mutable mapping, and reorgs retain orphan facts.
The first verified head opens one continuous browsing window. Live sync extends
its right edge and leased history extends its left edge. Recent reads can be
ready while the prefix checkpoint and history-dependent answers are pending.

Core facts commit atomically. Derived output becomes visible only through the
exact canonical block, stage version, lease and publication generation. Reorgs
and replay withdraw stale publications; raw rows alone never prove readiness.
RPC state reads stay pinned to one endpoint and exact block hash, without
falling back to height or `latest`. Database snapshots close before external
calls, and publication rechecks identity and ownership afterward. See
[indexing](indexing.md) and [durable publication](publication.md).

## Public Boundaries

The native API lives under `/api/v1`, the source verification adapter under `/v2/api`,
and operational endpoints on a separate listener. OpenAPI owns generated server
and browser contracts; integers beyond JavaScript's safe range are strings.
Unavailable, incomplete and observed-empty data remain distinct states.

Explorer traffic uses the generated same-origin client. Contract calls and
transactions use the injected wallet boundary. Browser sessions, API keys and
payment identities retain separate authorization rules. Compiler execution,
metadata retrieval and external adapters enforce bounded work, network policy
and redacted typed errors. See [API contracts](api.md), [Web boundaries](web.md)
and [accounts and billing](billing.md).

## Storage and optional capabilities

PostgreSQL owns canonical mappings, jobs, leases, manifests and publication.
NATS wake notifications, Redis and normalized-trace object caches are disposable
accelerators with bounded fallback. The blob archive is different: it durably
owns raw bodies, while PostgreSQL owns their identity and visibility. Losing
archived bodies affects retrieval and requires recovery.

Consensus observations and blob/request workers are optional enrichment; they
do not drive execution fork choice or core readiness. Contract verification
requires local compiler matching and canonical publication checks; an external
source label does not establish local verification. See
[storage boundaries](storage.md), [consensus and archives](consensus.md) and
[verification](verification.md).

## Domain designs

[Native Balance Index V2](native-balances.md) describes block-local ETH
indexing, effective publication, recovery after BAL expiry and historical
reads from PostgreSQL.

| Domain                                                                       | Detailed design                                                                       |
| ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| Components, package boundaries, readiness, telemetry and replica ownership   | [Runtime](runtime.md)                                                                 |
| PostgreSQL pools, SQL ownership, partitions and disposable accelerators      | [Storage](storage.md)                                                                 |
| Genesis, RPC ingestion, coverage, reorgs, repair and pending transactions    | [Chain indexing](indexing.md)                                                         |
| Leases, generations, journals, outbox, events, statistics and UserOperations | [Durable publication](publication.md)                                                 |
| Trace, proxy, Diamond, CWIA, ABI and execution identity                      | [Contract intelligence](contract-intelligence.md)                                     |
| Verification jobs, compilers, Sourcify and source discovery                  | [Contract verification](verification.md)                                              |
| HTTP contracts, search, partial browsing and event-log queries               | [Public API](api.md) and [Source verification adapter](etherscan-v2-compatibility.md) |
| Embedded assets, client lifecycle, watches, push, exports and Turnstile      | [Web and browser services](web.md)                                                    |
| ENS discovery, registration, resolution, history and invalidation            | [Background ENS](ens.md)                                                              |
| Balances, holder reconciliation, NFT metadata and media                      | [Tokens and NFTs](tokens.md)                                                          |
| Keys, prepaid credit, payment options and facilitator settlement             | [Accounts and billing](billing.md)                                                    |
| Amsterdam, Beacon observations, execution requests and blob archives         | [Consensus and protocol projections](consensus.md)                                    |
| Disposable local nodes, gateway, genesis contracts and payment fixtures      | [Preview architecture](../../preview/docs/architecture.md)                            |

## Source-of-Truth Routing

This overview and its topic documents describe the current architecture and
its constraints.
[Development](../development.md) owns change workflow;
[testing](../testing.md) and the [Makefile](../../Makefile) own validation;
[operations](../operations.md) owns deployment, telemetry interpretation and recovery.
[Plans](../plans/index.md) retain substantial delivery milestones, acceptance and
unresolved blockers. Routine change evidence belongs in PRs and Git.

## DeFi positions

The optional enrich-owned DeFi index uses reviewed current-chain deployment
identities, canonical Transfer candidates and exact-block state inputs collected by sync.
PostgreSQL retains resumable runs, immutable observations and lease-fenced
publications. A deployment seals discovery before publishing any owner. An
owner becomes readable when every candidate for that owner has an observation.
An empty set is conclusive only after discovery. Pending requests rotate behind
untouched candidates. A failed position marks only its owner's result partial,
while incomplete instrument discovery applies to the deployment.

API readers select a common canonical target across the requested deployments
and pin the corresponding run IDs for the summary, filters and subsequent
pages. Reads never call RPC. A correction anywhere in discovery retires the
affected runs, including already visible owners. See the
[DeFi runbook](../operations/defi.md).
