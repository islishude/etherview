# Dependency updates

[Development index](../development.md) · Commands run from the repository root.

- [Dependency maintenance](#dependency-maintenance)

## Dependency maintenance

`.github/dependency-registry.json` owns dependencies that require coordinated
updates or dedicated review. Each entry identifies its public release source,
exact linked version positions, update policy, permitted generated locks and
Dependabot exclusions. Versions stay in their existing owning files; the
registry matches them rather than maintaining a second current-version value.
Missing positions, conflicting versions and duplicate ownership fail the gate.
Add new Makefile `*_VERSION` settings to the registry in the same change.
JSON pins use a `jsonPath` array of object keys and a template for the string
value only; whitespace, property order and surrounding commas are not pins.
Updates serialize JSON with two-space indentation and a final newline, preserving
unregistered field values. Non-JSON pins retain exact text templates and counts.

- `make dependency-check` queries upstream versions without modifying files.
  `DEP=caddy` restricts discovery. Output distinguishes available automatic
  candidates, review-only updates, no updates and upstream errors. Network
  discovery is intentionally outside deterministic `make check`. GitHub requests
  use an optional `GH_TOKEN` for authenticated rate limits; the workflow supplies
  its built-in read-only token automatically.
- `make dependency-update DEP=caddy VERSION=2.11.10` illustrates preparing
  an exact update. Use a published version newer than the current pin. Versions
  omit a leading `v`. The command requires a clean working tree, prepares an
  isolated temporary checkout, runs package installation/lock generation and
  candidate regressions, then applies the validated patch without committing.
  Failed preparation leaves the original working tree unchanged. An equal
  version, downgrade, prerelease or review-only dependency is rejected.
- `make test-dependency-updates` checks the registry and runs offline regression
  tests. It also runs through `make test-workflow-scripts` and ordinary CI.

Automatic candidates stay within the current major version; `0.x` candidates
stay within the current minor. Registered npm dependencies follow only
`dist-tags.latest`, including explicit version requests; `next` and other tags
are not candidates. Missing, unpublished, prerelease or deprecated `latest`
versions fail discovery without falling back to other versions. A `latest`
version outside the automatic upgrade boundary is reported for review.
One dependency and all its linked locations form
one PR. pnpm and Python locks are regenerated with their package managers.

`make install-security-tools`, `make install-lint-tools`, and
`make install-preview-tools` resolve govulncheck, gitleaks, golangci-lint, and
mkcert with Go's `@latest` at install time.

Dependabot retains monthly ownership of ordinary Go/npm/Actions/container
updates, including nested E2E Dockerfiles and deployment Compose. Exclusions
cover coordinated pins and rolling toolchain tags. CI and Docker resolve Go,
Foundry, Node.js and pnpm from their stable release channels. The Go module
directive records the source compatibility floor. Pyodide, Reth, the solc
wrapper and Go modules that require source and checksum review are report-only. Reth upgrades
require the Preview payment-chain acceptance.
The uv entry tracks the supported minimum: setup-uv already resolves a version
inside the configured range, so raising that compatibility floor is a reviewed
policy change. Existing Vyper discovery owns new compiler additions. Historical
compiler locks, Solidity fixture versions, sample inputs and authenticated
hashes are not generic upgrade targets.

The weekly workflow, permissions, PR approval and recovery procedure are in
[operations](../operations/maintenance.md#dependency-update-automation). A successful candidate
check is not full production acceptance; all existing PR CI gates still apply.
