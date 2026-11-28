# ADR-0024: Verifier v2 Workflow and Dynamic Compiler Catalog

Status: accepted

Solidity/Yul execution follows ADR-0031/ADR-0040, Vyper follows
ADR-0053/ADR-0054, and Geas follows ADR-0039. This decision owns the shared
catalog-integrity, dual-compilation, matching, canonical-publication and
hostile-input boundaries; it does not require native compilers or runner services.

## Context

The first contract-verification implementation requires one caller-selected
`source:name`, compiles once, rejects unresolved libraries, and publishes only
when both creation and runtime bytecode match. That boundary cannot provide
automatic contract discovery, deployment transformations, Yul, batch
verification, ERC-5202 blueprints, or a dynamically discovered compiler
catalog.

The replacement follows the behavior of Blockscout smart-contract-verifier at
commit `5cb8bdc88ebdbccf779bc138f1aeb8933b37eb07`, but is an independent Go
implementation. Blockscout source is not copied, vendored, linked, or included
as a dependency.

This ADR replaces the earlier verifier-v1 request, compiler-catalog, match,
publication, and Sourcify decisions where they conflict with this decision.
Their general lease fencing, canonicality, hostile-input, redaction, and
fail-closed cleanup requirements remain mandatory.

## Decision

- Compiler work remains asynchronous and PostgreSQL-backed in both monolith and
  split roles. Native REST is the only new public protocol; no Blockscout gRPC
  compatibility or zkSync compiler is added.
- Solidity, Yul, and Vyper Standard JSON and multipart requests compile every
  bounded candidate. Solidity batch requests compile once per input variant and
  compare at most 100 supplied contracts.
- Every compiler input is executed twice with the same exact compiler. The
  second copy appends one ASCII space to every ordinary source. Strictly
  validated differences between the two artifact sets locate compiler metadata
  auxdata; a candidate-set or bytecode-length difference is a compiler-output
  failure.
- Address verification of official solc-js Yul output that omits
  `evm.deployedBytecode` is accepted only for a certified Genesis target and
  only when its link-free, protocol-sized bytecode has the compiler's static
  object wrapper: one exact trailing byte range is copied with `CODECOPY` and
  returned. Arbitrary initcode is not executed. Both compiler executions
  independently derive that bounded runtime before the normal stable-shape and
  byte-for-byte matching rules apply. The derived runtime is compiler candidate
  data, never a substitute for an on-chain creation fact; standalone, batch,
  and ordinary transaction-deployment verifier semantics do not use this path.
- Matching records bounded Verifier Alliance-style transformations and values.
  Creation matching may replace CBOR auxdata and library slots and insert ABI-
  canonical constructor arguments. Runtime matching may replace CBOR auxdata,
  libraries, and compiler-declared immutables. Values repeated under one
  identifier must agree.
- ABI parsing, including method lookup, bounds document bytes, type depth,
  type-name length and expanded fixed-array/tuple shape before reflection-type
  construction. Constructor matching preflights decoded node and byte budgets
  before Unpack/Pack, counting aliased offsets on every visit. Canonical
  re-encoding remains mandatory after this preflight. The Go matching process
  does not rely on the compiler subprocess's heap limit for protection.
- A match is `full` only when authenticated metadata is present and unchanged
  after deployment transformations. An auxdata replacement or absence of
  authenticated metadata is `partial`. Undeclared differences never match.
- Candidate selection is deterministic: both sides full, creation full,
  runtime full, then any partial result; an Etherscan compatibility hint wins
  only within one evidence tier, followed by ascending fully-qualified name.
- Address verification derives creation and runtime bytecode from canonical
  PostgreSQL facts. Missing creation facts are accepted only for a non-empty
  runtime authenticated by a completed Genesis import whose imported block is
  still canonical block zero and whose exact account code and code hash equal
  the selected canonical runtime. That Genesis provenance is bound into the
  durable request and revalidated under the publication transaction; no
  creation match or constructor evidence is fabricated. Ordinary addresses
  still require canonical creation facts. A runtime full or partial match is
  required for publication; creation-only matches remain valid only for
  standalone or batch verifier results. Completion rechecks the exact
  canonical code observation before atomically inserting the immutable result
  and its projection.
- ERC-5202 creation and runtime wrappers must decode to the same non-empty
  initcode when both are supplied. Sourcify results and compiler-list contents
  are hostile external input and never become local publication evidence.
- Solidity compiler lists are fetched hourly into immutable PostgreSQL generations.
  Failed refresh retains the last generation; a missing or older-than-24-hour
  catalog prevents new compiler binding and is retried by leased workers.
  Submission does not require a live catalog. Lists are limited to 8 MiB and 4096 entries.
  Entries require canonical versions, an allowed HTTPS origin, a non-zero
  SHA-256 digest, and an artifact no larger than 200 MiB.
- Solidity artifacts are checksum-addressed solc-js from the approved
  emscripten-wasm32 catalog or an equivalent mirror. The verification/all-owned restricted
  SEA reauthenticates runtime and artifact identities; provenance binds compiler,
  executor and catalog generation once under the lease. ADR-0031/ADR-0037/ADR-0040
  own downloader, cache, process permissions, I/O/time/memory limits and fail-closed
  process-group cleanup. No runner image, native compiler or alternate-platform
  fallback is selected. Vyper uses ADR-0054's application snapshot without remote
  catalog expiry; Geas uses its pinned helper without a compiler catalog.
- Compiler diagnostics are bounded domain outcomes and are never logged.
  Sandbox, transport, cache, runtime, and nested upstream diagnostics remain
  stable redacted system failures.
- Explicit Sourcify source import uses `POST
  /api/v1/contracts/{address}/verification/sourcify` with `contract:verify`
  authorization and a required decimal-string `chain_id` selecting the source
  chain on Sourcify. This positive uint64 may differ from the deployment's chain:
  only source lookup uses it. The local target remains the same address on the
  deployment's chain. The API resolves the exact canonical target, closes its
  snapshot and durably enqueues a `sourcify_import` job before returning 202.
  Verification workers perform the bounded GET with lease heartbeats, validate
  source identity, exact runtime equality and bounded inline inputs, and bind
  the first accepted input in immutable `verification_import_inputs`. Original
  request and deduplication identity remain unchanged. The same job ID proceeds
  through local compilation and lease/canonical publication. Failed source
  lookup, mismatch and invalid sources are task errors; temporary outages use
  bounded attempts and lease-expiry recovery. A restart reuses bound input.
  No database transaction spans a remote call. Solidity/Yul and supported
  Vyper inputs retain their ordinary compiler policies, including authenticated
  Genesis runtime-only publication. Import performs no external source upload.
  The Web defaults to direct import and offers a separate import action after
  external publication, with separate local and external job results.
  Direct import exposes the source chain with the deployment's chain as its
  default. Source publication has separate source-file and compiler-metadata
  upload controls; each replacement preserves the other selection and revokes
  publication consent. The submitted file-map contract and total bounds remain
  unchanged.
- Calling a Sourcify verification endpoint is the explicit publication
  consent. Sourcify jobs are bounded to three attempts, a 20-second request,
  one-second polling, and 120 polls. Their success is returned as an external
  result only.
- Etherscan imports accept an optional, write-only `etherscan_api_key`, separate
  from Etherview's `X-API-Key` authentication. Submission authorizes forwarding
  that credential to the configured Sourcify service in the JSON `apiKey` field.
  The API encrypts it before durable enqueue using AES-256-GCM with a fresh
  random nonce and authenticated chain/address context. Independent encryption
  and HMAC deduplication keys are derived with versioned, domain-separated
  HKDF-SHA256 from the API role's existing `security.api_key_pepper` secret.
  The stored request contains only a versioned ciphertext envelope and a keyed
  fingerprint; randomized ciphertext is excluded from request identity. Raw
  credentials never enter database parameters, logs, outcomes or job responses.
  Workers decrypt only for the outbound request; missing keys or failed
  authentication fail closed. All API, verification and all-role replicas share the same secret.
  Drain pending imports before rotating the pepper and retain the matching
  secret separately from backups needed to restore encrypted jobs.
- Sourcify requests use HTTPS with public-network address checks by default.
  The independent `sourcify.unsafe_allow_private_networks` override permits local
  Fake-IP/private-network development. It defaults off outside Preview; Preview
  explicitly enables it in its shared configuration.
  It relaxes only the Sourcify client's IP classification: TLS verification,
  checked-IP dialing, redirect rejection, disabled environment proxies, request
  bounds and explicit source-publication consent remain mandatory.
- The consolidated baseline creates the current verification contracts in a
  fresh database. Earlier development schemas must be recreated; there is no
  dual read, data conversion, or rollback format.

### Session-authenticated verification

The embedded Verify page uses four Cookie-authenticated writes under
`/api/v1/verification-jobs`: `local`, `sourcify-import`, `sourcify`, and
`sourcify-from-etherscan`. Local and source-import requests carry `address` in
the JSON body; source import also carries the source `chain_id`. All writes
require an active writer-authoritative SIWE session, exact configured Origin,
and its CSRF token before input parsing, external work or enqueueing. The
existing native and Etherscan protocols still require `contract:verify` API
keys; neither credential substitutes for the other.

`GET /api/v1/verification-jobs/{id}` requires an active session and remains
available when new public submissions are disabled. It returns only job state,
match evidence and durable target address/chain, excluding submitted sources,
compiler artifacts and upstream credentials. As with the keyed job reader,
authorized callers may read a known UUID; jobs are not user-owned and no
personal history is introduced. The existing rate admission, input/work bounds,
compiler identity, PostgreSQL queue and publication fences are shared across
both submission channels. Browser verification requires user authentication to
be enabled and never provisions or embeds a substitute API key.

## Consequences

Verification can discover the matching contract and preserve the exact
transformations needed to reproduce deployed code. Dynamic compiler coverage
does not permit a retry to change compiler or runner identity. Operators retain
any needed backup before recreating an earlier development database; the new
baseline does not import its verification records. Authenticated Genesis
predeploys can publish runtime source without inventing a deployment
transaction, initcode, or constructor arguments; an incomplete or stale
Genesis proof remains unavailable rather than weakening the creation boundary.

## Optional browser submission challenge

`turnstile.enabled` defaults off and is shared by verification, CSV exports
and future protected operations. When enabled, all four browser
submission POSTs require a single `X-Turnstile-Token`, after SIWE, Origin, CSRF
and capability checks but before source parsing, target resolution, upstream
calls or enqueueing. Cloudflare Siteverify must confirm success, action
`verification`, and the hostname from `server.public_url`. Native/Etherscan
API-key operations and job GETs retain their existing authentication semantics.
Failures return redacted `turnstile_invalid` (403) or `turnstile_unavailable`
(503); upstream outages never withdraw core readiness. The fixed HTTPS request
has a five-second deadline, no redirects or retries, and a 16 KiB response cap.
Tokens are at most 2048 characters, single-use and valid for five minutes.
Secrets are environment/file-only and read by API/all roles; public runtime
config exposes only the site key and shared switch when enabled. No database snapshot is held
while validating, and tokens are never persisted in job inputs.

### Input persistence and admission capacity

Task metadata is separate from the sole compact source body. Standard JSON
stores one base input; multipart alternatives store ordered settings differences
and reconstruct the exact candidate inputs. PostgreSQL publication guards read
the effective source body only when authenticating evidence. Status queries use
projected target identity, outcome and timestamps without fetching source TOAST.
The native API preserves its complete-result contract with a separate evidence
read; browser and compatibility status polling use only the stored summary.

Request-body, individual compiler-input and compact-task limits are independent
(default 6 MiB, 5 MiB and 16 MiB). Admission validates every variant including
the second, perturbed compiler input. Predictable bounds fail with a typed 4xx.

PostgreSQL owns admission counters in the creation transaction. A shared budget
lock precedes related job row locks for creation, terminal release, import binding
and cleanup. Limits default to 100 queued/running jobs, 256 MiB compact input,
and five jobs per user. Sessions and all keys owned by a user share that user
principal; ownerless keys use the key prefix. Internal jobs use an explicit
system principal and consume global capacity. Active/successful digest reuse
allocates nothing and leaves the original owner and UUID read policy unchanged.
Unknown asynchronous source inputs reserve the configured compact-input maximum;
binding adjusts the reservation to actual retained bytes. Retry and takeover do
not allocate again. User saturation returns 429, global saturation 503, both
with Retry-After 30; compatibility responses retain their protocol envelope.

The verification role cleans at most 100 old failed/cancelled inputs per hourly
pass after seven days. It retains metadata, digest, target, timestamps and result
identity, and never removes successful or referenced publication evidence.
The same supervised component runs in all and split layouts. These are fresh
schema contracts, without legacy adapters or startup backfills.
