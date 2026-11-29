# P80 — Architecture consolidation

Status: `done`

## Outcome

Give each repeated production rule a named owner and migrate each consumer in
one reversible change. The [architecture map](../architecture/overview.md)
owns the system data-flow graph and links to state and publication ownership.
The [development guide](../development.md) routes changes to source contracts.

## Work Items

| ID      | Status | Depends on | Deliverable                                                                                                                         | Verification                                                                                         |
| ------- | ------ | ---------- | ----------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------- |
| P80-T01 | done   | P00        | Consolidate stored billing usage conversion, execution-revert classification and compatibility address presentation                 | Typed row conversions, package regressions and source/lint gates                                     |
| P80-T02 | done   | P00        | Inspect remaining runtime, browser and tooling dependencies, migrate confirmed duplicate contracts and record retained differences  | Production import graph, boundary tests and affected build gates                                     |
| P80-T03 | done   | P00        | Bind unsigned Go values to PostgreSQL NUMERIC through one exact codec across readers, workers and configuration-bound chain queries | Full-range codec regression, Go package checks and managed PostgreSQL integration                    |
| P80-T04 | done   | P80-T02    | Extract the fork-bound ABI decoder and migrate all readers, workers and selector indexing                                           | Decoder corpus, caller regressions, PostgreSQL and dependency checks                                 |
| P80-T05 | done   | P80-T04    | Reconcile remaining duplicated production rules across the explorer, browser and verification adapters                              | Compare caller contracts, run focused regressions and verify the relevant build and dependency gates |

## Consolidation inventory

The [code dependency and ownership map](../architecture/overview.md#code-dependencies-and-state-ownership)
routes future changes. The decisions below explain which implementations share
a contract and where consumers require different behavior.

| Surface                              | Canonical implementation                                                                                                                                                             | Differences retained after review                                                                                                                                         |
| ------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Billing, SQL and data access         | Four generated billing rows convert to one charge model. Typed unsigned bindings use the dbaccess codec. A configured reader binds its chain at construction.                        | Raw decimal input, SQL NULL and arbitrary-precision balances have distinct validation contracts. Watch start heights compare as complete SQL values.                      |
| RPC, receipts and domain queries     | ethrpc owns revert/capability classification and address formatting. chainbundle validates stored receipt projections. catalog owns token unavailability and activity cursor hashes. | Individual receipts can validate continuity only within that receipt. Whole blocks supply the first log index. Holder and DeFi probes have different evidence thresholds. |
| API, authorization and configuration | Stored key prefixes share the auth validator. Config admission and wire dispatch share reserved-header and loopback predicates.                                                      | Bearer parsing has its own case contract. Browser wallet HTTP has a narrower host allowlist. Application and standalone facilitator credentials have separate scopes.     |
| Browser, design and state            | Shared pagination, presentation labels, log formatting and verification inputs have one owner each. The push panel and session lifetime share locked subscription operations.        | Lifetime cleanup loads on session end. The generated client retains a type-only cycle. Asset budgets check which code reaches the initial route.                          |
| Runtime, errors and telemetry        | Components parse roles. Events classifies persisted halt codes for sync, publication and metrics.                                                                                    | Production registration and the independent component manifest check each other. Retryable errors, fatal readiness and bounded metric labels have separate outcomes.      |
| Toolchain                            | The compiler build stages and signs a complete executable before atomic publication. Native delegation-clearing evidence passes through the production processor.                    | The two runtime topologies exercise identical public behavior. Their databases and fixtures are isolated.                                                                 |
| ABI and parser policies              | Exact verified calldata and constructor checks go directly through abicalldata. The generated SQL row carries the native field types into its domain mapping.                        | Constructor and function decoding have different resource budgets. Metadata validates PostgreSQL-compatible JSON text, including its NUL restriction.                     |

## Review queue

| Decision                                  | Evidence and next action                                                                                                                                                                                                                                                                      |
| ----------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Compatibility of existing quantity inputs | The HTTP `canonicalQuantity` and Etherscan `parseCanonicalDecimal` readers accept some signed text through `big.Int.SetString`. Strict parsing changes the input accepted by these paths. Before tightening admission, decide the public compatibility policy and pin the affected endpoints. |
| Retained independent implementations      | The standalone genesis verification image builds from its own tool directory. Its command lifecycle stays local. PostgreSQL NUMERIC precision, full EVM word range, RPC hexadecimal quantities and 63-bit event IDs each keep their field constraints.                                        |

## Completed optimizations

- **Local SQL row mappings.** Billing, address activity and the Etherscan
  transaction, log and token transfer projections consume typed rows directly.
  Etherscan token information and ERC-20/ERC-721 holding candidates now share
  the nullable display metadata rules and validate their own row identities.
  Catalog transaction resource pages read the resolved inclusion, published stage
  and item rows in one snapshot. Transaction and address logs share a typed log
  projection. Full traces and transaction failures project typed frame rows
  through one mapper. Cached and stored frames share execution identity
  validation. A PostgreSQL replay between publication lookup and frame retrieval
  verifies that one response reads a single generation.

## Acceptance

- [x] A single production implementation serves all consumers of each migrated rule.
- [x] Independent review and targeted tests cover observable behavior; source and build checks enforce the applicable boundaries.

## Current Blockers

None.

## Evidence

- P80-T01. Go and managed PostgreSQL verified prepaid charge conversion,
  receipt projections, stable RPC error classification and Etherscan response
  mapping. Independent review checked nullable fields and error ordering.
- P80-T02. Independent review found no runtime cycles in 207 production
  browser modules. The production build rejects static and lazy cycles in the
  app and workers. The Go compiler resolved 98 packages with integration and
  runtime tags. All 282 Chromium scenarios and 1,056 Vitest cases passed.
  Production-image schema migration, monolithic and split runtime, and x402
  acceptance passed. Generation, lint and repository test gates passed.
- P80-T03. Managed PostgreSQL regressions demonstrated login on chain 10000
  and push notification across heights 9 and 10. Both cases failed before
  repair. The complete managed PostgreSQL and Go race gates passed.
- P80-T04. The pre-migration corpus pins fork and transaction isolation,
  ambiguous layouts, selected-function returns and shared candidate budgets.
  Worker, reader and selector callers use `abidecode`. Independent review,
  targeted race and fuzz runs, managed PostgreSQL ABI and selector regressions,
  full Go tests and the direct/transitive dependency gates passed.
  Exact facet and signature matching admit a genuine zero-selector function
  and exclude selectorless declarations. Registry dispatch retains receive and fallback.
- P80-T05. Independent review followed the numeric, JSON, URL, compiler,
  polling and browser callers through their error paths. Strict EVM word and
  uint64 boundaries, PostgreSQL NUL handling, wake/deadline selection and
  transaction-path checks have executable regressions. The dependency fixture
  failed before the import rule and passed afterward. The full quality gate and
  managed PostgreSQL race suite passed. A separate database run exercised both
  derived-verification workers after their final migration.
  All 282 embedded Chromium cases passed. The final image passed fresh schema
  migration, restart/reorg recovery and x402 settlement in both runtime layouts.
  Hardhat, automatic source discovery and Vyper passed both layouts. Hardhat
  and Vyper wrote matching topology results for the same image after cleanup.
  These are local acceptance results. P70 retains the production release gates.
