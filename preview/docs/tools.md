# Preview manual tools

[Documentation index](README.md). Run commands from the repository root after
`make start-preview`. `make preview-tool` installs the locked pnpm dependencies
before running the CLI. The tools operate on
that already-running disposable chain; they never start, stop or reset it.
Local IPFS metadata normally uses Preview's dedicated metadata worker.
The metadata policy forbids the private-network exception in `all`. An all-role
deployment needs an HTTPS gateway accepted by the strict address policy. The CLI does not change
that policy or the deployment layout.

## Quick start

```sh
make preview-tool ARGS='doctor'
make preview-tool ARGS='list'
make preview-tool ARGS='run requests'
make preview-tool ARGS='run blob'
make preview-tool ARGS='run aa'
make preview-tool ARGS='run proxy.uups'
make preview-tool ARGS='run events'
make preview-tool ARGS='run defi --to 0xYOUR_WALLET'
make preview-tool ARGS='act --run RUN_ID upgrade'
make preview-tool ARGS='run eip7702'
make preview-tool ARGS='act --run RUN_ID redelegate'
make preview-tool ARGS='act --run RUN_ID clear'
make preview-tool ARGS='wallet prepare --to 0xYOUR_WALLET'
make preview-tool ARGS='run all --to 0xYOUR_WALLET'
make preview-tool ARGS='check --run RUN_ID'
make preview-tool ARGS='report --run RUN_ID'
```

Replace `RUN_ID` and the example address with actual values. Each invocation
prints its run ID, inspection URLs and a Markdown report path. Open those links
in your normal browser. After an action, use the explorer's **Refresh** button:
ordinary explorer pages intentionally do not replace their snapshot automatically.

`run all` without `--to` prepares browser assets for the documented public
Preview account 0. An explicit wallet address is recommended. The CLI never
requests that wallet's private key or changes its EIP-7702 delegation. Scenario
owners and EIP-7702 authorities are separate generated disposable accounts,
funded by public development account 0. Only use these tools on Preview.

## Scenario catalog

| Scenario            | Initial data                                                                                                        | Explicit actions                                                                 |
| ------------------- | ------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| `requests`          | Validator deposit, withdrawal, consolidation, builder deposit and builder exit demonstration requests               | None                                                                             |
| `defi`              | Local demonstration V2/V3/V4 LPs, Aave supply/debt, Curve LP and Lido staking/withdrawals                           | `activity`, `finalize`                                                           |
| `events`            | Verified/unverified emitters, 33 direct logs, overloaded and anonymous events, four topics and an upgradeable proxy | `emit`, `upgrade`                                                                |
| `transactions`      | Legacy, access-list and EIP-1559 transfers; creation, internal transfer, state/log changes and revert               | `activity`                                                                       |
| `blob`              | Real one-blob and two-blob transactions, cell proofs, archive readback                                              | None                                                                             |
| `aa`                | Funded SimpleAccount deployed through Rundler v0.9                                                                  | `execute`, `revert`, `bad-signature`, `insufficient-prefund`                     |
| `tokens`            | ERC-20, ERC-721 and ERC-1155; large integer IDs and local IPFS metadata                                             | `transfer`, `approve`, `burn`, `metadata-update`, `metadata-invalid`, `activity` |
| `ens`               | A unique `.test` registration and matching primary name                                                             | `renew`, `transfer`, `reclaim`, `set-address`, `set-primary`, `mismatch`         |
| `contracts`         | Exact verified, same-code and unverified examples; source upload files                                              | `verify`                                                                         |
| `proxy.erc1967`     | ERC-1967 proxy and implementation                                                                                   | `write`, `upgrade`                                                               |
| `proxy.transparent` | Transparent proxy and its immutable ProxyAdmin                                                                      | `write`, `upgrade`                                                               |
| `proxy.uups`        | UUPS proxy plus valid and invalid upgrade targets                                                                   | `write`, `bad-upgrade`, `upgrade`                                                |
| `proxy.beacon`      | Two independently initialized proxies sharing one Beacon                                                            | `write`, `upgrade`                                                               |
| `proxy.erc1167`     | Factory-created standard clone                                                                                      | `write`                                                                          |
| `proxy.immutable`   | OpenZeppelin immutable-args clone                                                                                   | `write`                                                                          |
| `proxy.cwia`        | Exact Solady legacy CWIA with large integer and bytes arguments                                                     | `write`, `unauthorized`                                                          |
| `proxy.safe`        | Official Safe 1.4.1 singleton and factory-created proxy                                                             | None; inspect recognition, not management authorization                          |
| `proxy.diamond`     | Diamond and two facets                                                                                              | `write`, `add`, `replace`, `remove`                                              |
| `eip7702`           | A separately funded authority delegated to verified code                                                            | `execute`, `redelegate`, `skip`, `revert`, `clear`                               |
| `wallet`            | ETH, Local USD, ERC-20, ERC-721 and ERC-1155 for the specified browser wallet                                       | `activity`                                                                       |

With a multi-scenario run, select the scenario explicitly:

```sh
make preview-tool ARGS='act --run RUN_ID --scenario proxy.beacon upgrade'
make preview-tool ARGS='act --run RUN_ID --scenario ens transfer'
make preview-tool ARGS='act --run RUN_ID --scenario ens reclaim'
make preview-tool ARGS='act --run RUN_ID --scenario ens set-address'
make preview-tool ARGS='act --run RUN_ID --scenario ens set-primary'
```

ENS transfer and reclaim deliberately remain separate. The new generated name
owner receives gas; a transferred registrar token does not automatically change
the Registry controller. `mismatch` changes the forward record to another
account so that the primary-name match can be checked.

Use `run SCENARIO --lifecycle` or `resume --run RUN_ID --lifecycle` for the
catalog's ordered full flow. The default preserves the initial state. Lifecycle
execution ends at the final state (including cleared delegation and invalid
metadata), so inspect the initial state first if you need a visual comparison.
Actions are real transactions. For example, repeating a transfer of the same
ERC-721 after ownership has changed can revert. Reports retain that outcome.

### ERC-20 checks

`tokens` and `wallet` deploy a fresh ERC-20 per scenario. The tool records
`totalSupply` and the run owner's `balanceOf` at the canonical block hash of
the mint, transfer or burn. It saves both amounts before the following NFT
transactions. In `wallet`, the saved balance reflects the transfer to the
browser wallet. The checks match the token address and supply in token detail
and the owner's `rpc_exact` balance for that contract. Each balance scan
follows up to 100 pages of 100 candidates within the publication timeout,
restarting at the first page if the cursor expires. These temporary
deployments have no [reviewed holder release](../../docs/architecture/tokens.md#confirmed-holder-releases).
`check` reuses the saved amounts, including for runs that timed out on `holders`.

### Contract event logs

`run events` prepares a verified emitter with more than 25 logs, a separate
unverified emitter, and a proxy with old-implementation events. Its report links
open the Event Logs tab directly, including `Changed(uint256)`,
`Changed(bytes32)`, anonymous `Hidden(bytes)` and each exact topic0–3 filter.
The generated values include integers above JavaScript's safe range.

`act --run RUN_ID emit` adds another page of direct events for explicit refresh.
`act --run RUN_ID upgrade` upgrades only the fixture proxy and emits
`AfterUpgrade(address,uint256)`. The new implementation omits the old event
declarations; checks require the proxy's historical `Changed(uint256)` logs to
remain available with the proxy as emitter. Use `run events --lifecycle` to
prepare both final states in one run.

Automatic checks cover all four topic positions, full-signature selection,
overloaded names, anonymous logs, raw unverified logs, address isolation and
two descending keyset pages without duplicates. `check` repeats pagination
from a fresh snapshot without sending transactions. `--no-verify` leaves name
and decoded-source acceptance manual. Reports keep the browser checklist
unchecked: inspect name search, mutually exclusive mode switching, URL reload,
next/previous pages, raw data and provenance in both languages and mobile layout.
An ordinary EOA must not show the new tab.

## Block request demonstrations

`make preview-tool ARGS='run requests'` submits all five request types to the
Preview chain. It is also included in `run all`. Each type has its own saved
transaction and deterministic demonstration parameters. Reports link directly
to the actual published block's Requests tab; requests may occupy different
blocks. The checker follows at most 64 blocks from each submission, including
paginated results, to accommodate queue draining. Use `--timeout 600` on slower
hosts. `resume` reconciles saved transactions; `check` and `report` never send.

The four system queues use hash-pinned fee quotes with small bounded headroom.
Validator and builder deposits each spend 1 local ETH, plus queue/gas fees, from
the run's disposable funded account. The validator deposit is a Preview-only
event fixture at the EL/CL deposit address. It checks lengths and amounts but
intentionally does not verify BLS signatures or deposit roots. Demo public keys
and signatures do not represent valid validators/builders: inclusion is not
successful staking, withdrawal, consolidation or exit. Never use real funds.

`doctor` checks consensus enablement and all five genesis code identities. Old
networks without the deposit fixture require explicit
[network reinitialization](operations.md); this tool never resets them. No
backend mock, database injection or production API changes are involved.
Inspect all five report links, filter request types, expand raw fields, and
check English/Chinese and desktop/mobile layouts. Automatic publication checks
do not mark the manual checklist complete.

## DeFi demonstrations

`make preview-tool ARGS='run defi'` creates six-protocol positions for the run's
new disposable account. `--to ADDRESS` creates them for that wallet without its
private key. `run all` includes DeFi and retains its existing recipient default.
Open the report's **DeFi assets** link to Assets → DeFi. These are explicitly
local demonstration contracts, not upstream Uniswap, Aave, Curve or Lido
compatibility evidence. They accept no real funds and intentionally allow minting.

Preview starts with authenticated genesis contracts but no owner positions.
The tool emits real Transfer transactions; the enrich worker discovers and
publishes their positions through the normal PostgreSQL pipeline. `doctor`
checks the six deployment IDs and genesis code identities. If the bundle is old
or the manifest differs, it reports the mismatch; it never resets the network
or changes the manifest. Reinitialize only through the documented explicit
[network procedure](operations.md).

`act --run RUN_ID activity` adds another batch. `act --run RUN_ID finalize`
finalizes that run's existing withdrawal NFTs; `--lifecycle` performs both in
that order. Request IDs and issuer checks isolate runs, including when several
runs target the same wallet. LP reserve ratios and conversion rates are fixed
for demonstrations, so another run does not change earlier position accounting.
Fungible receipts accumulate on the selected wallet; `check` compares the current
aggregate balance at the publication's exact block, while checking only this
run's NFT IDs. Publications must include every recorded transaction.

Checks traverse cursor pages, verify all six completed deployments, and compare
asset/debt/claimable quantities against hash-pinned RPC state and fixed fixture
accounting. Reports retain these expected quantities and publication hashes.
`check` and `report` send no transactions; `resume` preserves recorded hashes.
A newer publication may update read-only accounting evidence in a report.
Use `--timeout 600` for slower local hosts; a timeout leaves the run recoverable.

Inspect initial pending withdrawals before `finalize`, then click Refresh to
see claimable ETH. Review Aave debt separately from assets, V3 recorded claimable
amounts separately from fees, and exact quantities/IDs in the details. Check
protocol filtering, both languages/themes and mobile layout. No USD portfolio
sum or recursive vault positions are provided.

## Reports and recovery

Runs live in `.local/preview-tools/runs/RUN_ID/`. `report.json` and `report.md`
contain addresses, hashes, expected API values, links and unchecked manual
items. `verification/` contains the exact standard-JSON submissions for the
fixture compiler and its imports. These are suitable for the browser Verify
flow; the CLI also performs native API verification by default. Safe uses its
locked upstream bytecode instead of recompiling the 0.7.6 artifact with 0.8.30.
Its new local singleton address is outside Safe’s chain-aware deployment manifest:
expect `canonical_proxy_shell=true` and `official_singleton=false`.

`state.json` and `private/` are private execution state, including signed
payloads, ENS commitment material and disposable keys. Do not share them.
Reports intentionally omit this material. Large integers remain strings.
`blobs/*.bin` contains the original unsigned 131072-byte blob bodies for manual
download comparisons; the report records their SHA-256 and versioned hashes.
CLI archive checks acquire a temporary operator `api:read` key, read the
raw bytes from `/api/v1/developer/blocks/{hash}/blobs/{index}/content` and
revoke the key afterward. Browser preview and download require a signed-in
session and its CSRF token. Blob downloads do not require Turnstile.

The lifecycle distinguishes prepared/submitted transactions, mined receipts,
API publication and manual inspection. Proxy verification can reject a stale
publication while indexing advances; the CLI records the failed job and makes
fresh verification submissions within the configured timeout (at most 30),
with staggered delays. This never resends a transaction. API rate limits use
bounded `Retry-After` backoff; multi-blob checks retain downloads already verified
during that check, so a later rate limit cannot starve the remaining downloads.
A successful API check means data is ready for inspection; it never marks the
browser checklist completed. Negative
AA admission tests require the expected RPC rejection code; they do not create
an explorer transaction. An execution revert is instead a real included result.

```sh
make preview-tool ARGS='check --run RUN_ID'
make preview-tool ARGS='resume --run RUN_ID'
make preview-tool ARGS='report --run RUN_ID --json'
```

`check` queries receipts and public APIs without signing or sending operations.
It also reconciles the funding transaction shown separately in the report.
For unfinished setup or actions it reconciles submitted operations, then
prompts for `resume` before polling for the final state.
`resume` reuses the recorded identities and continues only after previous
transactions are confirmed. A submitted or prepared operation with no known
receipt remains uncertain: the tool does not replace it or allocate a new nonce.
New transactions reserve integer fee headroom for Preview’s tiny base fee;
explicit fee inputs and already-journaled payloads are unchanged.
Investigate the recorded hash. Start a new run only after deciding that new
chain activity is intended. An expired ENS commitment likewise requires an
explicit new run, not a silently replaced secret.

Writers lock the run and shared funding account. Funding locks stay in the
repository’s `.local/preview-tools/locks/` even with a custom `--dir`, so separate
state directories cannot race the same developer nonce. An uncertain shared
payment deliberately retains its lock even after a normal process exit. New
scenario transactions also stop until earlier uncertain operations reconcile.
Before removing a stale lock, verify that its PID is no longer running and
reconcile the saved payment hash with `check`. A dead PID alone does not prove
that a payment was not sent. Keep the private run intact; do not release an
unresolved payment merely to allow another run to spend the same nonce.
Changing the Preview genesis invalidates old runs; use a new run on the new
network. Recreating containers without changing the network retains validity.

## Options and browser checklist

- `--dir PATH`: isolated state/report directory.
- `--rpc ORIGIN`, `--bundler ORIGIN`, `--app ORIGIN`: local endpoints; otherwise
  the standard HTTPS hosts and `PREVIEW_HTTPS_PORT` are used. TLS verification
  stays enabled. Make supplies the Preview CA through `NODE_EXTRA_CA_CERTS`.
- `--timeout SECONDS`: bounded per-operation/publication wait, default 180,
  maximum 1800. Failure retains evidence and a nonzero exit status.
- `--project NAME`, `--compose-files FILE,...`: select the Compose project used
  for temporary verification credentials and local IPFS fixture uploads. Defaults
  to the daily Preview.
- `--no-verify`: leave source verification and binding preparation manual;
  this does not establish source/ABI/write-interface acceptance.
- `--json`: machine-readable public result; operation failures return nonzero.

For browser acceptance, check Chinese and English, light/dark themes, desktop
and 390px layouts, exact integer display, pagination, link navigation and
explicit refresh. Inspect proxy source/read/write/management tabs separately;
Safe detection and same-code artifacts do not authorize arbitrary writes.
EIP-7702 checks distinguish the authority's storage context from its execution
code address and retain authorization history after clearing.

For private features, prepare your wallet, add Preview, sign in and create a
user API key through the normal UI. Check both local Billing methods, approval
and signature prompts, usage and balances using the
[x402 procedure](operations.md#preview-x402-billing). An uncertain payment must
be reconciled rather than repaid. Watch an address, grant notification permission,
then invoke `activity`; export its CSV. API-key creation/revocation, wallet
signatures and notification permissions remain explicit browser actions.

Home, status, genesis, search and charts use the generated activity. Pending
transactions may disappear quickly on the three-second-slot chain. Consensus and execution requests expose actual network data; the `requests`
scenario produces nonempty sets for all five types. Admin permissions, external source services and real browser-provider
push delivery require their own prerequisites and remain unverified until
checked. This tool does not perform outages, reorg injection, clock changes or
public-chain acceptance.

## Acceptance

`make test-preview-tools` runs journal, input, artifact, privacy and blob-helper
regressions.

`make test-preview-tools-e2e` is the default CLI smoke gate. It creates one
isolated split-role Reth/Lighthouse Compose project and runs only `transactions`
with `--no-verify`: real transactions, receipts and public API checks, report
creation, lifecycle continuation, completed-resume transaction identity and
read-only `check` stability. It does not build the blob helper or launch a
browser. The test-process deadline is 15 minutes. This still requires the real
Preview stack; it is not a unit test.

`make test-preview-tools-e2e-full` explicitly runs the full catalog and lifecycle
in independent all/split projects, with initial/final English desktop and Chinese
mobile browser assertions and screenshots. Its test-process deadline is 80
minutes. Run it when changing scenario lifecycles, report-to-browser integration,
or tool behavior across deployment layouts. It is opt-in and does not run in
ordinary PR, push or scheduled CI. Browser prerequisites are described in
[Preview testing](testing.md). The full Go test also requires
`PREVIEW_TOOLS_FULL=1`, supplied by this Make target, so a broad tagged Go test
cannot accidentally opt in.

Both E2E targets have `-prebuilt` variants that use already-built images:
`make test-preview-tools-e2e-prebuilt` and
`make test-preview-tools-e2e-full-prebuilt`. CI runs the smoke variant without
installing Chromium, shares its CI job with gateway/genesis and x402 checks,
and retains CLI reports and diagnostics. Business acceptance
remains in the metadata, contracts/Bundler/ENS, consensus/blob and runtime gates;
UI coverage remains in the frontend/browser gates.

The isolated E2E config uses a 250ms runtime poll interval for the large catalog on three-second
slots; source discovery services stay disabled. Exact canonical binding checks
remain enabled. The all-role subtest retains strict metadata network policy and
uses a test-owned HTTPS gateway on an internal Docker subnet with addresses
accepted by that policy, following the runtime source-provider fixture pattern.
It trusts the fixture CA and uses offline local Kubo; it never contacts a public
IPFS gateway. The split subtest exercises the normal metadata-only exception.
With slower operator polling, binding may time out while new heads advance;
the run preserves its transactions for `check` and `resume`. Test cleanup owns
only its projects, never the daily Preview. These gates establish local
behavior, not external payment, public-source availability or remote CI results.

The `events` report also links the original emission's single-block interval and
the upgraded proxy's new-event interval. `check` derives inclusive bounds from
saved mined receipts, verifies exact topic matches and empty earlier ranges, and
requires the post-upgrade directory to exclude old signatures. It sends no new
transactions, so an existing run can validate a UI/API update on the same Preview.

## IPFS file tool

The independent `preview/cmd/ipfs` command uses the local Kubo management API. This
API is published only on `127.0.0.1:5001`; the HTTPS proxy serves `/ipfs/` reads
and does not expose management operations. No host IPFS CLI is needed.

```sh
go run ./preview/cmd/ipfs upload --api http://127.0.0.1:5001 ./file.json
go run ./preview/cmd/ipfs upload --wrap --api http://127.0.0.1:5001 ./metadata.json
go run ./preview/cmd/ipfs download --api http://127.0.0.1:5001 --output ./download.json CID/metadata.json
```

Upload accepts one regular file and pins its CIDv1 SHA-256/raw-leaf content.
Without `--wrap`, stdout contains the file CID; with `--wrap`, it contains the
directory CID, allowing `CID/filename` downloads. Download accepts a CID,
CID/path, or `ipfs://CID/path` and requires a new output filename. Bare CID/path
arguments preserve literal filename characters, including `+`, `%`, `?`, and
`#`. URI paths use percent encoding (for example, `my%20file.json` or
`token%231.json`), decoded once per segment; query strings, fragments and
decoded traversal/separator characters are rejected. It streams to
a same-directory temporary file, then publishes atomically without overwriting
an existing file. Failures and cancellation remove temporary output. Directory
recursion and IPNS are unsupported. Uploaded data remains pinned locally until
explicitly removed; other nodes' retention is not guaranteed.

Both commands default to `--api http://127.0.0.1:5001` and `--timeout 5m`.
HTTPS endpoints use system certificate trust. RPC redirects and environment
proxies are disabled. Diagnostics go to stderr; exit codes are 0 for success,
2 for argument errors, and 1 for operation failures. Build an independent
binary with `go build -o /tmp/etherview-ipfs ./preview/cmd/ipfs`.
