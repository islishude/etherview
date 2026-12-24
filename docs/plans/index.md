# Plan Catalog

The root [implementation plan](../../PLAN.md) owns current status and release
dependencies. This catalog groups the child plans by responsibility.

## Core chain and data

- [P00 — Foundation](P00-foundation.md)
- [P10 — Indexing](P10-indexing.md)
- [P20 — Enrichment & Durable Archives](P20-enrichment.md)

## Contract platform and runtime

- [P30 — Contract Platform & Runtime Operations](P30-contract-verification.md)
  is the canonical plan for contract verification, contract intelligence, and
  shared runtime/operations responsibilities.

## Public API and Web capabilities

- [P40 — API & Data Exports](P40-api.md)
- [P50 — Embedded Web](P50-web.md)

## User accounts and billing

- [P60 — User Accounts, Billing & Personal Tools](P60-user-auth-billing.md)

## Release

- [P70 — Release](P70-release.md)

## Consolidated capability ownership

The architecture consolidation (P80) and backend rewrite (P81) are folded
into the milestones below. The [product audit](../reviews/backend-product-audit.md#product-audit)
records local coverage and the five open [release checks](P70-release.md#backend-release-acceptance).

| Former items | Owning milestones                                             | Scope                                                                      |
| ------------ | ------------------------------------------------------------- | -------------------------------------------------------------------------- |
| P80-T01, T03 | P00-T04, P10-T01, P40-T06, P60-T13                            | Exact SQL values, RPC errors, address presentation and billing rows        |
| P80-T02, T05 | P00-T03, P00-T05, P30-T33, P50-T01                            | Dependency checks, shared runtime, compiler and browser rules              |
| P80-T04      | P20-T02, P30-T20                                              | Fork-bound ABI decoding                                                    |
| P81-T01, T02 | P10-T02 through T05, P30-T154                                 | Continuous history, durable block facts and writer takeover                |
| P81-T03      | P10-T08, P20-T36 through T39, P40-T37                         | Execution inputs, coverage and historical balances                         |
| P81-T04      | P20-T04, P20-T09, P20-T18, P40-T21                            | Token, NFT and Holder publications                                         |
| P81-T05      | P20-T13, T17, T19–T21, T27, T33, T35; P30-T15, T20, T24, T158 | Contract identity, ERC-4337, consensus, archives, ENS, charts and DeFi     |
| P81-T06      | P40-T01, T05, T06, T09; P50-T11, T14                          | Native API, shared refresh, verification tools and browser workflows       |
| P81-T07      | P40-T23, P50-T74, P60-T11–T13, T18, T20, T25, T26, T32        | Export, watches, charges and payment recovery                              |
| P81-T08      | P10-T04, P10-T05, P30-T33, P70-T03, P70-T04                   | Local history and topology checks; independent recovery and capacity gates |

ENS discovery, resolution, registration profiles and history belong to P20-T27;
P40-T27 owns database-only APIs and P50-T81 owns browsing. P30-T150 retains local
production acceptance and P30-T151 retains independent representative Mainnet
reconciliation. Those evidence boundaries remain separate.

Completed follow-up items are folded into their existing capability milestone:

| Owning milestone                                    | Folded identifiers                                                                  |
| --------------------------------------------------- | ----------------------------------------------------------------------------------- |
| P20-T01 / P20-T13 / P20-T20 / P20-T27               | T10 / T03 / T32 / T28–T31 respectively                                              |
| P30-T15 / P30-T138 / P30-T141 / P30-T144 / P30-T150 | T16 / T142 / T140 / T143 and T145 / T149 respectively                               |
| P40-T11 / P40-T21 / P40-T22 / P40-T27               | T30 / T31 (NFT/statistics scope in T03) / T32 / T28–T29 respectively                |
| P50-T01 / P50-T11 / P50-T75 / P50-T81               | T76 / T84 / T85 / T82–T83 respectively                                              |
| P60-T13 / P60-T25 / P60-T26                         | T22–T23 (whole-token input in T14) / T24 / T30 respectively                         |
| P60-T20                                             | T19's durable notification design is removed; current delivery is volatile Web Push |

These are ownership redirects, not new acceptance claims. Historical review
identifiers remain provenance. Superseded implementations and routine change
logs live in Git, not additional archive plans.

## Planning and retention

Follow the [planning threshold](../development.md#planning-threshold). Plans
track substantial capabilities, architecture migrations and unresolved release
gates. Completed plans are compact milestone summaries, not maintenance logs.
Remove obsolete or routine items after resolving incoming dependencies, code
TODOs and documentation links. Git retains detailed history; do not create an
archive copy of the deleted ledger. Preserve unresolved blockers and acceptance
limits. Historical review identifiers are provenance, not active work.

P55 (proxy interaction) was absorbed by P20/P30/P40/P50. P66 (accountless
request billing) was replaced by P60. Neither has active work.

## Identifier allocation

Never renumber or reuse an allocated ID, including removed items. Allocate a
new item only when the planning threshold is met, above both the watermark
below and every item currently in its plan. Advance the watermark in the same
change. New plan IDs start at P82; all lower gaps and retired prefixes stay reserved.

| Plan          | Highest allocated task number |
| ------------- | ----------------------------- |
| P00           | 14                            |
| P10           | 8                             |
| P20           | 40                            |
| P30           | 161                           |
| P40           | 37                            |
| P50           | 91                            |
| P60           | 32                            |
| P70           | 52                            |
| P80 (retired) | 5                             |
| P81 (retired) | 8                             |
| P55 (retired) | 4                             |
| P66 (retired) | 8                             |
