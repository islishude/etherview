-- name: BlockInputRead :one
SELECT evidence,error_code,generation,attempts FROM block_inputs
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash)
AND kind=sqlc.arg(kind) AND version=1;

-- name: BlockInputSubmit :exec
-- Primary and supplementary prestate are a single acquisition. A new
-- State Diff generation can switch providers, even if the rejected
-- response looked successful to Sync. Fence late supplementary replies.
WITH retired AS (
 DELETE FROM block_inputs
 WHERE sqlc.arg(kind)::text='state_diff@3' AND kind='full_prestate@1' AND version=1
 AND chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
 AND block_hash=sqlc.arg(block_hash) AND generation<sqlc.arg(generation)::bigint
)
INSERT INTO block_inputs(chain_id,block_number,block_hash,kind,version,generation)
VALUES(sqlc.arg(chain_id)::numeric,sqlc.arg(block_number)::numeric,sqlc.arg(block_hash),sqlc.arg(kind),1,sqlc.arg(generation)::bigint)
ON CONFLICT(chain_id,block_number,block_hash,kind,version) DO UPDATE
SET generation=EXCLUDED.generation,claim_token=NULL,attempts=0,error_code='',evidence=NULL,lease_until=clock_timestamp()
WHERE (block_inputs.error_code<>'' OR block_inputs.kind IN ('blob','state_diff@3','full_prestate@1'))
 AND block_inputs.generation<EXCLUDED.generation;

-- name: BlockInputClaim :one
-- Pick at most one row per enabled kind before comparing them. A disabled
-- or backed-up collector must not make an idle sibling scan its queue.
WITH recent AS (
 SELECT c.* FROM unnest(sqlc.arg(kinds)::text[]) AS k(kind)
 CROSS JOIN LATERAL (
    SELECT b.block_number,b.block_hash,b.kind FROM block_inputs b
    WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.version=1 AND b.kind=k.kind
      AND b.evidence IS NULL AND b.error_code='' AND b.lease_until<=statement_timestamp()
    ORDER BY b.block_number DESC LIMIT 1 FOR UPDATE SKIP LOCKED
 ) c WHERE sqlc.arg(prefer_recent)::boolean ORDER BY c.block_number DESC LIMIT 1
), oldest AS (
 SELECT c.block_number,c.block_hash,c.kind FROM unnest(sqlc.arg(kinds)::text[]) AS k(kind)
 CROSS JOIN LATERAL (
    SELECT b.block_number,b.block_hash,b.kind,b.lease_until FROM block_inputs b
    WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.version=1 AND b.kind=k.kind
      AND b.evidence IS NULL AND b.error_code='' AND b.lease_until<=statement_timestamp()
    ORDER BY b.lease_until,b.block_number LIMIT 1 FOR UPDATE SKIP LOCKED
 ) c WHERE NOT sqlc.arg(prefer_recent)::boolean ORDER BY c.lease_until,c.block_number LIMIT 1
), next AS (
 SELECT * FROM recent UNION ALL SELECT * FROM oldest
)
UPDATE block_inputs b SET claim_token=gen_random_uuid(),attempts=attempts+1,lease_until=clock_timestamp()+sqlc.arg(lease_ms)::bigint*interval '1 millisecond'
FROM next n WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.version=1 AND b.block_number=n.block_number AND b.block_hash=n.block_hash AND b.kind=n.kind
RETURNING b.block_number,b.block_hash,b.kind,b.generation,b.attempts,b.claim_token;

-- name: BlockInputFinish :execrows
UPDATE block_inputs SET claim_token=NULL,evidence=sqlc.narg(evidence)::jsonb,error_code=sqlc.arg(error_code),lease_until='-infinity'
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric AND block_hash=sqlc.arg(block_hash)
AND kind=sqlc.arg(kind) AND version=1 AND generation=sqlc.arg(generation) AND attempts=sqlc.arg(attempts)
AND claim_token=sqlc.arg(claim_token) AND evidence IS NULL AND error_code='' AND lease_until>clock_timestamp();

-- name: BeaconNetworkConflict :one
SELECT EXISTS(SELECT 1 FROM consensus_overviews WHERE chain_id=sqlc.arg(chain_id)::numeric AND last_error='beacon_network_mismatch');

-- name: BlockInputTransactionHashes :many
SELECT tx_hash FROM transaction_inclusions WHERE chain_id=$1 AND block_number=$2 AND block_hash=$3 ORDER BY tx_index;

-- name: BlockInputTraceEndpoint :one
SELECT (evidence->>'endpoint')::text AS endpoint FROM block_inputs
WHERE chain_id=$1 AND block_number=$2 AND block_hash=$3 AND generation=$4 AND kind='state_diff@3' AND version=1 AND error_code='' AND evidence IS NOT NULL;

-- A processor may discover that a slot has moved, or an acquired blob has
-- disappeared from the archive. Preserve the lease counter and retry budget.
-- name: BlockInputRejectEvidence :execrows
UPDATE block_inputs SET evidence=NULL,
    error_code=sqlc.arg(code)::text,
    lease_until=clock_timestamp()+interval '1 second'
WHERE chain_id=$1 AND block_number=$2 AND block_hash=$3 AND kind=$4 AND version=1
  AND generation=$5 AND attempts=sqlc.arg(attempts) AND error_code='' AND evidence=sqlc.arg(previous)::jsonb;
