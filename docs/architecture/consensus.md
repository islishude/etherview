# Protocol projections, consensus and blob archives

[Architecture overview](overview.md).

This topic owns optional protocol observations and durable archives.
See [operator procedures](../operations/chain-data.md) and
[acceptance requirements](../testing/chain-data.md) for execution and validation.

- [Amsterdam protocol projections](#amsterdam-protocol-projections)
- [Optional consensus observations and blob archives](#optional-consensus-observations-and-blob-archives)

## Amsterdam protocol projections

Amsterdam support includes the paired execution slot/BAL-hash projection,
EIP-7778/EIP-8037 gas accounting and EIP-7708 protocol logs.

Transaction and address log reads decode EIP-7708 directly from the stored
receipt log after checking its block and transaction identity. The exact block
header must indicate Amsterdam. The system emitter, Transfer topic, indexed
addresses and nonzero amount identify the protocol event.

Both views first select ordered identities in the page snapshot and remove
the lookahead before requesting details. Each transaction inclusion has one
detail query. For Amsterdam system logs, PostgreSQL checks the receipt's
top-level transaction hash, index, block hash and number against the inclusion
and matches embedded logs by block-wide index. The reader verifies the
emitter, ordered topics and data. Missing or duplicate matches, conflicting
evidence, failed receipts, pre-Byzantium roots and malformed protocol logs
fail decoding. Contract events with the
same signature retain ordinary ABI handling. Protocol logs are excluded
from token indexing, contract ABI decoding and trace attribution. They require
only Core ingestion, independently of Native Balance Index V2 and BAL body
availability.

PostgreSQL sums each log's raw JSON, stored ABI arguments and candidates,
and matching receipt log together in request order. It returns only the
longest prefix that fits the remaining page budget. The address reader
carries that budget across inclusions in descending order. The limit covers
JSON bodies sent to the reader, excluding identity rows, wire framing and
database work to inspect the receipt. A short page resumes after the last
returned log. If the first complete log cannot fit, Core reports unavailable.

The shared Web address identity labels `0xfffffffffffffffffffffffffffffffffffffffe` as
System Address in both locales while retaining the address, navigation and copying.
Its Event Logs tab remains accessible even when the account has no code.
Opening or resetting the tab defaults to Topic filtering because the ABI
event directory excludes protocol logs. Explicit filters in links are
preserved. Both views label the EIP-7708 amount in wei and copy the exact
decimal integer.

## Optional consensus observations and blob archives

With Beacon integration enabled, independent enrich workers publish `consensus@1`
observations and `blob@1` manifests through the same generation/lease protocol
as other stages. The sync role runs discovery against already-published core outbox history.
A leased overview publisher pins the head and state roots and atomically stores
its observation with a runtime invalidation event. PostgreSQL remains the
identity/publication authority; the dedicated blob bucket durably owns S2-compressed
binary bodies with raw-byte manifest identities. Objects are KZG-bound to authenticated transaction hashes and
independently read back before their manifest can publish. No object operation
holds a database snapshot. Reorgs retain immutable content and orphan metadata.

Block models select consensus slots when enabled and published, with explicit
execution-header fallback and `slot_number_source`. Consensus and blob HTTP
metadata reads do not contact upstream nodes. Exact-hash content reads decompress and validate the object, then recheck the
published manifest. The [developer API](api.md#developer-reads) returns
131072 binary bytes using the writer-backed reader, exact hash and uint64
ordinal. The weight-5 read requires `api:read`.
The free browser-only content GET
requires SIWE and CSRF, without Turnstile. Origin may be omitted; when supplied
it must match. Sec-Fetch-Site, when supplied, must be `same-origin`. The expanded content details
provide a bottom-right download icon that saves the already loaded bytes.
Preview and file saving share a session-scoped in-memory byte buffer. Core execution readiness and fork
choice never depend on either optional upstream.

Consensus body decoding verifies the complete fork-specific SSZ root before the
execution hash can establish an association. Replay may reuse retained authenticated
observations and manifests, but still rechecks network identity, generation,
lease and canonicality. Existing archived bytes are independently revalidated;
upstream pruning does not revoke intact archived history. Core reorgs rewind
persistent discovery even while the feature is disabled, and a cursor generation
prevents an older scan from overwriting the rewind. Canonical-attach replay keys
are shared with the outbox dispatcher.

### Execution request publications

`requests@1` independently authenticates and publishes the five EIP-7685 request
types when consensus is enabled. Electra/Fulu use the Beacon body; Gloas uses the
root-addressed payload envelope with bid commitment and execution-header checks.
PostgreSQL stores immutable manifests and ordered rows, with canonicality inherited
from the manifest and visibility fenced by stage publication. Discovery, reindex,
reorg replay and runtime parity follow the existing optional consensus lifecycle.
The generated API pages requests within a repeatable-read snapshot. The block
Requests tab loads by execution hash, provides type filters and expandable exact
fields, and loads its bilingual resources with the feature page.
