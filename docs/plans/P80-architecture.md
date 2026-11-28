# P80 — Architecture consolidation

Status: `in_progress`

## Outcome

Give each repeated production rule a named owner and migrate each consumer in
one reversible change. The [architecture map](../architecture/overview.md)
owns the system data-flow graph and links to state and publication ownership.
The [development guide](../development.md) routes changes to source contracts.

## Work Items

| ID | Status | Depends on | Deliverable | Verification |
| --- | --- | --- | --- | --- |
| P80-T01 | in_progress | P00 | Consolidate stored billing usage conversion, execution-revert classification and compatibility address presentation | Typed row conversions, package regressions and source/lint gates |
| P80-T02 | in_progress | P00 | Inspect remaining runtime, browser and tooling dependencies, migrate confirmed duplicate contracts and record retained differences | Production import graph, boundary tests and affected build gates |
| P80-T03 | in_progress | P00 | Bind unsigned Go values to PostgreSQL NUMERIC through one exact codec across readers, workers and configuration-bound chain queries | Full-range codec regression, Go package checks and managed PostgreSQL integration |

## Review queue

| Surface | Owner and investigation |
| --- | --- |
| Billing and storage | Four generated rows now share the charge model. Audit typed unsigned SQL parameters separately from nullable values and untrusted decimal text. |
| Execution state | NFT observation and contract probes now use the RPC classifier; holder invalid-opcode and DeFi code-only rules have distinct outcomes. |
| Public API | Etherscan wraps the infallible geth address formatter with an error return. Keep raw address decoding and receipt success checks at their current boundaries. Compare stored receipt projections across both readers. |
| Identity and configuration | Compare prefix validation in auth, billing and HTTP. Check facilitator header policy at config admission and HTTP dispatch. |
| UI and state | Inspect route, component, query and generated-client imports for cycles and repeated browser policies. |
| Runtime and tooling | Inspect role wiring, retry/observability ownership and existing automated checks before extending them. |

## Acceptance

- [ ] A single production implementation serves all consumers of each migrated rule.
- [ ] Independent review and targeted tests cover observable behavior; source and build checks enforce the applicable boundaries.

## Current Blockers

None.

## Evidence

Package regressions cover migrated billing, receipt, identity and browsing paths. Managed PostgreSQL exercised prepaid usage and Etherscan reads. Runtime and repository gates are in progress.
