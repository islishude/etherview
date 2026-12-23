-- name: VerifyV2SubmitJob :one
INSERT INTO verification_jobs (
    id, kind, language, catalog_language, compiler_version, compiler_platform,
    catalog_generation_id,
    compiler_digest, executor_kind, execution_policy, executor_digest,
    chain_id, address, code_hash, block_hash,
    request, request_payload, request_digest, max_attempts, admission_principal
) VALUES (
    sqlc.arg('id')::uuid, sqlc.arg('kind'), sqlc.narg('language'), sqlc.narg('catalog_language'), sqlc.narg('compiler_version'), sqlc.narg('compiler_platform'), sqlc.narg('catalog_generation_id'), sqlc.arg('compiler_digest'), NULL, NULL, NULL,
    sqlc.narg('chain_id')::numeric, sqlc.arg('address'), sqlc.arg('code_hash'), sqlc.arg('block_hash'), sqlc.arg('request')::jsonb, sqlc.arg('request_payload'), sqlc.arg('request_digest'), sqlc.arg('max_attempts'), sqlc.arg('admission_principal')
)
ON CONFLICT (admission_principal, request_digest) WHERE status IN ('queued', 'running', 'succeeded') OR kind IN ('sourcify','sourcify_from_etherscan')
DO NOTHING
RETURNING id::text, kind, language, compiler_version, compiler_platform,
          catalog_generation_id, compiler_digest, executor_kind,
          execution_policy, executor_digest, request_payload, request_digest,
          status, outcome_kind, outcome, error_code, attempt_count,
          max_attempts, created_at, updated_at;

-- name: VerifyV2FindActiveJobByDigest :one
SELECT id::text, kind, language, compiler_version, compiler_platform,
       catalog_generation_id, compiler_digest, executor_kind,
       execution_policy, executor_digest, COALESCE((SELECT input.payload FROM verification_import_inputs input WHERE input.job_id = verification_jobs.id), request_payload)::bytea AS request_payload, request_digest,
       status, outcome_kind, outcome, error_code, attempt_count,
       max_attempts, created_at, updated_at
FROM verification_jobs
WHERE request_digest = sqlc.arg('request_digest')::bytea AND admission_principal=sqlc.arg(admission_principal)
  AND (status IN ('queued', 'running', 'succeeded') OR kind IN ('sourcify','sourcify_from_etherscan'))
ORDER BY created_at, id
LIMIT 1;

-- name: VerifyV2ClaimRunnable :one
WITH exhausted AS (
    UPDATE verification_jobs
    SET status = 'failed', error_code = CASE
          WHEN EXISTS (SELECT FROM sourcify_dispatches d WHERE d.job_id=verification_jobs.id)
          THEN 'sourcify_outcome_unknown' ELSE 'attempts_exhausted' END,
        leased_by = NULL, lease_token = NULL, lease_expires_at = NULL,
        updated_at = clock_timestamp()
    WHERE id = (
        SELECT id FROM verification_jobs
        WHERE (status = 'queued' OR (status = 'running' AND lease_expires_at <= clock_timestamp()))
          AND ((kind = 'sourcify_import' AND language IS NULL) OR kind = 'proxy' OR
              (kind IN ('sourcify','sourcify_from_etherscan') AND sqlc.arg(sourcify_enabled)::boolean
               AND NOT EXISTS (SELECT FROM sourcify_dispatches d WHERE d.job_id=verification_jobs.id
                 AND sqlc.arg(upstream)::text<>'' AND d.upstream<>sqlc.arg(upstream)))
               OR (sqlc.arg('solidity_enabled')::boolean AND language IN ('solidity', 'yul'))
               OR (sqlc.arg('geas_enabled')::boolean AND language = 'geas')
               OR (sqlc.arg('vyper_enabled')::boolean AND language = 'vyper')
               OR (sqlc.arg('vyper_prepared_enabled')::boolean AND language = 'vyper' AND compiler_digest IS NOT NULL AND executor_kind = 'node_vyper_wasm_v1'))
          AND (attempt_count >= max_attempts OR poll_recovery_used)
          AND (poll_recovery_used OR NOT EXISTS (SELECT FROM sourcify_dispatches d
            WHERE d.job_id=verification_jobs.id AND d.verification_id IS NOT NULL))
        ORDER BY created_at, id FOR UPDATE SKIP LOCKED LIMIT 1
    )
    RETURNING id
), candidate AS (
    SELECT id FROM verification_jobs
    WHERE NOT poll_recovery_used
      AND (status = 'queued' OR (status = 'running' AND lease_expires_at <= clock_timestamp())
        OR (status='failed' AND error_code='sourcify_outcome_unknown'
            AND EXISTS (SELECT FROM sourcify_dispatches d
                        WHERE d.job_id=verification_jobs.id AND d.verification_id IS NOT NULL)
            AND EXISTS (SELECT FROM verification_budget b
                        LEFT JOIN verification_principal_budget p ON p.principal=verification_jobs.admission_principal
                        WHERE b.jobs<b.max_jobs AND b.bytes+verification_jobs.input_bytes<=b.max_bytes
                          AND (verification_jobs.admission_principal LIKE 'system:%' OR coalesce(p.jobs,0)<b.max_user_jobs))))
      AND ((kind = 'sourcify_import' AND language IS NULL) OR kind = 'proxy' OR
              (kind IN ('sourcify','sourcify_from_etherscan') AND sqlc.arg(sourcify_enabled)::boolean
               AND NOT EXISTS (SELECT FROM sourcify_dispatches d WHERE d.job_id=verification_jobs.id
                 AND sqlc.arg(upstream)::text<>'' AND d.upstream<>sqlc.arg(upstream)))
           OR (sqlc.arg('solidity_enabled')::boolean AND language IN ('solidity', 'yul'))
           OR (sqlc.arg('geas_enabled')::boolean AND language = 'geas')
               OR (sqlc.arg('vyper_enabled')::boolean AND language = 'vyper')
               OR (sqlc.arg('vyper_prepared_enabled')::boolean AND language = 'vyper' AND compiler_digest IS NOT NULL AND executor_kind = 'node_vyper_wasm_v1'))
      AND (attempt_count < max_attempts OR (NOT poll_recovery_used AND EXISTS (
          SELECT FROM sourcify_dispatches d WHERE d.job_id=verification_jobs.id AND d.verification_id IS NOT NULL)))
      AND NOT EXISTS (SELECT 1 FROM exhausted WHERE exhausted.id = verification_jobs.id)
    AND (NOT EXISTS (SELECT 1 FROM bytecode_db_attempts a WHERE a.job_id=verification_jobs.id)
      OR NOT EXISTS (SELECT 1 FROM verification_jobs active JOIN bytecode_db_attempts a ON a.job_id=active.id
                     WHERE active.status='running' AND active.lease_expires_at>clock_timestamp()))
    ORDER BY EXISTS (SELECT 1 FROM bytecode_db_attempts a WHERE a.job_id=verification_jobs.id), created_at, id FOR UPDATE SKIP LOCKED LIMIT 1
)
UPDATE verification_jobs AS job
SET status = 'running', leased_by = sqlc.arg('leased_by'), lease_token = sqlc.arg('lease_token'),
    lease_expires_at = clock_timestamp() + (sqlc.arg('lease_microseconds')::bigint * INTERVAL '1 microsecond'),
    poll_recovery_used = job.status='failed' OR job.attempt_count = job.max_attempts,
    error_code = NULL,
    attempt_count = LEAST(job.max_attempts,job.attempt_count + 1), updated_at = clock_timestamp()
FROM candidate
WHERE job.id = candidate.id
RETURNING job.id::text AS id, job.kind, job.language, job.compiler_version,
          job.compiler_platform, job.catalog_generation_id,
          job.compiler_digest, job.executor_kind, job.execution_policy,
          job.executor_digest, COALESCE((SELECT input.payload FROM verification_import_inputs input WHERE input.job_id = job.id), job.request_payload)::bytea AS request_payload, job.request_digest,
          job.status, job.outcome_kind, job.outcome, job.error_code,
          job.attempt_count, job.max_attempts, job.created_at, job.updated_at;

-- name: VerifyV2LockRunningJob :one
SELECT id::text, kind, language, compiler_version, compiler_platform,
       catalog_generation_id, compiler_digest, executor_kind,
       execution_policy, executor_digest, COALESCE((SELECT input.payload FROM verification_import_inputs input WHERE input.job_id = verification_jobs.id), request_payload)::bytea AS request_payload, request_digest,
       status, outcome_kind, outcome, error_code, attempt_count,
       max_attempts, created_at, updated_at
FROM verification_jobs
WHERE id = sqlc.arg('id')::uuid
  AND status = 'running'
  AND lease_token = sqlc.arg('lease_token')
  AND lease_expires_at > clock_timestamp()
FOR UPDATE;

-- name: VerifyV2GetJob :one
SELECT id::text, kind, language, compiler_version, compiler_platform,
       catalog_generation_id, compiler_digest, executor_kind,
       execution_policy, executor_digest, COALESCE((SELECT input.payload FROM verification_import_inputs input WHERE input.job_id = verification_jobs.id), request_payload)::bytea AS request_payload, request_digest,
       status, outcome_kind, verification_full_outcome(id,kind,outcome)::jsonb AS outcome, error_code, attempt_count,
       max_attempts, created_at, updated_at
FROM verification_jobs
WHERE id = sqlc.arg('job_id')::uuid;

-- name: VerifyV2GetJobSummary :one
SELECT id::text,kind,status,summary_outcome AS outcome,error_code,created_at,updated_at,
       summary_chain_id,summary_address
FROM verification_jobs WHERE id=sqlc.arg('id')::uuid AND admission_principal=sqlc.arg(principal);

-- name: VerifyV2GetJobOutcome :one
SELECT verification_full_outcome(id,kind,outcome)::jsonb AS outcome FROM verification_jobs WHERE id=sqlc.arg('id')::uuid AND admission_principal=sqlc.arg(principal);

-- name: VerifyStartDispatch :one
WITH owned AS (
    SELECT id,summary_chain_id,summary_address,request_payload IS NOT NULL AND NOT poll_recovery_used AS may_submit FROM verification_jobs WHERE id=sqlc.arg(id)::uuid AND status='running'
      AND lease_token=sqlc.arg(lease_token) AND lease_expires_at>clock_timestamp()
      AND kind IN ('sourcify','sourcify_from_etherscan') FOR UPDATE
), started AS (
    INSERT INTO sourcify_dispatches(job_id,upstream) SELECT id,sqlc.arg(upstream)::text FROM owned WHERE may_submit
    ON CONFLICT DO NOTHING RETURNING job_id
)
SELECT EXISTS(SELECT FROM started) AS first_send, coalesce(owned.summary_chain_id,'')::text AS target_chain,coalesce(owned.summary_address,'')::text AS target_address,
       COALESCE(d.verification_id,'')::text AS ticket,COALESCE(d.upstream,'')::text AS upstream
FROM owned LEFT JOIN sourcify_dispatches d ON d.job_id=owned.id;

-- name: VerifyAcknowledgeDispatch :execrows
UPDATE sourcify_dispatches SET verification_id=sqlc.arg(ticket)::text, acknowledged_at=clock_timestamp()
WHERE job_id=sqlc.arg(job_id)::uuid AND verification_id IS NULL;

-- name: VerifyLeaseDeadline :one
SELECT lease_expires_at FROM verification_jobs WHERE id=sqlc.arg(id)::uuid FOR UPDATE;

-- name: PublicationDeadlineValid :one
SELECT clock_timestamp()<sqlc.arg(deadline)::timestamptz AS valid;
