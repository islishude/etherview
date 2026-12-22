-- Materialize the ordered identity page before reading bodies. Correlated scalar
-- lookups keep publication joins from driving an unbounded candidate sort.
-- name: AddressLogsAll :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint)
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogsTopic0 :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint) AND l.topic0=sqlc.arg(topic)::bytea
  AND (sqlc.narg(topic0)::bytea IS NULL OR l.topic0=sqlc.narg(topic0)::bytea)
  AND (sqlc.narg(topic1)::bytea IS NULL OR l.topic1=sqlc.narg(topic1)::bytea)
  AND (sqlc.narg(topic2)::bytea IS NULL OR l.topic2=sqlc.narg(topic2)::bytea)
  AND (sqlc.narg(topic3)::bytea IS NULL OR l.topic3=sqlc.narg(topic3)::bytea)
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogsTopic1 :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint) AND l.topic1=sqlc.arg(topic)::bytea
  AND (sqlc.narg(topic0)::bytea IS NULL OR l.topic0=sqlc.narg(topic0)::bytea)
  AND (sqlc.narg(topic1)::bytea IS NULL OR l.topic1=sqlc.narg(topic1)::bytea)
  AND (sqlc.narg(topic2)::bytea IS NULL OR l.topic2=sqlc.narg(topic2)::bytea)
  AND (sqlc.narg(topic3)::bytea IS NULL OR l.topic3=sqlc.narg(topic3)::bytea)
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogsTopic2 :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint) AND l.topic2=sqlc.arg(topic)::bytea
  AND (sqlc.narg(topic0)::bytea IS NULL OR l.topic0=sqlc.narg(topic0)::bytea)
  AND (sqlc.narg(topic1)::bytea IS NULL OR l.topic1=sqlc.narg(topic1)::bytea)
  AND (sqlc.narg(topic2)::bytea IS NULL OR l.topic2=sqlc.narg(topic2)::bytea)
  AND (sqlc.narg(topic3)::bytea IS NULL OR l.topic3=sqlc.narg(topic3)::bytea)
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogsTopic3 :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint) AND l.topic3=sqlc.arg(topic)::bytea
  AND (sqlc.narg(topic0)::bytea IS NULL OR l.topic0=sqlc.narg(topic0)::bytea)
  AND (sqlc.narg(topic1)::bytea IS NULL OR l.topic1=sqlc.narg(topic1)::bytea)
  AND (sqlc.narg(topic2)::bytea IS NULL OR l.topic2=sqlc.narg(topic2)::bytea)
  AND (sqlc.narg(topic3)::bytea IS NULL OR l.topic3=sqlc.narg(topic3)::bytea)
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogsSignature :many
WITH selected AS MATERIALIZED (
 SELECT l.chain_id,l.block_number,l.block_hash,l.tx_index,l.log_index
 FROM address_event_logs l
 WHERE l.chain_id=sqlc.arg(chain_id)::numeric AND l.address=sqlc.arg(address)::bytea
  AND l.block_number<=sqlc.arg(snapshot_number)::numeric AND l.block_number>=sqlc.arg(from_block)::numeric
  AND (l.block_number,l.tx_index,l.log_index)<(sqlc.arg(before_number)::numeric,sqlc.arg(before_tx)::bigint,sqlc.arg(before_log)::bigint) AND l.signature_id = ANY (ARRAY(SELECT id FROM event_signatures WHERE (sqlc.arg(signature)::text='' OR (signature_digest=sha256(convert_to(sqlc.arg(signature)::text,'UTF8')) AND signature=sqlc.arg(signature)::text)) AND (sqlc.narg(event_id)::bytea IS NULL OR digest=sqlc.narg(event_id)::bytea))) AND (SELECT true FROM logs raw WHERE raw.chain_id=l.chain_id AND raw.block_number=l.block_number AND raw.block_hash=l.block_hash AND raw.log_index=l.log_index
 AND (sqlc.narg(topic0)::bytea IS NULL OR raw.topic0=sqlc.narg(topic0)::bytea)
 AND (sqlc.narg(topic1)::bytea IS NULL OR raw.topic1=sqlc.narg(topic1)::bytea)
 AND (sqlc.narg(topic2)::bytea IS NULL OR raw.topic2=sqlc.narg(topic2)::bytea)
 AND (sqlc.narg(topic3)::bytea IS NULL OR raw.topic3=sqlc.narg(topic3)::bytea)) AND (SELECT p.state FROM published_block_stage_results p WHERE p.chain_id=l.chain_id AND p.block_number=l.block_number AND p.block_hash=l.block_hash AND p.stage='abi' AND p.stage_version=5 LIMIT 1)='complete'
  AND l.block_hash=(SELECT c.block_hash FROM canonical_blocks c WHERE c.chain_id=l.chain_id AND c.number=l.block_number)
 ORDER BY l.block_number DESC,l.tx_index DESC,l.log_index DESC LIMIT sqlc.arg(page_limit)::integer
)
SELECT s.block_number::text AS block_number,s.block_hash,
 (SELECT l.tx_hash FROM logs l WHERE l.chain_id=s.chain_id AND l.block_number=s.block_number AND l.block_hash=s.block_hash AND l.log_index=s.log_index) AS tx_hash,
 s.tx_index,s.log_index,
 COALESCE((SELECT b.timestamp::text FROM blocks b WHERE b.chain_id=s.chain_id AND b.number=s.block_number AND b.hash=s.block_hash),'')::text AS block_timestamp
FROM selected s
ORDER BY s.block_number DESC,s.tx_index DESC,s.log_index DESC;

-- name: AddressLogEvents :many
SELECT d.signature_id,s.digest,s.definition,COALESCE(s.name,'')::text AS name,s.signature,lower(left(d.name,128))::text AS sort_name
FROM address_event_directory d JOIN event_signatures s ON s.id=d.signature_id
WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.address=sqlc.arg(address)::bytea
 AND (sqlc.narg(event_id)::bytea IS NULL OR s.digest=sqlc.narg(event_id)::bytea)
 AND lower(left(d.name,128)) LIKE sqlc.arg(name_prefix)::text ESCAPE '\'
 AND (lower(left(d.name,128)),d.signature_id)>(COALESCE((SELECT lower(left(name,128)) FROM event_signatures WHERE id=sqlc.arg(after_id)::bigint),''),sqlc.arg(after_id)::bigint)
 AND EXISTS (SELECT 1 FROM address_event_blocks b
 JOIN canonical_blocks c ON c.chain_id=b.chain_id AND c.number=b.block_number AND c.block_hash=b.block_hash
 JOIN published_block_stage_results p ON p.chain_id=b.chain_id AND p.block_number=b.block_number AND p.block_hash=b.block_hash AND p.stage='abi' AND p.stage_version=5 AND p.state='complete'
 WHERE b.chain_id=d.chain_id AND b.address=d.address AND b.signature_id=d.signature_id AND b.block_number<=sqlc.arg(snapshot_number)::numeric AND b.block_number>=sqlc.arg(from_block)::numeric)
ORDER BY lower(left(d.name,128)),d.signature_id LIMIT sqlc.arg(page_limit)::integer;

-- name: AddressLogEventDefinition :one
SELECT s.definition FROM event_signatures s
WHERE s.digest=sqlc.arg(event_id)::bytea
 AND EXISTS (SELECT 1 FROM address_event_blocks b
 JOIN canonical_blocks c ON c.chain_id=b.chain_id AND c.number=b.block_number AND c.block_hash=b.block_hash
 JOIN published_block_stage_results p ON p.chain_id=b.chain_id AND p.block_number=b.block_number AND p.block_hash=b.block_hash
  AND p.stage='abi' AND p.stage_version=5 AND p.state='complete'
 WHERE b.signature_id=s.id AND b.chain_id=sqlc.arg(chain_id)::numeric AND b.address=sqlc.arg(address)::bytea);
