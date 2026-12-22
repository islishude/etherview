# Preview Testing

[Documentation index](README.md). Run shell commands from the repository root.

### Preview gateway regressions

`make test-preview-gateway` runs the shipped Caddyfile against the pinned
Caddy image declared in `preview/compose/compose.gateway.yaml`, with isolated
upstreams and a test-only trusted CA.
It covers domain routing, raw IPFS paths, CORS, TLS, request limits, streaming,
cancellation, deadlines and WSS/SSE idle connections. Origin regressions cover
arbitrary website, extension, null and absent Origins for Reth RPC/preflight/WSS,
plus the unchanged Beacon/Bundler allowlist and its override. These checks do
not establish an actual MetaMask extension connection. The official image is
pulled through `make preview-images`; no custom gateway binary is built.

Preview browser acceptance requires the locked pnpm workspace and Chrome, or
`PLAYWRIGHT_USE_BUNDLED=1` with `pnpm --dir web exec playwright install chromium`.
The metadata gate runs real SIWE, CSRF, wallet URL and node CORS/WSS/SSE browser
checks only after the first mined transaction, beyond the genesis waiting period.
Metadata acceptance requires the explicitly allowlisted local IPFS image to
project as `available` with its exact HTTPS navigation URL while the worker
successfully fetches metadata text. Navigation regressions retain default-empty
and unlisted-local-origin rejection, exact host/port matching, confirmation before
requests, cancellation, and opener-free/no-referrer navigation. Config and app
regressions prove that navigation exceptions never authorize media or metadata
network fetches.
It trusts only the test certificate SPKI and explicitly grants local-network
permission to its test pages; it never disables general TLS verification.

Full acceptance runs `make test-preview-metadata`, `make test-preview-consensus`,
`make test-preview-contracts` and `make test-preview-x402`, plus `make check`, `make test-e2e`,
`make test-runtime-e2e`, and `make test-rustfs`. Preview clients use the trusted
HTTPS virtual hosts with test-owned ephemeral port mappings. The actual app
still owns same-origin browser security and session checks.

`go test ./e2e/previewmetadata -run TestPreviewGenesisSystemContracts` checks
the Preview template against the pinned Geth system contract allocations in the
ordinary Go test suite. Receipt polling retains compatibility with null results and Geth's
specific transaction-indexing RPC error within the existing three-minute wait;
other RPC/transport failures and mismatched transaction hashes remain fatal.

## Compiler cache regressions

`make preview-network-check` includes compiler-cache regressions for repeated
initialization with mapped ownership, application-visible UID/GID and mode
rejection, redirected paths, access-probe failure and cleanup, artifact
preservation, and isolation/failure propagation of both helper containers.
For Docker-backed validation, use a dedicated temporary bind directory with
`PREVIEW_COMPILER_CACHE_DIR`: run initialization twice, check access as
`65532:65532`, and clean it after stopping its consumers. Never use the daily
cache for destructive rejection or cleanup tests. A Docker-managed volume
can separately exercise native Linux ownership rejection without Desktop
bind-owner mapping.

## Real Lighthouse Preview acceptance

`make test-preview-metadata` now uses the real PoS Preview network and locally
signed transactions. It preserves the offline Kubo, two-version NFT metadata,
restart, Amsterdam header and exact EIP-7708 log decoding in split and
all-role layouts. Every test owns its generated network bundle, Compose project,
volumes and ephemeral loopback ports; it never overwrites the daily Preview.

All four Preview E2E gates also own a separate compiler bind directory. They
use the same restricted initialization and cleanup tool as daily Preview,
with UID/GID 65532 and mode 0750. Cleanup stops the Compose project before
removing the private cache and fails the test if either step fails. Reports
remain host-owned and outside this cache. The existing Preview CI gates verify
this lifecycle on native Linux; Docker Desktop evidence alone does not establish
native Linux host cleanup behavior.

`make test-preview-consensus` runs the
[Compose-pinned Reth and Lighthouse images](../compose/compose.chain.yaml)
with Gloas at genesis and the durable RustFS archive. Daily Preview,
metadata acceptance and consensus acceptance share the minimal Beacon preset
with eight slots per epoch and three seconds per slot. The metadata,
consensus and contract scenarios verify the live Beacon preset and timing. The generator
revision and configuration are part of the network fingerprint. Older bundles
require explicit reinitialization.
The default target is a single split-role smoke test: send one real blob
transaction with cell proofs, wait for publication, and check the exact
Beacon/execution association, consensus-selected slot, execution requests,
manifest checksum and KZG commitment and independent Beacon readback. Compare
the archived bytes from the authenticated native developer download
against the submitted blob. It has an eight-minute scenario budget and a ten-minute
process deadline. It does not wait for finality or exercise outages, restarts,
permissions or the all-role layout.

Run `make test-preview-consensus-full` on demand for the complete acceptance:
read-only API credentials and independent S3 readback, client/object-store
outages, core recreation during archive outages in both role layouts, failed
and repeated archive initialization, container recreation, monolith publication
and a nonzero finalized epoch. With Lighthouse and the validator stopped,
the test mounts a fresh archive volume. The first download must report
`blob_storage_unavailable`. It restores the compressed object from a
backup captured with the read-only credential. The test uses the original
manifest key and checks the downloaded bytes before restarting the clients
and again after switching layouts.
It retains the 22-minute scenario budget and
25-minute process deadline. Use it when changing archive permissions,
provisioning, outage/recovery behavior, deployment topology or finality handling.
It is outside ordinary PR, push and scheduled CI. The Go test requires
`PREVIEW_CONSENSUS_FULL=1`, supplied by the explicit full Make target.
Both targets offer prebuilt variants: `make test-preview-consensus-prebuilt`
and `make test-preview-consensus-full-prebuilt`.

Writer IAM enforcement of conditional headers remains deferred on RustFS 1.0.5;
the full test's read-only denial check does not establish that property.
Evaluate the pinned image and proposed policy against the
[IAM clearing conditions](operations.md#preview-archive-iam-limitation);
a passing `make test-rustfs` establishes application conditional-create behavior,
not writer-policy enforcement.
Diagnostics and `consensus-report.json` remain in the test's temporary artifacts
directory. The report identifies `smoke` or `full` mode. False finality,
restart, archive permission and restore flags in smoke mode mean those
checks were not run. These local
private-network results do not prove public historical retention, production
backup/restore, or native CI execution.

Preview lifecycle helpers and their unit tests live in `preview/scripts/`.
The administrator helper in `preview/contracts/admin.mjs` uses the installed
pnpm workspace. `make preview-network-check` also checks its real development-wallet
signatures, login-before-promotion ordering, wrong origin/chain rejection,
failure propagation, temporary-session cleanup, and both Make lifecycle hooks.
`make preview-network-check` exercises immutable reuse, incomplete material,
configuration drift, tampering, symlinks and rejected single-file overrides.
It also checks Preview env creation, key-pair reuse and validation, operator-setting
preservation and 0600 permissions in the unified `.local/preview.env`, including
Turnstile settings and repeated CLI/Make initialization. Deterministic short-scalar cases verify
32-byte private-key encoding, unchanged public identity and reuse without rotation.
Preview Compose behavior is exercised by the metadata, consensus, contracts
and x402 E2E gates. Production deployment render commands pass
`--project-directory .`; the shared Go Compose helper
anchors tests at the repository root, while the standalone x402 fixture
explicitly retains its own directory. Runtime, compiler, schema and RustFS
tests continue to exercise the external-chain template.
Run the metadata, consensus, contracts and x402 Preview gates, `make check`, `make test-rustfs` and
`make test-runtime-e2e` for changes to this deployment.

## Preview application contracts acceptance

`make preview-contracts-check` uses the installed Anvil to reproduce the genesis
allocations and exercise registration, commitment age/expiry, pricing, renewal,
transfer/reclaim, permissions and reverse/forward mismatch. Time advancement is
confined to this contract test; it does not establish PoS or Bundler acceptance.

`make test-preview-contracts` builds the production image and pulls the pinned official Rundler image,
then runs the Go-owned real Reth/Lighthouse Preview gate. The prebuilt equivalent
is `make test-preview-contracts-prebuilt` after loading the production image and
running `make preview-images-prebuilt`.
It checks block-zero code/storage/nonces/balances and authenticated genesis import,
standard Bundler RPC and rejected debug methods, signed successful/reverted
UserOperations, bad signatures, insufficient prefund at submission (Rundler can
estimate unfunded accounts), duplicate submission,
local `.test` registration/renewal/transfer, generated API data and real browser
pages in split/all layouts. Container recreation retains state. PostgreSQL ENS
generations must have no official source. Tests own their project, network and
volumes; pending CLI secret files are separately scoped and removed, while
redacted reports and screenshots remain with the Preview diagnostics.

Changes also require `make generate-check`, `make lint-go`, `make docs-check`,
`make plan-check`, `make check`, `make test-integration-race`, `make test-schema-e2e`,
`make test-runtime-e2e`, `make test-e2e`, and the existing Preview metadata,
consensus and x402 gates. Local evidence cannot close unrelated live payment or
cloud acceptance milestones.

## Metadata gate

- `make test-preview-metadata`: rebuild the host-native production image and
  run a Go-owned local Kubo acceptance gate against a unique full Preview
  Compose project with fresh volumes and random loopback ports. The pinned Kubo
  runs offline with `Gateway.NoFetch=true`; no public
  gateway or P2P retrieval participates. Its startup script imports the reviewed
  CIDv1 directory with `/metadata.json` and verifies the exact CID, 205 bytes and
  SHA-256 `a87d3d327d1a2c7f839000c080e07cd152b49ddf653f1a5afa5144eeec103d8d`.
  The test builds `preview/cmd/ipfs` and exercises wrapped/repeated uploads, empty and
  binary file roundtrips, unknown-CID failure, and gateway restart persistence.
  Trusted TLS must pass, an untrusted CA must fail, and the HTTPS gateway must
  not expose the management API. The reviewed solc 0.8.30 ERC-721/ERC-4906
  creation artifact remains unchanged; the funded Hardhat development account
  signs transactions locally for the real Lighthouse PoS network.
  Both the initial version and no-Transfer `MetadataUpdate(1)` version require
  exactly one successful attempt, exact JSON/content type/hash/size, canonical
  holdings and inventory, source/document/job history, and restart-stable
  database persistence. Native ERC-721 counts and IDs cost the user key
  100 units per populated page. The same operator reads leave the account
  unchanged. Every connected/resolved IP must belong to the owned gateway;
  `policy_bypassed=true` is mandatory. A reused connection may omit new DNS
  results. Reports record application/Kubo/Caddy image identities, offline mode,
  CID, content digest and network evidence. Success and failure artifacts are
  retained and their directory is printed. Run `make preview-cert` first (also
  after upgrading a Preview that lacks the wildcard gateway certificate).
  CI runs the same test through `make test-preview-metadata-prebuilt` in the
  independent `Preview metadata, consensus, and blobs E2E` job on Ubuntu AMD64
  for pull requests, main pushes and the daily schedule.
  The job installs mkcert via `make install-preview-tools` and uses `make preview-cert` with an
  ephemeral runner-local CA and system trust. The wildcard gateway key remains
  0600 and only Caddy mounts it. The job loads the production application image,
  pulls official Caddy and node images, and uploads reports/diagnostics on success
  or failure for seven days; certificate and CA private keys are never uploaded.
  This gate remains outside `make check` and does not establish public IPFS
  availability. Image pulls/builds require normal registry/toolchain access.

### Historical ETH balances

The metadata target also runs `TestPreviewBalanceHistory`. Each production
layout starts with its own empty PostgreSQL database and isolated Reth node.
The fixture drives Reth through an authenticated loopback Engine API, with
Amsterdam activated at block four. The ordinary Lighthouse smoke test keeps
its original Genesis settings. Both layouts must produce identical chain
identities and reference balances from the same application image.

The fixture reverses a contract balance across transactions, checks failed
execution and gas, applies grouped withdrawals, mines an empty block and
switches between competing heads before reattaching the original hash. It
then simulates BAL pruning with a null result and restores BAL with both
Trace and State Diff disabled. A deliberate Core gap must reject stale
balances. Reads continue through successful and failed refreshes.

After saving exact-hash Reth samples the test recreates the API, stops split
Sync or holds the monolith head poll, and blocks the sole execution endpoint.
The explorer first queries the fee recipient and a never-used address during
this offline sweep. Every new RPC attempt fails the test. PostgreSQL triggers
count committed writes. Reports in each printed diagnostics directory include
`*-balance-oracle.json`, `*-balance-responses.json` (number then hash for
each sample), and `*-balance-offline.json`. This controlled fixture does
not measure natural BAL retention.

## x402 billing gate

`make test-preview-x402` builds the production image and local helper images,
then exercises the same Preview Reth/Lighthouse deployment in a disposable
project with isolated ports, network material and volumes. The prebuilt form
is `make test-preview-x402-prebuilt` after loading the production image and
running `make preview-images-prebuilt`.
It checks both EIP-3009 and Permit2, exact allowance consumption, replay,
chain/credit equality, genesis predeployment, Facilitator recreation, API restart and spending during
Facilitator outage in split and all-role modes. It also pauses the validator,
checks persisted `settlement_pending` with the exact broadcast hash, resumes
mining and reconciles one credit without resending. Controlled RPC tests cover
pre-broadcast rejection, receipt indexing, reverts, wrong hashes, broadcast
uncertainty and receipt errors/timeouts. Its HTTP loopback test origin
isolates payment/runtime acceptance; it does not establish browser wallet or
funded public-network compatibility. The existing Preview metadata/browser
and consensus gates remain required. The contract fixture
checks genesis token storage, owner balance and Facilitator funding. No local test closes P60-T17.

## Genesis verification inputs

`make preview-verification-check` checks the source bundle checksums, reproduces
local ENS/Local USD compiler inputs, and runs complete-inventory, wrong-identity,
publication, repeat-run, compiler-failure and bounded-timeout regressions.
`make preview-network-check` also runs the helper regressions;
`make preview-contracts-check` also checks generated verification inputs.

`node preview/verification/generate.mjs` explicitly regenerates `local.json`
and `inventory.json` after reviewed contract changes. It uses the same pinned
compiler settings and source hashes as the genesis application manifest and
resolves all imports into inline content. Ordinary startup does not run this
generator. The other JSON bundles retain their upstream source URLs/revision;
Sourcify snapshots provide inputs only, never local verification evidence.
The SimpleAccount implementation shares its factory's compilation unit, using
the pinned account-abstraction revision and OpenZeppelin 5.0.2. The historical
deployment JSON at that revision contains older account sources and a different
OpenZeppelin version; it must not replace the matching checked-in input.
Local compilation of the system assembly bundle must match the actual genesis
bytes exactly.

Real acceptance runs `make verify-preview-genesis` against Reth/Lighthouse and
the production API, requiring the complete non-empty allocation inventory to publish, then
repeats it to prove reuse. This check is additive to existing Preview chain,
Bundler, ENS and billing acceptance; a mocked helper test does not establish
compiler execution or durable publication.

## Manual scenario tool acceptance

See [manual tools](tools.md#acceptance) for the journal and real Preview CLI gates.
`TestPreviewProxyVerification` exercises `proxy.uups` in both layouts
with native proxy jobs, upgrade, restart and read-only checks. Run
`IMAGE=etherview:local go test -count=1 -v -timeout=20m -tags=previewmetadatae2e -run '^TestPreviewProxyVerification$' ./e2e/previewmetadata`
after `make preview-e2e-check`. The tool saves the admitted job ID under
the proxy and expected implementation. A resumed run polls that ID.
A stale canonical target requires fresh admission.

The default `make test-preview-tools-e2e` runs a single split-role transactions
scenario through the real CLI, including reports, read-only checks and resume
identity checks, without a browser. Use `make test-preview-tools-e2e-full` on
demand for the complete catalog, lifecycle and initial/final split/all browser
checks. Both targets have `-prebuilt` variants. Reports retain manual wallet and
provider-dependent checks as unverified.

For address event logs, run `make preview-tool ARGS='run events'` on the running
Preview, inspect the initial report, then run `emit` and `upgrade` with its run
ID. The CLI checks published overloads/anonymous events, exact positioned topics,
raw unverified emitters, proxy history and descending keyset pages. Follow with
read-only `check`; its transaction identities must remain unchanged. The full
browser harness also opens the event tab in English desktop and Chinese mobile
layouts and retains screenshots. Unit coverage rejects overlapping, ascending
and cross-emitter pages and verifies encoded filter links in public reports.

### Reth payment fixture regressions

`make preview-contracts-check` also verifies the deterministic Reth seed and
runs `preview/reth/test.mjs` using the same Reth image as the Preview payment service.
The genesis activates Amsterdam and its prerequisite forks at time zero.
The test verifies system bytecode, Amsterdam header fields, timer-driven empty
blocks, health checks and rejection of missing database or identity files. The test
settles EIP-3009 and standard Permit2 transfers of both six- and eighteen-decimal
tokens with exact allowance consumption, restarts the
node and checks recipient balances, spent authorizations and unchanged native
funds. It also rejects a changed seed. This fixture evidence does not establish
multi-option account funding or unified credit; those are covered separately by
`make test-preview-x402`. Local evidence does not replace real-network or AWS KMS acceptance.

The gateway suite covers the Reth host's HTTP routes, local-wallet CORS and WSS,
request limits, scrubbed upstream failures and absence of write retries.

Standard payment artifacts are rebuilt explicitly with
`node preview/contracts/regenerate-x402.mjs`, using the pinned upstream commits,
stable Forge and upstream compiler settings. It also exports complete inline
verification sources. Then run the contracts, Reth and verification generators,
and `node preview/contracts/x402-standard.mjs --write-fixture`. Constructor
immutables are initialized to each chain ID and canonical address. Both standard
contracts are included in the genesis verification inventory.

### Genesis source verification helper

`go test -race ./tools/genesis-verify` checks the complete checked-in source
inventory, Solidity/Yul/Geas submission payloads, canonical genesis identities,
publication reuse, transient admission, failed or stuck jobs, cancellation and
bounded HTTP transport. The HTTP regression runs the Go command against test
servers and verifies all 47 submissions and an idempotent replay. Host credential
creation, stdin handoff and cleanup remain covered by
`node --test preview/scripts/verify.test.mjs`.

`make preview-genesis-verify-image` builds the non-root Go helper image without
rebuilding the production application. `make preview-network-check` includes the
Go and host-wrapper regressions. Compose layout checks verify the extended
service, read-only inputs and isolation from the Bundler image.

## IPFS CLI regressions

- `go test -race ./preview/cmd/ipfs`: streaming upload/download regressions for binary
  and empty files, Kubo multipart filename encoding, literal and URI-encoded
  paths, encoded traversal rejection, input type, RPC and stream errors,
  cancellation/timeouts, non-overwriting publication and temporary cleanup.

## DeFi demonstration acceptance

`make preview-network-check` includes the DeFi manifest generator's final-genesis,
chain/code/receipt/pool identity and deterministic-digest regressions.
`make preview-contracts-check` reproduces the local DeFi genesis contracts and
ordinary verifier inputs. `make test-preview-tools` checks recipient selection,
resume identities, per-run finalization, pagination and hash-pinned large values.
`make test-preview-tools-e2e-full` includes the six-protocol scenario in both
split/all layouts, initial and finalized browser states, exact-block quantities,
API/enrich restart and read-only reconciliation. Screenshots cover English desktop,
Chinese mobile, both themes and protocol filtering. The full gate's report and
browser assertions remain separate from unperformed manual wallet checks.
For focused isolation after building the production image and preparing Preview
images, run `IMAGE=etherview:local go test -count=1 -v -timeout=20m -tags=previewmetadatae2e -run '^TestPreviewDeFi$' ./e2e/previewmetadata`.
It uses the same six-protocol, browser, lifecycle, restart and repeated-wallet
assertions in fresh all/split projects. It does not replace the complete catalog
gate or conceal failures in other scenarios.
This evidence uses demonstration contracts and does not complete P30-T158.

The full catalog also retains the clearing transaction's exact-block
`prestateTracer` response in `tools-<layout>-clear-evidence.json`. Reth
includes the [upstream explicit code-clear fix](https://github.com/alloy-rs/evm2/pull/858).
Acceptance requires the old delegation designator in `pre` and an explicit
`"code":"0x"` in `post`, alongside the unchanged authorization, history and
browser checks. Omitted post code continues to mean unchanged code; the backend
must reject a clearing authorization whose exact evidence contradicts it.

## Block requests demonstration acceptance

`make test-preview-tools` covers five-type encoding, queue fees and deposit
amounts, fixed resume identities, paginated delayed publications, reorg rejection,
genesis mismatch and report links. `make preview-contracts-check` reproduces the
deposit genesis allocation and verifier sources. `make preview-network-check`
covers network-bundle identity. `make test-preview-tools-e2e-full` includes all
five types in both all/split layouts, read-only checks and resume transaction
identity, plus type filtering and expanded fields in English desktop and Chinese
mobile screenshots. These checks establish inclusion/display, not successful
validator or builder state transitions.

For focused isolation after building the production image and preparing Preview
images, run `IMAGE=etherview:local go test -count=1 -v -timeout=20m -tags=previewmetadatae2e -run '^TestPreviewRequests$' ./e2e/previewmetadata`.
It retains both layouts, initial/final browser evidence, restarts and read-only
checks. It does not replace the complete catalog gate.
