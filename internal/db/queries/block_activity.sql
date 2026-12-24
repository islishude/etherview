-- name: BeneficiaryBlocksAsc :many
SELECT
    block.number::text AS block_number,
    block.hash AS block_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner
FROM blocks AS block
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = block.chain_id
 AND canonical.number = block.number
 AND canonical.block_hash = block.hash
WHERE block.chain_id = sqlc.arg('chain_id')::text::numeric
  AND lower(block.miner_text) = sqlc.arg('miner')::text
  AND block.number BETWEEN sqlc.arg('from_block')::text::numeric AND sqlc.arg('to_block')::text::numeric
ORDER BY block.number ASC, block.hash ASC
LIMIT sqlc.arg('limit')::bigint;

-- name: BeneficiaryBlocksDesc :many
SELECT
    block.number::text AS block_number,
    block.hash AS block_hash,
    block.timestamp::text AS block_timestamp,
    block.miner_text AS miner
FROM blocks AS block
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = block.chain_id
 AND canonical.number = block.number
 AND canonical.block_hash = block.hash
WHERE block.chain_id = sqlc.arg('chain_id')::text::numeric
  AND lower(block.miner_text) = sqlc.arg('miner')::text
  AND block.number BETWEEN sqlc.arg('from_block')::text::numeric AND sqlc.arg('to_block')::text::numeric
ORDER BY block.number DESC, block.hash DESC
LIMIT sqlc.arg('limit')::bigint;

-- name: BlockActivityCounts :one
-- One statement pins Core and both publications to the same canonical hash.
-- A missing observation or a head behind the selected tip cannot prove a future height.
SELECT coalesce(status.latest_number >= coverage.range_end
                AND sqlc.arg('number')::text::numeric > status.latest_number, false)::boolean AS future,
       c.block_hash,
       (SELECT count(*)::text FROM transaction_inclusions i
        WHERE i.chain_id=c.chain_id AND i.block_number=c.number AND i.block_hash=c.block_hash) AS transactions,
       COALESCE(tr.state, 'pending')::text AS trace_state,
       COALESCE(tok.state, 'pending')::text AS token_state,
       (SELECT count(*)::text FROM canonical_normalized_traces t
        WHERE tr.state='complete' AND t.chain_id=c.chain_id AND t.block_number=c.number
          AND t.block_hash=c.block_hash AND t.depth>0) AS internal_count,
       transfers.erc20_count, transfers.erc721_count, transfers.erc1155_count
FROM core_coverage_ranges coverage
LEFT JOIN sync_runtime_status status USING (chain_id)
LEFT JOIN canonical_blocks c ON c.chain_id=coverage.chain_id
 AND c.number=sqlc.arg('number')::text::numeric
 AND c.number BETWEEN coverage.range_start AND coverage.range_end
LEFT JOIN published_block_stage_results tr ON tr.chain_id=c.chain_id AND tr.block_number=c.number
 AND tr.block_hash=c.block_hash AND tr.stage='trace' AND tr.stage_version=sqlc.arg(trace_version)::integer
LEFT JOIN published_block_stage_results tok ON tok.chain_id=c.chain_id AND tok.block_number=c.number
 AND tok.block_hash=c.block_hash AND tok.stage='token' AND tok.stage_version=sqlc.arg(token_version)::integer
CROSS JOIN LATERAL (
    SELECT count(*) FILTER (WHERE e.standard='erc20')::text AS erc20_count,
           count(*) FILTER (WHERE e.standard='erc721')::text AS erc721_count,
           count(*) FILTER (WHERE e.standard='erc1155')::text AS erc1155_count
    FROM token_events e
    WHERE tok.state='complete' AND e.chain_id=c.chain_id AND e.block_number=c.number
      AND e.block_hash=c.block_hash AND e.event_kind IN ('transfer','mint','burn')
) transfers
WHERE coverage.chain_id=sqlc.arg(chain_id)::numeric;
