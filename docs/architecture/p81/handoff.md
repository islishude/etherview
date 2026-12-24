# Etherview P81 session handoff

Start at the repository root. Copy the following instructions into the new session.

> Continue Etherview P81. Read AGENTS.md, docs/plans/P81-backend.md and docs/architecture/p81/handoff.md first. Check the working tree, task dependencies, blockers and latest acceptance evidence. Preserve existing changes. Continue the work that is ready under the agreed product scope and architecture. After verification, update the evidence under the original P81 task.

## Resuming work

1. Read the [repository instructions](../../../AGENTS.md) and [development guide](../../development.md). Inspect `git status --short --untracked-files=all`, `git diff --cached`, `git diff` and relevant untracked files. When switching branches, worktrees or machines, verify that both the implementation and plan carried over.
2. Follow the [root plan](../../../PLAN.md#current-work) to the [P81 work items](../../plans/P81-backend.md#work-items). Check the [blockers](../../plans/P81-backend.md#current-blockers) and limitations in the [acceptance evidence](../../plans/P81-backend.md#evidence). Resume existing `in_progress` work. Before starting a new `todo`, verify that its dependencies are complete and claim it in the original table to avoid duplicating another session's work.
3. Use the table below to locate the design. Find the IDs in [product coverage](../../plans/P81-backend.md#product-coverage), the user commitments and rationale in [product scope](product-scope.md#all-138-product-decisions), and the minimum inputs, publication conditions and removable dependencies in [section 22](backend.md#22-architecture-mapping-for-all-138-product-decisions). Check the [current architecture guides](../overview.md#domain-designs) and working tree to see what is implemented.
4. Verify against the [testing guide](../../testing.md#common-gates) and [Makefile](../../../Makefile). Record acceptance results, missing evidence and conditions for clearing blockers in [P81](../../plans/P81-backend.md#acceptance). Maintain task status, dependencies and acceptance records only in the plan.

## Reading by task

[Sections 01–04](backend.md#01-goals-sources-of-truth-and-visibility) define chain identity, attachment IDs, evidence and versions. [Sections 09–11](backend.md#09-work-discovery-range-proofs-and-publication) describe coverage, concurrent publication and same-hash corrections. Use the [walkthrough in section 20](backend.md#20-walkthrough-from-cold-start-to-correction-of-the-same-block) to check behavior across modules.

| Task | Design references | What to check |
| --- | --- | --- |
| T01 | [Cold start and backfill](backend.md#06-cold-start-and-historical-backfill) · [Head tracking](backend.md#07-head-tracking-finality-and-recovery) · [Reorgs](backend.md#08-reorgs-and-catch-up-after-downtime) | Maintain one contiguous range. Advance backfill and head tracking independently, resolve forks in the overlap first and preserve finality. |
| T02 | [Bundles and attachment identity](backend.md#03-canonical-chain-block-bundles-and-execution-positions) · [Bundle preparation](backend.md#05-node-evidence-prefetching-and-bundle-preparation) · [Writer takeover](backend.md#10-publication-transactions-and-concurrency) | Distinguish immutable facts from the current attachment. Test A → B → A and stale writers. |
| T03 | [Execution and balances](backend.md#12-transactions-addresses-account-abstraction-and-offline-balances) · [Same-hash corrections](backend.md#11-same-hash-corrections-rebuilds-and-old-versions) | Limit gaps to conclusions that depend on the affected range. Treat late inputs and withdrawn versions separately. |
| T04 | [Assets and NFTs](backend.md#13-assets-nfts-and-holder-publication) · [Holder eligibility](product-scope.md#holder-eligibility-and-publication) | Register rules by chain, token and runtime code hash, optionally including initial allocation addresses. Preserve browsing and exact point lookups for unregistered assets. |
| T05 | [Account abstraction](backend.md#12-transactions-addresses-account-abstraction-and-offline-balances) · [Contracts and verification](backend.md#14-contract-identity-proxies-verification-and-interaction) · [ENS and DeFi](backend.md#15-ordered-state-for-ens-and-defi) · [Consensus and charts](backend.md#16-consensus-chain-status-and-18-charts) | Check distinct execution positions in one block, late evidence, and independent publication and invalidation for six position types, blobs and 18 metrics. |
| T06 | [Native queries](backend.md#17-native-queries-pagination-and-public-updates) · [Tool interfaces](backend.md#tool-interfaces) · [36 V2 actions](product-scope.md#disposition-of-36-v2-actions) | Check shared refresh and cursor invalidation, the four Foundry and Hardhat actions, native proxy jobs and historical GUIDs. Distinguish pricing for 28 native operations from billing under historical aliases. |
| T07 | [Identity, notifications, exports and payments](backend.md#18-identity-notifications-exports-usage-and-payments) | Isolate index replay from user commands. Check confirmation scope, recovery from unknown payment outcomes, outstanding obligations and reconciliation evidence. |
| T08 | [Deployment and recovery](backend.md#19-physical-layout-deployment-and-disaster-recovery) · [Validation and costs](backend.md#21-design-validation-implementation-order-and-costs-to-measure) | Verify net catch-up speed for full history, storage growth, branch replacement costs, hot reads, recovery and parity between deployment modes. |

## T05 verification scope

Read the coverage limitations at the end of the [T05 acceptance record](../../plans/P81-backend.md#p81-t05) first, then inspect the relevant domains. Use these scenarios to identify behavior still requiring evidence. The record tracks actual progress.

- **Address verification** — See [verification matching](../verification.md#submission-matching-and-derived-verification). When a contract is redeployed at the same address with identical runtime code, address reads must still distinguish the two verification identities.
- **DeFi publication** — See [target granularity](backend.md#defi-publication-granularity) and the [current position implementation](../overview.md#defi-positions). Check that a gap in evidence for one address affects only its partition and that the overview, details and pagination use the same version.
- **Proxies and ABIs** — See [execution identity](../contract-intelligence.md#abi-attribution-and-execution-identity). Check unchanged forwarding, rewritten calldata and gaps in trace history separately. Preserve raw input and flag ambiguity when evidence is insufficient.
