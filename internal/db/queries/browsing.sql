-- name: BrowsingStatus :one
WITH origin AS (
    SELECT COALESCE(sqlc.narg(requested_from)::numeric, (SELECT configured_start FROM core_index_configuration
                     WHERE chain_id=sqlc.arg(chain_id)::numeric),0) AS requested,
           CASE WHEN sqlc.arg(stage)::text = 'core' OR sqlc.arg(position_list)::boolean THEN
               (SELECT range_start FROM core_coverage_ranges WHERE chain_id=sqlc.arg(chain_id)::numeric)
           END AS connected
), bounds AS (
    -- A continuation can retain an older, narrower interval after backfill.
    -- Keep measuring missing history relative to the requested history, even on later pages.
    SELECT CASE WHEN sqlc.arg(position_list)::boolean THEN
               GREATEST(connected, requested, sqlc.narg(from_block)::numeric)
           ELSE COALESCE(sqlc.narg(from_block)::numeric, connected, requested) END AS first_block,
           sqlc.arg(to_block)::numeric AS last_block, requested
    FROM origin
), coverage AS (
    SELECT COALESCE(CASE WHEN sqlc.arg(stage)::text='core' THEN
        (SELECT nummultirange(numrange(range_start,range_end+1,'[)')) FROM core_coverage_ranges
         WHERE chain_id=sqlc.arg(chain_id)::numeric)
      ELSE (SELECT covered FROM browsing_coverage
        WHERE chain_id=sqlc.arg(chain_id)::numeric AND stage=sqlc.arg(stage)::text
          AND stage_version=sqlc.arg(stage_version)::integer
          AND configuration_digest=sqlc.arg(configuration_digest)::text) END, '{}'::nummultirange) AS covered
)
SELECT first_block::text AS from_block,
       -- Both sources use browsing_revision_seq in the same serialized drain.
       -- Separate seeks keep each lookup on the stage revision index.
       GREATEST((SELECT revision FROM browsing_blocks
           WHERE chain_id=sqlc.arg(chain_id)::numeric AND stage=sqlc.arg(stage)::text
             AND stage_version=sqlc.arg(stage_version)::integer
             AND block_number BETWEEN first_block AND last_block
           ORDER BY revision DESC LIMIT 1),
           CASE WHEN sqlc.arg(stage)::text <> 'core' THEN
               (SELECT revision FROM browsing_blocks
                WHERE chain_id=sqlc.arg(chain_id)::numeric AND stage='core' AND stage_version=1
                  AND block_number BETWEEN first_block AND last_block
                ORDER BY revision DESC LIMIT 1)
           END,0)::text AS revision,
       CASE WHEN first_block > last_block THEN 'pending'
            WHEN covered @> numrange(first_block, last_block + 1, '[)')
                 AND (NOT sqlc.arg(position_list)::boolean OR first_block = requested) THEN 'complete'
            WHEN covered && nummultirange(numrange(first_block, last_block + 1, '[)')) THEN 'partial'
            ELSE 'pending' END::text AS state
FROM bounds CROSS JOIN coverage;
