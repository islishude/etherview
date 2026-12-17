# Dependency updates

[Development index](../development.md) · Commands run from the repository root.

- [Dependabot](#dependabot)
- [Coordinated updates](#coordinated-updates)

## Dependabot

[Dependabot](../../.github/dependabot.yml) checks ordinary Go modules, pnpm
workspaces, GitHub Actions, Dockerfiles and Compose manifests monthly. The uv
job covers the tooling project in `compiler/vyper`, including `packaging` and
its `uv.lock`. Dependabot excludes `compiler/vyper/versions/**` because contract
verification relies on the exact dependencies pinned for each compiler version.
The dedicated Vyper workflow discovers new supported compiler
versions and prepares their application lock and reference fixtures. Historical
compiler locks, Solidity fixtures and authenticated artifacts follow their
compiler-specific procedures.

Dependabot proposes Caddy, Rundler, Reth and Lighthouse image updates from the Preview
Compose manifests. The gateway and Reth payment fixture tests use the same
images as Preview. Rundler PRs require the real PoS and v0.9 acceptance in
[Preview contract tests](../../preview/docs/testing.md#preview-application-contracts-acceptance).
Reth has a dedicated Dependabot group for both chains. Its PRs require Preview consensus
and payment-chain acceptance, including the restart and identity checks in
`make preview-contracts-check`.
The dedicated `preview-lighthouse` group updates the Beacon node and validator
client together. Verify block production, restart and finality with
[`make test-preview-consensus-full`](../../preview/docs/testing.md#real-lighthouse-preview-acceptance).

Dependabot tracks pinned Foundry releases separately for the Forge client
Dockerfile (`foundry-client`) and the runtime and x402 Anvil services
(`foundry-anvil`). Review both groups when upgrading Foundry.

CI installs Foundry from the stable channel. CI and Docker resolve Go,
Node.js and pnpm from rolling release channels.
`make install-security-tools`, `make install-lint-tools`, and
`make install-preview-tools` resolve govulncheck, gitleaks, golangci-lint and
mkcert with Go's `@latest` at install time.

## Coordinated updates

`.github/dependency-registry.json` owns dependencies that require coordinated
updates, dedicated review or discovery outside a supported manifest. Entries
identify release sources, version positions, update policies and applicable
Dependabot exclusions. The registry checks version agreement across owning files.
JSON pins identify string fields by `jsonPath`. Other pins use exact templates
and counts.

The Go directive in `go.mod` records the source compatibility floor and has
its own stable-release discovery. Dependabot can raise the directive when a
module update requires it. The registry checks standalone Go releases.

| Report-only entry | Coordinated change                                                                                                                              |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| Pyodide           | Update the modern execution runtime, its policy, generated manifests and Vyper application lock. Discover candidates from the npm `latest` tag. |
| Pyodide legacy    | Update the separate legacy runtime and regenerate its identity and application lock. Discover candidates from the npm `stable-0.29` tag.        |
| Geas              | Synchronize the genesis verifier's recorded compiler version and review source and module checksum.                                             |
| solc wrapper      | Synchronize the SEA build, manifest, Go runtime and native acceptance. The historical solc fixtures retain their versions.                      |
| ENS               | Pin the source commit, refresh the source archive and regenerate Preview genesis allocation and contract manifests.                             |

CI already selects a compatible uv executable using `tool.uv.required-version`
in `compiler/vyper/pyproject.toml`. Raising the minimum is a compatibility
policy change and requires reference resolver tests.

- `make dependency-check` queries upstream versions without modifying files.
  `DEP=go` restricts discovery. Output distinguishes available automatic
  candidates, review-only updates, no updates and upstream errors. Network
  discovery is intentionally outside deterministic `make check`. GitHub requests
  use an optional `GH_TOKEN` for authenticated rate limits; the workflow supplies
  its built-in read-only token automatically.
- `make dependency-update DEP=go VERSION="$new_go_version"` prepares an exact
  update. Set `new_go_version` to a published version newer than the current pin. Versions
  omit a leading `v`. The command requires a clean working tree, prepares an
  isolated temporary checkout, validates the registry, documentation links and
  diff, then applies the patch without committing.
  Failed preparation leaves the original working tree unchanged. An equal
  version, downgrade, prerelease or review-only dependency is rejected.

Automatic candidates stay within the current major version. Candidates on
`0.x` stay within the current minor. Each report-only npm entry tracks a
published, stable, non-deprecated version from its configured distribution tag.
One automatic candidate and its linked locations form one PR.

See [operations](../operations/maintenance.md#dependency-update-automation)
for the weekly workflow, permissions, PR approval and recovery. Full PR CI
remains required after candidate preparation.
