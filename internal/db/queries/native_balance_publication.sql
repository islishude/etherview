-- name: NativeBalanceConsume :exec
WITH inputs AS (
 SELECT id FROM state_input_groups
 WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
  AND block_hash=sqlc.arg(block_hash) AND consumer='native_balance@2/' || sqlc.arg(generation)::bigint::text
), cleared AS (
 DELETE FROM stage_state_inputs WHERE group_id IN (SELECT id FROM inputs)
), released AS (
 DELETE FROM state_input_groups WHERE id IN (SELECT id FROM inputs)
)
DELETE FROM bal_acquisitions b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
 AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
 AND b.generation=sqlc.arg(generation)::bigint;


-- name: NativeBalanceLockPublication :one
SELECT c.block_hash FROM canonical_blocks c
WHERE c.chain_id=sqlc.arg(chain_id)::numeric AND c.number=sqlc.arg(block_number)::numeric
  AND c.block_hash=sqlc.arg(block_hash)
  AND NOT EXISTS (SELECT 1 FROM transactional_outbox a WHERE a.chain_id=c.chain_id
    AND a.topic='core.block.canonical' AND a.message_key='0x'||encode(c.block_hash,'hex') AND a.published_at IS NULL)
FOR UPDATE OF c;

-- name: NativeBalanceEffective :one
SELECT job_generation,(details->>'source')::text AS source,(details->>'addresses')::int AS addresses
FROM effective_native_balances
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash);

-- name: NativeBalancePrior :many
SELECT address,balance::text AS balance,rpc_exact,COALESCE(indexed_generation=sqlc.arg(generation)::bigint,false)::boolean AS member
FROM native_balance_observations
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash)
AND (indexed_generation=sqlc.arg(generation) OR address=ANY(sqlc.arg(addresses)::bytea[]))
ORDER BY address FOR UPDATE;

-- name: NativeBalanceWriteMembers :execrows
INSERT INTO native_balance_observations AS o(chain_id,block_number,block_hash,address,balance,indexed_generation,rpc_exact,canonical,acquisition_endpoint)
SELECT sqlc.arg(chain_id)::numeric,sqlc.arg(block_number)::numeric,sqlc.arg(block_hash),
       decode(item.address,'hex'),item.balance::numeric,sqlc.arg(generation)::bigint,item.exact,true,
       CASE WHEN item.exact THEN sqlc.arg(endpoint)::text END
FROM jsonb_to_recordset(sqlc.arg(members)::jsonb) AS item(address text,balance text,exact boolean)
ORDER BY item.address
ON CONFLICT (chain_id,block_number,block_hash,address) DO UPDATE SET
    indexed_generation=EXCLUDED.indexed_generation,canonical=true,rpc_exact=o.rpc_exact OR EXCLUDED.rpc_exact,
    acquisition_endpoint=CASE WHEN o.rpc_exact THEN o.acquisition_endpoint ELSE EXCLUDED.acquisition_endpoint END
WHERE o.balance=EXCLUDED.balance;

-- name: NativeBalanceInstall :execrows
WITH repaired AS (
 DELETE FROM native_balance_conflicts
 WHERE job_id=sqlc.arg(job_id) AND repair_generation=sqlc.arg(generation)
)
INSERT INTO native_balance_publications(chain_id,block_number,block_hash,job_id,published_generation,
 source,address_count,state_diff_job_id,state_diff_generation)
SELECT chain_id,block_number,block_hash,job_id,job_generation,details->>'source',(details->>'addresses')::int,
 (details->>'state_diff_job_id')::bigint,(details->>'state_diff_generation')::bigint
FROM durable_stage_publications l
WHERE l.job_id=sqlc.arg(job_id) AND l.job_generation=sqlc.arg(generation)
 AND stage='native_balance' AND stage_version=2 AND state='complete' AND details->>'outcome'='indexed'
ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE SET
 job_id=EXCLUDED.job_id, published_generation=EXCLUDED.published_generation,
 source=EXCLUDED.source,address_count=EXCLUDED.address_count,state_diff_job_id=EXCLUDED.state_diff_job_id,
 state_diff_generation=EXCLUDED.state_diff_generation,published_at=clock_timestamp();

-- name: NativeBalanceQuarantine :exec
WITH withdrawn AS (
 DELETE FROM native_balance_publications
 WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
 AND block_hash=sqlc.arg(block_hash) RETURNING published_generation
)
INSERT INTO native_balance_conflicts(chain_id,block_number,block_hash,job_id,job_generation,previous_generation,reason,disputed_addresses)
VALUES(sqlc.arg(chain_id),sqlc.arg(block_number),sqlc.arg(block_hash),sqlc.arg(job_id),sqlc.arg(generation),
 (SELECT published_generation FROM withdrawn),sqlc.arg(reason),sqlc.arg(disputed_addresses)::bytea[])
-- A repair can reveal an additional contradictory exact value. Keep the
-- original conflict identity and require the next repair to prove every dispute.
ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE
SET disputed_addresses=ARRAY(
 SELECT DISTINCT disputed.address
 FROM unnest(native_balance_conflicts.disputed_addresses || EXCLUDED.disputed_addresses) AS disputed(address)
 ORDER BY disputed.address
), repair_generation=NULL;

-- name: NativeBalanceConflict :one
SELECT COALESCE(repair_generation,0)::bigint AS repair_generation,disputed_addresses
FROM native_balance_conflicts
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash);

-- name: NativeBalanceAuthorizeRepair :exec
UPDATE native_balance_conflicts x SET repair_generation=j.requested_generation
FROM durable_jobs j WHERE x.job_id=j.id AND j.id=sqlc.arg(job_id);

-- name: NativeBalanceInvalidateDiff :execrows
DELETE FROM native_balance_publications
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
AND block_hash=sqlc.arg(block_hash) AND state_diff_job_id=sqlc.arg(job_id)
AND state_diff_generation<sqlc.arg(next_generation);

-- name: NativeBalanceWakeWaiters :exec
UPDATE durable_jobs j SET available_at=clock_timestamp()
WHERE j.chain_id=sqlc.arg(chain_id)::numeric AND j.kind='enrichment' AND j.stage='native_balance' AND j.stage_version=2
 AND j.payload->>'block_hash'='0x'||encode(sqlc.arg(block_hash)::bytea,'hex') AND j.status='queued';

-- name: NativeBalanceReadyReplaySource :one
SELECT l.job_id::text AS job_id, l.job_generation
FROM current_block_stage_results d
JOIN durable_stage_publications l ON l.job_id=d.durable_job_id AND l.job_generation=d.job_generation
 AND l.chain_id=d.chain_id AND l.block_number=d.block_number AND l.block_hash=d.block_hash
 AND l.stage=d.stage AND l.stage_version=d.stage_version AND l.state=d.state AND l.details=d.details
WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.block_hash=sqlc.arg(block_hash)
 AND d.block_number=sqlc.arg(block_number)::numeric AND d.stage='state_diff' AND d.stage_version=3
 AND d.state='complete' AND d.details->>'outcome'='complete'
 AND EXISTS (
 SELECT 1 FROM durable_jobs j WHERE j.chain_id=sqlc.arg(chain_id)::numeric
 AND j.kind='enrichment' AND j.stage='native_balance' AND j.stage_version=2
 AND j.payload->>'block_hash'='0x'||encode(sqlc.arg(block_hash)::bytea,'hex') AND j.status='failed'
 AND j.last_error IN ('native_balance_state_diff_unavailable','native_balance_state_diff_failed')
 AND NOT EXISTS (SELECT 1 FROM native_balance_publications p WHERE p.chain_id=j.chain_id
  AND p.block_number=sqlc.arg(block_number)::numeric AND p.block_hash=sqlc.arg(block_hash))
 AND NOT EXISTS (SELECT 1 FROM native_balance_conflicts x WHERE x.job_id=j.id)
);

-- name: NativeBalanceDiffStillPublished :one
SELECT EXISTS (
 SELECT 1 FROM current_block_stage_results d
 JOIN durable_stage_publications l ON l.job_id=d.durable_job_id AND l.job_generation=d.job_generation
  AND l.chain_id=d.chain_id AND l.block_number=d.block_number AND l.block_hash=d.block_hash
  AND l.stage=d.stage AND l.stage_version=d.stage_version AND l.state=d.state AND l.details=d.details
 WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.block_number=sqlc.arg(block_number)::numeric
 AND d.block_hash=sqlc.arg(block_hash) AND d.durable_job_id=sqlc.arg(job_id)::bigint
 AND d.job_generation=sqlc.arg(generation)::bigint AND d.stage='state_diff' AND d.stage_version=3
 AND d.state='complete' AND d.details->>'outcome'='complete'
);

-- name: NativeBalanceConfirmedConflict :one
SELECT EXISTS(SELECT 1 FROM durable_stage_publications WHERE job_id=$1 AND job_generation=$2
  AND state='failed' AND last_error='balance_integrity_conflict');

-- name: NativeBalanceMissing :one
-- The caller already owns the publication and exact canonical block locks.
SELECT (NOT EXISTS (
    SELECT 1 FROM effective_native_balances b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
      AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
) AND NOT EXISTS (
    SELECT 1 FROM native_balance_conflicts b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
      AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
))::boolean AS missing;
