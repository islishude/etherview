-- name: NativeBalanceInsertObservation :execrows
INSERT INTO native_balance_observations(chain_id,block_number,block_hash,address,balance,rpc_exact,acquisition_endpoint)
VALUES(sqlc.arg(chain_id)::numeric,sqlc.arg(block_number)::numeric,sqlc.arg(block_hash),sqlc.arg(address),sqlc.arg(balance)::numeric,sqlc.arg(rpc_exact),sqlc.narg(acquisition_endpoint))
ON CONFLICT (chain_id,block_number,block_hash,address) DO UPDATE
SET rpc_exact=native_balance_observations.rpc_exact OR EXCLUDED.rpc_exact,
    acquisition_endpoint=CASE WHEN native_balance_observations.rpc_exact THEN native_balance_observations.acquisition_endpoint ELSE EXCLUDED.acquisition_endpoint END
WHERE native_balance_observations.balance=EXCLUDED.balance
  AND native_balance_observations.block_number=EXCLUDED.block_number;

-- name: NativeBalanceLockCanonical :one
SELECT block_hash FROM canonical_blocks
WHERE chain_id=sqlc.arg(chain_id)::numeric AND number=sqlc.arg(block_number)::numeric
  AND block_hash=sqlc.arg(block_hash) FOR UPDATE;

-- name: NativeBalanceRead :many
WITH requested AS (SELECT DISTINCT unnest(sqlc.arg(addresses)::bytea[]) AS address), observation AS (
SELECT requested.address, coverage.covered,
       COALESCE(latest.block_number, CASE WHEN genesis.chain_id IS NOT NULL THEN 0 END) AS block_number,
       COALESCE(latest.balance, allocation.balance, 0) AS balance
FROM requested
JOIN canonical_blocks target ON target.chain_id=sqlc.arg(chain_id)::numeric
    AND target.number=sqlc.arg(block_number)::numeric AND target.block_hash=sqlc.arg(block_hash)
LEFT JOIN browsing_coverage coverage ON coverage.chain_id=target.chain_id
    AND coverage.stage='native_balance' AND coverage.stage_version=2 AND coverage.configuration_digest=''
LEFT JOIN LATERAL (
    SELECT o.balance, o.block_number
    FROM native_balance_observations o
    JOIN canonical_blocks c ON c.chain_id=o.chain_id AND c.number=o.block_number AND c.block_hash=o.block_hash
    WHERE o.chain_id=sqlc.arg(chain_id)::numeric AND o.address=requested.address
      AND o.block_number<=sqlc.arg(block_number)::numeric
      AND ((o.rpc_exact AND NOT EXISTS (
              SELECT 1 FROM native_balance_conflicts conflict
              WHERE conflict.chain_id=o.chain_id AND conflict.block_number=o.block_number
                AND conflict.block_hash=o.block_hash AND o.address=ANY(conflict.disputed_addresses)))
           OR (o.indexed_generation IS NOT NULL AND EXISTS (
              SELECT 1 FROM published_block_stage_results p
              WHERE p.chain_id=o.chain_id AND p.block_number=o.block_number AND p.block_hash=o.block_hash
                AND p.stage='native_balance' AND p.stage_version=2 AND p.state='complete'
                AND p.job_generation=o.indexed_generation AND p.details->>'outcome'='indexed')))
    ORDER BY o.block_number DESC LIMIT 1
) latest ON TRUE
LEFT JOIN native_balance_genesis genesis ON latest.block_number IS NULL AND genesis.chain_id=target.chain_id
    AND (genesis.disputed_addresses IS NULL OR NOT requested.address=ANY(genesis.disputed_addresses))
LEFT JOIN genesis_account_observations allocation ON allocation.chain_id=genesis.chain_id
    AND allocation.block_hash=genesis.block_hash AND allocation.address=requested.address
)
SELECT observation.address::bytea AS address,
       COALESCE(observation.block_number::text, '')::text AS baseline,
       CASE WHEN observation.block_number=sqlc.arg(block_number)::numeric
              OR (observation.block_number IS NOT NULL AND observation.covered @>
                  numrange(observation.block_number+1,sqlc.arg(block_number)::numeric+1,'[)'))
            THEN observation.balance::text ELSE '' END::text AS balance,
       EXISTS (SELECT 1 FROM native_balance_conflicts conflict
               WHERE conflict.chain_id=sqlc.arg(chain_id)::numeric
                 AND conflict.block_number=sqlc.arg(block_number)::numeric
                 AND conflict.block_hash=sqlc.arg(block_hash)
                 AND observation.address=ANY(conflict.disputed_addresses)) AS disputed
FROM observation;

-- name: NativeBalanceCanonicalMarker :one
SELECT c.number::text AS height,c.block_hash FROM chain_finality f
JOIN canonical_blocks c ON c.chain_id=f.chain_id
 AND c.number=CASE sqlc.arg(marker)::text WHEN 'safe' THEN f.safe_number WHEN 'finalized' THEN f.finalized_number END
 AND c.block_hash=CASE sqlc.arg(marker) WHEN 'safe' THEN f.safe_hash WHEN 'finalized' THEN f.finalized_hash END
WHERE f.chain_id=sqlc.arg(chain_id)::numeric
 AND NOT EXISTS(SELECT FROM chain_writers w WHERE w.chain_id=f.chain_id AND w.halt_code IS NOT NULL);

-- name: NativeBalanceCanonicalHash :one
SELECT number::text AS block_number FROM canonical_blocks
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_hash=sqlc.arg(block_hash);

-- name: NativeBalanceCanonicalNumber :one
SELECT block_hash FROM canonical_blocks
WHERE chain_id=sqlc.arg(chain_id)::numeric AND number=sqlc.arg(block_number)::numeric;

-- name: NativeBalanceMiss :one
-- Inspect only unresolved proofs. The first missing height is an indexed
-- lookup even for a range spanning millions of blocks.
WITH gap AS (
    SELECT lower(nummultirange(numrange(sqlc.arg(start_number)::numeric,
             sqlc.arg(block_number)::numeric+1, '[)')) - COALESCE((
        SELECT covered FROM browsing_coverage WHERE chain_id=sqlc.arg(chain_id)::numeric
        AND stage='native_balance' AND stage_version=2 AND configuration_digest=''
    ),'{}'::nummultirange)) AS number
)
SELECT EXISTS (
    SELECT 1 FROM native_balance_conflicts conflict
    JOIN canonical_blocks c ON c.chain_id=conflict.chain_id AND c.number=conflict.block_number
         AND c.block_hash=conflict.block_hash
    WHERE conflict.chain_id=sqlc.arg(chain_id)::numeric
      AND conflict.block_number BETWEEN sqlc.arg(start_number)::numeric AND sqlc.arg(block_number)::numeric
      AND (conflict.block_number<>0 OR sqlc.arg(address)::bytea=ANY(conflict.disputed_addresses))
) AS disputed,
CASE WHEN sqlc.arg(start_number)::numeric=0 THEN EXISTS (
    SELECT 1 FROM genesis_state_imports WHERE chain_id=sqlc.arg(chain_id)::numeric AND state='pending'
) ELSE EXISTS (
    SELECT 1 FROM canonical_blocks c JOIN gap ON gap.number=c.number
    WHERE c.chain_id=sqlc.arg(chain_id)::numeric
      AND EXISTS (SELECT 1 FROM durable_jobs j
           WHERE j.chain_id=c.chain_id AND j.kind='enrichment' AND j.status IN ('queued','leased')
             AND j.stage='native_balance' AND j.stage_version=2
             AND j.payload->>'block_hash'='0x'||encode(c.block_hash,'hex')
             AND j.payload->>'block_number'=c.number::text)
) END::boolean AS pending;

-- name: NativeBalanceCoverage :one
SELECT genesis_complete::boolean AS genesis_complete, indexed_through::text AS indexed_through,
       highest_indexed_block::text AS highest_indexed_block, coverage_complete::boolean AS coverage_complete,
       first_gap::text AS first_gap, gap_ranges::text AS gap_ranges
FROM native_balance_coverage WHERE chain_id=sqlc.arg(chain_id)::numeric;

-- name: NativeBalanceLateConflict :execrows
-- An RPC read may have started before the index publisher took ownership.
-- Withdraw under the same canonical lock, preserving the original ledger.
WITH withdrawn AS (
 DELETE FROM native_balance_publications
 WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
 AND block_hash=sqlc.arg(block_hash)::bytea RETURNING job_id,published_generation
)
INSERT INTO native_balance_conflicts AS x
 (chain_id,block_number,block_hash,job_id,job_generation,previous_generation,reason,disputed_addresses,late_exact)
SELECT o.chain_id,o.block_number,o.block_hash,p.job_id,p.published_generation,p.published_generation,
 'rpc_exact',ARRAY[o.address],CASE WHEN o.rpc_exact THEN '{}'::jsonb ELSE
 jsonb_build_object(encode(o.address,'hex'),jsonb_build_object('balance',sqlc.arg(amount)::text,
 'endpoint',sqlc.narg(endpoint)::text)) END
FROM native_balance_observations o LEFT JOIN withdrawn p ON true
WHERE o.chain_id=sqlc.arg(chain_id) AND o.block_number=sqlc.arg(block_number)
 AND o.block_hash=sqlc.arg(block_hash) AND o.address=sqlc.arg(address)
ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE SET
 disputed_addresses=x.disputed_addresses || EXCLUDED.disputed_addresses,
 late_exact=EXCLUDED.late_exact || x.late_exact,repair_generation=NULL
WHERE NOT (sqlc.arg(address)::bytea=ANY(x.disputed_addresses));

-- name: NativeBalanceRestoreLateProof :exec
UPDATE native_balance_observations o SET rpc_exact=true,
 acquisition_endpoint=x.late_exact->encode(o.address,'hex')->>'endpoint'
FROM native_balance_conflicts x WHERE x.job_id=sqlc.arg(job_id)::bigint
 AND x.repair_generation=sqlc.arg(generation)::bigint
 AND o.chain_id=x.chain_id AND o.block_number=x.block_number AND o.block_hash=x.block_hash
 AND o.balance::text=x.late_exact->encode(o.address,'hex')->>'balance' AND NOT o.rpc_exact;
