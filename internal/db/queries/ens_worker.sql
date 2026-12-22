-- name: ListENSSyncSchedulableCandidates :many
SELECT c.*, j.id AS previous_job_id,
 COALESCE(j.state='complete' AND ens_sync_job_current(j.id),false)::boolean AS refresh_only
FROM ens_sync_candidates c JOIN ens_sync_progress p ON p.source_id=c.source_id
LEFT JOIN ens_sync_jobs j ON j.source_id=c.source_id AND j.candidate_id=c.id AND j.generation=c.requested_generation
WHERE c.source_id= @source_id AND p.state NOT IN ('halted','unsupported') AND p.target_hash IS NOT NULL
AND (j.id IS NULL OR NOT ens_sync_job_current(j.id) OR (j.state='complete' AND c.refresh_at<=clock_timestamp()))
ORDER BY row_number() OVER(PARTITION BY c.direction ORDER BY COALESCE(c.refresh_at,c.discovered_at),c.id),c.id LIMIT @row_limit;

-- name: GetENSSyncCandidateByID :one
SELECT * FROM ens_sync_candidates WHERE source_id= @source_id AND id= @candidate_id;

-- name: GetENSSyncWorkerJob :one
SELECT j.*,c.direction,c.lookup_key,c.coin_type,b.number,b.block_time
FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.source_id=j.source_id AND c.id=j.candidate_id
JOIN ens_sync_blocks b ON b.source_id=j.source_id AND b.hash=j.target_hash
WHERE j.source_id= @source_id AND j.id= @job_id;

-- name: ListENSSyncLatestContractDependencies :many
SELECT p.* FROM ens_sync_projections p JOIN ens_sync_blocks b ON b.source_id=p.source_id AND b.hash=p.block_hash AND b.canonical
WHERE p.source_id= @source_id AND p.deployment= @deployment AND p.kind='lifecycle' AND p.key= @key
ORDER BY p.revision DESC LIMIT 1;

-- name: ListENSSyncJobDependencies :many
SELECT p.* FROM ens_sync_job_dependencies d JOIN ens_sync_projections p
ON p.source_id=d.source_id AND p.kind=d.kind AND p.key=d.key AND p.revision=d.revision
WHERE d.source_id= @source_id AND d.job_id= @job_id ORDER BY d.kind,d.key LIMIT 256;

-- name: GetENSSyncPreviousProjectionObservation :one
SELECT o.job_id, o.source_revision, o.deployment, o.outcome, o.name, o.address, o.resolver,
       o.reverse_resolver, clock_timestamp()::timestamptz AS sampled_at
FROM ens_sync_observations o JOIN ens_sync_jobs j ON j.id=o.job_id
WHERE o.source_id= @source_id AND o.candidate_id= @candidate_id AND o.evidence='projection' AND j.state='complete'
AND NOT EXISTS(SELECT 1 FROM ens_sync_job_dependencies d JOIN ens_sync_projections f
 ON f.source_id=d.source_id AND f.kind=d.kind AND f.key=d.key AND f.revision=d.revision
 JOIN ens_sync_blocks b ON b.source_id=f.source_id AND b.hash=f.block_hash
 WHERE d.source_id=o.source_id AND d.job_id=o.job_id AND (NOT b.canonical OR EXISTS(
  SELECT 1 FROM ens_sync_projections newer JOIN ens_sync_blocks nb ON nb.source_id=newer.source_id AND nb.hash=newer.block_hash AND nb.canonical
  WHERE newer.source_id=d.source_id AND newer.kind=d.kind AND newer.key=d.key AND newer.revision>d.revision)))
ORDER BY o.id DESC LIMIT 1;

-- name: RefreshENSSyncCandidate :one
UPDATE ens_sync_candidates SET requested_generation=requested_generation+1,refresh_at=NULL
WHERE source_id= @source_id AND id= @candidate_id AND requested_generation= @expected_generation
RETURNING requested_generation;
