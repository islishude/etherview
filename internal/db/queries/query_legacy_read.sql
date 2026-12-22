-- name: QueryAddressOriginCoverage :one
-- One proof through the account observation, even if the candidate is older.
SELECT EXISTS (
    SELECT 1 FROM core_coverage_ranges c
    JOIN browsing_coverage t ON t.chain_id=c.chain_id AND t.stage='trace'
      AND t.stage_version=4 AND t.configuration_digest=''
    WHERE c.chain_id=sqlc.arg(chain_id)::numeric
      AND c.range_start=0 AND c.range_end>=sqlc.arg(target)::numeric
      AND t.covered @> numrange(0,sqlc.arg(target)::numeric+1,'[)')
) AS complete;

-- name: QueryAddressOriginReference :one
SELECT EXISTS (
    SELECT 1
    FROM canonical_blocks
    WHERE chain_id = sqlc.arg('chain_id')::numeric
      AND number = sqlc.arg('number')::numeric
      AND block_hash = sqlc.arg('block_hash')
);

-- name: QueryBlockByHash :one
SELECT
    block.number::text AS block_number,
    block.hash AS hash,
    block.parent_hash AS parent_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner_text,
    block.gas_used_quantity AS gas_used_quantity,
    block.gas_limit_quantity AS gas_limit_quantity,
    block.base_fee_per_gas_quantity AS base_fee_per_gas_quantity,
    block.slot_number_raw AS slot_number_raw,
    block.block_access_list_hash_raw AS block_access_list_hash_raw,
    block.transaction_count AS transaction_count,
    (SELECT COUNT(*) FROM transaction_inclusions AS inclusion
     WHERE inclusion.chain_id = block.chain_id
       AND inclusion.block_number = block.number
       AND inclusion.block_hash = block.hash) AS normalized_transaction_count,
    block.withdrawals_present AS withdrawals_present,
    block.withdrawal_count AS withdrawal_count,
    (COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'index', withdrawal.withdrawal_index::text,
            'validator_index', withdrawal.validator_index::text,
            'address', '0x' || encode(withdrawal.address, 'hex'),
            'amount', withdrawal.amount::text
        ) ORDER BY withdrawal.withdrawal_index)
        FROM withdrawals AS withdrawal
        WHERE withdrawal.chain_id = block.chain_id
          AND withdrawal.block_number = block.number
          AND withdrawal.block_hash = block.hash
    ), '[]'::jsonb))::jsonb AS withdrawals,
    ((canonical.block_hash IS NOT NULL))::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number
FROM blocks AS block
LEFT JOIN canonical_blocks AS canonical
  ON canonical.chain_id = block.chain_id
 AND canonical.number = block.number
 AND canonical.block_hash = block.hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = block.chain_id
WHERE block.chain_id = sqlc.arg('chain_id')::numeric AND block.hash = sqlc.arg('hash')
  AND EXISTS (SELECT 1 FROM canonical_attachments a WHERE a.chain_id=block.chain_id AND a.block_hash=block.hash)
LIMIT 1;

-- name: QueryBlockByNumber :one
SELECT
    block.number::text AS block_number,
    block.hash AS hash,
    block.parent_hash AS parent_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner_text,
    block.gas_used_quantity AS gas_used_quantity,
    block.gas_limit_quantity AS gas_limit_quantity,
    block.base_fee_per_gas_quantity AS base_fee_per_gas_quantity,
    block.slot_number_raw AS slot_number_raw,
    block.block_access_list_hash_raw AS block_access_list_hash_raw,
    block.transaction_count AS transaction_count,
    (SELECT COUNT(*) FROM transaction_inclusions AS inclusion
     WHERE inclusion.chain_id = block.chain_id
       AND inclusion.block_number = block.number
       AND inclusion.block_hash = block.hash) AS normalized_transaction_count,
    block.withdrawals_present AS withdrawals_present,
    block.withdrawal_count AS withdrawal_count,
    (COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'index', withdrawal.withdrawal_index::text,
            'validator_index', withdrawal.validator_index::text,
            'address', '0x' || encode(withdrawal.address, 'hex'),
            'amount', withdrawal.amount::text
        ) ORDER BY withdrawal.withdrawal_index)
        FROM withdrawals AS withdrawal
        WHERE withdrawal.chain_id = block.chain_id
          AND withdrawal.block_number = block.number
          AND withdrawal.block_hash = block.hash
    ), '[]'::jsonb))::jsonb AS withdrawals,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number
FROM canonical_blocks AS canonical
JOIN blocks AS block
  ON block.chain_id = canonical.chain_id
 AND block.number = canonical.number
 AND block.hash = canonical.block_hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = canonical.chain_id
WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric AND canonical.number = sqlc.arg('number')::numeric;

-- name: QueryFirstContractOrigin :one
WITH candidates AS (
    SELECT receipt.block_number, receipt.tx_index,
           ARRAY[]::bigint[] AS trace_order, 0 AS source_rank,
           decode(substr(inclusion.raw->>'from', 3), 'hex') AS source_address,
           receipt.tx_hash AS transaction_hash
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
     AND inclusion.tx_hash = receipt.tx_hash
    WHERE receipt.chain_id = sqlc.arg('chain_id')::numeric
      AND receipt.block_number <= sqlc.arg('max_block_number')::numeric
      AND lower(receipt.raw->>'contractAddress') =
          lower('0x' || encode(sqlc.arg('encode'), 'hex'))
      AND receipt.raw->>'status' = '0x1'

    UNION ALL

    SELECT trace.block_number, trace.transaction_index,
           string_to_array(trace.trace_path, '.')::bigint[] AS trace_order,
           1 AS source_rank, trace.from_address, trace.transaction_hash
    FROM normalized_traces AS trace
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = trace.chain_id
     AND canonical.number = trace.block_number
     AND canonical.block_hash = trace.block_hash
    WHERE trace.chain_id = sqlc.arg('chain_id')::numeric
      AND trace.block_number <= sqlc.arg('max_block_number')::numeric
      AND trace.created_address = sqlc.arg('encode')
      AND trace.reverted = FALSE
      AND trace.call_type IN ('CREATE', 'CREATE2')
      AND trace.from_address IS NOT NULL
)
SELECT block_number::text, source_address, transaction_hash
FROM candidates
ORDER BY block_number, tx_index, source_rank, trace_order
LIMIT 1;

-- name: QueryFirstFunding :one
-- Trace roots have been matched to their inclusion (from, to, value, input).
-- Pre-Byzantium receipts carry a state root instead of a success bit.
SELECT t.block_number::text AS block_number, t.from_address AS source_address, t.transaction_hash,
       t.value::text AS amount, b.timestamp::text AS block_timestamp,
       t.block_hash, t.transaction_index, t.trace_path
FROM normalized_traces t
JOIN canonical_blocks c ON c.chain_id=t.chain_id AND c.number=t.block_number AND c.block_hash=t.block_hash
JOIN receipts r ON r.chain_id=t.chain_id AND r.block_number=t.block_number
    AND r.block_hash=t.block_hash AND r.tx_index=t.transaction_index AND r.tx_hash=t.transaction_hash
JOIN blocks b ON b.chain_id=t.chain_id AND b.number=t.block_number AND b.hash=t.block_hash
WHERE t.chain_id=sqlc.arg(chain_id)::numeric AND t.block_number<=sqlc.arg(target)::numeric
    AND t.to_address=sqlc.arg(address)::bytea AND t.from_address<>t.to_address
    AND NOT t.reverted AND t.value>0 AND t.call_type IN ('CALL','SELFDESTRUCT')
    AND (r.raw->>'status'='0x1' OR (r.raw->>'status' IS NULL AND length(r.raw->>'root')=66))
ORDER BY t.block_number,t.transaction_index,string_to_array(t.trace_path,'.')::bigint[]
LIMIT 1;

-- name: QueryProtocolOrigin :one
-- These labels describe protocol activity only when no funding transfer exists.
WITH candidates AS (
    (SELECT w.block_number,w.block_hash,'withdrawal'::text AS origin_kind,w.withdrawal_index::text AS withdrawal_index
     FROM withdrawals w JOIN canonical_blocks c
       ON c.chain_id=w.chain_id AND c.number=w.block_number AND c.block_hash=w.block_hash
     WHERE w.chain_id=sqlc.arg(chain_id)::numeric AND w.block_number<=sqlc.arg(target)::numeric
       AND w.address=sqlc.arg(address)::bytea
     ORDER BY w.block_number,w.withdrawal_index LIMIT 1)
    UNION ALL
    (SELECT b.number,b.hash,'block_fee_recipient'::text,NULL::text
     FROM blocks b JOIN canonical_blocks c
       ON c.chain_id=b.chain_id AND c.number=b.number AND c.block_hash=b.hash
     WHERE b.chain_id=sqlc.arg(chain_id)::numeric AND b.number<=sqlc.arg(target)::numeric
       AND lower(b.miner_text)='0x'||encode(sqlc.arg(address),'hex')
     ORDER BY b.number LIMIT 1)
)
SELECT block_number::text,block_hash,origin_kind,COALESCE(withdrawal_index,'')::text AS withdrawal_index
FROM candidates ORDER BY block_number,withdrawal_index IS NULL LIMIT 1;

-- name: QueryOriginGenesisComplete :one
SELECT EXISTS (SELECT 1 FROM native_balance_genesis WHERE chain_id=sqlc.arg(chain_id)::numeric);

-- name: QueryGenesisAddressOrigin :one
SELECT EXISTS (
    SELECT 1
    FROM genesis_account_observations AS observation
    JOIN genesis_state_imports AS imported
      ON imported.chain_id = observation.chain_id
     AND imported.block_hash = observation.block_hash
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = observation.chain_id
     AND canonical.number = 0
     AND canonical.block_hash = observation.block_hash
    WHERE observation.chain_id = sqlc.arg('chain_id')::numeric
      AND observation.address = sqlc.arg('address')
      AND (NOT sqlc.arg(require_code)::boolean OR octet_length(observation.code)>0)
      AND imported.state = 'complete'
);

-- name: QueryListBlocks :many
SELECT
    block.number::text AS block_number,
    block.hash AS hash,
    block.parent_hash AS parent_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner_text,
    block.gas_used_quantity AS gas_used_quantity,
    block.gas_limit_quantity AS gas_limit_quantity,
    block.base_fee_per_gas_quantity AS base_fee_per_gas_quantity,
    block.slot_number_raw AS slot_number_raw,
    block.block_access_list_hash_raw AS block_access_list_hash_raw,
    block.transaction_count AS transaction_count,
    (SELECT COUNT(*) FROM transaction_inclusions AS inclusion
     WHERE inclusion.chain_id = block.chain_id
       AND inclusion.block_number = block.number
       AND inclusion.block_hash = block.hash) AS normalized_transaction_count,
    block.withdrawals_present AS withdrawals_present,
    block.withdrawal_count AS withdrawal_count,
    (COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'index', withdrawal.withdrawal_index::text,
            'validator_index', withdrawal.validator_index::text,
            'address', '0x' || encode(withdrawal.address, 'hex'),
            'amount', withdrawal.amount::text
        ) ORDER BY withdrawal.withdrawal_index)
        FROM withdrawals AS withdrawal
        WHERE withdrawal.chain_id = block.chain_id
          AND withdrawal.block_number = block.number
          AND withdrawal.block_hash = block.hash
    ), '[]'::jsonb))::jsonb AS withdrawals,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number
FROM canonical_blocks AS canonical
JOIN blocks AS block
  ON block.chain_id = canonical.chain_id
 AND block.number = canonical.number
 AND block.hash = canonical.block_hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = canonical.chain_id
WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric
  AND canonical.number < sqlc.arg('max_number')::numeric
  AND canonical.number >= sqlc.arg('min_number')::numeric
ORDER BY canonical.number DESC
LIMIT sqlc.arg('limit');

-- name: QueryListBlocksFirst :many
SELECT
    block.number::text AS block_number,
    block.hash AS hash,
    block.parent_hash AS parent_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner_text,
    block.gas_used_quantity AS gas_used_quantity,
    block.gas_limit_quantity AS gas_limit_quantity,
    block.base_fee_per_gas_quantity AS base_fee_per_gas_quantity,
    block.slot_number_raw AS slot_number_raw,
    block.block_access_list_hash_raw AS block_access_list_hash_raw,
    block.transaction_count AS transaction_count,
    (SELECT COUNT(*) FROM transaction_inclusions AS inclusion
     WHERE inclusion.chain_id = block.chain_id
       AND inclusion.block_number = block.number
       AND inclusion.block_hash = block.hash) AS normalized_transaction_count,
    block.withdrawals_present AS withdrawals_present,
    block.withdrawal_count AS withdrawal_count,
    (COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'index', withdrawal.withdrawal_index::text,
            'validator_index', withdrawal.validator_index::text,
            'address', '0x' || encode(withdrawal.address, 'hex'),
            'amount', withdrawal.amount::text
        ) ORDER BY withdrawal.withdrawal_index)
        FROM withdrawals AS withdrawal
        WHERE withdrawal.chain_id = block.chain_id
          AND withdrawal.block_number = block.number
          AND withdrawal.block_hash = block.hash
    ), '[]'::jsonb))::jsonb AS withdrawals,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number
FROM canonical_blocks AS canonical
JOIN blocks AS block
  ON block.chain_id = canonical.chain_id
 AND block.number = canonical.number
 AND block.hash = canonical.block_hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = canonical.chain_id
WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric
  AND canonical.number <= sqlc.arg('max_number')::numeric
ORDER BY canonical.number DESC
LIMIT sqlc.arg('limit');

-- name: QueryListTransactionsFirst :many
SELECT
    inclusion.raw AS raw,
    receipt.raw AS receipt_raw,
    inclusion.block_number::text AS block_number,
    inclusion.block_hash AS block_hash,
    inclusion.tx_index AS tx_index,
    inclusion.tx_hash AS tx_hash,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    block.timestamp::text AS block_timestamp,
    block.base_fee_per_gas_quantity AS block_base_fee_per_gas
FROM transaction_inclusions AS inclusion
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = inclusion.chain_id
 AND canonical.number = inclusion.block_number
 AND canonical.block_hash = inclusion.block_hash
JOIN blocks AS block
  ON block.chain_id = inclusion.chain_id
 AND block.number = inclusion.block_number
 AND block.hash = inclusion.block_hash
JOIN receipts AS receipt
  ON receipt.chain_id = inclusion.chain_id
 AND receipt.block_number = inclusion.block_number
 AND receipt.block_hash = inclusion.block_hash
 AND receipt.tx_index = inclusion.tx_index
LEFT JOIN chain_finality AS finality ON finality.chain_id = inclusion.chain_id
WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric
  AND inclusion.block_number <= sqlc.arg('max_block_number')::numeric
ORDER BY inclusion.block_number DESC, inclusion.tx_index DESC
LIMIT sqlc.arg('limit');

-- name: QueryListTransactionsWithMethod :many
SELECT
    inclusion.raw AS raw,
    receipt.raw AS receipt_raw,
    inclusion.block_number::text AS block_number,
    inclusion.block_hash AS block_hash,
    inclusion.tx_index AS tx_index,
    inclusion.tx_hash AS tx_hash,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    block.timestamp::text AS block_timestamp,
    block.base_fee_per_gas_quantity AS block_base_fee_per_gas,
    EXISTS (
	    SELECT 1
	    FROM current_block_stage_results AS published_state_diff
	    WHERE published_state_diff.chain_id = inclusion.chain_id
	      AND published_state_diff.block_number = inclusion.block_number
	      AND published_state_diff.block_hash = inclusion.block_hash
	      AND published_state_diff.stage = 'state_diff'
	      AND published_state_diff.stage_version = 3
	      AND published_state_diff.state = 'complete'
	),
    execution.resolution,
    execution.execution_address,
    execution.execution_code_hash,
    decoding.signature,
    decoding.source,
    decoding.confidence
FROM transaction_inclusions AS inclusion
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = inclusion.chain_id
 AND canonical.number = inclusion.block_number
 AND canonical.block_hash = inclusion.block_hash
JOIN blocks AS block
  ON block.chain_id = inclusion.chain_id
 AND block.number = inclusion.block_number
 AND block.hash = inclusion.block_hash
JOIN receipts AS receipt
  ON receipt.chain_id = inclusion.chain_id
 AND receipt.block_number = inclusion.block_number
 AND receipt.block_hash = inclusion.block_hash
 AND receipt.tx_index = inclusion.tx_index
LEFT JOIN chain_finality AS finality ON finality.chain_id = inclusion.chain_id

LEFT JOIN LATERAL (
	    SELECT resolution, execution_address, execution_code_hash
	    FROM (
        SELECT effective.resolution, effective.execution_address,
               effective.execution_code_hash, 1 AS priority
        FROM canonical_transaction_effective_execution_identities AS effective
        WHERE effective.chain_id = inclusion.chain_id
          AND effective.block_number = inclusion.block_number
          AND effective.block_hash = inclusion.block_hash
          AND effective.transaction_hash = inclusion.tx_hash
          AND effective.transaction_index = inclusion.tx_index
          AND effective.context_address =
              decode(substring(inclusion.raw->>'to' from 3), 'hex')
          AND EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_abi
              WHERE published_abi.chain_id = effective.chain_id
                AND published_abi.block_number = effective.block_number
                AND published_abi.block_hash = effective.block_hash
                AND published_abi.stage = 'abi'
                AND published_abi.stage_version = 5
                AND published_abi.state = 'complete'
          )
        UNION ALL
        SELECT raw.resolution, raw.execution_address,
               raw.execution_code_hash, 2 AS priority
        FROM canonical_transaction_execution_code_resolutions AS raw
        WHERE raw.chain_id = inclusion.chain_id
          AND raw.block_number = inclusion.block_number
          AND raw.block_hash = inclusion.block_hash
          AND raw.transaction_hash = inclusion.tx_hash
          AND raw.transaction_index = inclusion.tx_index
          AND raw.context_address =
              decode(substring(inclusion.raw->>'to' from 3), 'hex')
          AND NOT EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_abi
              WHERE published_abi.chain_id = raw.chain_id
                AND published_abi.block_number = raw.block_number
                AND published_abi.block_hash = raw.block_hash
                AND published_abi.stage = 'abi'
                AND published_abi.stage_version = 5
                AND published_abi.state = 'complete'
          )
          AND EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_state_diff
              WHERE published_state_diff.chain_id = raw.chain_id
                AND published_state_diff.block_number = raw.block_number
                AND published_state_diff.block_hash = raw.block_hash
                AND published_state_diff.stage = 'state_diff'
                AND published_state_diff.stage_version = 3
                AND published_state_diff.state = 'complete'
          )
	    ) AS candidates
    ORDER BY priority
    LIMIT 1
) AS execution ON TRUE
LEFT JOIN canonical_abi_decodings AS decoding
  ON decoding.chain_id = inclusion.chain_id
 AND decoding.block_number = inclusion.block_number
 AND decoding.block_hash = inclusion.block_hash
 AND decoding.transaction_hash = inclusion.tx_hash
 AND decoding.object_kind = 'transaction_calldata'
 AND decoding.object_index = ''
 AND decoding.target_address = execution.execution_address
 AND decoding.target_code_hash = execution.execution_code_hash
 AND decoding.status = 'decoded'
 AND EXISTS (
     SELECT 1
     FROM current_block_stage_results AS published_abi
     WHERE published_abi.chain_id = decoding.chain_id
       AND published_abi.block_number = decoding.block_number
       AND published_abi.block_hash = decoding.block_hash
       AND published_abi.stage = 'abi'
       AND published_abi.stage_version = 5
       AND published_abi.state = 'complete'
 )
WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric
  AND (
      inclusion.block_number < sqlc.arg('max_block_number')::numeric
      OR (inclusion.block_number = sqlc.arg('max_block_number')::numeric AND inclusion.tx_index < sqlc.arg('tx_index'))
  )
  AND inclusion.block_number >= sqlc.arg('min_block_number')::numeric
ORDER BY inclusion.block_number DESC, inclusion.tx_index DESC
LIMIT sqlc.arg('limit');

-- name: QueryListTransactionsWithMethodFirst :many
SELECT
    inclusion.raw AS raw,
    receipt.raw AS receipt_raw,
    inclusion.block_number::text AS block_number,
    inclusion.block_hash AS block_hash,
    inclusion.tx_index AS tx_index,
    inclusion.tx_hash AS tx_hash,
    (TRUE)::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    block.timestamp::text AS block_timestamp,
    block.base_fee_per_gas_quantity AS block_base_fee_per_gas,
    EXISTS (
	    SELECT 1
	    FROM current_block_stage_results AS published_state_diff
	    WHERE published_state_diff.chain_id = inclusion.chain_id
	      AND published_state_diff.block_number = inclusion.block_number
	      AND published_state_diff.block_hash = inclusion.block_hash
	      AND published_state_diff.stage = 'state_diff'
	      AND published_state_diff.stage_version = 3
	      AND published_state_diff.state = 'complete'
	),
    execution.resolution,
    execution.execution_address,
    execution.execution_code_hash,
    decoding.signature,
    decoding.source,
    decoding.confidence
FROM transaction_inclusions AS inclusion
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = inclusion.chain_id
 AND canonical.number = inclusion.block_number
 AND canonical.block_hash = inclusion.block_hash
JOIN blocks AS block
  ON block.chain_id = inclusion.chain_id
 AND block.number = inclusion.block_number
 AND block.hash = inclusion.block_hash
JOIN receipts AS receipt
  ON receipt.chain_id = inclusion.chain_id
 AND receipt.block_number = inclusion.block_number
 AND receipt.block_hash = inclusion.block_hash
 AND receipt.tx_index = inclusion.tx_index
LEFT JOIN chain_finality AS finality ON finality.chain_id = inclusion.chain_id

LEFT JOIN LATERAL (
	    SELECT resolution, execution_address, execution_code_hash
	    FROM (
        SELECT effective.resolution, effective.execution_address,
               effective.execution_code_hash, 1 AS priority
        FROM canonical_transaction_effective_execution_identities AS effective
        WHERE effective.chain_id = inclusion.chain_id
          AND effective.block_number = inclusion.block_number
          AND effective.block_hash = inclusion.block_hash
          AND effective.transaction_hash = inclusion.tx_hash
          AND effective.transaction_index = inclusion.tx_index
          AND effective.context_address =
              decode(substring(inclusion.raw->>'to' from 3), 'hex')
          AND EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_abi
              WHERE published_abi.chain_id = effective.chain_id
                AND published_abi.block_number = effective.block_number
                AND published_abi.block_hash = effective.block_hash
                AND published_abi.stage = 'abi'
                AND published_abi.stage_version = 5
                AND published_abi.state = 'complete'
          )
        UNION ALL
        SELECT raw.resolution, raw.execution_address,
               raw.execution_code_hash, 2 AS priority
        FROM canonical_transaction_execution_code_resolutions AS raw
        WHERE raw.chain_id = inclusion.chain_id
          AND raw.block_number = inclusion.block_number
          AND raw.block_hash = inclusion.block_hash
          AND raw.transaction_hash = inclusion.tx_hash
          AND raw.transaction_index = inclusion.tx_index
          AND raw.context_address =
              decode(substring(inclusion.raw->>'to' from 3), 'hex')
          AND NOT EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_abi
              WHERE published_abi.chain_id = raw.chain_id
                AND published_abi.block_number = raw.block_number
                AND published_abi.block_hash = raw.block_hash
                AND published_abi.stage = 'abi'
                AND published_abi.stage_version = 5
                AND published_abi.state = 'complete'
          )
          AND EXISTS (
              SELECT 1
              FROM current_block_stage_results AS published_state_diff
              WHERE published_state_diff.chain_id = raw.chain_id
                AND published_state_diff.block_number = raw.block_number
                AND published_state_diff.block_hash = raw.block_hash
                AND published_state_diff.stage = 'state_diff'
                AND published_state_diff.stage_version = 3
                AND published_state_diff.state = 'complete'
          )
	    ) AS candidates
    ORDER BY priority
    LIMIT 1
) AS execution ON TRUE
LEFT JOIN canonical_abi_decodings AS decoding
  ON decoding.chain_id = inclusion.chain_id
 AND decoding.block_number = inclusion.block_number
 AND decoding.block_hash = inclusion.block_hash
 AND decoding.transaction_hash = inclusion.tx_hash
 AND decoding.object_kind = 'transaction_calldata'
 AND decoding.object_index = ''
 AND decoding.target_address = execution.execution_address
 AND decoding.target_code_hash = execution.execution_code_hash
 AND decoding.status = 'decoded'
 AND EXISTS (
     SELECT 1
     FROM current_block_stage_results AS published_abi
     WHERE published_abi.chain_id = decoding.chain_id
       AND published_abi.block_number = decoding.block_number
       AND published_abi.block_hash = decoding.block_hash
       AND published_abi.stage = 'abi'
       AND published_abi.stage_version = 5
       AND published_abi.state = 'complete'
 )
WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric
  AND inclusion.block_number <= sqlc.arg('max_block_number')::numeric
ORDER BY inclusion.block_number DESC, inclusion.tx_index DESC
LIMIT sqlc.arg('limit');

-- name: QueryStatusState :one
SELECT
	configuration.configured_start AS configured_start,
    coverage.range_start AS window_start,
    coverage.range_end AS window_end,
    tip.block_hash AS window_hash,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    trace_result.state AS trace_state,
    diff_result.state AS state_diff_state,
    COALESCE(balance.genesis_complete,false)::boolean AS genesis_complete,
    COALESCE(balance.indexed_through,'')::text AS indexed_through,
    COALESCE(balance.highest_indexed_block,'')::text AS highest_indexed_block,
    COALESCE(balance.coverage_complete,false)::boolean AS coverage_complete,
    COALESCE(balance.first_gap,'')::text AS first_gap,
    COALESCE(balance.gap_ranges,'0')::text AS gap_ranges
FROM (SELECT 1) AS singleton
LEFT JOIN native_balance_coverage balance
  ON balance.chain_id = sqlc.arg('chain_id')::numeric
LEFT JOIN core_index_configuration AS configuration
  ON configuration.chain_id = sqlc.arg('chain_id')::numeric
LEFT JOIN core_coverage_ranges AS coverage
  ON coverage.chain_id = configuration.chain_id
LEFT JOIN canonical_blocks AS tip
  ON tip.chain_id = coverage.chain_id AND tip.number = coverage.range_end
LEFT JOIN chain_finality AS finality
  ON finality.chain_id = sqlc.arg('chain_id')::numeric
LEFT JOIN current_block_stage_results AS trace_result
  ON trace_result.chain_id = sqlc.arg('chain_id')::numeric
 AND trace_result.block_number = coverage.range_end
 AND trace_result.block_hash = tip.block_hash
 AND trace_result.stage = 'trace'
 AND trace_result.stage_version = 4
LEFT JOIN current_block_stage_results AS diff_result
  ON diff_result.chain_id = sqlc.arg('chain_id')::numeric
 AND diff_result.block_number = coverage.range_end
 AND diff_result.block_hash = tip.block_hash
 AND diff_result.stage = 'state_diff'
 AND diff_result.stage_version = 3;

-- name: QueryTransactionByHash :one
SELECT
    inclusion.raw AS raw,
    receipt.raw AS receipt_raw,
    inclusion.block_number::text AS block_number,
    inclusion.block_hash AS block_hash,
    inclusion.tx_index AS tx_index,
    inclusion.tx_hash AS tx_hash,
    ((canonical.block_hash IS NOT NULL))::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    block.timestamp::text AS block_timestamp,
    block.base_fee_per_gas_quantity AS block_base_fee_per_gas
FROM transaction_inclusions AS inclusion
JOIN blocks AS block
  ON block.chain_id = inclusion.chain_id
 AND block.number = inclusion.block_number
 AND block.hash = inclusion.block_hash
JOIN receipts AS receipt
  ON receipt.chain_id = inclusion.chain_id
 AND receipt.block_number = inclusion.block_number
 AND receipt.block_hash = inclusion.block_hash
 AND receipt.tx_index = inclusion.tx_index
LEFT JOIN canonical_blocks AS canonical
  ON canonical.chain_id = inclusion.chain_id
 AND canonical.number = inclusion.block_number
 AND canonical.block_hash = inclusion.block_hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = inclusion.chain_id
WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric AND inclusion.tx_hash = sqlc.arg('tx_hash')
  AND EXISTS (SELECT 1 FROM canonical_attachments a WHERE a.chain_id=inclusion.chain_id AND a.block_hash=inclusion.block_hash)
ORDER BY (canonical.block_hash IS NOT NULL) DESC, inclusion.block_number DESC
LIMIT 1;

-- name: QueryTransactionSelectorCandidates :many
WITH request(
    ordinal, block_number, block_hash, transaction_index,
    address, code_hash, selector, selector_scope, exact_address_only
) AS (
    SELECT (element->>'ordinal')::integer,
           element->>'block_number',
           element->>'block_hash',
           (element->>'transaction_index')::bigint,
           element->>'address',
           element->>'code_hash',
           element->>'selector',
           element->>'selector_scope',
           (element->>'exact_address_only')::boolean
    FROM jsonb_array_elements(sqlc.arg('requests')::jsonb) AS element
), direct_candidates AS (
    SELECT request.ordinal,
           CASE WHEN qualification.exact THEN 'verified' ELSE 'code_hash' END AS source,
           indexed.address AS source_address,
           indexed.code_hash AS source_code_hash,
           selector.abi_entry,
           CASE WHEN qualification.exact THEN indexed.valid_from_block ELSE 0 END AS valid_from_block,
           CASE WHEN qualification.exact THEN verified.valid_to_block ELSE NULL END AS valid_to_block,
           FALSE AS selector_scoped,
           selector.signature
    FROM request
    JOIN verified_function_selector_sets AS indexed
      ON indexed.chain_id = sqlc.arg('chain_id')::numeric
     AND ((NOT request.exact_address_only AND
           indexed.code_hash = decode(request.code_hash, 'hex')) OR
          (request.exact_address_only AND
           indexed.address = decode(request.address, 'hex')))
     AND indexed.status = 'complete'
    JOIN verified_contracts AS verified
      ON verified.chain_id = indexed.chain_id
     AND verified.address = indexed.address
     AND verified.code_hash = indexed.code_hash
     AND verified.valid_from_block = indexed.valid_from_block
     AND verified.verification_job_id = indexed.verification_job_id
    JOIN verified_function_selectors AS selector
      ON selector.verification_job_id = indexed.verification_job_id
     AND selector.chain_id = indexed.chain_id
     AND selector.address = indexed.address
     AND selector.code_hash = indexed.code_hash
     AND selector.selector = decode(request.selector, 'hex')
    CROSS JOIN LATERAL (
        SELECT (indexed.address = decode(request.address, 'hex')
                AND indexed.valid_from_block <= request.block_number::numeric
                AND (verified.valid_to_block IS NULL OR verified.valid_to_block >= request.block_number::numeric)
                AND verification_deployment_at(indexed.verification_job_id, request.block_number::numeric)) AS exact
        OFFSET 0
    ) AS qualification
    WHERE NOT request.exact_address_only OR qualification.exact
), bound_routes AS (
    SELECT request.ordinal, binding.source,
           binding.source_address, binding.source_code_hash,
           selector.abi_entry,
           request.block_number::numeric AS valid_from_block,
           request.block_number::numeric AS valid_to_block,
           TRUE AS selector_scoped,
           selector.signature
    FROM request
    JOIN canonical_contract_abis AS binding
      ON NOT request.exact_address_only
     AND binding.chain_id = sqlc.arg('chain_id')::numeric
     AND binding.address = decode(request.address, 'hex')
     AND binding.code_hash = decode(request.code_hash, 'hex')
     AND binding.source = 'diamond_facet'
     AND binding.valid_from_block <= request.block_number::numeric
     AND (binding.valid_to_block IS NULL OR binding.valid_to_block >= request.block_number::numeric)
     AND binding.selector_scope = decode(request.selector_scope, 'hex')
    JOIN verified_function_selector_sets AS indexed
      ON indexed.chain_id = binding.chain_id
     AND indexed.address = binding.source_address
     AND indexed.code_hash = binding.source_code_hash
     AND indexed.status = 'complete'
    JOIN verified_function_selectors AS selector
      ON selector.verification_job_id = indexed.verification_job_id
     AND selector.chain_id = indexed.chain_id
     AND selector.address = indexed.address
     AND selector.code_hash = indexed.code_hash
     AND selector.selector = decode(request.selector, 'hex')
), published_proxy_routes AS (
    SELECT request.ordinal, 'proxy_implementation'::text AS source,
           route.implementation_address AS source_address,
           route.implementation_code_hash AS source_code_hash,
           selector.abi_entry,
           request.block_number::numeric AS valid_from_block,
           request.block_number::numeric AS valid_to_block,
           FALSE AS selector_scoped,
           selector.signature
    FROM request
    JOIN LATERAL (
        SELECT observation.proxy_kind, observation.fixed_implementation,
               CASE WHEN observation.fixed_implementation THEN observation.implementation_address
                    ELSE executed.implementation_address END AS implementation_address,
               CASE WHEN observation.fixed_implementation THEN observation.implementation_code_hash
                    ELSE executed.implementation_code_hash END AS implementation_code_hash
        FROM published_abi_proxies AS observation
        LEFT JOIN published_root_delegates AS executed
          ON executed.chain_id = observation.chain_id
         AND executed.block_number = request.block_number::numeric
         AND executed.block_hash = decode(request.block_hash, 'hex')
         AND executed.transaction_index = request.transaction_index
         AND executed.context_address = observation.proxy_address
         AND executed.context_code_hash = observation.proxy_code_hash
        WHERE observation.chain_id = sqlc.arg('chain_id')::numeric
          AND observation.proxy_address = decode(request.address, 'hex')
          AND observation.proxy_code_hash = decode(request.code_hash, 'hex')
          AND observation.block_number <= request.block_number::numeric
        ORDER BY observation.block_number DESC, observation.generation_id DESC
        LIMIT 1
    ) AS route ON NOT request.exact_address_only
    JOIN verified_function_selector_sets AS indexed
      ON indexed.chain_id = sqlc.arg('chain_id')::numeric
     AND indexed.code_hash = route.implementation_code_hash
     AND indexed.status = 'complete'
     AND (
         indexed.address = route.implementation_address OR (
             route.proxy_kind = 'cwia'
             AND route.fixed_implementation
         )
     )
    JOIN verified_function_selectors AS selector
      ON selector.verification_job_id = indexed.verification_job_id
     AND selector.chain_id = indexed.chain_id
     AND selector.address = indexed.address
     AND selector.code_hash = indexed.code_hash
     AND selector.selector = decode(request.selector, 'hex')
), published_diamond_routes AS (
    SELECT request.ordinal, 'diamond_facet'::text AS source,
           route.facet_address AS source_address,
           route.facet_code_hash AS source_code_hash,
           selector.abi_entry,
           request.block_number::numeric AS valid_from_block,
           request.block_number::numeric AS valid_to_block,
           TRUE AS selector_scoped,
           selector.signature
    FROM request
    JOIN LATERAL (
        SELECT active.facet_address, facet.code_hash AS facet_code_hash
        FROM canonical_diamond_selector_intervals AS active
        JOIN LATERAL (
            SELECT candidate.code_hash
            FROM published_diamond_loupe_snapshots AS snapshot
            JOIN diamond_loupe_facets AS candidate
              ON candidate.snapshot_id = snapshot.id
            WHERE snapshot.chain_id = active.chain_id
              AND snapshot.diamond_address = active.diamond_address
              AND snapshot.block_number <= request.block_number::numeric
              AND snapshot.detection_state = 'confirmed'
              AND candidate.facet_address = active.facet_address
              AND candidate.facet_kind = 'facet'
              AND candidate.code_exists
              AND candidate.code_hash IS NOT NULL
            ORDER BY snapshot.block_number DESC, snapshot.id DESC
            LIMIT 1
        ) AS facet ON TRUE
        WHERE active.chain_id = sqlc.arg('chain_id')::numeric
          AND active.diamond_address = decode(request.address, 'hex')
          AND active.selector = decode(request.selector, 'hex')
          AND (
              active.valid_from_block_number < request.block_number::numeric OR
              (active.valid_from_block_number = request.block_number::numeric AND
               active.valid_from_transaction_index < request.transaction_index)
          )
          AND (
              active.valid_to_block_number IS NULL OR
              active.valid_to_block_number > request.block_number::numeric OR
              (active.valid_to_block_number = request.block_number::numeric AND
               active.valid_to_transaction_index >= request.transaction_index)
          )
        ORDER BY active.valid_from_block_number DESC,
                 active.valid_from_transaction_index DESC,
                 active.valid_from_log_index DESC,
                 active.valid_from_cut_index DESC,
                 active.valid_from_selector_index DESC
        LIMIT 1
    ) AS route ON NOT request.exact_address_only
    JOIN verified_function_selector_sets AS indexed
      ON indexed.chain_id = sqlc.arg('chain_id')::numeric
     AND indexed.address = route.facet_address
     AND indexed.code_hash = route.facet_code_hash
     AND indexed.status = 'complete'
    JOIN verified_function_selectors AS selector
      ON selector.verification_job_id = indexed.verification_job_id
     AND selector.chain_id = indexed.chain_id
     AND selector.address = indexed.address
     AND selector.code_hash = indexed.code_hash
     AND selector.selector = decode(request.selector, 'hex')
), combined AS (
    SELECT * FROM direct_candidates
    UNION
    SELECT * FROM bound_routes
    UNION
    SELECT * FROM published_proxy_routes
    UNION
    SELECT * FROM published_diamond_routes
)
SELECT ranked.ordinal, ranked.source, ranked.source_address,
       ranked.source_code_hash, ranked.abi_entry,
       ranked.valid_from_block::text, ranked.valid_to_block::numeric AS ranked_valid_to_block,
       ranked.selector_scoped, ranked.signature
FROM (
    SELECT combined.*,
           row_number() OVER (
               PARTITION BY combined.ordinal
               ORDER BY CASE combined.source
                            WHEN 'verified' THEN 1
                            WHEN 'code_hash' THEN 2
                            ELSE 3
                        END,
                        combined.signature, combined.source_address,
                        combined.source_code_hash
           ) AS candidate_number
    FROM combined
) AS ranked
WHERE ranked.candidate_number <= sqlc.arg('max_candidate_number')::bigint
ORDER BY ranked.ordinal, ranked.candidate_number;

-- name: QueryValidateTransactionCursor :one
SELECT
    EXISTS (
	    SELECT 1 FROM canonical_blocks AS snapshot
	    WHERE snapshot.chain_id = sqlc.arg('chain_id')::numeric
	      AND snapshot.number = sqlc.arg('number')::numeric
	      AND snapshot.block_hash = sqlc.arg('block_hash')
    )
AND EXISTS (
    SELECT 1
    FROM transaction_inclusions AS inclusion
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = inclusion.chain_id
     AND canonical.number = inclusion.block_number
     AND canonical.block_hash = inclusion.block_hash
    WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric
      AND inclusion.block_number = sqlc.arg('block_number')::numeric
      AND inclusion.block_hash = sqlc.arg('block_hash_2')
      AND inclusion.tx_index = sqlc.arg('tx_index')
      AND inclusion.tx_hash = sqlc.arg('tx_hash')
) AS valid;
