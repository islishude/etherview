-- name: HasCompleteCoreHistory :one
SELECT EXISTS (
    SELECT 1
    FROM core_index_configuration AS configuration
    JOIN core_coverage_ranges AS coverage ON coverage.chain_id = configuration.chain_id
    WHERE configuration.chain_id = sqlc.arg('chain_id')::numeric
      AND configuration.configured_start = 0
      AND coverage.range_start = 0
      AND coverage.range_end = (
          SELECT max(canonical.number)
          FROM canonical_blocks AS canonical
          WHERE canonical.chain_id = configuration.chain_id
      )
) AS complete;

-- name: CanonicalTransactionReceipt :one
SELECT receipt.raw, receipt.tx_hash, receipt.block_hash,
       receipt.block_number::text AS block_number, receipt.tx_index
FROM receipts AS receipt
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = receipt.chain_id
 AND canonical.number = receipt.block_number
 AND canonical.block_hash = receipt.block_hash
WHERE receipt.chain_id = sqlc.arg('chain_id')::numeric
  AND receipt.tx_hash = sqlc.arg('tx_hash')
LIMIT 1;

-- name: PublishedRevertOutput :one
SELECT t.output
FROM canonical_normalized_traces t
JOIN published_block_stage_results p
  ON p.chain_id=t.chain_id AND p.block_number=t.block_number AND p.block_hash=t.block_hash
 AND p.stage='trace' AND p.stage_version=4 AND p.state='complete'
WHERE t.chain_id=sqlc.arg(chain_id)::numeric AND t.block_number=sqlc.arg(block_number)::numeric
  AND t.block_hash=sqlc.arg(block_hash) AND t.transaction_hash=sqlc.arg(transaction_hash)
  AND t.transaction_index=sqlc.arg(transaction_index)
  AND t.trace_path='' AND t.depth=0 AND t.direct_reverted AND t.reverted
  AND octet_length(t.output) BETWEEN 4 AND 4096;

-- name: DeveloperTransactions :many
WITH candidates AS NOT MATERIALIZED (
    SELECT i.chain_id, i.block_number, i.block_hash, i.tx_index
    FROM transaction_inclusions i
    JOIN canonical_blocks c ON c.chain_id=i.chain_id AND c.number=i.block_number AND c.block_hash=i.block_hash
    WHERE i.chain_id=sqlc.arg(chain_id)::numeric
      AND i.block_number BETWEEN sqlc.arg(first_block)::numeric AND sqlc.arg(last_block)::numeric
      AND CASE WHEN sqlc.arg(either)::boolean THEN
            lower(i.raw->>'from') = sqlc.narg(sender)::text OR lower(i.raw->>'to') = sqlc.narg(recipient)::text
          ELSE (sqlc.narg(sender)::text IS NULL OR lower(i.raw->>'from') = sqlc.narg(sender)::text)
           AND (sqlc.narg(recipient)::text IS NULL OR lower(i.raw->>'to') = sqlc.narg(recipient)::text) END
), page AS MATERIALIZED (
    (SELECT * FROM candidates
     WHERE NOT sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, tx_index) >= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint))
     ORDER BY block_number ASC, tx_index ASC
     LIMIT sqlc.arg(page_size)::integer)
    UNION ALL
    (SELECT * FROM candidates
     WHERE sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, tx_index) <= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint))
     ORDER BY block_number DESC, tx_index DESC
     LIMIT sqlc.arg(page_size)::integer)
)
SELECT i.raw, r.raw AS receipt_raw, i.block_number::text AS block_number, i.block_hash, i.tx_index, i.tx_hash,
       true::boolean AS canonical, f.safe_number, f.finalized_number, b.timestamp::text AS block_timestamp,
       b.base_fee_per_gas_quantity AS block_base_fee_per_gas
FROM page k
JOIN transaction_inclusions i USING (chain_id,block_number,block_hash,tx_index)
JOIN receipts r USING (chain_id,block_number,block_hash,tx_index)
JOIN blocks b ON b.chain_id=k.chain_id AND b.number=k.block_number AND b.hash=k.block_hash
LEFT JOIN chain_finality f ON f.chain_id=k.chain_id
ORDER BY CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.block_number END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.tx_index END ASC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.block_number END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.tx_index END DESC;

-- name: DeveloperWithdrawals :many
WITH candidates AS NOT MATERIALIZED (
    SELECT w.chain_id, w.block_number, w.block_hash, w.withdrawal_index, w.validator_index, w.address, w.amount
    FROM withdrawals w
    JOIN canonical_blocks c ON c.chain_id=w.chain_id AND c.number=w.block_number AND c.block_hash=w.block_hash
    WHERE w.chain_id=sqlc.arg(chain_id)::numeric
      AND w.block_number BETWEEN sqlc.arg(first_block)::numeric AND sqlc.arg(last_block)::numeric
      AND (sqlc.narg(address)::bytea IS NULL OR w.address=sqlc.narg(address)::bytea)
), page AS MATERIALIZED (
    (SELECT * FROM candidates
     WHERE NOT sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, withdrawal_index) >= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::numeric))
     ORDER BY block_number ASC, withdrawal_index ASC
     LIMIT sqlc.arg(page_size)::integer)
    UNION ALL
    (SELECT * FROM candidates
     WHERE sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, withdrawal_index) <= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::numeric))
     ORDER BY block_number DESC, withdrawal_index DESC
     LIMIT sqlc.arg(page_size)::integer)
)
SELECT k.withdrawal_index::text AS position, k.validator_index::text AS validator, k.address, k.amount::text AS amount,
       k.block_number::text AS height, k.block_hash, b.timestamp::text AS block_time
FROM page k
JOIN blocks b ON b.chain_id=k.chain_id AND b.number=k.block_number AND b.hash=k.block_hash
ORDER BY CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.block_number END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.withdrawal_index END ASC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.block_number END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.withdrawal_index END DESC;

-- name: DeveloperCalls :many
WITH candidates AS NOT MATERIALIZED (
    SELECT t.chain_id, t.block_number, t.block_hash, t.transaction_index, t.transaction_hash, t.trace_path
    FROM normalized_traces t
    JOIN canonical_blocks c ON c.chain_id=t.chain_id AND c.number=t.block_number AND c.block_hash=t.block_hash
    JOIN published_block_stage_results p ON p.chain_id=c.chain_id AND p.block_number=c.number AND p.block_hash=c.block_hash
      AND p.stage='trace' AND p.stage_version=sqlc.arg(stage_version)::integer AND p.state='complete'
    WHERE t.chain_id=sqlc.arg(chain_id)::numeric
      AND t.block_number BETWEEN sqlc.arg(first_block)::numeric AND sqlc.arg(last_block)::numeric
      AND t.depth>0
      AND (sqlc.narg(tx_hash)::bytea IS NULL OR t.transaction_hash=sqlc.narg(tx_hash)::bytea)
      AND CASE WHEN sqlc.arg(either)::boolean THEN
            t.from_address = sqlc.narg(sender)::bytea OR (t.to_address = sqlc.narg(recipient)::bytea OR t.created_address = sqlc.narg(recipient)::bytea)
          ELSE (sqlc.narg(sender)::bytea IS NULL OR t.from_address = sqlc.narg(sender)::bytea)
           AND (sqlc.narg(recipient)::bytea IS NULL OR (t.to_address = sqlc.narg(recipient)::bytea OR t.created_address = sqlc.narg(recipient)::bytea)) END
), page AS MATERIALIZED (
    (SELECT * FROM candidates
     WHERE NOT sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, transaction_index, string_to_array(trace_path,'.')::bigint[]) >= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint, string_to_array(sqlc.arg(at_path)::text,'.')::bigint[]))
     ORDER BY block_number ASC, transaction_index ASC, string_to_array(trace_path,'.')::bigint[] ASC
     LIMIT sqlc.arg(page_size)::integer)
    UNION ALL
    (SELECT * FROM candidates
     WHERE sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, transaction_index, string_to_array(trace_path,'.')::bigint[]) <= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint, string_to_array(sqlc.arg(at_path)::text,'.')::bigint[]))
     ORDER BY block_number DESC, transaction_index DESC, string_to_array(trace_path,'.')::bigint[] DESC
     LIMIT sqlc.arg(page_size)::integer)
)
SELECT trace.block_number::text, trace.block_hash, block.timestamp::text,
       trace.transaction_hash, trace.transaction_index::text,
       trace.trace_path, trace.depth, trace.call_type,
       trace.from_address, trace.to_address, trace.created_address,
       trace.value AS trace_value, trace.gas AS trace_gas, trace.gas_used AS trace_gas_used,
       trace.input, trace.error, trace.reverted
FROM page k
JOIN normalized_traces trace USING (chain_id,block_number,block_hash,transaction_hash,trace_path)
JOIN blocks block ON block.chain_id=k.chain_id AND block.number=k.block_number AND block.hash=k.block_hash
ORDER BY CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.block_number END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.transaction_index END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN string_to_array(k.trace_path,'.')::bigint[] END ASC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.block_number END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.transaction_index END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN string_to_array(k.trace_path,'.')::bigint[] END DESC;

-- name: DeveloperTransfers :many
WITH candidates AS NOT MATERIALIZED (
    SELECT e.chain_id, e.block_number, e.block_hash, e.log_index, e.sub_index
    FROM token_events e
    JOIN canonical_blocks c ON c.chain_id=e.chain_id AND c.number=e.block_number AND c.block_hash=e.block_hash
    JOIN published_block_stage_results p ON p.chain_id=c.chain_id AND p.block_number=c.number AND p.block_hash=c.block_hash
      AND p.stage='token' AND p.stage_version=sqlc.arg(stage_version)::integer AND p.state='complete'
    WHERE e.chain_id=sqlc.arg(chain_id)::numeric
      AND e.block_number BETWEEN sqlc.arg(first_block)::numeric AND sqlc.arg(last_block)::numeric
      AND e.standard=sqlc.arg(standard)::text AND e.event_kind IN ('transfer','mint','burn')
      AND (sqlc.narg(contract)::bytea IS NULL OR e.token_address=sqlc.narg(contract)::bytea)
      AND CASE WHEN sqlc.arg(either)::boolean THEN
            e.from_address = sqlc.narg(sender)::bytea OR e.to_address = sqlc.narg(recipient)::bytea
          ELSE (sqlc.narg(sender)::bytea IS NULL OR e.from_address = sqlc.narg(sender)::bytea)
           AND (sqlc.narg(recipient)::bytea IS NULL OR e.to_address = sqlc.narg(recipient)::bytea) END
), page AS MATERIALIZED (
    (SELECT * FROM candidates
     WHERE NOT sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, log_index, sub_index) >= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint, sqlc.arg(at_sub)::integer))
     ORDER BY block_number ASC, log_index ASC, sub_index ASC
     LIMIT sqlc.arg(page_size)::integer)
    UNION ALL
    (SELECT * FROM candidates
     WHERE sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, log_index, sub_index) <= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint, sqlc.arg(at_sub)::integer))
     ORDER BY block_number DESC, log_index DESC, sub_index DESC
     LIMIT sqlc.arg(page_size)::integer)
)
SELECT event.block_number::text, event.block_hash, block.timestamp::text,
       event.transaction_hash, inclusion.tx_index::text,
       event.log_index::text, event.sub_index::text,
       event.token_address, event.standard, event.event_kind,
       event.from_address, event.to_address, event.token_id AS event_token_id,
       event.amount AS event_amount, event.confidence,
       (CASE WHEN receipt.raw->>'status'='0x1' THEN 'success'
             WHEN receipt.raw->>'status'='0x0' THEN 'failure'
             ELSE 'pre_status' END)::text AS receipt_status
FROM page k
JOIN token_events event USING (chain_id,block_number,block_hash,log_index,sub_index)
JOIN blocks block ON block.chain_id=k.chain_id AND block.number=k.block_number AND block.hash=k.block_hash
JOIN transaction_inclusions inclusion ON inclusion.chain_id=k.chain_id AND inclusion.block_number=k.block_number
 AND inclusion.block_hash=k.block_hash AND inclusion.tx_hash=event.transaction_hash
JOIN receipts receipt ON receipt.chain_id=k.chain_id AND receipt.block_number=k.block_number
 AND receipt.block_hash=k.block_hash AND receipt.tx_index=inclusion.tx_index
ORDER BY CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.block_number END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.log_index END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.sub_index END ASC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.block_number END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.log_index END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.sub_index END DESC;

-- name: DeveloperLogPositions :many
WITH candidates AS NOT MATERIALIZED (
    SELECT l.chain_id, l.block_number, l.block_hash, l.log_index, l.topic0, l.topic1, l.topic2, l.topic3
    FROM logs l
    JOIN canonical_blocks c ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
    WHERE l.chain_id=sqlc.arg(chain_id)::numeric
      AND l.block_number BETWEEN sqlc.arg(first_block)::numeric AND sqlc.arg(last_block)::numeric
      AND (sqlc.narg(address)::bytea IS NULL OR l.address=sqlc.narg(address)::bytea)
      AND (sqlc.narg(required_topic)::bytea IS NULL OR l.topic0=sqlc.narg(required_topic)::bytea)
), page AS MATERIALIZED (
    (SELECT * FROM candidates
     WHERE NOT sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, log_index) >= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint))
     ORDER BY block_number ASC, log_index ASC
     LIMIT sqlc.arg(scan_size)::integer)
    UNION ALL
    (SELECT * FROM candidates
     WHERE sqlc.arg(descending)::boolean
       AND (NOT sqlc.arg(resume)::boolean OR (block_number, log_index) <= (sqlc.arg(at_block)::numeric, sqlc.arg(at_index)::bigint))
     ORDER BY block_number DESC, log_index DESC
     LIMIT sqlc.arg(scan_size)::integer)
)
SELECT k.block_number::text AS height, k.log_index, k.topic0, k.topic1, k.topic2, k.topic3
FROM page k
ORDER BY CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.block_number END ASC,
         CASE WHEN NOT sqlc.arg(descending)::boolean THEN k.log_index END ASC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.block_number END DESC,
         CASE WHEN sqlc.arg(descending)::boolean THEN k.log_index END DESC;

-- name: DeveloperLogData :many
-- Only the bounded set of matching positions needs the full log body.
SELECT l.block_number::text AS height, l.block_hash, l.tx_hash, l.tx_index, l.log_index, l.raw,
       b.timestamp::text AS block_time
FROM unnest(sqlc.arg(heights)::text[]) WITH ORDINALITY AS selected(height,position)
JOIN canonical_blocks c ON c.chain_id=sqlc.arg(chain_id)::numeric AND c.number=selected.height::numeric
JOIN logs l ON l.chain_id=c.chain_id AND l.block_number=c.number AND l.block_hash=c.block_hash
 AND l.log_index=(sqlc.arg(indices)::bigint[])[selected.position]
JOIN blocks b ON b.chain_id=c.chain_id AND b.number=c.number AND b.hash=c.block_hash
ORDER BY selected.position;

-- name: DeveloperVerifiedOrigin :one
SELECT COALESCE(request #>> '{target,origin,block_hash}','')::text AS creation_hash,
       COALESCE(request #>> '{target,origin,transaction_index}','')::text AS creation_index,
       COALESCE(request #>> '{target,origin,trace_path}','')::text AS trace_path
FROM verification_jobs WHERE id=sqlc.arg(job_id)::text::uuid;

-- name: ContractCreationEvidence :one
WITH candidates AS (
    SELECT 'top_level'::text AS source_kind,
           receipt.raw AS receipt_raw, inclusion.raw AS transaction_raw,
           receipt.tx_hash AS transaction_hash, receipt.block_hash,
           receipt.block_number, block.timestamp, receipt.tx_index,
           NULL::text AS trace_path, NULL::integer AS trace_depth,
           NULL::text AS call_type, NULL::bytea AS factory_address,
           NULL::bytea AS trace_input, 0 AS source_rank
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
    JOIN blocks AS block
      ON block.chain_id = receipt.chain_id
     AND block.number = receipt.block_number
     AND block.hash = receipt.block_hash
    WHERE receipt.chain_id = sqlc.arg('chain_id')::numeric
      AND lower(receipt.raw->>'contractAddress') = lower('0x' || encode(sqlc.arg('encode'), 'hex'))
      AND receipt.raw->>'status' IS DISTINCT FROM '0x0'

    UNION ALL

    SELECT 'trace'::text AS source_kind,
           NULL::jsonb AS receipt_raw, inclusion.raw AS transaction_raw,
           trace.transaction_hash, trace.block_hash,
           trace.block_number, block.timestamp, trace.transaction_index,
           trace.trace_path, trace.depth, trace.call_type,
           trace.from_address AS factory_address, trace.input AS trace_input,
           1 AS source_rank
    FROM normalized_traces AS trace
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = trace.chain_id
     AND canonical.number = trace.block_number
     AND canonical.block_hash = trace.block_hash
    JOIN transaction_inclusions AS inclusion
      ON inclusion.chain_id = trace.chain_id
     AND inclusion.block_number = trace.block_number
     AND inclusion.block_hash = trace.block_hash
     AND inclusion.tx_index = trace.transaction_index
     AND inclusion.tx_hash = trace.transaction_hash
    JOIN blocks AS block
      ON block.chain_id = trace.chain_id
     AND block.number = trace.block_number
     AND block.hash = trace.block_hash
    JOIN published_block_stage_results p
      ON p.chain_id=trace.chain_id AND p.block_number=trace.block_number AND p.block_hash=trace.block_hash
     AND p.stage='trace' AND p.stage_version=4 AND p.state='complete'
    WHERE trace.chain_id = sqlc.arg('chain_id')::numeric
      AND trace.created_address = sqlc.arg('encode')
      AND trace.reverted = FALSE
      AND trace.depth > 0
      AND trace.call_type IN ('CREATE', 'CREATE2')
      AND trace.from_address IS NOT NULL
      AND trace.input IS NOT NULL
)
SELECT source_kind, receipt_raw, transaction_raw, transaction_hash,
       block_hash, block_number::text, timestamp::text, tx_index,
       trace_path, trace_depth, call_type, factory_address, trace_input
FROM candidates
ORDER BY candidates.block_number, tx_index, source_rank, string_to_array(trace_path,'.')::bigint[]
LIMIT 1;
