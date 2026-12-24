-- name: AnalyticsWriteDeleteDirty :execrows
DELETE FROM chart_rollup_dirty_hours
WHERE chain_id = sqlc.arg('chain_id')::numeric AND bucket_start = sqlc.arg('bucket_start') AND generation = sqlc.arg('generation');

-- name: AnalyticsWriteNextDirty :one
-- An open hour is never a retry. Finality or a prepend can make it eligible
-- without a new job. Also drain orphan-only hours with no canonical inputs.
SELECT d.bucket_start, d.generation
FROM chart_rollup_dirty_hours d
LEFT JOIN chart_source_hours h USING (chain_id,bucket_start)
LEFT JOIN chart_source_blocks parent ON parent.chain_id=d.chain_id AND parent.block_number=h.first_block-1
WHERE d.chain_id=sqlc.arg('chain_id')::numeric
  AND (h.first_block IS NULL OR (
      (h.first_block=0 OR parent.bucket_start<d.bucket_start)
      AND d.bucket_start < (
          SELECT tip.bucket_start FROM chain_finality f
          JOIN chart_source_blocks tip ON tip.chain_id=f.chain_id
           AND tip.block_number=f.finalized_number AND tip.block_hash=f.finalized_hash
          WHERE f.chain_id=d.chain_id)))
ORDER BY d.bucket_start DESC
LIMIT 1
FOR UPDATE OF d SKIP LOCKED;

-- name: AnalyticsWriteRecomputeRollup :execrows
-- The selected successor closes the hour, even when it has no stage results.
-- Each aggregate must cover every selected input position in this hour.
WITH bounds AS MATERIALIZED (
    SELECT h.*, successor.block_hash AS successor_hash, successor.attachment AS successor_attachment,
           after_hour.bucket_start AS successor_hour
    FROM chart_source_hours h
    JOIN chain_finality f ON f.chain_id=h.chain_id AND f.finalized_number>h.last_block
    JOIN canonical_blocks successor ON successor.chain_id=h.chain_id AND successor.number=h.last_block+1
    JOIN chart_source_blocks after_hour ON after_hour.chain_id=h.chain_id
        AND after_hour.block_number=successor.number AND after_hour.block_hash=successor.block_hash
        AND after_hour.bucket_start>h.bucket_start
    WHERE h.chain_id=sqlc.arg('chain_id')::numeric AND h.bucket_start=sqlc.arg('bucket_start')::timestamptz
      AND h.block_count=h.last_block-h.first_block+1
), missing AS MATERIALIZED (
    SELECT rule.*
    FROM bounds h CROSS JOIN chart_metric_rules rule
    WHERE NOT EXISTS (
        SELECT FROM chart_hourly_rollups r
        WHERE r.chain_id=h.chain_id AND r.metric=rule.metric AND r.rule_version=rule.rule_version
          AND r.bucket_start=h.bucket_start)
), sources AS (
    -- Scan each input once, regardless of the number of missing metrics.
    SELECT h.chain_id, h.first_block, h.last_block, v.stage, v.stage_version
    FROM bounds h CROSS JOIN (SELECT DISTINCT stage, stage_version FROM missing) v
), inputs AS (
    SELECT src.*, c.number, c.block_hash
    FROM sources src
    JOIN canonical_blocks c ON c.chain_id=src.chain_id AND c.number BETWEEN src.first_block AND src.last_block
    JOIN current_block_stage_results r ON r.chain_id=c.chain_id AND r.block_number=c.number
      AND r.block_hash=c.block_hash AND r.stage=src.stage AND r.stage_version=src.stage_version AND r.state='complete'
), execution AS (
    SELECT count(*) AS samples, sum(s.transaction_count) AS txs,
           coalesce(sum(s.transaction_count) FILTER (WHERE s.block_interval_seconds IS NOT NULL),0) AS timed,
           CASE WHEN count(s.failed_transaction_count)=count(*) THEN sum(s.failed_transaction_count) END AS failed,
           CASE WHEN count(s.contract_creation_count)=count(*) THEN sum(s.contract_creation_count) END AS creations, sum(s.gas_used) AS gas_used, sum(s.gas_limit) AS gas_limit,
           coalesce(sum(s.block_interval_seconds),0) AS seconds, count(s.block_interval_seconds) AS intervals,
           coalesce(sum(s.base_fee_per_gas),0) AS base_fees, count(s.base_fee_per_gas) AS base_samples,
           CASE WHEN count(s.execution_gas_fee_wei)=count(*) THEN sum(s.execution_gas_fee_wei) END AS execution_fees, CASE WHEN count(s.priority_fee_wei)=count(*) THEN sum(s.priority_fee_wei) END AS priority_fees,
           coalesce(sum(s.burned_wei),0) AS burned, coalesce(sum(s.blob_gas_used),0) AS blob_gas,
           coalesce(sum(s.blob_base_fee_per_gas),0) AS blob_fees, count(s.blob_base_fee_per_gas) AS blob_samples,
           coalesce(sum(s.blob_burned_wei),0) AS blob_burned
    FROM inputs i JOIN block_statistics s ON s.chain_id=i.chain_id AND s.block_number=i.number
        AND s.block_hash=i.block_hash
    WHERE i.stage='stats'
), transfers AS (
    SELECT (SELECT count(*) FROM inputs WHERE stage='token') AS samples,
           count(*) FILTER (WHERE e.standard='erc20') AS erc20,
           count(*) FILTER (WHERE e.standard IN ('erc721','erc1155')) AS nft
    FROM inputs i JOIN token_events e ON e.chain_id=i.chain_id AND e.block_number=i.number
        AND e.block_hash=i.block_hash
    WHERE i.stage='token' AND e.event_kind IN ('transfer','mint','burn')
)
INSERT INTO chart_hourly_rollups (
    chain_id, metric, rule_version, bucket_start, stage, stage_version, from_block, to_block, block_count,
    successor_hash, successor_attachment, successor_hour, numerator, denominator
)
SELECT h.chain_id, m.metric, m.rule_version, h.bucket_start, m.stage, m.stage_version,
       h.first_block, h.last_block, h.block_count, h.successor_hash, h.successor_attachment,
       h.successor_hour, value.numerator, value.denominator
FROM bounds h
LEFT JOIN execution s ON s.samples=h.block_count
LEFT JOIN transfers t ON t.samples=h.block_count
CROSS JOIN LATERAL (VALUES
    ('transactions', s.txs, NULL::numeric),
    ('failed-transactions', s.failed, NULL::numeric),
    ('average-tps', s.timed, s.seconds),
    ('erc20-transfers', t.erc20, NULL::numeric),
    ('nft-transfers', t.nft, NULL::numeric),
    ('contract-creations', s.creations, NULL::numeric),
    ('blocks', s.samples, NULL::numeric),
    ('average-block-time', s.seconds, s.intervals),
    ('gas-used', s.gas_used, NULL::numeric),
    ('gas-utilization', 100*s.gas_used, s.gas_limit),
    ('average-base-fee', s.base_fees, s.base_samples),
    ('execution-fees', s.execution_fees, NULL::numeric),
    ('average-transaction-fee', s.execution_fees, s.txs),
    ('priority-fees', s.priority_fees, NULL::numeric),
    ('burned-fees', s.burned, NULL::numeric),
    ('blob-gas-used', s.blob_gas, NULL::numeric),
    ('average-blob-base-fee', s.blob_fees, s.blob_samples),
    ('blob-burned-fees', s.blob_burned, NULL::numeric)
) AS value(metric,numerator,denominator)
JOIN missing m ON m.metric=value.metric
WHERE value.numerator IS NOT NULL;

-- name: AnalyticsWriteRefreshBackfill :exec
INSERT INTO chart_rollup_backfill AS current(chain_id,available_from,available_to,next_block,target_start_block,completed_blocks,total_blocks,complete)
SELECT sqlc.arg('chain_id')::numeric,
    (SELECT min(bucket_start) FROM chart_hourly_rollups WHERE chain_id=sqlc.arg('chain_id')::numeric),
    (SELECT successor_hour FROM chart_hourly_rollups WHERE chain_id=sqlc.arg('chain_id')::numeric ORDER BY bucket_start DESC LIMIT 1),
    (SELECT block_number FROM chart_source_blocks WHERE chain_id=sqlc.arg('chain_id')::numeric AND NOT ready ORDER BY block_number LIMIT 1),
    (SELECT configured_start FROM core_index_configuration WHERE chain_id=sqlc.arg('chain_id')::numeric),
    COALESCE(t.completed_blocks,0),COALESCE(t.total_blocks,0),
    COALESCE(t.completed_blocks=t.total_blocks,false)
FROM (SELECT 1) singleton
LEFT JOIN chart_source_totals t ON t.chain_id=sqlc.arg('chain_id')::numeric
ON CONFLICT(chain_id) DO UPDATE SET available_from=EXCLUDED.available_from,available_to=EXCLUDED.available_to,
    next_block=EXCLUDED.next_block,target_start_block=EXCLUDED.target_start_block,
    completed_blocks=EXCLUDED.completed_blocks,total_blocks=EXCLUDED.total_blocks,complete=EXCLUDED.complete,updated_at=now()
WHERE ROW(current.available_from,current.available_to,current.next_block,current.target_start_block,current.completed_blocks,current.total_blocks,current.complete)
    IS DISTINCT FROM ROW(EXCLUDED.available_from,EXCLUDED.available_to,EXCLUDED.next_block,EXCLUDED.target_start_block,EXCLUDED.completed_blocks,EXCLUDED.total_blocks,EXCLUDED.complete);

-- name: AnalyticsWriteReconcile :exec
SELECT reconcile_chart_sources(sqlc.arg('chain_id')::numeric);

-- name: AnalyticsWriteRollupLock :one
SELECT pg_try_advisory_xact_lock(hashtextextended('chart-rollup:' || sqlc.arg('chain_id'), 0));

-- name: AnalyticsWriteRollupMetrics :one
SELECT COALESCE(d.dirty_hours,0)::bigint AS count,
       COALESCE(extract(epoch FROM (sqlc.arg('now')::timestamptz -
           (SELECT dirtied_at FROM chart_rollup_dirty_hours WHERE chain_id=sqlc.arg('chain_id')::numeric ORDER BY dirtied_at LIMIT 1))),0)::double precision AS oldest_dirty_seconds,
       COALESCE(b.completed_blocks*100.0/NULLIF(b.total_blocks,0),0)::double precision AS backfill_percent
FROM (SELECT 1) singleton
LEFT JOIN chart_rollup_backfill b ON b.chain_id=sqlc.arg('chain_id')::numeric
LEFT JOIN chart_dirty_totals d ON d.chain_id=sqlc.arg('chain_id')::numeric;
