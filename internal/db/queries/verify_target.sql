-- name: VerifyResolveTarget :one
WITH current_code AS (
    SELECT observation.code_hash, observation.block_hash,
           observation.block_number, observation.code,
           canonical.attachment, canonical.bundle_revision
    FROM contract_code_observations AS observation
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = observation.chain_id
     AND canonical.number = observation.block_number
     AND canonical.block_hash = observation.block_hash
    WHERE observation.chain_id = sqlc.arg('chain_id')::numeric
      AND observation.address = sqlc.arg('address')
    ORDER BY observation.block_number DESC
    LIMIT 1
)
SELECT current_code.code_hash, current_code.block_hash, current_code.code,
       COALESCE(creation.creation_bytecode,'')::text AS creation_bytecode,
       (creation.tx_index = -1)::boolean AS genesis_predeploy,
       current_code.attachment, current_code.bundle_revision,
       creation.block_hash::bytea AS creation_hash,
       creation.attachment::bigint AS creation_attachment,
       creation.bundle_revision::bigint AS creation_revision,
       creation.tx_index::bigint AS creation_index,
       creation.trace_path::text AS trace_path,
       COALESCE(publication.durable_job_id,0)::bigint AS trace_job,
       COALESCE(publication.job_generation,0)::bigint AS trace_generation
FROM current_code
CROSS JOIN LATERAL (
    -- Select the last actual creation before testing its publication.
    -- A withheld trace must not expose an older deployment or Genesis.
    SELECT candidate.*
    FROM (
        (SELECT inclusion.raw->>'input' AS creation_bytecode,
                receipt.block_number, receipt.block_hash, receipt.tx_index, receipt.tx_hash,
                ''::text AS trace_path, false AS needs_trace, canonical.attachment, canonical.bundle_revision
         FROM receipts AS receipt
         JOIN canonical_blocks AS canonical
           ON canonical.chain_id = receipt.chain_id
          AND canonical.number = receipt.block_number
          AND canonical.block_hash = receipt.block_hash
         JOIN transaction_inclusions AS inclusion
           ON inclusion.chain_id = receipt.chain_id
          AND inclusion.block_number = receipt.block_number
          AND inclusion.block_hash = receipt.block_hash
          AND inclusion.tx_index = receipt.tx_index
         WHERE receipt.chain_id = sqlc.arg('chain_id')::numeric
           AND lower(receipt.raw->>'contractAddress') = sqlc.arg('contract_address_hex')::text
           AND receipt.raw->>'status' = '0x1'
         ORDER BY receipt.block_number DESC, receipt.tx_index DESC LIMIT 1)
        UNION ALL
        (SELECT '0x' || encode(trace.input, 'hex') AS creation_bytecode,
                trace.block_number, trace.block_hash, trace.transaction_index, trace.transaction_hash,
                trace.trace_path, true AS needs_trace, canonical.attachment, canonical.bundle_revision
         FROM normalized_traces AS trace
         JOIN canonical_blocks AS canonical
           ON canonical.chain_id = trace.chain_id
          AND canonical.number = trace.block_number
          AND canonical.block_hash = trace.block_hash
         WHERE trace.chain_id = sqlc.arg('chain_id')::numeric
           AND trace.created_address = sqlc.arg('address')
           AND NOT trace.reverted
           AND trace.call_type IN ('CREATE','CREATE2')
         ORDER BY trace.block_number DESC, trace.transaction_index DESC,
                  string_to_array(trace.trace_path,'.')::bigint[] DESC LIMIT 1)
        UNION ALL
        SELECT NULL::text, 0::numeric, imported.block_hash, -1::bigint, NULL::bytea, ''::text, false,
               genesis_canonical.attachment, genesis_canonical.bundle_revision
        FROM genesis_state_imports AS imported
        JOIN canonical_blocks AS genesis_canonical
          ON genesis_canonical.chain_id = imported.chain_id
         AND genesis_canonical.number = 0
         AND genesis_canonical.block_hash = imported.block_hash
        JOIN genesis_account_observations AS account
          ON account.chain_id = imported.chain_id
         AND account.block_hash = imported.block_hash
         AND account.address = sqlc.arg('address')
        WHERE imported.chain_id = sqlc.arg('chain_id')::numeric
          AND imported.state = 'complete'
          AND octet_length(account.code) > 0
          AND account.code_hash = current_code.code_hash
          AND account.code = current_code.code
    ) AS candidate
    ORDER BY candidate.block_number DESC, candidate.tx_index DESC, candidate.needs_trace,
             string_to_array(candidate.trace_path,'.')::bigint[] DESC
    LIMIT 1
) AS creation
LEFT JOIN current_block_stage_results AS publication
  ON creation.needs_trace
 AND publication.chain_id = sqlc.arg('chain_id')::numeric
 AND publication.block_number = creation.block_number
 AND publication.block_hash = creation.block_hash
 AND publication.stage = 'trace' AND publication.stage_version = 4
 AND publication.state = 'complete'
WHERE creation.block_number <= current_code.block_number
  AND (NOT creation.needs_trace OR publication.durable_job_id IS NOT NULL)
  -- A hint may constrain the selected deployment, never select an older one.
  AND (sqlc.narg('creation_tx_hash')::bytea IS NULL OR EXISTS (
      SELECT FROM transaction_inclusions i
      WHERE i.chain_id = sqlc.arg('chain_id')::numeric
        AND i.block_number = creation.block_number AND i.block_hash = creation.block_hash
        AND i.tx_index = creation.tx_index AND i.tx_hash = creation.tx_hash
        AND i.tx_hash = sqlc.narg('creation_tx_hash')::bytea
  ));

-- name: VerifyTargetPosition :one
SELECT attachment, bundle_revision FROM canonical_blocks
WHERE chain_id=sqlc.arg('chain_id')::numeric AND block_hash=sqlc.arg('block_hash');

-- name: VerifyLockCreation :one
SELECT number::text AS block_number FROM canonical_blocks
WHERE chain_id=sqlc.arg('chain_id')::numeric AND block_hash=sqlc.arg('block_hash')
  AND attachment=sqlc.arg('attachment') AND bundle_revision=sqlc.arg('bundle_revision')
FOR SHARE;

-- name: VerifyLockCreationTrace :one
SELECT job.id
FROM durable_jobs job
JOIN current_block_stage_results publication
  ON publication.durable_job_id=job.id AND publication.job_generation=job.requested_generation
WHERE job.id=sqlc.arg('job_id') AND job.requested_generation=sqlc.arg('generation')
  AND publication.chain_id=sqlc.arg('chain_id')::numeric AND publication.block_hash=sqlc.arg('block_hash')
  AND publication.stage='trace' AND publication.stage_version=4 AND publication.state='complete'
FOR SHARE OF job;

-- name: VerifyRequestCreationTrace :exec
-- An authenticated submission may accelerate one exact canonical input.
-- Missing, ambiguous or superseded hints must not start a history scan.
WITH matches AS MATERIALIZED (
 SELECT i.chain_id,i.block_number,i.block_hash
 FROM transaction_inclusions i JOIN canonical_blocks c
   ON (c.chain_id,c.number,c.block_hash)=(i.chain_id,i.block_number,i.block_hash)
 WHERE i.chain_id= @chain_id AND i.tx_hash= @tx_hash
 LIMIT 2
)
INSERT INTO block_inputs(chain_id,block_number,block_hash,kind,version,generation)
SELECT m.chain_id,m.block_number,m.block_hash,'trace@4',1,1 FROM matches m
WHERE (SELECT count(*) FROM matches)=1
  AND EXISTS (SELECT FROM contract_code_observations o JOIN canonical_blocks c
    ON (c.chain_id,c.number,c.block_hash)=(o.chain_id,o.block_number,o.block_hash)
    WHERE o.chain_id=m.chain_id AND o.address= @address AND o.block_number>=m.block_number)
  AND NOT EXISTS (SELECT FROM current_block_stage_results p
    WHERE p.chain_id=m.chain_id AND p.block_hash=m.block_hash AND p.stage='trace'
      AND p.stage_version=4 AND p.state='complete')
ON CONFLICT DO NOTHING;
