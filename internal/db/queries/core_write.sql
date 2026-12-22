-- name: StorePutBlocksBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           (item.value->>'number')::numeric AS number,
           decode(item.value->>'hash', 'hex') AS hash,
           decode(item.value->>'parent_hash', 'hex') AS parent_hash,
           (item.value->>'timestamp')::numeric AS timestamp,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (number, hash)
           number, hash, parent_hash, timestamp, raw
    FROM decoded
    ORDER BY number, hash, ordinality DESC
)
INSERT INTO blocks (chain_id, number, hash, parent_hash, timestamp, raw)
SELECT sqlc.arg('chain_id')::numeric, number, hash, parent_hash, timestamp, raw
FROM input
ON CONFLICT (chain_id, number, hash) DO UPDATE SET
    parent_hash = EXCLUDED.parent_hash,
    timestamp = EXCLUDED.timestamp,
    raw = EXCLUDED.raw;

-- name: StorePutTransactionsBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           decode(item.value->>'hash', 'hex') AS hash,
           (item.value->>'tx_type')::numeric AS tx_type,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (hash) hash, tx_type, raw
    FROM decoded
    ORDER BY hash, ordinality DESC
)
INSERT INTO transactions (chain_id, hash, tx_type, raw)
SELECT sqlc.arg('chain_id')::numeric, hash, tx_type, raw
FROM input
ON CONFLICT (chain_id, hash) DO NOTHING;

-- name: StorePutTransactionInclusionsBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           (item.value->>'block_number')::numeric AS block_number,
           decode(item.value->>'block_hash', 'hex') AS block_hash,
           (item.value->>'tx_index')::bigint AS tx_index,
           decode(item.value->>'tx_hash', 'hex') AS tx_hash,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (block_number, block_hash, tx_index)
           block_number, block_hash, tx_index, tx_hash, raw
    FROM decoded
    ORDER BY block_number, block_hash, tx_index, ordinality DESC
)
INSERT INTO transaction_inclusions (
    chain_id, block_number, block_hash, tx_index, tx_hash, raw
)
SELECT sqlc.arg('chain_id')::numeric, block_number, block_hash, tx_index, tx_hash, raw
FROM input
ON CONFLICT (chain_id, block_number, block_hash, tx_index)
DO UPDATE SET raw = EXCLUDED.raw;

-- name: StorePutReceiptsBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           (item.value->>'block_number')::numeric AS block_number,
           decode(item.value->>'block_hash', 'hex') AS block_hash,
           (item.value->>'tx_index')::bigint AS tx_index,
           decode(item.value->>'tx_hash', 'hex') AS tx_hash,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (block_number, block_hash, tx_index)
           block_number, block_hash, tx_index, tx_hash, raw
    FROM decoded
    ORDER BY block_number, block_hash, tx_index, ordinality DESC
)
INSERT INTO receipts (
    chain_id, block_number, block_hash, tx_index, tx_hash, raw
)
SELECT sqlc.arg('chain_id')::numeric, block_number, block_hash, tx_index, tx_hash, raw
FROM input
ON CONFLICT (chain_id, block_number, block_hash, tx_index)
DO UPDATE SET raw = EXCLUDED.raw;

-- name: StorePutLogsBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           (item.value->>'block_number')::numeric AS block_number,
           decode(item.value->>'block_hash', 'hex') AS block_hash,
           (item.value->>'log_index')::bigint AS log_index,
           (item.value->>'tx_index')::bigint AS tx_index,
           decode(item.value->>'tx_hash', 'hex') AS tx_hash,
           decode(item.value->>'address', 'hex') AS address,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (block_number, block_hash, log_index)
           block_number, block_hash, log_index, tx_index, tx_hash, address, raw
    FROM decoded
    ORDER BY block_number, block_hash, log_index, ordinality DESC
)
INSERT INTO logs (
    chain_id, block_number, block_hash, log_index, tx_index,
    tx_hash, address, raw
)
SELECT sqlc.arg('chain_id')::numeric, block_number, block_hash, log_index, tx_index,
       tx_hash, address, raw
FROM input
ON CONFLICT (chain_id, block_number, block_hash, log_index)
DO UPDATE SET raw = EXCLUDED.raw;

-- name: StorePutWithdrawalsBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           (item.value->>'block_number')::numeric AS block_number,
           decode(item.value->>'block_hash', 'hex') AS block_hash,
           (item.value->>'withdrawal_index')::numeric AS withdrawal_index,
           (item.value->>'validator_index')::numeric AS validator_index,
           decode(item.value->>'address', 'hex') AS address,
           (item.value->>'amount')::numeric AS amount,
           item.value->'raw' AS raw
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (block_number, block_hash, withdrawal_index)
           block_number, block_hash, withdrawal_index, validator_index, address, amount, raw
    FROM decoded
    ORDER BY block_number, block_hash, withdrawal_index, ordinality DESC
)
INSERT INTO withdrawals (
    chain_id, block_number, block_hash, withdrawal_index,
    validator_index, address, amount, raw
)
SELECT sqlc.arg('chain_id')::numeric, block_number, block_hash, withdrawal_index,
       validator_index, address, amount, raw
FROM input
ON CONFLICT (chain_id, block_number, block_hash, withdrawal_index)
DO UPDATE SET raw = EXCLUDED.raw;

-- name: StoreInsertCanonicalBlocksBatch :exec
WITH inserted AS (
    INSERT INTO canonical_blocks (chain_id, number, block_hash, attachment, bundle_revision)
    SELECT sqlc.arg('chain_id')::numeric, row.number::numeric, decode(row.hash, 'hex'),row.seq,row.revision
    FROM jsonb_to_recordset(sqlc.arg('rows')::jsonb) AS row(number text, hash text, seq bigint, revision bigint)
    ORDER BY row.number::numeric
    RETURNING chain_id,number,block_hash,attachment
)
INSERT INTO canonical_attachments(chain_id,number,block_hash,attached_seq)
SELECT chain_id,number,block_hash,attachment FROM inserted;

-- name: StoreDeleteCanonicalBlocksBatch :execrows
WITH input AS (
    SELECT (item.value->>'number')::numeric AS number, decode(item.value->>'hash', 'hex') AS hash, (item.value->>'seq')::bigint AS seq
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) AS item(value)
), rewind_consensus_discovery AS (
    UPDATE consensus_discovery_cursors
    SET next_number=GREATEST(next_number,(SELECT max(number) FROM input)),
        generation=generation+1
    WHERE chain_id=sqlc.arg('chain_id')::numeric AND EXISTS (SELECT 1 FROM input)
), withdraw_balances AS (
    DELETE FROM native_balance_publications p USING input i
    WHERE p.chain_id=sqlc.arg('chain_id')::numeric AND p.block_number=i.number AND p.block_hash=i.hash
), withdraw_bal_inputs AS (
    DELETE FROM bal_acquisitions a USING input i
    WHERE a.chain_id=sqlc.arg('chain_id')::numeric AND a.block_number=i.number AND a.block_hash=i.hash
), closed AS (
    UPDATE canonical_attachments h SET detached_seq=i.seq
    FROM input i JOIN canonical_blocks c ON c.number=i.number AND c.block_hash=i.hash
    WHERE c.chain_id=sqlc.arg('chain_id')::numeric AND h.chain_id=c.chain_id
      AND h.number=c.number AND h.attached_seq=c.attachment AND h.detached_seq IS NULL
)
DELETE FROM canonical_blocks AS canonical
USING input
WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric
  AND canonical.number = input.number
  AND canonical.block_hash = input.hash;

-- name: StoreSetBlockJournalsCanonicalBatch :exec
WITH input AS (
    SELECT decode(value, 'hex') AS hash
    FROM jsonb_array_elements_text(sqlc.arg('block_hashes')::jsonb)
)
UPDATE block_journals AS journal
SET canonical = sqlc.arg('canonical')::boolean
FROM input
WHERE journal.chain_id = sqlc.arg('chain_id')::numeric
  AND journal.block_hash = input.hash;

-- name: StoreInsertCoreOutboxBatch :exec
WITH decoded AS (
    SELECT item.ordinality,
           item.value->>'topic' AS topic,
           item.value->>'message_key' AS message_key,
           item.value->'payload' AS payload
    FROM jsonb_array_elements(sqlc.arg('rows')::jsonb) WITH ORDINALITY AS item(value, ordinality)
), input AS (
    SELECT DISTINCT ON (topic, message_key) topic, message_key, payload
    FROM decoded
    ORDER BY topic, message_key, ordinality DESC
)
INSERT INTO transactional_outbox (
    chain_id, topic, message_key, payload, generation, inputs_pending
)
SELECT sqlc.arg('chain_id')::numeric, topic, message_key, payload, 1, topic='core.block.canonical'
FROM input
ON CONFLICT (chain_id, topic, message_key) DO UPDATE SET
    payload = EXCLUDED.payload,
    generation = transactional_outbox.generation + 1,
    inputs_pending = EXCLUDED.inputs_pending,
    available_at = clock_timestamp(),
    published_at = NULL,
    attempts = 0,
    last_error = NULL;

-- name: StoreConfigureIndex :exec
INSERT INTO core_index_configuration (chain_id, configured_start)
VALUES (sqlc.arg(chain_id)::text::numeric, sqlc.arg(configured_start)::text::numeric);

-- name: StoreChainWindow :one
SELECT range_start::text AS first_height, range_end::text AS last_height
FROM core_coverage_ranges
WHERE chain_id = sqlc.arg(chain_id)::text::numeric;

-- name: StoreSetChainWindow :exec
INSERT INTO core_coverage_ranges (chain_id, range_start, range_end)
VALUES (sqlc.arg(chain_id)::text::numeric, sqlc.arg(first_height)::text::numeric,
        sqlc.arg(last_height)::text::numeric)
ON CONFLICT (chain_id) DO UPDATE
SET range_start = EXCLUDED.range_start, range_end = EXCLUDED.range_end;

-- name: StoreClaimBackfill :one
INSERT INTO core_backfill_leases (
    chain_id, range_start, range_end, owner, lease_token, claimed_at, expires_at, left_attachment, writer_term
) VALUES (
    sqlc.arg(chain_id)::text::numeric, sqlc.arg(first_height)::text::numeric,
    sqlc.arg(last_height)::text::numeric, sqlc.arg(owner), sqlc.arg(lease_token)::text::uuid,
    clock_timestamp(), clock_timestamp() + sqlc.arg(ttl_us)::bigint * interval '1 microsecond',
    (SELECT attachment FROM canonical_blocks WHERE chain_id=sqlc.arg(chain_id)::text::numeric
     AND number=sqlc.arg(last_height)::text::numeric + 1), sqlc.arg(writer_term)::bigint
)
ON CONFLICT (chain_id) DO UPDATE SET
    writer_term=EXCLUDED.writer_term, left_attachment=EXCLUDED.left_attachment, range_start = EXCLUDED.range_start, range_end = EXCLUDED.range_end,
    owner = EXCLUDED.owner, lease_token = EXCLUDED.lease_token,
    claimed_at = EXCLUDED.claimed_at, expires_at = EXCLUDED.expires_at
WHERE core_backfill_leases.expires_at <= clock_timestamp()
   OR (EXCLUDED.writer_term>0 AND core_backfill_leases.writer_term<>EXCLUDED.writer_term)
RETURNING expires_at;

-- name: StoreRenewBackfill :one
UPDATE core_backfill_leases
SET expires_at = clock_timestamp() + sqlc.arg(ttl_us)::bigint * interval '1 microsecond'
WHERE chain_id = sqlc.arg(chain_id)::text::numeric
  AND owner = sqlc.arg(owner)
  AND lease_token = sqlc.arg(lease_token)::text::uuid
  AND expires_at > clock_timestamp()
RETURNING expires_at;

-- name: StoreReleaseBackfill :execrows
DELETE FROM core_backfill_leases
WHERE chain_id = sqlc.arg(chain_id)::text::numeric
  AND range_start = sqlc.arg(first_height)::text::numeric
  AND range_end = sqlc.arg(last_height)::text::numeric
  AND owner = sqlc.arg(owner)
  AND lease_token = sqlc.arg(lease_token)::text::uuid
  AND expires_at > clock_timestamp();

-- name: StoreLockBackfillOwner :one
SELECT lease_token
FROM core_backfill_leases
WHERE chain_id = sqlc.arg(chain_id)::text::numeric
  AND range_start = sqlc.arg(first_height)::text::numeric
  AND range_end = sqlc.arg(last_height)::text::numeric
  AND owner = sqlc.arg(owner)
  AND lease_token = sqlc.arg(lease_token)::text::uuid
  AND expires_at > clock_timestamp()
FOR UPDATE;

-- name: StoreCancelDetachedBackfill :exec
DELETE FROM core_backfill_leases WHERE chain_id = sqlc.arg(chain_id)::text::numeric;

-- name: StoreClearDetachedSafe :exec
UPDATE chain_finality SET safe_number = NULL, safe_hash = NULL, updated_at = now()
WHERE chain_id = sqlc.arg(chain_id)::text::numeric;
