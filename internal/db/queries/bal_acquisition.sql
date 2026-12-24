-- name: BALDemandSubmit :one
INSERT INTO bal_acquisitions AS b(chain_id,block_number,block_hash,generation)
SELECT sqlc.arg(chain_id)::numeric,sqlc.arg(block_number)::numeric,sqlc.arg(block_hash)::bytea,sqlc.arg(generation)::bigint
FROM durable_jobs owner
WHERE owner.id=sqlc.arg(job_id)::bigint AND owner.chain_id=sqlc.arg(chain_id)
  AND owner.kind='enrichment' AND owner.stage='native_balance' AND owner.stage_version=2
  AND owner.payload->>'block_hash'='0x'||encode(sqlc.arg(block_hash)::bytea,'hex')
  AND owner.payload->>'block_number'=sqlc.arg(block_number)::numeric::text
  AND owner.status='leased' AND owner.leased_generation=sqlc.arg(generation)
  AND owner.requested_generation=owner.leased_generation
  AND owner.lease_token=sqlc.arg(token)::text AND owner.lease_expires_at>clock_timestamp()
FOR SHARE OF owner
ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE SET
    code=CASE WHEN EXCLUDED.generation>b.generation THEN 'pending' ELSE b.code END,
    observations=CASE WHEN EXCLUDED.generation=b.generation THEN b.observations END,
    attempts=CASE WHEN EXCLUDED.generation>b.generation THEN 0 ELSE b.attempts END,
    endpoint=CASE WHEN EXCLUDED.generation>b.generation THEN '' ELSE b.endpoint END,
    claim_token=CASE WHEN EXCLUDED.generation=b.generation THEN b.claim_token END,
    lease_until=CASE WHEN EXCLUDED.generation>b.generation THEN clock_timestamp() ELSE b.lease_until END,
    generation=EXCLUDED.generation
WHERE b.generation<=EXCLUDED.generation
RETURNING code,observations;

-- name: BALDemandClaim :one
WITH recent AS (
  SELECT b.block_number,b.block_hash FROM bal_acquisitions b
  WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.code='pending' AND b.lease_until<=statement_timestamp()
    AND sqlc.arg(prefer_recent)::boolean
  ORDER BY b.block_number DESC LIMIT 1 FOR UPDATE SKIP LOCKED
), oldest AS (
  SELECT b.block_number,b.block_hash FROM bal_acquisitions b
  WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.code='pending' AND b.lease_until<=statement_timestamp()
    AND NOT sqlc.arg(prefer_recent)::boolean
  ORDER BY b.lease_until,b.block_number LIMIT 1 FOR UPDATE SKIP LOCKED
), candidate AS (
  SELECT * FROM recent UNION ALL SELECT * FROM oldest
)
-- Core refresh can recreate the same generation and attempt at this hash.
UPDATE bal_acquisitions b SET claim_token=gen_random_uuid(),attempts=b.attempts+1,lease_until=clock_timestamp()+sqlc.arg(lease_ms)::bigint*interval '1 millisecond'
FROM candidate c WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.block_number=c.block_number AND b.block_hash=c.block_hash
RETURNING b.block_number,b.block_hash,b.attempts,b.generation,b.claim_token;

-- name: BALDemandFinish :execrows
UPDATE bal_acquisitions SET claim_token=NULL,observations=sqlc.narg(observations),code=sqlc.arg(code),endpoint=sqlc.arg(endpoint),lease_until='-infinity'
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash)
  AND code='pending' AND claim_token=sqlc.arg(claim_token) AND attempts=sqlc.arg(attempts) AND generation=sqlc.arg(generation) AND lease_until>clock_timestamp();
