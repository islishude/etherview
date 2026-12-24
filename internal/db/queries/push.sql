-- name: PushLockSubscriptions :exec
SELECT pg_advisory_xact_lock(hashtext('etherview:push-subscriptions'));

-- name: PushSession :one
SELECT s.expires_at FROM user_sessions s JOIN users u ON u.id=s.user_id
WHERE s.id=sqlc.arg(session_id)::uuid AND s.user_id=sqlc.arg(user_id)::uuid
AND u.chain_id=sqlc.arg(chain_id)::numeric AND u.status='active' AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp();

-- name: PushList :many
SELECT p.id,p.endpoint_hash,p.language,p.start_number,s.expires_at FROM push_subscriptions p JOIN user_sessions s ON s.id=p.session_id AND s.user_id=p.user_id
WHERE p.user_id=sqlc.arg(user_id)::uuid AND p.session_id=sqlc.arg(session_id)::uuid ORDER BY p.id LIMIT 10;

-- name: PushCount :one
SELECT count(*) FROM push_subscriptions p JOIN user_sessions s ON s.id=p.session_id AND s.user_id=p.user_id
WHERE p.user_id=sqlc.arg(user_id)::uuid AND p.endpoint<>sqlc.arg(endpoint)::text AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp();

-- name: PushReplace :exec
DELETE FROM push_subscriptions WHERE endpoint=sqlc.arg(endpoint)
AND (session_id,p256dh,auth) IS DISTINCT FROM (sqlc.arg(session_id)::uuid,sqlc.arg(p256dh)::text,sqlc.arg(auth)::text);

-- name: PushSave :one
INSERT INTO push_subscriptions(id,user_id,session_id,endpoint,endpoint_hash,p256dh,auth,language,start_number,start_hash)
VALUES(sqlc.arg(id),sqlc.arg(user_id),sqlc.arg(session_id),sqlc.arg(endpoint),sqlc.arg(endpoint_hash),sqlc.arg(p256dh),sqlc.arg(auth),sqlc.arg(language),sqlc.arg(start_number),sqlc.arg(start_hash))
ON CONFLICT(endpoint) DO UPDATE SET language=EXCLUDED.language
RETURNING id,endpoint_hash,language,start_number;

-- name: PushDelete :execrows
DELETE FROM push_subscriptions WHERE id=sqlc.arg(id)::uuid AND user_id=sqlc.arg(user_id)::uuid AND session_id=sqlc.arg(session_id)::uuid;

-- name: PushDeleteExpiredEndpoint :exec
DELETE FROM push_subscriptions WHERE id=sqlc.arg(id)::uuid AND session_id=sqlc.arg(session_id)::uuid AND p256dh=sqlc.arg(p256dh)::text AND auth=sqlc.arg(auth)::text;

-- name: PushActivate :exec
UPDATE push_subscriptions p SET start_number=t.number,start_hash=t.block_hash
FROM watch_live_tips t WHERE t.chain_id=sqlc.arg(chain_id)::numeric AND p.id IN (
 SELECT d.id FROM push_subscriptions d JOIN users u ON u.id=d.user_id
 WHERE u.chain_id=t.chain_id AND d.start_number IS NULL LIMIT 256 FOR UPDATE OF d SKIP LOCKED
);

-- The owner and chain locks serialize enrollment from either side. Lazy
-- initialization of next_number also covers a device awaiting a reliable tip.
-- name: PushEnroll :exec
INSERT INTO push_scans(watch_id,subscription_id,token,watch_version)
SELECT w.id,p.id,k.token,w.effective_version
FROM address_watches w JOIN push_subscriptions p ON p.user_id=w.user_id
CROSS JOIN (VALUES(false),(true)) k(token)
WHERE w.user_id=sqlc.arg(user_id)::uuid AND w.enabled
AND CASE WHEN k.token THEN w.kinds && ARRAY['erc20','erc721','erc1155'] ELSE 'transaction'=ANY(w.kinds) END
ON CONFLICT(watch_id,subscription_id,token) DO UPDATE SET
watch_version=EXCLUDED.watch_version,next_number=NULL,after_source='',revision=NULL,generation=NULL
WHERE push_scans.watch_version<>EXCLUDED.watch_version;

-- Share only the event lookup. Progress, enrollment and delivery identity
-- stay per device. A transaction scan can skip a proved empty suffix of
-- up to 63 additional finalized blocks. Token gaps always stop progress.
-- name: PushScan :one
WITH candidates AS MATERIALIZED (
 SELECT scan.watch_id,scan.subscription_id,scan.watch_version,scan.token,
        c.chain_id,c.number,c.block_hash,c.attachment,c.bundle_revision,f.number AS finalized,
        COALESCE(pub.job_generation,0) AS generation,
        CASE WHEN scan.revision=c.bundle_revision AND scan.generation=COALESCE(pub.job_generation,0)
             THEN scan.after_source ELSE '' END AS after_source,
        w.kinds,w.direction,'0x'||encode(w.address,'hex') AS address
 FROM push_scans scan
 JOIN address_watches w ON w.id=scan.watch_id AND w.effective_version=scan.watch_version
 JOIN push_subscriptions p ON p.id=scan.subscription_id AND p.user_id=w.user_id
 JOIN watch_finality f ON f.chain_id=w.chain_id
 JOIN canonical_blocks c ON c.chain_id=f.chain_id
   AND c.number=COALESCE(scan.next_number,GREATEST(w.start_number,p.start_number)+1)
   AND c.number BETWEEN f.range_start AND f.number
 LEFT JOIN current_block_stage_results pub ON scan.token AND pub.chain_id=c.chain_id
   AND pub.block_hash=c.block_hash AND pub.block_number=c.number
   AND pub.stage='token' AND pub.stage_version=2 AND pub.state='complete'
 WHERE w.chain_id=sqlc.arg(chain_id)::numeric AND scan.token=sqlc.arg(token)::boolean
   AND w.enabled AND w.start_number IS NOT NULL AND p.start_number IS NOT NULL
   AND (NOT scan.token OR pub.job_generation IS NOT NULL)
 ORDER BY scan.next_number NULLS FIRST,scan.watch_id,scan.subscription_id
 LIMIT 32 FOR UPDATE OF scan SKIP LOCKED
), filters AS (
 SELECT DISTINCT chain_id,number,block_hash,token,kinds,direction,address,after_source,finalized FROM candidates
), matches AS MATERIALIZED (
 SELECT a.*,ev.source_key,ev.source_kind
 FROM filters a LEFT JOIN LATERAL (
    SELECT src.source_key,src.source_kind
    FROM watch_activity_sources src
    WHERE src.chain_id=a.chain_id AND src.block_number=a.number AND src.block_hash=a.block_hash
      AND (src.source_kind<>'transaction')=a.token AND src.source_kind=ANY(a.kinds)
      AND src.source_key>a.after_source
      AND ((a.direction IN ('in','both') AND src.to_address=a.address)
        OR (a.direction IN ('out','both') AND src.from_address=a.address))
    ORDER BY src.source_key LIMIT 64
 ) ev ON true
), page AS MATERIALIZED (
 SELECT c.*,m.source_key,m.source_kind
 FROM candidates c JOIN matches m USING(chain_id,number,block_hash,token,kinds,direction,address,after_source,finalized)
), queued AS (
 INSERT INTO push_deliveries(chain_id,watch_id,watch_version,subscription_id,block_number,block_hash,
                             attachment,bundle_revision,source_key,source_kind,source_generation)
 SELECT chain_id,watch_id,watch_version,subscription_id,number,block_hash,attachment,bundle_revision,
        source_key,source_kind,generation FROM page WHERE source_key IS NOT NULL
 ON CONFLICT DO NOTHING
), progress AS (
 SELECT watch_id,subscription_id,token,chain_id,number,finalized,bundle_revision,generation,
        count(source_key)=64 AS more,max(source_key) AS last_key
 FROM page GROUP BY watch_id,subscription_id,token,chain_id,number,finalized,bundle_revision,generation
), jumps AS MATERIALIZED (
 SELECT a.chain_id,a.number,COALESCE((
    SELECT min(h.n) FROM generate_series(a.number+1,least(a.number+63,a.finalized)) h(n)
    LEFT JOIN canonical_blocks c ON c.chain_id=a.chain_id AND c.number=h.n
    LEFT JOIN blocks b ON b.chain_id=c.chain_id AND b.number=c.number AND b.hash=c.block_hash
    WHERE b.transaction_count IS DISTINCT FROM 0
 ),least(a.number+64,a.finalized+1)) AS next_number
 FROM (SELECT DISTINCT chain_id,number,finalized FROM progress
       WHERE NOT token AND NOT more AND number<finalized) a
), advanced AS (
 UPDATE push_scans s SET next_number=CASE WHEN a.more THEN a.number ELSE COALESCE(j.next_number,a.number+1) END,
   after_source=CASE WHEN a.more THEN a.last_key ELSE '' END,revision=a.bundle_revision,generation=a.generation
 FROM progress a LEFT JOIN jumps j USING(chain_id,number) WHERE s.watch_id=a.watch_id AND s.subscription_id=a.subscription_id AND s.token=a.token
 RETURNING s.watch_id
)
SELECT count(*) FROM advanced;

-- Claim exactly one attempt. An interrupted external call is permanently
-- unknown, including a crash between commit and the first network byte.
-- name: PushClaim :one
WITH candidate AS MATERIALIZED (
 SELECT d.* FROM push_deliveries d JOIN watch_finality f ON f.chain_id=d.chain_id
 WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.outcome='pending' AND d.block_number<=f.number
 ORDER BY d.id LIMIT 1 FOR UPDATE OF d SKIP LOCKED
), authorized AS MATERIALIZED (
 SELECT d.id,w.address,w.label,p.endpoint,p.p256dh,p.auth,p.language,p.session_id,src.activity
 FROM candidate d
 JOIN address_watches w ON w.id=d.watch_id AND w.chain_id=d.chain_id AND w.effective_version=d.watch_version
 JOIN push_subscriptions p ON p.id=d.subscription_id AND p.user_id=w.user_id
 JOIN user_sessions s ON s.id=p.session_id AND s.user_id=w.user_id
 JOIN users u ON u.id=s.user_id AND u.chain_id=d.chain_id
 JOIN watch_finality f ON f.chain_id=d.chain_id AND d.block_number BETWEEN f.range_start AND f.number
 JOIN canonical_blocks c ON c.chain_id=d.chain_id AND c.number=d.block_number AND c.block_hash=d.block_hash
    AND c.attachment=d.attachment AND c.bundle_revision=d.bundle_revision
 JOIN watch_activity_sources src ON src.chain_id=d.chain_id AND src.block_number=d.block_number
    AND src.block_hash=d.block_hash AND src.source_kind=d.source_kind AND src.source_key=d.source_key
    AND src.source_generation=d.source_generation
 WHERE w.enabled AND w.start_number<d.block_number AND p.start_number<d.block_number
    AND u.status='active' AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
    AND d.source_kind=ANY(w.kinds)
    AND ((w.direction IN ('in','both') AND src.to_address='0x'||encode(w.address,'hex'))
      OR (w.direction IN ('out','both') AND src.from_address='0x'||encode(w.address,'hex')))
 FOR SHARE OF w,p,s,u
)
UPDATE push_deliveries delivery
SET outcome=CASE WHEN a.id IS NULL THEN 'cancelled' ELSE 'unknown' END,updated_at=clock_timestamp()
FROM candidate d LEFT JOIN authorized a ON a.id=d.id
WHERE delivery.id=d.id
RETURNING delivery.id,delivery.outcome,delivery.subscription_id,delivery.block_hash,delivery.source_key,
          a.address,COALESCE(a.label,'')::text AS label,COALESCE(a.endpoint,'')::text AS endpoint,
          COALESCE(a.p256dh,'')::text AS p256dh,COALESCE(a.auth,'')::text AS auth,
          COALESCE(a.language,'')::text AS language,a.session_id,a.activity;

-- name: PushFinish :execrows
UPDATE push_deliveries SET outcome=sqlc.arg(outcome),updated_at=clock_timestamp()
WHERE id=sqlc.arg(id) AND outcome='unknown';

-- name: PushLeaderLock :one
SELECT pg_try_advisory_lock(hashtext('etherview:browser-push'),hashtext(sqlc.arg(chain_id)::text));

-- name: PushLeaderUnlock :one
SELECT pg_advisory_unlock(hashtext('etherview:browser-push'),hashtext(sqlc.arg(chain_id)::text));

-- name: PushCleanup :exec
DELETE FROM push_subscriptions WHERE id IN (
SELECT p.id FROM push_subscriptions p JOIN user_sessions s ON s.id=p.session_id AND s.user_id=p.user_id
WHERE s.revoked_at IS NOT NULL OR s.expires_at<=clock_timestamp() LIMIT 1000);
