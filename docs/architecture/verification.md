# Contract verification and compiler execution

[Architecture overview](overview.md).

This topic owns verification provenance and compiler execution.
See [operator procedures](../operations/verification.md) and
[acceptance requirements](../testing/contracts.md) for execution and validation.

- [Verification task execution](#verification-task-execution)
- [Submission, matching and derived verification](#submission-matching-and-derived-verification)
- [Compiler identity and isolation](#compiler-identity-and-isolation)
- [Sourcify and browser submission](#sourcify-and-browser-submission)
- [Automatic external source discovery](#automatic-external-source-discovery)

## Verification task execution

`verification` owns compiler refresh, source discovery, Sourcify calls, local
compilation and factory-derived workers; `api` admits and reads tasks. Each
instance uses its own worker count. PostgreSQL atomically claims jobs with
leases and fences publication. Optional NATS `jobs` hints wake claimers after
commit; periodic polling remains active and is the sole path without NATS.
Sourcify import returns 202 before source lookup and retains one job ID through
retrieval and local verification. First accepted inputs are immutable and
reused after restart; failed lookups are durable task outcomes. Public Vyper
versions read worker-published PostgreSQL entries matching the application's
recipe lock without installing an API compiler runtime.

## Submission, matching and derived verification

- Etherscan source verification reuses the native durable verification service
  and is gated by both the public-verification safety switch and an API key.
  The server derives code, code hash, block hash, and creation input from
  canonical PostgreSQL facts, verifies the stored runtime hash, then returns
  the durable verification-job UUID as the compatibility GUID. Source submit
  uses POST and source status permits GET or POST.

- Native proxy jobs pin the exact canonical mapping and
  require verified implementation source. An exact clone relation can bind
  without shell source. Other proxies require their own verified source too.
  The worker rechecks the mapping and required publications before committing
  a binding without compilation.

- `POST /api/v1/contracts/{address}/proxy/verification` accepts an empty
  JSON object or an `expected_implementation` address. The request is
  limited to 1024 bytes and requires a `contract:verify` key. The writer resolves
  the current binding before admission to the verification queue. A missing canonical mapping returns 503. A
  mismatched implementation or missing source returns 409 before admission.
  A queued job returns 202. A still-current binding returns 200 with its
  original successful job for the same principal. Other callers receive
  their own independent operation.

- `GET /api/v1/verifier/jobs/{id}` accepts the same key and reads native
  job IDs and historical proxy GUIDs. A successful proxy outcome identifies the proxy and
  implementation addresses and code hashes, the mechanism, pattern,
  observation hash and publication block. Internal generation identifiers
  stay in PostgreSQL. After a change, the historical job keeps its original
  evidence. Read `GET /api/v1/contracts/{address}/proxy` to check the current
  binding. Browser polling continues to receive only a status summary.

- [Tool preflight](etherscan-v2-compatibility.md#source-verification-preflight)
  checks the current deployment on the writer. Only that deployment's own
  verification can cause a client to skip submission. Native display and
  decoding can still reuse same-code artifacts with explicit attribution.

- Native verification resolves the target directly on the PostgreSQL writer.
  Tool adapters and automatic discovery use the same resolver. It selects
  the last successful creation in transaction and numeric frame order, or
  authenticated Genesis with deployed code. A successful top-level status
  receipt is sufficient. A state root alone needs a successful published
  trace before the creation is usable.
  A nested CREATE or CREATE2 requires the current complete `trace@4`
  generation. A pending replay cannot expose an earlier creation as current.
  Native and browser address submissions may supply a
  `creation_transaction_hash`. After choosing the deployment, the same
  query checks the receipt or frame against the transaction inclusion at
  that block number, hash and index. A hint for another deployment, a
  Genesis account or an unpublished creation returns
  `verification_target_unavailable` before admission. This lookup needs
  only local creation evidence and an exact runtime observation. When Trace
  is enabled, a unique canonical hint with matching code evidence can
  schedule the missing block input. The request remains unavailable until
  publication. There is no historical factory scan. The job pins the resolved position,
  so providing the matching hint leaves its identity unchanged.
  An optional constructor-argument suffix is stripped only after exact
  comparison with the canonical creation
  input. Both boundaries reject empty runtime bytecode or a code hash that
  differs from its Keccak-256 digest. A durable submission
  digest covers the exact request payload and the server-derived public sandbox
  requirement; only the same active or successful digest is idempotent. A
  leased verification worker resolves and binds the job to one exact catalog generation,
  `emscripten-wasm32` artifact identity, compiler digest, and runtime executor
  digest before execution, and expired leases
  stop at their persisted attempt budget. Successful worker output is
  publishable only when the completion transaction finds an exact canonical
  code observation for the request's chain, address, runtime, code hash and
  block hash. The durable request pins the separate code and creation
  attachments and Core revisions, plus the transaction position and any
  trace path, job and generation. Publication locks and checks that evidence
  again. A repair or reattachment changes the admission digest even if the
  bytecode is identical. A newer creation without a corresponding runtime
  observation leaves the target unavailable.

  At read time, `verification_deployment_at` checks these pins in the reader's
  snapshot. A different intervening runtime or a later successful creation
  ends the address binding, including CREATE2 with identical runtime bytes.
  An earlier block can still resolve the original verification job. The new
  deployment may reuse a same-code artifact with its original provenance.
  Exact address status requires verification of the new deployment.
  A stale target becomes a stable terminal failure, while successful results are
  immutable provenance rows projected deterministically to the verified
  contract read model. The fresh-database baseline creates the final publication
  guards directly. Production writes retain the relation order: immutable
  results, verified projections, then terminal job updates.

- Verification prepares duplicate-key-free, inline-source Solidity and Yul
  Standard JSON inputs with bounded server-owned outputs. It compiles the
  original sources and one whitespace-modified copy with the same exact
  compiler, uses their strictly validated differences to locate compiler
  auxdata, and automatically compares every bounded candidate. Matches retain
  Verifier Alliance-style auxdata, library, constructor, and immutable
  transformations and are classified as full or partial. Address publication
  requires a canonical runtime match and the exact immutable job result; a
  creation-only result is never address publication evidence. Every compiled
  variant retains its exact Standard JSON input alongside its full candidate
  set. Selection carries both through compilation-unit authentication and result
  settings, including when an earlier variant failed compilation.

- Successful Solidity address verification also retains one immutable bounded
  compilation unit. Factory-derived scans match its complete candidate set
  against canonical non-reverted CREATE/CREATE2 input and exact child runtime
  observations without RPC or recompilation. Each successful `trace@4` or
  `proxy@2` publication generation creates one durable forward event; events
  merge a fork-aware rescan floor, proxy publication wakes pending-runtime
  attempts, and successful pages reset rather than consume the failure budget.

- The scan lease heartbeats during bounded work. Candidate hydration, matching,
  uniqueness, and result construction occur once without a database snapshot;
  the final short transaction rechecks the canonical block, trace, creator code
  epoch, child runtime, immutable compilation identity, and prepared digests.
  Factory scans and public provenance read `published_creation_traces`.
  Each scan carries the Trace job and generation through matching. A late
  result cannot claim a replacement frame at the same path. Derived jobs pin
  that generation, transaction index, frame path and block attachment just
  as direct address verification does.

  Queuing a replay withdraws the dependent address binding. Replacing a
  frame removes its match attempts in the same transaction. Immutable jobs,
  results and compilation units remain available for code-hash reuse. The
  new Trace publication schedules a scan that can establish a fresh binding.
  Public creation provenance is exact-address and additive. Submitted source
  origin remains submitted, children are scoped to the source compilation/code
  epoch, and code-hash artifact reuse never claims target-address creation.

## Compiler identity and isolation

- The `all` or `verification` process owns official catalog discovery, checksum-addressed
  artifact caching, and execution. Only the published
  `emscripten-wasm32/list.json` catalog is accepted; this is an
  architecture-independent compiler artifact format, not a Docker or CPU
  platform. Resolution validates approved HTTPS origins, redirects, catalog
  size, artifact size, and SHA-256. The API persists the generation, artifact
  identity, compiler digest, executor kind/policy, and executor digest, then
  atomically binds that complete identity under the worker lease.
  An artifact is streamed into a same-directory temporary file, authenticated,
  then installed under its digest while holding a writer PostgreSQL session
  advisory lock only for the final destination recheck, rename, and stable-file
  validation. Replicas may download one cold miss concurrently, but lock
  waiters do not retain a writer connection between attempts and a cache hit
  does not acquire the lock. Compose keeps this rebuildable cache across
  application replacement; Helm may mount one operator-owned shared PVC or
  retain its default memory-backed cache. Every replica sharing one cache must
  use the same writer database lock domain. Cache persistence never overrides
  catalog freshness or provenance.

- Vyper uses an application-embedded version lock. Vyper 0.2.0 is retired.
  Exact locked upstream archives download from PyPI into an authenticated SHA-256 cache.
  The shared bounded Go assembler produces the locked package before atomic
  installation. There is no runtime index lookup, dependency resolution or pip.
  PostgreSQL retains immutable application snapshot generations, recipe-bound
  requests and compiler/executor bindings; no remote expiry governs Vyper.
  Each process resolves its own application snapshot, not another replica's head.
  Dual Pyodide runtime selection, fresh restricted SEA processes, before/after
  identity validation and native AMD64/ARM64 monolith/split acceptance remain.
  Solidity's independently refreshed compiler catalog remains unchanged.

- Native address verification also accepts a bounded inline Geas v0.3.3 source
  filesystem with a required runtime entrypoint and optional creation
  entrypoint. Each entrypoint is assembled twice with stack checking in fresh
  helper subprocesses; runtime and supplied creation input match exactly, with
  no Solidity transformations or ABI. Only transitively read source files are
  published. The helper's exact Go module checksum and executable digest bind
  once under the job lease without a compiler catalog.

- The production image includes one Node.js SEA containing the
  `solc@0.8.37` wrapper protocol, plus a canonical read-only runtime manifest
  and any target-rootfs-missing ELF libraries discovered recursively at build
  time. It contains no general Node executable, npm tree, wrapper source, or
  bundled default compiler. Startup verifies every manifest path and digest and
  performs a permission self-test. Each deterministic compilation is a separate subprocess with a
  minimal environment, private temporary directory, 384 MiB V8 heap,
  input/output/time bounds, and whole-process-group termination. The subprocess
  may read only its runtime and selected compiler artifact and receives no
  network, child-process, worker, addon, WASI, FFI, or inspector permission.
  The permission model is defense in depth for trusted checksum-pinned solc-js,
  not a claim that Node isolates malicious JavaScript.

- API readiness is independent of temporary solc catalog availability. When no
  validated catalog generation is available, the version surface reports
  unavailable and Solidity/Yul jobs remain queued rather than being executed
  with an unbound artifact. Geas, proxy, or Sourcify jobs may continue. There is no
  standalone runner, runner network, native compiler fallback, or CPU-platform
  selection.

## Sourcify and browser submission

- Sourcify v2 remains an optional interoperability adapter rather than a local
  trust root. Calling its dedicated verification endpoint is explicit source
  publication consent. Bounded asynchronous polling returns an external result
  only; local address publication still requires the ordinary compiler,
  transformation, runtime, lease, and canonicality checks.
  The original normalized upstream must be enabled for both claim and
  exhaustion handling. An unknown outcome with a late ticket can use one
  recovery claim on that upstream, even after request body cleanup. It
  performs only status GETs. Principal and worker capacity limits still
  apply. An absent ticket or disabled upstream cannot authorize another POST.
  The Web Verify entry lives under More and uses a two-step form/result flow.
  SIWE login is required to submit or read a task, with no Etherview API-key
  field. Four explicit session endpoints under `/api/v1/verification-jobs`
  share the native verifier service; local and Sourcify import bodies include
  the target address. Cookie, exact Origin and CSRF protect writes; native and
  Etherscan programmatic submissions retain API-key scope checks. A
  `/verify?job=<UUID>` result link restores status after login without restoring
  uploaded files or credentials. Results show progress and outcome first, with
  technical details collapsed. Session changes cancel requests and discard
  private query data; result reads expose target identity and match evidence
  rather than sources or compiler artifacts. External publication requires separate consent.
  The Web verification page uses service cards and defaults the Sourcify workspace
  to importing existing sources into Etherview. The API resolves a canonical
  local target, closes its snapshot and enqueues a `sourcify_import` job. The
  verification worker retrieves bounded sources by the selected source chain
  and same address, persists its input and performs local address verification. Remote source/runtime
  inconsistencies fail closed; local source and ABI publication still require
  compiler matching and canonical/lease fencing. External source publication is
  a separate action with source/metadata and Etherscan modes, both requiring
  explicit consent. Completed external jobs offer local import using their
  submitted chain/address. The source chain is a positive uint64 string and never
  changes the local target's chain. Source files and metadata have independent
  upload controls and share the existing bounded file-map submission contract.
  Local Standard JSON and source inputs also use file selection. Browser-side
  extension checks allow `.sol` for Solidity, `.yul` for Yul, `.vy`/`.vyi` for
  Vyper, `.eas` for Geas, and `.json` for Standard JSON and metadata; Sourcify
  sources accept `.sol`/`.yul`/`.vy`/`.vyi`. Extensions must be lowercase.
  Source paths can be edited independently of file contents, with relative-path
  and duplicate checks. Selection is bounded before reads and complete JSON
  requests are bounded before submission (1024 files and 5 MiB). These Web
  checks do not change API filename rules or Standard JSON source keys.
  All actions use the generated same-origin client. Job views
  identify Sourcify results separately from local verification and show the
  external verification ID without implying local source or ABI publication.
  Etherscan imports accept a chain ID and address only. The server rejects
  third-party keys and credential envelopes at admission and before an
  outbound request. The request digest uses the same serialized input as
  other verification jobs. The verification worker has no use for the
  API-key pepper. It sends an empty JSON object to Sourcify, which owns
  any upstream access needed to retrieve the source.
  Its HTTPS client checks public-network addresses by default. The independent
  `sourcify.unsafe_allow_private_networks` development override defaults off outside
  Preview. Preview enables it for Fake-IP/private destinations while retaining
  TLS verification, redirect rejection and explicit publication consent.

- Verification reads and submissions are separate runtime capabilities.
  API-key-protected job reads and anonymous, free verified-artifact reads
  remain backed by PostgreSQL when public compilation submission is disabled;
  the public configuration advertises only actually usable submission and
  Sourcify surfaces.

## Automatic external source discovery

The optional eth-bytecode-db adapter is search-only and disabled by default
outside Preview. Preview enables it together with local verification.
Verification/all workers repeatedly scan canonical contract addresses using durable
per-chain cursors, fetch bounded candidates through an HTTPS client with
public-network checks by default,
and enqueue low-priority local verification. PostgreSQL owns provider/bytecode
lookup identity, global request admission, cooldowns, leases and candidate/job
provenance. At most one automatic compilation runs concurrently. Local
compiler identity, dual compilation, exact target and publication fences remain
mandatory; an external FULL label or ABI never grants local verification.
Ordinary contracts wait for creation facts, while authenticated Genesis
predeploys retain their existing exception. Successful source origin is exposed
as `eth_bytecode_db`. See the
[operator procedure](../operations/verification.md#automatic-bytecode-database-source-discovery).
The independent `bytecode_db.unsafe_allow_private_networks` development override
defaults off outside Preview. Preview enables it for Fake-IP/private destinations while
retaining TLS verification, redirect rejection and all source-verification fences.

## Queue capacity and input lifecycle

PostgreSQL reserves capacity when creating a job and releases it when the job
reaches a terminal state. Both updates occur in the job transaction and take
the shared budget lock before job row locks. A job belongs to its admission
principal. Reusing that principal's job consumes no extra capacity. Workers
flush deferred checks while holding the job row and compare the original
lease deadline to database time before commit, including proxy publication.
A factory result references an immutable compilation, source file and contract
name. Address bindings hold identities and ABI availability. Document reads
resolve those references on demand. Authorization and capacity stay per job.
Small job metadata and source-free status projections remain available after
failed-input retention expires. The source body stores the base compiler input
once, with ordered settings alternatives, and workers reconstruct variants before
compiling. Successful evidence remains durable. `verification-input-cleanup`
runs with the verification role in every layout; it performs bounded hourly work.

Status polling reads a stored outcome summary containing kind, verification ID and
match evidence, alongside target identity and task state. It does not detoast
submitted sources or full successful results. The native status endpoint retains
its existing complete-result contract through a separate evidence read; browser
and compatibility polling never fetch that source-bearing evidence.
