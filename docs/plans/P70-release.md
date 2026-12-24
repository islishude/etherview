# P70 — Release

Status: `blocked`

## Outcome

Etherview v1.0.0 has conformance, migration, security, performance, deployment,
and user/operator evidence sufficient for a production public release.
Feature implementation belongs to its owning plan; this plan tracks final
release acceptance and publication only.

## References

- [Root release gates](../../PLAN.md#global-release-gates)
- [Plan catalog](index.md)
- [Architecture](../architecture/overview.md)
- [User Accounts, Billing & Personal Tools](P60-user-auth-billing.md)
- [Operations](../operations.md)
- [Testing](../testing.md)

## Work Items

| ID      | Status  | Depends on                                  | Deliverable                                                                                                                                           | Verification                                      |
| ------- | ------- | ------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- |
| P70-T01 | todo    | P10, P20, P30, P40, P50, P60                | Execution/API/token/holder/proxy/verification/authentication/billing and database-only current-chain ENS v1/v2 conformance matrix                     | conformance suite                                 |
| P70-T02 | todo    | P10, P20, P30, P40, P50, P60                | Threat model, security audit, dependency, compiler, session, holder/payment and ENS source/CCIP/publication review                                    | security gates                                    |
| P70-T03 | blocked | P10, P20, P30, P40, P50, P60                | Monolith/split E2E, migration/rollback, outage, reorg, Holder/payment and ENS recovery/soak, push and disaster cutover                                | Release CI and independent K04, M07, N05 evidence |
| P70-T04 | blocked | P10, P20, P30, P40, P50                     | Full-history load, Holder rebuilds, fork costs, hot reads and 500 RPS reference capacity with concurrent Holder/ENS reconciliation, plus tuning guide | N01, N03 and capacity reports                     |
| P70-T05 | todo    | P00, P10, P20, P30, P40, P50, P60           | User/operator/API/authentication/billing/holder/ENS synchronization and recovery/runbook/upgrade documentation                                        | doc review and link check                         |
| P70-T06 | todo    | P70-T01, P70-T02, P70-T03, P70-T04, P70-T05 | SBOM, checksums, signed multi-arch artifacts and v1.0.0 release                                                                                       | release verification                              |

## Acceptance

- [x] P20-T27, P40-T27 and P50-T81 are delivered;
      P30-T150 proves local all/split behavior and P30-T151 supplies independent
      Mainnet v1/v2 activation, coverage and reconciliation evidence. ENS
      request-time fallback, missing-as-absent results and stale identity display
      cannot be accepted as substitutes.

- [ ] Every required feature plan and root release gate is complete with evidence.
- [ ] Final-revision conformance and monolith/split acceptance cover the same
      public contracts, persistence, outages, reorgs, and payment semantics.
- [ ] All 138 [product definitions](../reviews/backend-product-audit.md#product-audit) have an exercised
      owner in both layouts. Missing evidence never becomes a definitive zero,
      absence or first occurrence.
- [ ] Both layouts pass K04, M07 and N05 with independent records and have
      representative N01, N03, branch switch and hot read measurements.
- [ ] Clean deployment, upgrade, rollback, backup/restore and repair are reproducible.
- [ ] Security review has no unresolved critical/high finding.
- [ ] The named reference environment sustains 500 read requests/second for
      30 minutes with common-query p95 below 500 ms, error rate below 0.1%, and
      core lag no more than two blocks under a healthy upstream.
- [ ] User/operator/API documentation and upgrade guidance match the release.
- [ ] Reproducible signed multi-architecture artifacts include checksums and an
      SBOM, and the release is published only after all acceptance gates pass.

## Current Blockers

P70-T01, P70-T02 and P70-T05 await final review. P70-T03 and P70-T04
need the independent evidence below. P30-T158 still requires independent
position reconciliation against six deployed protocols in both layouts.

ENS conformance/capacity must include profile jobs, name details/alias search,
independent expiry and operation history. The
[profile extension report](../reviews/ens-current-chain-acceptance.md#registration-profile-local-acceptance) is local
evidence and does not extend the [Mainnet samples](../reviews/ens-current-chain-acceptance.md)
or prove full directory coverage. Later multi-payment/facilitator local evidence
likewise does not extend P60-T17's earlier live-payment acceptance.

P70-T04 is blocked on an operator-provisioned reference environment for the
final clean revision and image digest: at least two failure domains with room
for the documented 11-to-20-pod topology, HA PostgreSQL sized for its connection
budget, a named representative chain snapshot with cardinalities, healthy
purpose-specific RPC behavior, and independent timestamp-aligned resource
monitoring. Running the exact 500 RPS/30-minute target there must include
representative high-cardinality native holder pages, `tokenholderlist`,
`tokenholdercount`, and concurrent incremental holder reconciliation while
preserving the existing latency, error-rate, and lag thresholds. Preserving
the load report, resource peaks, monitoring data, and tuning guide clears the
blocker. Use the documented topology and connection budget with ENS workers
inside enrich. Include published-name reads, bounded indexing,
invalidation and refresh in the final capacity run.

P70-T06 remains dependency-gated until P70-T01 through P70-T05 are complete.
No release is authorized by documentation cleanup.

### Backend release acceptance

Use the [external checks](../reviews/backend-product-audit.md#external-acceptance-checks)
as the baseline. Record results for both `all` and split roles against
the release revision and image digest. All five external checks remain open.

#### P70-T03: delivery, reconciliation and recovery

- **K04** is paused at the operator's request. The operator received no
  notification and the outcome is unknown. Never replay that delivery.
  Once resumed, use a [provider route allowed by the sender](../operations/accounts.md#private-watches-notifications-and-csv-exports),
  a signed-in test browser with notification permission, a new matching
  event after the page closes and operator confirmation of receipt.
  Keep the build, layout, browser, OS and permission state with the result.
- **M07** needs a consistent ledger backup and independently retained
  payment evidence covering the backup cutoff and subsequent outcomes.
  Match network, intent and authorization, transaction, payer, asset,
  recipient, amount, receipt and transfer to each reservation and credit.
  Include outstanding or uncertain attempts. A designated test deployment
  can supply the records without initiating new payments.
- **N05** needs an empty, isolated target in a separate failure domain,
  a matched database and object archive backup, source chain, Genesis
  and dataset identities, an independently trusted finalized height and
  full hash, and any intervening history. Retain delivery records and M07
  evidence separately from the backup. Follow the [restore procedure](../operations/recovery.md#restore-a-backup)
  with operational sends and payments disabled on the copy.
- For unresolved Sourcify dispatches, follow the
  [read-only reconciliation procedure](../operations/verification.md#sourcify-operations).
  Preserve the original identity and unresolved outcome if the service
  cannot confirm the result. Never issue a replacement POST as a probe.

#### P70-T04: history and capacity

- **N01 and N03** need the target chain and representative history range,
  live observation window, sustained request and concurrency limits,
  tracing and historical state allowances and the total cost or request
  ceiling. Supply any separate head, archive, Trace, state or Beacon
  sources needed by the workload. For N03 supply the
  [reviewed Holder rules](../operations/recovery.md#holder-reconciliation)
  and full or segmented rebuild targets. No eligible asset can be inferred
  from a successful RPC call.
- Measure sustained net catch-up rate and storage amplification under the
  archive quota with live arrivals, large contract calls and a range of hot
  addresses. Compare the first complete answer against an authenticated
  checkpoint where supported. Measure full and segmented Holder rebuilds
  over longer histories under a real state provider budget. Track storage
  retention and reclamation during continued arrivals.
- Measure branch switch time and hot read cost with large bundles, concurrent
  publications, many affected Holder and DeFi releases, and repeated forks
  with distinct event signatures. Include release invalidation and inactive
  directory scans as history grows.
- Run [the reference soak](../testing/performance.md#commands) for 30 minutes
  at 500 RPS with Holder and ENS work active. Require at least 495 successful
  RPS, p95 below 500 ms, errors below 0.1% and final lag at most two blocks.

## Evidence

Final release acceptance is incomplete. Feature-level historical results remain
in their owning plans and do not close final conformance, security, topology,
documentation or capacity gates. Record final revision/image-bound reports and
artifact identities here as those gates complete. Documentation consolidation
establishes no new release acceptance.
