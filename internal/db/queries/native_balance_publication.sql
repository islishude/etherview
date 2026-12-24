-- name: NativeBalanceConsume :exec
WITH released AS (
 DELETE FROM state_input_groups WHERE chain_id=sqlc.arg(chain_id)::numeric
 AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash)
 AND consumer='native_balance@2/' || sqlc.arg(generation)::bigint::text
)
DELETE FROM bal_acquisitions b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
 AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
 AND b.generation=sqlc.arg(generation)::bigint;


-- name: NativeBalanceLockPublication :one
SELECT 1::bigint AS locked FROM canonical_blocks c
WHERE c.chain_id=sqlc.arg(chain_id)::numeric AND c.number=sqlc.arg(block_number)::numeric
  AND c.block_hash=sqlc.arg(block_hash)
  AND (sqlc.narg(expected_attachment)::bigint IS NULL OR
       (c.attachment=sqlc.narg(expected_attachment) AND c.bundle_revision=sqlc.narg(expected_revision)::bigint))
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
INSERT INTO native_balance_observations AS o(chain_id,block_number,block_hash,address,balance,indexed_generation,rpc_exact,acquisition_endpoint)
SELECT sqlc.arg(chain_id)::numeric,sqlc.arg(block_number)::numeric,sqlc.arg(block_hash),
       decode(item.address,'hex'),item.balance::numeric,
       CASE WHEN item.member THEN sqlc.narg(generation)::bigint END,item.exact,
       CASE WHEN item.exact THEN sqlc.arg(endpoint)::text END
FROM jsonb_to_recordset(sqlc.arg(members)::jsonb) AS item(address text,balance text,exact boolean,member boolean)
ORDER BY item.address
ON CONFLICT (chain_id,block_number,block_hash,address) DO UPDATE SET
    -- An exact-only write on failure cannot change a serving membership.
    indexed_generation=CASE WHEN sqlc.narg(generation)::bigint IS NULL THEN o.indexed_generation ELSE EXCLUDED.indexed_generation END,
    rpc_exact=o.rpc_exact OR EXCLUDED.rpc_exact,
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
INSERT INTO native_balance_conflicts(chain_id,block_number,block_hash,job_id,job_generation,previous_generation,reason,disputed_addresses,late_exact)
VALUES(sqlc.arg(chain_id),sqlc.arg(block_number),sqlc.arg(block_hash),sqlc.arg(job_id),sqlc.arg(generation),
 (SELECT published_generation FROM withdrawn),sqlc.arg(reason),sqlc.arg(disputed_addresses)::bytea[],sqlc.arg(late_exact)::jsonb)
-- A repair can reveal an additional contradictory exact value. Keep the
-- original conflict identity and require the next repair to prove every dispute.
ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE
SET disputed_addresses=ARRAY(
 SELECT DISTINCT disputed.address
 FROM unnest(native_balance_conflicts.disputed_addresses || EXCLUDED.disputed_addresses) AS disputed(address)
 ORDER BY disputed.address
), late_exact=EXCLUDED.late_exact || native_balance_conflicts.late_exact, repair_generation=NULL;

-- name: NativeBalanceConflict :one
SELECT COALESCE(repair_generation,0)::bigint AS repair_generation,
       COALESCE(previous_generation,0)::bigint AS previous_generation,
       disputed_addresses,late_exact
FROM native_balance_conflicts
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash);

-- name: NativeBalanceAuthorizeRepair :exec
UPDATE native_balance_conflicts x SET job_id=j.id,repair_generation=j.requested_generation
FROM durable_jobs j WHERE j.id=sqlc.arg(job_id) AND x.chain_id=j.chain_id
AND x.block_number=(j.payload->>'block_number')::numeric
AND x.block_hash=decode(substr(j.payload->>'block_hash',3),'hex');

-- name: NativeBalanceInvalidateDiff :execrows
DELETE FROM native_balance_publications
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
AND block_hash=sqlc.arg(block_hash) AND state_diff_job_id=sqlc.arg(job_id)
AND state_diff_generation<sqlc.arg(next_generation);

-- name: NativeBalanceWakeWaiters :exec
UPDATE durable_jobs j SET available_at=clock_timestamp()
WHERE j.id=sqlc.arg(job_id) AND j.status='queued';

-- name: NativeBalanceReadyReplaySource :one
SELECT d.durable_job_id::text AS job_id, d.job_generation::bigint AS job_generation
FROM effective_balance_state_diffs d
WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.block_hash=sqlc.arg(block_hash)
 AND d.block_number=sqlc.arg(block_number)::numeric
 AND EXISTS (
 SELECT 1 FROM durable_jobs j WHERE j.id=sqlc.arg(balance_job_id)::bigint AND j.status='failed'
 AND (j.last_error IN ('native_balance_state_diff_unavailable','native_balance_state_diff_failed')
      OR j.result->'details'->>'state_diff_generation' <> d.job_generation::text)
 AND NOT EXISTS (SELECT 1 FROM native_balance_publications p WHERE p.chain_id=j.chain_id
  AND p.block_number=sqlc.arg(block_number)::numeric AND p.block_hash=sqlc.arg(block_hash))
 AND NOT EXISTS (SELECT 1 FROM native_balance_conflicts x WHERE x.chain_id=d.chain_id
  AND x.block_number=d.block_number AND x.block_hash=d.block_hash)
);

-- name: NativeBalanceDiffStillPublished :one
SELECT EXISTS (
 SELECT 1 FROM effective_balance_state_diffs d
 WHERE d.chain_id=sqlc.arg(chain_id)::numeric AND d.block_number=sqlc.arg(block_number)::numeric
 AND d.block_hash=sqlc.arg(block_hash) AND d.durable_job_id=sqlc.arg(job_id)::bigint
 AND d.job_generation=sqlc.arg(generation)::bigint
);

-- name: NativeBalanceConfirmedTerminal :one
SELECT EXISTS(SELECT 1 FROM durable_stage_publications WHERE job_id=$1 AND job_generation=$2
  AND state=sqlc.arg(state)::text AND COALESCE(last_error,'')=sqlc.arg(reason)::text);

-- name: NativeBalanceExplicitRepair :one
SELECT EXISTS(SELECT 1 FROM durable_job_replay_requests
 WHERE job_id=$1 AND requested_generation=sqlc.arg(requested_generation)::bigint AND source_kind='native-balance-repair');

-- name: NativeBalanceRetire :execrows
WITH retired AS (
 DELETE FROM native_balance_observations o
 WHERE o.chain_id=sqlc.arg(chain_id)::numeric AND o.block_number=sqlc.arg(block_number)::numeric
 AND o.block_hash=sqlc.arg(block_hash) AND NOT o.rpc_exact
 AND o.address=ANY(sqlc.arg(addresses)::bytea[])
 AND NOT EXISTS (SELECT 1 FROM effective_native_balances p WHERE p.chain_id=o.chain_id
      AND p.block_number=o.block_number AND p.block_hash=o.block_hash)
 RETURNING address,balance,indexed_generation
)
INSERT INTO native_balance_retirements(job_id,repair_generation,address,balance,retired_generation)
SELECT sqlc.arg(job_id),sqlc.arg(generation),address,balance,indexed_generation FROM retired;

-- name: NativeBalanceMissing :one
-- The caller already owns the publication and exact canonical block locks.
SELECT (NOT EXISTS (
    SELECT 1 FROM effective_native_balances b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
      AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
) AND NOT EXISTS (
    SELECT 1 FROM native_balance_conflicts b WHERE b.chain_id=sqlc.arg(chain_id)::numeric
      AND b.block_number=sqlc.arg(block_number)::numeric AND b.block_hash=sqlc.arg(block_hash)
))::boolean AS missing;
