-- name: WatchLockOwner :one
SELECT id FROM users WHERE id=sqlc.arg('user_id')::uuid AND chain_id=sqlc.arg('chain_id')::numeric AND status='active' FOR UPDATE;

-- name: WatchTip :one
SELECT number,block_hash FROM watch_live_tips WHERE chain_id=sqlc.arg(chain_id)::numeric;

-- name: WatchActivate :exec
UPDATE address_watches w SET start_number=t.number,start_hash=t.block_hash
FROM watch_live_tips t WHERE t.chain_id=sqlc.arg(chain_id)::numeric AND w.chain_id=t.chain_id
AND w.id IN (SELECT id FROM address_watches WHERE chain_id=t.chain_id AND enabled AND start_number IS NULL
             LIMIT 256 FOR UPDATE SKIP LOCKED);

-- name: WatchCount :one
SELECT count(*) FROM address_watches WHERE user_id=sqlc.arg('user_id')::uuid;

-- name: WatchCreate :one
INSERT INTO address_watches(id,user_id,chain_id,address,label,kinds,direction,enabled,start_number,start_hash)
VALUES(sqlc.arg('id'),sqlc.arg('user_id'),sqlc.arg('chain_id'),sqlc.arg('address'),sqlc.arg('label'),sqlc.arg('kinds'),sqlc.arg('direction'),sqlc.arg('enabled'),sqlc.arg('start_number'),sqlc.arg('start_hash')) RETURNING *;

-- name: WatchList :many
SELECT * FROM address_watches WHERE user_id=sqlc.arg('user_id')::uuid AND chain_id=sqlc.arg('chain_id')::numeric ORDER BY created_at,id LIMIT 5;

-- name: WatchUpdate :one
UPDATE address_watches SET label=sqlc.arg('label'), kinds=sqlc.arg('kinds'), direction=sqlc.arg('direction'), enabled=sqlc.arg('enabled'),
effective_version=effective_version+CASE WHEN sqlc.arg(reset_start)::boolean THEN 1 ELSE 0 END,
start_number=CASE WHEN sqlc.arg(reset_start) THEN sqlc.narg(start_number)::numeric ELSE start_number END,
start_hash=CASE WHEN sqlc.arg(reset_start) THEN sqlc.narg(start_hash)::bytea ELSE start_hash END
WHERE id=sqlc.arg('id')::uuid AND user_id=sqlc.arg('user_id')::uuid RETURNING *;

-- name: WatchDelete :execrows
DELETE FROM address_watches WHERE id=sqlc.arg('id')::uuid AND user_id=sqlc.arg('user_id')::uuid;

-- name: ExportLock :exec
SELECT pg_advisory_xact_lock(hashtext('etherview:address-export-admission'));

-- name: ExportAdmit :execrows
INSERT INTO address_export_admissions(token,user_id)
SELECT sqlc.arg('token')::uuid,sqlc.arg('user_id')::uuid
WHERE (SELECT count(*) FROM address_export_admissions WHERE user_id=sqlc.arg('user_id') AND started_at>clock_timestamp()-interval '1 minute')<5
AND NOT EXISTS(SELECT 1 FROM address_export_admissions WHERE user_id=sqlc.arg('user_id') AND NOT released AND expires_at>clock_timestamp())
AND (SELECT count(*) FROM address_export_admissions WHERE NOT released AND expires_at>clock_timestamp())<4;

-- name: ExportRelease :exec
UPDATE address_export_admissions SET released=TRUE WHERE token=sqlc.arg('token')::uuid;

-- name: ExportCleanup :exec
DELETE FROM address_export_admissions WHERE token IN (SELECT token FROM address_export_admissions WHERE started_at<now()-interval '1 minute' AND (released OR expires_at<now()) LIMIT 1000 FOR UPDATE SKIP LOCKED);

-- Browsing serializes revisions separately per chain and stage, including
-- withdrawals. Any changed height in this window advances that stage's
-- maximum. Never combine the two maxima or include an unrelated later tip.
-- name: ExportCoverage :one
WITH bounds AS MATERIALIZED (
 SELECT f.chain_id,f.number,f.block_hash,f.timestamp,
   CASE WHEN f.range_start=0 THEN 0 ELSE oldest.timestamp END AS available_from
 FROM export_finality f
 JOIN canonical_blocks low ON low.chain_id=f.chain_id AND low.number=f.range_start
 JOIN blocks oldest ON oldest.chain_id=low.chain_id AND oldest.number=low.number AND oldest.hash=low.block_hash
 JOIN users u ON u.chain_id=f.chain_id AND u.id=sqlc.arg(user_id)::uuid AND u.status='active'
 JOIN user_sessions s ON s.user_id=u.id AND s.id=sqlc.arg(session_id)::uuid
 JOIN address_export_admissions a ON a.user_id=u.id AND a.token=sqlc.arg(admission)::uuid
 WHERE f.chain_id=sqlc.arg(chain_id)::numeric AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
 AND NOT a.released AND a.expires_at>clock_timestamp()
 AND (sqlc.narg(pinned_hash)::bytea IS NULL OR EXISTS(
    SELECT FROM canonical_blocks orig WHERE orig.chain_id=f.chain_id AND orig.block_hash=sqlc.narg(pinned_hash)
      AND orig.number<=f.number))
)
SELECT f.number::text AS finalized_number,f.block_hash,f.timestamp::bigint AS finalized_at,
       f.available_from::bigint AS available_from, inputs.first_number,inputs.last_number,
       inputs.missing_number,inputs.missing_time,inputs.core_revision,inputs.token_revision
FROM bounds f CROSS JOIN LATERAL (
 SELECT min(c.number)::numeric AS first_number,max(c.number)::numeric AS last_number,
   COALESCE(min(c.number) FILTER (WHERE core.revision IS NULL OR (sqlc.arg(tokens)::boolean AND p.revision IS NULL))::text,'')::text AS missing_number,
   COALESCE(min(b.timestamp) FILTER (WHERE core.revision IS NULL OR (sqlc.arg(tokens) AND p.revision IS NULL)),0)::bigint AS missing_time,
   COALESCE(max(core.revision),0)::bigint AS core_revision,
   COALESCE(max(p.revision),0)::bigint AS token_revision
 FROM blocks b
 JOIN canonical_blocks c ON c.chain_id=b.chain_id AND c.number=b.number AND c.block_hash=b.hash
 LEFT JOIN browsing_blocks core ON core.chain_id=c.chain_id AND core.block_number=c.number
    AND core.stage='core' AND core.stage_version=1 AND core.complete
 LEFT JOIN browsing_blocks p ON sqlc.arg(tokens) AND p.chain_id=c.chain_id
    AND p.block_number=c.number AND p.stage='token' AND p.stage_version=2 AND p.complete
 WHERE b.chain_id=f.chain_id AND b.timestamp>=sqlc.arg(from_timestamp)::numeric
   AND b.timestamp<sqlc.arg(to_timestamp)::numeric AND c.number<=f.number
   AND sqlc.arg(from_timestamp)>=f.available_from AND sqlc.arg(to_timestamp)<=f.timestamp+1
) inputs;

-- name: ExportActivity :many
SELECT source.block_number,source.tx_index,source.source_key::text AS source_key,source.activity
FROM watch_activity_sources AS source
WHERE source.chain_id=sqlc.arg(chain_id)::numeric
AND source.block_number BETWEEN sqlc.arg(first_number)::numeric AND sqlc.arg(last_number)::numeric
AND (source.block_number,source.tx_index,source.source_key)>
    (sqlc.arg(after_number)::numeric,sqlc.arg(after_index)::bigint,sqlc.arg(after_key)::text)
AND ((sqlc.arg('kind')::text='all' AND source.source_kind IN ('transaction','erc20','erc721','erc1155')) OR source.source_kind=sqlc.arg('kind') OR (sqlc.arg('kind')='nft' AND source.source_kind IN ('erc721','erc1155')))
AND ((sqlc.arg('direction')::text IN ('in','both') AND source.to_address=sqlc.arg('address')::text)
 OR (sqlc.arg('direction') IN ('out','both') AND source.from_address=sqlc.arg('address')))
ORDER BY source.block_number,source.tx_index,source.source_key LIMIT sqlc.arg(page_size)::int;
