-- name: BlockCountdownBasis :one
WITH tip AS (
    SELECT number
    FROM canonical_blocks
    WHERE chain_id = sqlc.arg('chain_id')::numeric
    ORDER BY number DESC
    LIMIT 1
), tip_coverage AS (
    SELECT configuration.configured_start,
           coverage.range_start, coverage.range_end
    FROM tip
    JOIN core_index_configuration AS configuration
      ON configuration.chain_id = sqlc.arg('chain_id')::numeric
    JOIN core_coverage_ranges AS coverage
      ON coverage.chain_id = configuration.chain_id
     AND coverage.range_start <= tip.number
     AND coverage.range_end >= tip.number
    ORDER BY coverage.range_start DESC
    LIMIT 1
), recent AS (
    SELECT block.number, block.timestamp, block.hash
    FROM blocks AS block
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = block.chain_id
     AND canonical.number = block.number
     AND canonical.block_hash = block.hash
    CROSS JOIN tip
    CROSS JOIN tip_coverage AS coverage
    WHERE block.chain_id = sqlc.arg('chain_id')::numeric
      AND block.number >= coverage.range_start
      AND block.number <= tip.number
    ORDER BY block.number DESC
    LIMIT 128
), current_sample AS (
    SELECT number, timestamp, hash FROM recent ORDER BY number DESC LIMIT 1
), anchor AS (
    SELECT number, timestamp, hash FROM recent ORDER BY number ASC LIMIT 1
), sample_count AS (
    SELECT count(*) AS value FROM recent
)
SELECT current_sample.number::text, current_sample.timestamp::text,
       anchor.number::text, anchor.timestamp::text,
       sample_count.value::text, coverage.configured_start::text,
       coverage.range_start::text, coverage.range_end::text,
       current_sample.hash AS tip_hash, anchor.hash AS anchor_hash
FROM current_sample
CROSS JOIN anchor
CROSS JOIN sample_count
CROSS JOIN tip_coverage AS coverage;

-- name: BlockByTimeBefore :one
SELECT
    block.number::text AS block_number,
    block.hash AS block_hash,
    block.timestamp::text AS block_timestamp
FROM blocks AS block
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = block.chain_id
 AND canonical.number = block.number
 AND canonical.block_hash = block.hash
WHERE block.chain_id = sqlc.arg('chain_id')::text::numeric
  AND block.timestamp <= sqlc.arg('timestamp')::text::numeric
ORDER BY block.timestamp DESC, block.number DESC, block.hash DESC
LIMIT 1;

-- name: BlockByTimeAfter :one
SELECT
    block.number::text AS block_number,
    block.hash AS block_hash,
    block.timestamp::text AS block_timestamp
FROM blocks AS block
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = block.chain_id
 AND canonical.number = block.number
 AND canonical.block_hash = block.hash
WHERE block.chain_id = sqlc.arg('chain_id')::text::numeric
  AND block.timestamp >= sqlc.arg('timestamp')::text::numeric
ORDER BY block.timestamp ASC, block.number ASC, block.hash ASC
LIMIT 1;
