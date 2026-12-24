-- name: HolderLockRules :exec
SELECT pg_advisory_xact_lock(hashtext('etherview:holder-rules'),hashtext(sqlc.arg(chain_id)::numeric::text));

-- name: HolderCleanupFailed :execrows
WITH oldest AS MATERIALIZED (
 SELECT w.id FROM reclaimable_holder_work w
 WHERE w.chain_id=sqlc.arg(chain_id)::numeric
   AND EXISTS(SELECT FROM erc20_holder_balances b WHERE b.release_id=w.id)
 ORDER BY w.updated_at,w.id LIMIT 1
), batch AS MATERIALIZED (
 SELECT b.release_id,b.holder_address FROM erc20_holder_balances b
 WHERE b.release_id=(SELECT id FROM oldest)
 ORDER BY b.holder_address LIMIT 512 FOR UPDATE OF b SKIP LOCKED
)
DELETE FROM erc20_holder_balances b USING batch a
WHERE (b.release_id,b.holder_address)=(a.release_id,a.holder_address);

-- name: HolderRetireRules :exec
-- A changed review or allocation set creates a new identity, even if the
-- asset address and bytecode are unchanged.
WITH retired AS (
 UPDATE erc20_holder_rules r SET active=false
 WHERE r.chain_id=sqlc.arg(chain_id)::numeric AND r.active AND NOT EXISTS(
    SELECT 1 FROM jsonb_to_recordset(sqlc.arg(rules)::jsonb) AS x(token text,code text,review text,initial jsonb)
    WHERE r.token_address=decode(x.token,'hex') AND r.code_hash=decode(x.code,'hex') AND r.review=x.review
      AND r.initial_holders=ARRAY(SELECT decode(a,'hex') FROM jsonb_array_elements_text(x.initial) a)
 ) RETURNING r.id
)
UPDATE erc20_holder_snapshots s SET state='withdrawn',claim_token=NULL,updated_at=clock_timestamp()
FROM retired WHERE s.rule_id=retired.id AND s.state IN ('scan','balances','published');

-- name: HolderRegisterRules :exec
INSERT INTO erc20_holder_rules(chain_id,token_address,code_hash,review,initial_holders)
SELECT sqlc.arg(chain_id)::numeric,decode(x.token,'hex'),decode(x.code,'hex'),x.review,
 ARRAY(SELECT decode(a,'hex') FROM jsonb_array_elements_text(x.initial) a)
FROM jsonb_to_recordset(sqlc.arg(rules)::jsonb) AS x(token text,code text,review text,initial jsonb)
ON CONFLICT(chain_id,token_address) WHERE active DO NOTHING;

-- The audited maintenance request is the replay key. A range identifies
-- affected discovery inputs. Each active rule refreshes at the next eligible
-- finalized target, even if the input range contains many blocks.
-- name: HolderRequestRefresh :one
WITH request AS MATERIALIZED (
 SELECT m.id,m.chain_id,m.holder_refresh_at
 FROM repair_requests m
 WHERE m.id=sqlc.arg(request_id)::bigint AND m.chain_id=sqlc.arg(chain_id)::numeric
   AND m.operation='reindex' AND m.stage='holder' AND m.status='running'
   AND m.allow_finalized AND (m.holder_refresh_at IS NOT NULL OR EXISTS(
     SELECT FROM chain_finality f JOIN core_coverage_ranges h ON h.chain_id=f.chain_id
     WHERE f.chain_id=m.chain_id AND f.finalized_number>=m.to_block
       AND h.range_start=0 AND h.range_end>=f.finalized_number))
 FOR UPDATE OF m
), scheduled AS (
 UPDATE erc20_holder_rules r SET refresh_request_id=q.id
 FROM request q WHERE r.chain_id=q.chain_id AND r.active AND q.holder_refresh_at IS NULL
 RETURNING r.id
), recorded AS (
 UPDATE repair_requests m SET holder_refresh_at=clock_timestamp()
 FROM request q WHERE m.id=q.id AND EXISTS(SELECT FROM scheduled)
 RETURNING m.id
)
SELECT count(*)>0 AS accepted FROM (
 SELECT id FROM request WHERE holder_refresh_at IS NOT NULL
 UNION ALL SELECT id FROM recorded
) accepted_requests;

-- name: HolderDueRule :one
-- Coalesce updates at finality. Take the latest eligible target only when
-- its predecessor has finished. Failed work cannot spin on a missing archive.
-- Events expedite a release after the coalescing interval. A quiet token
-- still gets a full periodic audit. A Transfer is never proof of a balance.
SELECT r.id,COALESCE(prev.id,0)::bigint AS previous_id FROM erc20_holder_rules r
JOIN chain_finality f ON f.chain_id=r.chain_id
JOIN core_coverage_ranges h ON h.chain_id=r.chain_id AND h.range_start=0 AND h.range_end>=f.finalized_number
LEFT JOIN LATERAL (
 SELECT s.id,s.state,s.block_number,s.updated_at,s.last_error FROM erc20_holder_snapshots s
 WHERE s.rule_id=r.id ORDER BY s.id DESC LIMIT 1
) prev ON true
WHERE r.chain_id=sqlc.arg(chain_id)::numeric AND r.active
 AND CASE
   WHEN prev.state IS NULL OR prev.state='withdrawn' OR prev.last_error='holder_endpoint_changed' THEN true
   WHEN prev.state IN ('scan','balances') THEN false
   WHEN r.refresh_request_id IS NOT NULL THEN true
   WHEN prev.updated_at>statement_timestamp()-interval '5 minutes' THEN false
   WHEN prev.last_error IN ('holder_state_unavailable','holder_supply_conflict') THEN true
   WHEN f.finalized_number<=prev.block_number THEN false
   WHEN prev.state='failed' OR prev.updated_at<=statement_timestamp()-interval '1 day' THEN true
   ELSE EXISTS (
      SELECT FROM logs l JOIN canonical_blocks c
        ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
      WHERE l.chain_id=r.chain_id AND l.address=r.token_address AND l.topic0=sqlc.arg(transfer)::bytea
        AND l.block_number>prev.block_number AND l.block_number<=f.finalized_number
   )
 END
ORDER BY prev.updated_at NULLS FIRST,r.id LIMIT 1;

-- name: HolderStart :execrows
-- The chain admission fence only compares the selected rule and predecessor.
-- The log lookup and candidate iteration run outside that fence.
WITH task AS (
 SELECT r.id,r.chain_id,r.refresh_request_id FROM erc20_holder_rules r
 WHERE r.id=sqlc.arg(rule_id)::bigint AND r.active
   AND COALESCE((SELECT max(p.id) FROM erc20_holder_snapshots p WHERE p.rule_id=r.id),0)=sqlc.arg(previous_id)::bigint
 FOR UPDATE
), inserted AS (
 INSERT INTO erc20_holder_snapshots(rule_id,refresh_request_id,chain_id,block_number,block_hash,attachment,bundle_revision,
                                   base_release_id,scan_number,endpoint,total_supply)
 SELECT t.id,t.refresh_request_id,c.chain_id,c.number,c.block_hash,c.attachment,c.bundle_revision,
        p.id,COALESCE(p.block_number+1,0),
        CASE WHEN reuse.allowed THEN p.endpoint END,CASE WHEN reuse.allowed THEN p.total_supply END
 FROM task t JOIN chain_finality f ON f.chain_id=t.chain_id
 JOIN canonical_blocks c ON c.chain_id=t.chain_id AND c.number=f.finalized_number AND c.block_hash=f.finalized_hash
 JOIN core_coverage_ranges h ON h.chain_id=t.chain_id AND h.range_start=0 AND h.range_end>=c.number
 LEFT JOIN erc20_holder_snapshots p ON p.id=sqlc.arg(previous_id) AND p.rule_id=t.id
   AND t.refresh_request_id IS NULL AND p.block_number<=c.number
   AND (p.state='published' OR (p.state='failed' AND p.last_error IN ('holder_state_unavailable','holder_endpoint_changed','holder_supply_conflict')))
 CROSS JOIN LATERAL (SELECT p.last_error='holder_state_unavailable' AND p.block_hash=c.block_hash AND p.attachment=c.attachment
   AND p.bundle_revision=c.bundle_revision AND p.reused_count=0 AND p.total_supply IS NOT NULL AS allowed) reuse
 ON CONFLICT DO NOTHING RETURNING rule_id,refresh_request_id
)
UPDATE erc20_holder_rules r SET refresh_request_id=NULL FROM inserted i
WHERE r.id=i.rule_id AND i.refresh_request_id IS NOT NULL;

-- name: HolderClaim :one
WITH next AS (
 SELECT s.id FROM erc20_holder_snapshots s
 WHERE s.chain_id=sqlc.arg(chain_id)::numeric AND s.state IN ('scan','balances') AND s.due_at<=statement_timestamp()
 ORDER BY s.due_at,s.id LIMIT 1 FOR UPDATE SKIP LOCKED
)
UPDATE erc20_holder_snapshots s SET claim_token=gen_random_uuid(),
 due_at=clock_timestamp()+sqlc.arg(lease_ms)::bigint*interval '1 millisecond'
FROM next n,erc20_holder_rules r
WHERE s.id=n.id AND s.rule_id=r.id AND r.active
RETURNING s.id,s.chain_id,s.block_number,s.block_hash,s.claim_token,s.due_at,s.state,s.endpoint,COALESCE(s.total_supply::text,'')::text AS total_supply,r.token_address,r.code_hash;

-- name: HolderScan :execrows
-- Use the raw address/topic index in execution order. Registration, not
-- token metadata confidence, certifies the discovery rule.
WITH task AS MATERIALIZED (
 SELECT s.*,r.token_address,r.initial_holders FROM erc20_holder_snapshots s
 JOIN erc20_holder_rules r ON r.id=s.rule_id AND r.active
 WHERE s.id=sqlc.arg(release_id)::bigint AND s.claim_token=sqlc.arg(claim_token)::uuid
   AND s.state='scan' AND s.due_at>clock_timestamp() FOR UPDATE OF s
), prior AS MATERIALIZED (
 SELECT b.holder_address,CASE WHEN t.endpoint IS NOT NULL THEN b.balance END AS balance
 FROM task t CROSS JOIN LATERAL (
    SELECT holder_address,balance FROM erc20_holder_balances
    WHERE release_id=t.base_release_id AND holder_address>t.copy_after ORDER BY holder_address LIMIT 512
 ) b WHERE t.scan_log<0 AND t.base_release_id IS NOT NULL
 UNION ALL
 -- Registration sorts the bounded allocation. Use the same durable
 -- checkpoint for both sources and finish the seed before scanning logs.
 SELECT a.holder_address,NULL::numeric FROM task t CROSS JOIN LATERAL (
    SELECT holder_address FROM unnest(t.initial_holders) a(holder_address)
    WHERE holder_address>t.copy_after ORDER BY holder_address LIMIT 512
 ) a WHERE t.scan_log<0 AND t.base_release_id IS NULL
), events AS (
 SELECT e.* FROM task t CROSS JOIN LATERAL (
   SELECT l.block_number,l.tx_index,l.log_index,l.topic1,l.topic2,
     (l.topic1 IS NULL OR l.topic2 IS NULL OR l.topic3 IS NOT NULL OR
      substr(l.topic1,1,12)<>decode(repeat('00',12),'hex') OR substr(l.topic2,1,12)<>decode(repeat('00',12),'hex')
      OR COALESCE(l.raw->>'data','') !~ '^0x[0-9a-fA-F]{64}$') AS malformed
   FROM logs l JOIN canonical_blocks c ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
   WHERE l.chain_id=t.chain_id AND l.address=t.token_address AND l.topic0=sqlc.arg(transfer)::bytea
    AND (SELECT count(*) FROM prior)<512 AND l.block_number<=t.block_number AND l.block_number>=t.scan_number
    AND (l.block_number,l.tx_index,l.log_index)>(t.scan_number,t.scan_tx,t.scan_log)
   ORDER BY l.block_number,l.tx_index,l.log_index LIMIT 512
 ) e
), candidates AS (
 SELECT substr(topic1,13) AS address FROM events
 UNION SELECT substr(topic2,13) FROM events
 UNION SELECT holder_address FROM prior
), seeded AS (
 INSERT INTO erc20_holder_balances(release_id,holder_address,balance)
 SELECT t.id,c.address,p.balance FROM task t CROSS JOIN candidates c LEFT JOIN prior p ON p.holder_address=c.address
 WHERE c.address<>decode(repeat('00',20),'hex') AND NOT EXISTS(SELECT FROM events WHERE malformed)
 ON CONFLICT DO NOTHING RETURNING balance
), batch AS (
 SELECT count(*) n,COALESCE(bool_or(malformed),false) invalid FROM events
), last_position AS (
 SELECT * FROM events ORDER BY block_number DESC,tx_index DESC,log_index DESC LIMIT 1
)
UPDATE erc20_holder_snapshots s SET
 copy_after=COALESCE((SELECT holder_address FROM prior ORDER BY holder_address DESC LIMIT 1),s.copy_after),
 reused_count=s.reused_count+(SELECT count(balance) FROM seeded),
 holder_count=s.holder_count+(SELECT count(*) FROM seeded WHERE balance>0),
 balance_sum=s.balance_sum+COALESCE((SELECT sum(balance) FROM seeded),0),
 scan_number=COALESCE(p.block_number,s.scan_number),scan_tx=COALESCE(p.tx_index,s.scan_tx),scan_log=COALESCE(p.log_index,s.scan_log),
 state=CASE WHEN b.invalid THEN 'failed' WHEN b.n<512 AND (SELECT count(*) FROM prior)<512 THEN 'balances' ELSE 'scan' END,
 last_error=CASE WHEN b.invalid THEN 'holder_event_invalid' END,
 claim_token=NULL,due_at=clock_timestamp(),updated_at=clock_timestamp()
FROM task t CROSS JOIN batch b LEFT JOIN last_position p ON true WHERE s.id=t.id AND s.due_at>clock_timestamp();

-- Keep exactly one pinned endpoint for a release. A stale worker cannot
-- create inputs after a withdrawal, takeover or successful publication.
-- name: HolderStateInputGroup :one
INSERT INTO state_input_groups(chain_id,block_number,block_hash,consumer,endpoint)
SELECT s.chain_id,s.block_number,s.block_hash,'holder/'||s.id::text,COALESCE(s.endpoint,'')
FROM erc20_holder_snapshots s WHERE s.id=sqlc.arg(release_id)::bigint
 AND s.claim_token=sqlc.arg(claim_token)::uuid AND s.state='balances' AND s.due_at>clock_timestamp()
FOR UPDATE OF s
ON CONFLICT(chain_id,block_hash,consumer) DO UPDATE SET consumer=EXCLUDED.consumer
RETURNING id;

-- name: HolderPageInputs :many
-- Missing requests submitted in this statement appear pending in its
-- snapshot. Sync processes them after commit, outside our page transaction.
WITH wanted AS MATERIALIZED (
 SELECT v.request,v.ord FROM unnest(sqlc.arg(requests)::bytea[]) WITH ORDINALITY AS v(request,ord)
), submitted AS (
 INSERT INTO stage_state_inputs(group_id,request)
 SELECT sqlc.arg(group_id)::bigint,w.request FROM wanted w WHERE NOT EXISTS (
   SELECT 1 FROM stage_state_inputs i WHERE i.group_id=sqlc.arg(group_id)
    AND i.request_hash=sha256(w.request))
 ORDER BY w.ord
 ON CONFLICT DO NOTHING
)
SELECT COALESCE(i.outcome,'')::text AS outcome,
 (CASE WHEN w.ord=1 THEN i.result ELSE substr(i.result,1,33) END)::bytea AS result
FROM wanted w LEFT JOIN stage_state_inputs i ON i.group_id=sqlc.arg(group_id)
 AND i.request_hash=sha256(w.request) AND i.request=w.request
ORDER BY w.ord;

-- name: HolderForgetPage :exec
-- Keep the runtime code and supply until the release is terminal. Their
-- retained results prevent the collector from unpinning between pages.
DELETE FROM stage_state_inputs WHERE group_id=sqlc.arg(group_id)::bigint
 AND request=ANY(sqlc.arg(requests)::bytea[]);

-- name: HolderPendingBalances :many
SELECT holder_address FROM erc20_holder_balances
WHERE release_id=$1 AND balance IS NULL ORDER BY holder_address LIMIT 200;

-- name: HolderReleaseClaim :execrows
UPDATE erc20_holder_snapshots SET claim_token=NULL,
 state=CASE WHEN sqlc.arg(failure)::text='' THEN state ELSE 'failed' END,
 last_error=NULLIF(sqlc.arg(failure),''),
 due_at=clock_timestamp()+sqlc.arg(delay_ms)::bigint*interval '1 millisecond',updated_at=clock_timestamp()
WHERE id=sqlc.arg(release_id)::bigint AND claim_token=sqlc.arg(claim_token)::uuid AND due_at>clock_timestamp();

-- name: HolderWritePage :execrows
WITH task AS (
 SELECT s.id FROM erc20_holder_snapshots s WHERE s.id=sqlc.arg(release_id)::bigint AND s.state='balances'
   AND s.claim_token=sqlc.arg(claim_token)::uuid AND s.due_at>clock_timestamp() FOR UPDATE
), recorded AS (
 UPDATE erc20_holder_balances b SET balance=x.amount
 FROM task t, (SELECT unnest(sqlc.arg(addresses)::bytea[]) AS address,
                      unnest(sqlc.arg(amounts)::numeric[]) AS amount) x
 WHERE b.release_id=t.id AND b.holder_address=x.address AND b.balance IS NULL
 RETURNING b.balance
)
UPDATE erc20_holder_snapshots s SET holder_count=s.holder_count+(SELECT count(*) FROM recorded WHERE balance>0),
 balance_sum=s.balance_sum+COALESCE((SELECT sum(balance) FROM recorded),0),
 total_supply=sqlc.arg(total_supply)::numeric,endpoint=sqlc.arg(endpoint)::text,updated_at=clock_timestamp()
FROM task t WHERE s.id=t.id AND s.due_at>clock_timestamp()
 AND (s.endpoint IS NULL OR s.endpoint=sqlc.arg(endpoint))
 AND (s.total_supply IS NULL OR s.total_supply=sqlc.arg(total_supply))
 AND cardinality(sqlc.arg(addresses))=cardinality(sqlc.arg(amounts))
 AND (SELECT count(*) FROM recorded)=cardinality(sqlc.arg(addresses));

-- name: HolderPublish :one
-- Run after recording a page in the same transaction so the pending index
-- includes that page. A repair withdraws an in-progress target as well.
UPDATE erc20_holder_snapshots s SET claim_token=NULL,due_at=clock_timestamp(),updated_at=clock_timestamp(),
 state=CASE WHEN EXISTS(SELECT 1 FROM erc20_holder_balances b WHERE b.release_id=s.id AND b.balance IS NULL)
             THEN 'balances' WHEN s.balance_sum=s.total_supply THEN 'published' ELSE 'failed' END,
 last_error=CASE WHEN s.balance_sum<>s.total_supply AND NOT EXISTS(
    SELECT 1 FROM erc20_holder_balances b WHERE b.release_id=s.id AND b.balance IS NULL
 ) THEN 'holder_supply_mismatch' END
FROM erc20_holder_rules r,canonical_blocks c,chain_finality f,core_coverage_ranges h
WHERE s.id=sqlc.arg(release_id)::bigint AND s.state='balances' AND r.id=s.rule_id AND r.active
  AND s.claim_token=sqlc.arg(claim_token)::uuid AND s.due_at>clock_timestamp()
  AND c.chain_id=s.chain_id AND c.number=s.block_number AND c.block_hash=s.block_hash
  AND c.attachment=s.attachment AND c.bundle_revision=s.bundle_revision
  AND f.chain_id=s.chain_id AND f.finalized_number>=s.block_number
  AND h.chain_id=s.chain_id AND h.range_start=0 AND h.range_end>=s.block_number
  AND NOT EXISTS(SELECT FROM erc20_holder_snapshots newer WHERE newer.rule_id=s.rule_id
    AND newer.state='published' AND newer.block_number>s.block_number)
RETURNING s.state;

-- name: CatalogReviewedToken :one
SELECT r.code_hash,s.block_number::text AS number,s.block_hash,
       s.total_supply::text AS supply,s.updated_at
FROM erc20_holder_rules r JOIN erc20_holder_snapshots s ON r.id=s.rule_id
WHERE r.chain_id=$1 AND r.token_address=$2 AND r.active AND s.state='published'
  AND s.block_number <= $3
ORDER BY s.block_number DESC,s.id DESC LIMIT 1;

-- name: CatalogHolderReadSnapshot :one
SELECT s.block_number::text AS number,s.block_hash,s.id AS release_id,
 s.holder_count::text AS holder_count,COALESCE(s.total_supply::text,'')::text AS total_supply,s.balance_sum::text AS balance_sum
FROM erc20_holder_rules r JOIN LATERAL (
 SELECT p.* FROM erc20_holder_snapshots p WHERE p.rule_id=r.id AND p.state='published'
 ORDER BY p.block_number DESC,p.id DESC LIMIT 1
) s ON true
WHERE r.chain_id=$1 AND r.token_address=$2 AND r.active;

-- name: CatalogHolderRelease :one
SELECT s.block_number::text AS number,s.block_hash,s.id AS release_id,
 s.holder_count::text AS holder_count,COALESCE(s.total_supply::text,'')::text AS total_supply,s.balance_sum::text AS balance_sum
FROM erc20_holder_snapshots s JOIN erc20_holder_rules r ON r.id=s.rule_id
WHERE r.chain_id=$1 AND r.token_address=$2 AND s.id=$3 AND r.active AND s.state='published';

-- name: CatalogHolderPage :many
SELECT b.holder_address,COALESCE(b.balance::text,'')::text AS balance FROM erc20_holder_balances b
WHERE b.release_id=sqlc.arg(release_id)::bigint AND b.balance>0 AND b.holder_address>sqlc.arg(after_address)::bytea
ORDER BY b.holder_address LIMIT sqlc.arg(row_limit)::bigint;
