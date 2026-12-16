# Etherview repository instructions

## Before editing

Inspect staged, unstaged and untracked changes. Preserve existing work.

Read the [development guide](docs/development.md), relevant
[architecture sections](docs/architecture/overview.md) and applicable
[testing rules](docs/testing.md). Follow the development guide's
[coding conventions](docs/development.md#coding-and-abstraction) and
[review and repair scope](docs/development.md#review-and-repair-scope).

- For UI presentation or shared components, follow the
  [design style guide](docs/design-style-guide.md).
- Apply the [planning threshold](docs/development.md#planning-threshold).
  Routine maintenance normally needs no plan entry.
- When scope, dependencies, acceptance or blockers of planned work change,
  read [PLAN.md](PLAN.md) and the [owning child plan](docs/plans/index.md).
- For planned work, claim a dependency-ready item before implementation. Update the milestone
  in place, preserve blockers and clearing conditions, and never reuse or
  renumber IDs. Sync the root only for scope, dependency or overall status changes.

## Preserve these boundaries

- Target the fresh-database schema. Add compatibility adapters, startup
  backfills or legacy readiness states only on explicit request.
- PostgreSQL owns identities and publication. Store optional blob bodies in
  durable object archives with PostgreSQL-owned manifests. Redis, NATS and
  trace caches are disposable.
- Preserve chain and block identity, canonical and orphan history, and
  lease-fenced atomic publication. Pin RPC state reads to one endpoint and
  the exact block hash. Never fall back to height or `latest`.
- Close database snapshots before external calls. Recheck identity and
  ownership before publishing. Bound untrusted input and work. Return stable
  typed errors without nested errors, URLs or credentials.
- Keep components and persistence identical across `serve --roles=all` and
  split roles. Align builders, production manifest, readiness, shutdown and
  parity tests.
- Edit public HTTP contracts in `api/openapi.yaml` and production SQL in
  `internal/db/queries/`. Regenerate derived files. Never edit them by hand.
  Encode public integers outside JavaScript's safe range as strings.
- Keep secrets server-side and role-scoped. Use the generated same-origin
  client for explorer traffic and allowlisted injected-provider RPC for wallets.

Document changed boundaries in the relevant architecture guide without separate
decision records. Put operator procedures in the [runbook](docs/operations.md).

## Verify and report

Deliver [focused regressions](docs/testing.md#test-design) with behavior changes.
Run them first, then every applicable [gate](docs/testing.md#common-gates)
using the current [Makefile](Makefile). For this file, run `make docs-check`
and `make plan-check`.

If blocked, follow the [host failure matrix](docs/testing.md#restricted-automation-hosts)
and continue independent work. Keep required targets and acceptance criteria
intact. Report outstanding checks and what would unblock them.

Review the final diff and working tree. Record commands, results and limits
in the PR or completion report following the [evidence rules](docs/testing.md#evidence-rules).
Claim completion only after applicable checks pass. For planned work, record
concise acceptance evidence in the owning milestone before marking it `done`.

Keep this file limited to repository-wide rules and document routing. Add nested
`AGENTS.md` files only for genuinely different subtree rules.
