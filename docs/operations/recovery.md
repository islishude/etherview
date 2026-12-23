# Repair and reindex

[Operations index](../operations.md) · Commands run from the repository root.

- [Repair and reindex](#repair-and-reindex)
- [Resume halted sync](#resume-halted-sync)
- [Restore a backup](#restore-a-backup)

## Resume halted sync

A safety halt survives release, expiry, dataset rotation and process
restart. Preserve the affected data and collect the reason on the writer.

```sql
SELECT c.chain_id, encode(c.genesis_hash, 'hex'), c.dataset_id,
       w.term, w.halt_code, w.halted_at, f.finalized_number,
       encode(f.finalized_hash, 'hex')
FROM chains c JOIN chain_writers w USING (chain_id)
LEFT JOIN chain_finality f USING (chain_id)
WHERE w.halt_code IS NOT NULL;
```

1. Stop every serving role and administrative writer. Check the chain,
   Genesis and dataset identity against the deployment. Verify the selected
   ancestry and finalized hash against an independent trusted anchor.
   Investigate the recorded reason and correct the source, storage or
   resource constraint. Leave the halt in place while any conflict remains.
2. Connect directly to the writer. Use the recorded dataset UUID and term
   and a non-sensitive audit reason of 1–512 bytes. Configure `chain.id` and
   `chain.genesis_hash` explicitly.

   ```sh
   etherview admin dataset resume-sync --config /etc/etherview/config.yaml \
     --expected-id "$DATASET_ID" --halt-term "$HALT_TERM" \
     --reason "Corrected upstream and verified the finalized anchor"
   ```

3. Check `sync_resumptions` for that dataset and term and recheck
   `chain_writers` if the command outcome is uncertain. The transaction
   requires exclusive dataset access and records the original reason and
   time before expiring the term. It leaves the selected chain unchanged.
   Restart the roles and confirm a fresh observation in a new term before
   restoring traffic. Never clear the halt by editing leases.

## Restore a backup

1. Isolate old writers, workers and their credentials before switching
   traffic. Keep a separate record of the last trusted finalized height
   and hash. Preserve the original database, payment ledger, signing and
   delivery records, audit history, verification inputs and archive objects.
2. Restore a consistent backup into an isolated empty database matching
   the schema revision. For a custom-format dump use
   `pg_restore --exit-on-error -d restored history.dump` against a newly
   created disposable database. Disable external sends and payment execution.
   Check `etherview migrate status`, the chain ID and Genesis hash, both
   selected endpoints, attachment history and finalized hash. Verify
   [archive manifests and bodies](chain-data.md#optional-consensus-and-blob-archives)
   independently. A database dump does not contain the object archive.
3. Check the restored branch against the independently recorded finalized
   anchor. If the backup predates the anchor, recover the intervening history
   in isolation and verify the exact hash before serving. Stop on conflict.
   Never replace the trusted anchor with an earlier backup value.
4. Stop all serving roles and administrative writers on the isolated copy.
   Use a direct connection to the restored writer. Set `chain.id` and
   `chain.genesis_hash` in the recovery configuration. Compare the single
   row below with the identity saved alongside the backup. Stop if any field
   differs or more than one chain is present.

   ```sql
   SELECT chain_id, encode(genesis_hash, 'hex'), dataset_id FROM chains;
   ```

   Rotate once, using the backup UUID and the independently trusted
   finalized height and full 0x-prefixed hash from step 3.

   ```sh
   etherview admin dataset rotate --config /etc/etherview/config.yaml \
     --expected-id "$BACKUP_DATASET_ID" \
     --finalized-number "$FINALIZED_NUMBER" --finalized-hash "$FINALIZED_HASH"
   ```

   Record the returned identities and anchor. The transaction checks the
   canonical hash, preserves later safe progress, expires copied work leases,
   clears live readiness and assigns a fresh UUID. If the outcome is
   unclear, reread the row and finality before retrying with the original
   expected ID. Never rotate on ordinary restart. Keep the original cluster
   and its credentials isolated.

5. Reconcile payment reservations, settlement and delivery attempts against
   independent receipts and delivery records. Rotation retains business
   identities and cannot resolve uncertain external outcomes. Leave sends
   and payments disabled if the latest records are unavailable.
6. Compare historical answers, orphan lookups and per-stage coverage with
   the backup manifest. Resume durable work from PostgreSQL. Start with
   empty disposable caches and verify readiness and live progress before
   routing traffic.

## Repair and reindex

Before scheduling work, record the exact chain, inclusive block range, current
canonical hashes, finalized height, and an operator reason. Never use repair as
fork choice.

```sh
etherview repair --config /etc/etherview/config.yaml \
  --from 12000000 --to 12000010 --stage core \
  --reason "replace incomplete receipts from validated history provider"

etherview reindex --config /etc/etherview/config.yaml \
  --from 12000000 --to 12000010 --stage token \
  --reason "refresh token facts after a rule change"

etherview reindex --config /etc/etherview/config.yaml \
  --from 0 --to 12000010 --stage proxy \
  --reason "publish proxy v2 after the OpenZeppelin schema cutover"

etherview reindex --config /etc/etherview/config.yaml \
  --from 0 --to 12000010 --stage abi \
  --reason "publish ABI v5 after trace v4 and proxy v2 are complete"

etherview reindex --config /etc/etherview/config.yaml \
  --from 0 --to 12000010 --stage trace \
  --reason "publish trace v4 execution identities and constructor decoding"

etherview reindex --config /etc/etherview/config.yaml \
  --from 0 --to 12000010 --stage state_diff \
  --reason "publish state_diff v3 complete-prestate execution identities"

etherview reindex --config /etc/etherview/config.yaml \
  --from 12000000 --to 12000010 --stage userop \
  --reason "publish userop@1 for the reviewed EntryPoint registry"

etherview admin repair list --config /etc/etherview/config.yaml --limit 100 --format table
```

The sync role claims `repair --stage core` and re-fetches through the history-purpose RPC path. The
database rechecks chain, height, canonical hash, parent, and finality while
holding the chain lock. It cannot move canonicality or checkpoints. A range at
or below finalized height requires `--allow-finalized` plus the recorded
reason. This permits only a same-identity refresh.

A Core repair changes the bundle revision and withdraws the affected
publications, including UserOperation coverage, in one commit. The canonical
outbox entry gets a new generation for the same hash. Processing it queues
the enabled stages for that block, including native balances. Sync schedules
fresh enabled Trace and State Diff inputs and checks the header for a BAL
commitment. Inspect `block_inputs` for current requests and
`execution_input_history` for retired responses. Check the new generation
in `published_block_stage_results` before relying on coverage. An earlier
gap in Trace also prevents a first-funding conclusion through a later
account observation.

The maintenance role executes
`reindex --stage requests|consensus|blob|native_balance|proxy|abi|token|stats|trace|state_diff|userop` and queues work for
the currently canonical block hash. It does not steal queued work or an active
lease. For work beyond the repaired blocks or a rule change, specify the
affected range and stages explicitly and wait for durable publication.
After the OpenZeppelin proxy cutover, schedule `proxy` before `abi`. The ABI
worker waits for the current `proxy@2` publication before claiming the block.

The `trace@4` cutover is an explicit bounded reindex, never a migration-time
historical enqueue. Each completed Trace generation requests the existing
`proxy@2` replay and then `abi@5`; wait for those publications before treating
the range as proxy-interaction complete. Nodes that reject `withLog` with
`-32602` still publish the call tree, but their logs remain visibly on the
conservative address fallback path.

The baseline includes transaction execution-code rows and the current
`state_diff@3` witness. It creates no historical coverage or replay workload.
Run `reindex --stage state_diff` for the chosen canonical range and
wait for `state_diff@3`. Its completion wakes dependent native balance work
and directly updates the relevant Trace, Proxy and ABI consumers. For complete
proxy history, enable Trace too and wait for `trace@4`, `proxy@2` and `abi@5`.
Then rebuild and verify the affected coverage range. Operators must not substitute block-end or `latest`
code for unavailable transaction prestate.

The baseline also includes partitioned ABI-owned effective execution identities
for `abi@5`; initialization never backfills or queues history.
For a bounded historical or Preview range, first ensure its canonical
`state_diff@3` and `trace@4` publications exist, replay `proxy@2`, then run
`reindex --stage abi` and wait for `abi@5`. The replay uses only stored exact
block evidence. Do not derive an identity from block-end state, `latest`, or
the last delegation observed for an address in the block.

### Holder reconciliation

Leave the top-level `holders` list empty until a review establishes the
[discovery and accounting assumptions](../architecture/tokens.md#confirmed-holder-releases).
Use [the example configuration](../../deploy/config.example.yaml) to record
the chain, token, Keccak-256 hash of the deployed runtime code, review ID and
any initial addresses absent from logs. Do not register a proxy by its shell
hash. Register at most 1,024 distinct assets and 4,096 distinct nonzero
initial addresses per rule. Keep the review reference within 256 bytes.

Roll out the same list to all Enrich instances. Stop instances with the old
list before starting replacements. Each startup reconciles the entire list.
Removing a rule or changing its evidence withdraws its published and pending
releases. Reordering addresses preserves the review. Removing the last rule
does not disable token browsing or individual balance lookups.

Sync needs historical state at the finalized hash. Check that Core covers
genesis through finality, then inspect the latest work for each asset.

```sql
SELECT encode(r.token_address, 'hex') AS token, r.review, s.id AS release_id,
       s.block_number, s.state, s.last_error, s.updated_at
FROM erc20_holder_rules r
LEFT JOIN LATERAL (
    SELECT * FROM erc20_holder_snapshots
    WHERE rule_id = r.id ORDER BY id DESC LIMIT 1
) s ON true
WHERE r.chain_id = 1 AND r.active;
```

Restore missing historical state before retrying `holder_state_unavailable`.
Investigate the review, initial distribution and canonical logs after a code,
event or supply mismatch. Correct the source or withdraw the rule before
requesting a refresh. The latest valid published version remains readable
until withdrawn. A count is authoritative only on a published version.

```sh
etherview reindex --config /etc/etherview/config.yaml \
  --from 12000000 --to 12000010 --stage holder --allow-finalized \
  --reason "reconcile reviewed assets after correcting transfer history"
```

The audited range must already be finalized. One request schedules all active
rules at the next eligible finalized hash, even for a same-height correction.
Concurrent requests can share a release. `repair_requests.holder_refresh_at`
records scheduling and protects against duplicate execution. Completion of
the request confirms scheduling. Check the release separately and compare
the native list and count using the same `release_id`.

### Proxy detection deployment acceptance

Standard and Solady legacy CWIA detection always run. Published evidence is
returned as `proxy_detection`; there is no separate collection or visibility
switch. Safe and Diamond remain independent, default-off capabilities:

```yaml
features:
  safe_proxy_detection: true
  diamond_proxy_detection: true
```

Use `ETHERVIEW_FEATURE_SAFE_PROXY_DETECTION` and
`ETHERVIEW_FEATURE_DIAMOND_PROXY_DETECTION` for equivalent environment overrides.
Apply the selected family settings consistently to all enrichment processes.

The unified schema and binary are a fresh-baseline cutover. Recreate older
development databases using [fresh database initialization](deployment.md#fresh-database-initialization)
and remove retired configuration keys; strict YAML rejects unknown fields.
Update external clients to `proxy_detection`. There are no wire aliases,
startup conversions or automatic historical scans.

Before serving a new revision to users, run an isolated acceptance deployment
with the exact image, schema and intended detector configuration. Record its
chain and a finalized range of at most 10,001 blocks, including known positives
for each enabled family and 100 deterministic negatives (or the whole smaller
population). Use the
[deployment review template](../reviews/proxy-detection-deployment-review-template.md).
Existing regression/CI results do not establish live-chain acceptance.

For an explicitly approved bounded historical sample, record canonical boundary
hashes and the operator reason, then replay Proxy before ABI:

```sh
etherview reindex --config /etc/etherview/config.yaml \
  --from "$FROM_BLOCK" --to "$TO_BLOCK" --stage proxy \
  --reason "proxy detection deployment acceptance" --allow-finalized
```

Reindex `abi` only after the exact Proxy generations have published. The command
resolves heights to exact hashes; generation fences make retries idempotent.
Replaying older history can establish new authoritative CWIA coverage, so the
range and that effect must be part of the operator's explicit backfill approval.
Migrations and startup never enqueue that work.

Require complete current publications and independently read back canonical
standard/CWIA relations, exact bindings, detector evidence and Diamond Loupe/Cut
maps. Review every unknown, inconsistent and conflicting outcome. Check Safe
shell/slot-0/official-singleton distinctions; use the maintained fixed-mainnet
identities for official provenance claims. Bulk acceptance does not cover
interface-only deep Safe candidates. Confirm that Safe cannot authorize ordinary
implementation writes and that Diamond calls target the Diamond with selector
and code identity checks. Public responses must contain the expected evidence
without changing existing binding and management eligibility.

Compare `etherview_proxy_detection_duration_ms`, RPC call/error counters,
result/conflict counters, Safe counters, allocation/GC and database write volume
against the prior revision for the same sample. The standard RPC path is now
included in the shared context counters; additional summary rows are expected.
No unexplained unknowns, publication gaps or authority changes qualify as a pass.

Disabling `safe_proxy_detection` stops new Safe detection. Disabling
`diamond_proxy_detection` stops new Loupe work and DiamondCut indexing. Neither
removes historical facts or hides already published evidence. There is no global
hide-results or old-detector fallback: withdraw a failing revision from service
and deploy a corrected matching binary/schema. Do not point an older binary at
the new baseline. Keep controlled exports for diagnosis and preserve orphan facts.

The list command is newest-first and bounded to 1–1000 rows. Its default JSON
output and optional `--format table` both report `failure_present` without
returning stored nested error text. Use the stable
maintenance log code and metrics to choose the next investigation, then inspect
PostgreSQL under the deployment's controlled operator-access policy if deeper
forensics are required.

The maintenance role also owns feature-gated PostgreSQL housekeeping. When
wallet authentication is enabled it deletes at most 1,000 expired challenges
and at most 1,000 expired or revoked sessions per sweep. When prepaid billing
is enabled it expires bounded legacy/top-up payment leases, releases expired
usage reservations, and expires untouched top-up intents without changing a
committed debit. All sweeps are chain-scoped, select
candidate rows with `SKIP LOCKED`, use the writer, run once at startup and then
on `maintenance.interval`, and stop with the shared supervisor. A transient
failure retains readiness, logs only
`user_auth_cleanup_failed`, `x402_billing_expiry_failed`, or
`prepaid_billing_expiry_failed`, and retries with
bounded backoff. Disabling a feature registers no corresponding housekeeper.
The split maintenance role must not receive session, fingerprint, or
facilitator-header Secrets.

## Temporarily unreachable execution endpoints

At least one verified endpoint must satisfy each purpose required by enabled
roles. An unreachable backup may start quarantined; `rpc-recovery` retries with
5-second to 1-minute backoff. It logs endpoint names and stable errors, never URLs
or credentials. A successful probe revalidates chain/genesis and capabilities
before reuse. Identity/configuration/invalid-response errors fail startup or the
recovery component; fix the configured endpoint before restarting. Recovery uses
the same supervisor and cancellation path in all and split deployments.
