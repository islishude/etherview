-- name: RegisterDeFiSource :exec
INSERT INTO defi_sources(id,chain_id,deployment,protocol,manifest_digest)
VALUES(@id,@chain_id,@deployment,@protocol,@manifest_digest) ON CONFLICT(id) DO NOTHING;

-- name: ClaimDeFiSource :one
UPDATE defi_sources SET lease_token= @lease_token,lease_until=clock_timestamp()+interval '60 seconds'
WHERE id= @id AND failures < 5 AND next_run_at<=clock_timestamp() AND (lease_until IS NULL OR lease_until<clock_timestamp()) RETURNING *;

-- name: FenceDeFiSource :one
SELECT id FROM defi_sources WHERE id= @id AND lease_token= @lease_token AND lease_until>clock_timestamp() FOR UPDATE;

-- name: ReleaseDeFiSource :execrows
UPDATE defi_sources SET lease_token=NULL,lease_until=NULL,next_run_at=clock_timestamp()+make_interval(secs=> @delay_seconds::integer)
WHERE id= @id AND lease_token= @lease_token AND lease_until>clock_timestamp();

-- name: LatestDeFiBlock :one
-- Reuse the most advanced target for this manifest when catching up. A
-- deployment that has reached it can start a new target at the current tip.
WITH targets AS (
 SELECT s.id= @source_id AS own, t.block_number FROM defi_sources s
 JOIN LATERAL (
    SELECT r.block_number FROM defi_runs r
    WHERE r.source_id=s.id AND r.state<>'invalid'
    ORDER BY r.block_number DESC LIMIT 1
 ) t ON true
 WHERE s.chain_id= @chain_id AND s.manifest_digest= @manifest_digest
), progress AS (
 SELECT max(block_number) AS furthest,
        max(CASE WHEN own THEN block_number END) AS previous
 FROM targets
)
SELECT c.number::text AS number,c.block_hash,c.attachment,origin.block_hash AS start_hash
FROM core_coverage_ranges h
JOIN canonical_blocks origin ON origin.chain_id=h.chain_id AND origin.number= @start_block::numeric
JOIN chains ch ON ch.chain_id=h.chain_id AND ch.genesis_hash= @genesis_hash
CROSS JOIN progress p
JOIN canonical_blocks c ON c.chain_id=h.chain_id AND c.number=CASE
 WHEN p.furthest>= @start_block::numeric AND p.furthest>coalesce(p.previous,-1)
 THEN p.furthest ELSE h.range_end END
WHERE h.chain_id= @chain_id AND h.range_start<= @start_block::numeric AND h.range_end>= @start_block::numeric
FOR SHARE OF origin,c NOWAIT;

-- name: DeFiCanonicalBlock :one
SELECT attachment FROM canonical_blocks
WHERE chain_id= @chain_id AND number= @block_number AND block_hash= @block_hash
FOR SHARE;

-- name: ActiveDeFiRun :one
SELECT * FROM defi_runs WHERE source_id= @source_id AND state IN ('seed_instruments','instruments','seed_candidates','candidates','observations');

-- name: InsertDeFiRun :exec
INSERT INTO defi_runs(id,source_id,previous_run,block_number,block_hash,attachment,coverage_start,scan_number,scan_index,instrument_offset,state)
VALUES(@id,@source_id,sqlc.narg(previous_run),@block_number,@block_hash,@attachment,@coverage_start,@scan_number,@scan_index,@instrument_offset,@state);

-- name: InvalidateDeFiRun :exec
UPDATE defi_runs SET state='invalid' WHERE id= @id AND state<>'complete';

-- name: AdvanceDeFiRun :execrows
UPDATE defi_runs SET state= @state,instrument_offset= @instrument_offset,scan_number= @scan_number,scan_index= @scan_index,after_candidate= @after_candidate,
 failure_code=CASE WHEN @failure_code::text='' THEN failure_code ELSE @failure_code::text END,
 published_at=CASE WHEN @state::text IN ('observations','complete') THEN coalesce(published_at,clock_timestamp()) END
WHERE id= @id AND state NOT IN ('complete','invalid');

-- name: InsertDeFiInstrument :exec
INSERT INTO defi_instruments(run_id,address,pool,kind) VALUES(@run_id,@address,@pool,@kind) ON CONFLICT DO NOTHING;

-- name: ListDeFiCandidateLogs :many
SELECT l.raw,i.kind,i.pool FROM logs l
JOIN canonical_blocks c ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
JOIN defi_instruments i ON i.run_id= @run_id AND i.address=l.address
WHERE l.chain_id= @chain_id AND l.block_number>= @start_block::numeric AND l.block_number<= @end_block::numeric
AND (l.block_number,l.log_index)>(@after_number::numeric,@after_index::bigint)
AND l.topic0= @transfer_topic
ORDER BY l.block_number,l.log_index LIMIT 201;

-- name: InsertDeFiCandidate :exec
INSERT INTO defi_candidates(run_id,key,owner,candidate) VALUES(@run_id,@key,@owner,@candidate) ON CONFLICT DO NOTHING;

-- name: ListDeFiCandidates :many
-- Only an already paid withdrawal has immutable settlement facts. A
-- transferred ticket can return to the owner and must be observed again.
WITH pending AS MATERIALIZED (
 SELECT c.run_id,c.key,c.owner,c.candidate FROM defi_candidates c
 WHERE c.run_id= @run_id AND c.observed_at IS NULL
 ORDER BY c.attempted_at,c.key LIMIT 11
)
SELECT c.key,c.candidate,o.position AS settlement
FROM pending c
JOIN defi_runs r ON r.id=c.run_id
LEFT JOIN defi_runs prior ON c.candidate->>'kind'='withdrawal'
 AND prior.id=r.previous_run AND prior.source_id=r.source_id
 AND prior.state='complete' AND prior.coverage_start=r.coverage_start
LEFT JOIN defi_observations o ON o.run_id=prior.id AND o.key=c.key AND o.owner=c.owner
 AND o.state='claimed' AND o.position->>'protocol'='lido'
 AND jsonb_typeof(o.position->'claim')='object';

-- name: DeferDeFiCandidates :exec
UPDATE defi_candidates SET attempted_at=clock_timestamp()
WHERE run_id= @run_id AND key=ANY(@keys::text[]) AND observed_at IS NULL;

-- name: InsertDeFiObservation :exec
WITH recorded AS (
 INSERT INTO defi_observations(run_id,key,owner,state,position) VALUES(@run_id,@key,@owner,@state,@position)
 ON CONFLICT(run_id,key) DO UPDATE SET owner=EXCLUDED.owner,state=EXCLUDED.state,position=EXCLUDED.position
 RETURNING run_id,key
)
UPDATE defi_candidates c SET observed_at=clock_timestamp() FROM recorded r
WHERE c.run_id=r.run_id AND c.key=r.key AND c.observed_at IS NULL;

-- name: ListDeFiPublications :many
-- At most 32 deployments per manifest. Probe their latest targets, then
-- choose the one covering the most deployments, preferring newer ties.
-- A cursor restricts all probes to its immutable publication IDs.
-- Discovery seals all owner partitions. An owner with no candidates has
-- a proven empty set. Any outstanding key keeps the entire owner private.
WITH requested AS MATERIALIZED (
 SELECT s.*, @run_ids::text[] AS pinned, active.id AS ready
 FROM defi_sources s
 LEFT JOIN defi_runs active ON active.source_id=s.id AND active.state='observations'
   AND active.published_at IS NOT NULL AND NOT EXISTS (
     SELECT FROM defi_candidates c WHERE c.run_id=active.id AND c.owner= @owner AND c.observed_at IS NULL
   )
 WHERE s.id=ANY(@source_ids::text[])
), candidates AS (
 SELECT DISTINCT r.block_number
 FROM requested s
 JOIN LATERAL (
    SELECT dr.block_number FROM defi_runs dr
    WHERE dr.source_id=s.id AND (dr.state='complete' OR dr.id=s.ready)
      AND (cardinality(s.pinned)=0 OR dr.id=ANY(s.pinned))
    ORDER BY dr.block_number DESC LIMIT 1
 ) r ON true
), target AS (
 SELECT t.block_number FROM candidates t
 JOIN requested s ON EXISTS (
    SELECT FROM defi_runs dr WHERE dr.source_id=s.id AND (dr.state='complete' OR dr.id=s.ready)
      AND dr.block_number=t.block_number AND (cardinality(s.pinned)=0 OR dr.id=ANY(s.pinned))
 )
 GROUP BY t.block_number ORDER BY count(*) DESC,t.block_number DESC LIMIT 1
)
SELECT s.id AS source_id,s.protocol,s.deployment,s.failure_code AS source_failure,
 COALESCE(r.id,'')::text AS run_id,COALESCE(r.block_number::text,'')::text AS block_number,
 r.block_hash,COALESCE(r.coverage_start::text,'')::text AS coverage_start,
 COALESCE((SELECT max(c.observed_at) FROM defi_candidates c WHERE c.run_id=r.id AND c.owner= @owner),r.published_at)::timestamptz AS published_at,
 CASE WHEN EXISTS (SELECT FROM defi_observations o WHERE o.run_id=r.id AND o.owner= @owner AND o.state IN ('unsupported','unavailable'))
      THEN 'partial' ELSE COALESCE(r.failure_code,'') END::text AS failure_code
FROM requested s
LEFT JOIN LATERAL (
 SELECT dr.* FROM defi_runs dr
 JOIN canonical_blocks c ON c.chain_id=s.chain_id AND c.number=dr.block_number
    AND c.block_hash=dr.block_hash AND c.attachment=dr.attachment
 WHERE dr.source_id=s.id AND (dr.state='complete' OR dr.id=s.ready) AND dr.block_number=(SELECT block_number FROM target)
   AND (cardinality(s.pinned)=0 OR dr.id=ANY(s.pinned))
 ORDER BY dr.published_at DESC,dr.id DESC LIMIT 1
) r ON true
ORDER BY s.protocol,s.deployment;

-- name: DeFiWithdrawalClaim :many
-- The queue indexes request, owner and receiver. A duplicate match is
-- ambiguous even if both receipts happen to report the same amount.
SELECT l.topic3,COALESCE(l.raw->>'data','')::text AS amount,l.tx_hash,l.block_hash,l.log_index
FROM logs l JOIN canonical_blocks c
 ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
WHERE l.chain_id= @chain_id AND l.address= @queue AND l.topic0= @signature
 AND l.topic1= @request AND l.topic2= @owner AND l.block_number BETWEEN @start_block AND @end_block
LIMIT 2;

-- name: ListDeFiPositions :many
WITH portfolio AS (
 SELECT o.run_id, o.key, s.protocol, s.deployment,
   CASE o.position->>'kind'
     WHEN 'liquidity-nft' THEN 'liquidity'
     WHEN 'supply' THEN 'lending'
     WHEN 'borrow' THEN 'lending'
     ELSE o.position->>'kind'
   END AS category,
   CASE
     WHEN o.state IN ('unsupported','unavailable') THEN 'unresolved'
     WHEN o.state='claimable' AND o.position->>'kind'='withdrawal' THEN 'claimable'
     WHEN o.position->'range'->>'in_range'='false' THEN 'out_of_range'
     ELSE ''
   END AS attention
 FROM defi_observations o
 JOIN defi_runs r ON r.id=o.run_id JOIN defi_sources s ON s.id=r.source_id
 JOIN canonical_blocks c ON c.chain_id=s.chain_id AND c.number=r.block_number AND c.block_hash=r.block_hash AND c.attachment=r.attachment
 WHERE o.run_id=ANY(@run_ids::text[]) AND o.owner= @owner AND o.state<>'closed' AND r.state IN ('observations','complete')
), totals AS (
 SELECT count(DISTINCT protocol) AS protocols, count(*) AS positions,
   count(*) FILTER (WHERE category='liquidity') AS liquidity,
   count(*) FILTER (WHERE category='lending') AS lending,
   count(*) FILTER (WHERE category='staking') AS staking,
   count(*) FILTER (WHERE category='withdrawal') AS withdrawal,
   count(*) FILTER (WHERE attention='out_of_range') AS out_of_range,
   count(*) FILTER (WHERE attention='claimable') AS claimable,
   count(*) FILTER (WHERE attention='unresolved') AS unresolved
 FROM portfolio
), selected AS (
 SELECT run_id,key,protocol,deployment FROM portfolio
 WHERE (@position_filter::text='' OR category= @position_filter OR attention= @position_filter)
 AND (protocol,deployment,key)>(@after_protocol::text,@after_deployment::text,@after_key::text)
 ORDER BY protocol,deployment,key LIMIT @row_limit
)
SELECT totals.*, o.position, COALESCE(p.protocol,'')::text AS protocol,
 COALESCE(p.deployment,'')::text AS deployment, COALESCE(p.key,'')::text AS key
FROM totals LEFT JOIN selected p ON true
LEFT JOIN defi_observations o ON o.run_id=p.run_id AND o.key=p.key
ORDER BY p.protocol,p.deployment,p.key;

-- name: FailDeFiSource :execrows
UPDATE defi_sources SET failure_code= @failure_code,failures=failures+1,lease_token=NULL,lease_until=NULL,next_run_at=clock_timestamp()+interval '30 seconds'
WHERE id= @id AND lease_token= @lease_token AND lease_until>clock_timestamp();

-- name: ClearDeFiSourceFailure :exec
UPDATE defi_sources SET failure_code='',failures=0 WHERE id= @id AND lease_token= @lease_token AND lease_until>clock_timestamp();

-- name: LastDeFiRun :one
SELECT r.id,r.block_hash,r.block_number,r.instrument_offset,
 (r.failure_code<>'' OR EXISTS (
    SELECT FROM defi_observations o WHERE o.run_id=r.id AND o.state IN ('unsupported','unavailable')
 ))::boolean AS partial
FROM defi_runs r WHERE r.source_id= @source_id AND r.state='complete'
ORDER BY r.block_number DESC,r.published_at DESC,r.id DESC LIMIT 1 FOR SHARE OF r;

-- name: ListDeFiSeedInstruments :many
SELECT address,pool,kind FROM defi_instruments WHERE run_id= @run_id AND address> @after_address ORDER BY address LIMIT 201;

-- name: ListDeFiSeedCandidates :many
SELECT c.key,c.owner,c.candidate FROM defi_candidates c
JOIN defi_observations o ON o.run_id=c.run_id AND o.key=c.key AND o.state<>'closed'
WHERE c.run_id= @previous_run AND c.key> @after_key
AND EXISTS (SELECT 1 FROM defi_instruments i WHERE i.run_id= @run_id AND encode(i.address,'hex')=lower(substring(c.candidate->>'contract' FROM 3)))
ORDER BY c.key LIMIT 201;

-- name: EmitDeFiPublication :exec
INSERT INTO runtime_events(chain_id,event_type,payload)
VALUES(@chain_id,'status',jsonb_build_object('reason','defi_publication','deployment',@deployment::text,'block_number',@block_number::text));

-- name: CountDeFiBlockPublications :one
SELECT count(*) FROM defi_runs WHERE source_id= @source_id AND block_hash= @block_hash AND attachment= @attachment AND state='complete';
