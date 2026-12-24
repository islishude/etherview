-- name: ListAnalyticsSnapshots :many
SELECT rule.metric,rule.rule_version::text AS rule_version, canonical.number::text AS block_number, canonical.block_hash,
       rollup.successor_hour AS completed_to,
       (SELECT min(first.bucket_start)::timestamptz FROM chart_hourly_rollups first
         WHERE first.chain_id=rollup.chain_id AND first.metric=rule.metric
           AND first.rule_version=rule.rule_version) AS available_from
FROM chart_metric_rules rule
CROSS JOIN LATERAL (
    SELECT r.chain_id, r.to_block, r.successor_hour
    FROM chart_hourly_rollups r
    WHERE r.chain_id=sqlc.arg('chain_id')::numeric
      AND r.metric=rule.metric AND r.rule_version=rule.rule_version
    ORDER BY r.bucket_start DESC LIMIT 1
) rollup
JOIN canonical_blocks AS canonical
  ON canonical.chain_id=rollup.chain_id AND canonical.number=rollup.to_block
WHERE rule.metric=ANY(sqlc.arg('metrics')::text[]);

-- name: GetAnalyticsCoverage :one
SELECT backfill.available_from,
       backfill.available_to,
       ((totals.total_blocks>0 AND totals.total_blocks=totals.completed_blocks AND NOT EXISTS (
           SELECT FROM chart_rollup_dirty_hours dirty
           JOIN chain_finality f ON f.chain_id=dirty.chain_id
           JOIN chart_source_blocks tip ON tip.chain_id=f.chain_id AND tip.block_number=f.finalized_number
           WHERE dirty.chain_id=totals.chain_id AND dirty.bucket_start<tip.bucket_start
       )) IS TRUE)::boolean AS complete,
       COALESCE((SELECT dirty_hours FROM chart_dirty_totals WHERE chain_id=sqlc.arg('chain_id')::numeric),0)::text AS dirty_hours,
       CASE
           WHEN COALESCE(totals.total_blocks, 0) = 0 THEN '0'::text
           ELSE trim(trailing '.' FROM trim(trailing '0' FROM
               round(totals.completed_blocks::numeric * 100 / totals.total_blocks, 18)::text
           ))::text
       END AS progress
FROM (SELECT 1) AS singleton
LEFT JOIN chart_source_totals totals ON totals.chain_id=sqlc.arg('chain_id')::numeric
LEFT JOIN chart_rollup_backfill AS backfill
  ON backfill.chain_id = sqlc.arg('chain_id')::numeric;

-- name: ListAnalyticsHours :many
-- Each series has its own bounds, including in a single overview query.
WITH windows AS (
    SELECT unnest(sqlc.arg('metrics')::text[]) AS metric,
           unnest(sqlc.arg('starts')::timestamptz[]) AS from_time,
           unnest(sqlc.arg('ends')::timestamptz[]) AS to_time
), ranges AS MATERIALIZED (
    SELECT w.*, rule.rule_version FROM windows w JOIN chart_metric_rules rule USING(metric)
), hours AS (
    SELECT r.metric, r.bucket_start, r.from_block, r.to_block, r.numerator, r.denominator
    FROM ranges w JOIN chart_hourly_rollups r USING(metric,rule_version)
    WHERE r.chain_id=sqlc.arg('chain_id')::numeric
      AND r.bucket_start>=w.from_time AND r.bucket_start<w.to_time
    UNION ALL
    -- Only expand the requested part of a proven blockless interval.
    SELECT r.metric, generate_series(greatest(r.bucket_start+interval '1 hour',w.from_time),
                           least(r.successor_hour,w.to_time)-interval '1 hour',
                           interval '1 hour') AS bucket_start,
           r.to_block, r.to_block+1, 0, 0
    FROM ranges w JOIN chart_hourly_rollups r USING(metric,rule_version)
    WHERE r.chain_id=sqlc.arg('chain_id')::numeric
      AND r.successor_hour-r.bucket_start>interval '1 hour'
      AND r.successor_hour>w.from_time AND r.bucket_start<w.to_time
), requested AS (
    SELECT metric, date_trunc(sqlc.arg('bucket_interval')::text,bucket_start,'UTC')::timestamptz AS bucket_start,
           from_block, to_block, numerator, denominator
    FROM hours
)
SELECT metric, bucket_start, count(*) AS source_hours,
       min(from_block)::text AS from_block, max(to_block)::text AS to_block,
       sum(numerator)::text AS numerator, coalesce(sum(denominator),0)::text AS denominator
FROM requested
GROUP BY metric,bucket_start
ORDER BY metric,bucket_start;
