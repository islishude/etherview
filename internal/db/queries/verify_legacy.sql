-- name: VerifyLegacyRenewVerification :execrows
UPDATE verification_jobs
SET lease_expires_at = clock_timestamp() + (sqlc.arg('lease_microseconds')::bigint * INTERVAL '1 microsecond'),
    updated_at = clock_timestamp()
WHERE id = sqlc.arg('id')::uuid
  AND status = 'running'
	  AND lease_token = sqlc.arg('lease_token')
	  AND lease_expires_at > clock_timestamp();

-- name: VerifyLegacyTryCompilerCacheInstallLock :one
SELECT pg_try_advisory_lock(
    hashtextextended('etherview:compiler-cache:' || sqlc.arg('platform')::text, 0)
);

-- name: VerifyLegacyUnlockCompilerCacheInstall :one
SELECT pg_advisory_unlock(
    hashtextextended('etherview:compiler-cache:' || sqlc.arg('platform')::text, 0)
);

-- name: VerifyLegacyVerificationCanonicalGenesisTarget :one
SELECT observation.block_number::text
FROM contract_code_observations AS observation
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = observation.chain_id
 AND canonical.number = observation.block_number
 AND canonical.block_hash = observation.block_hash
JOIN genesis_state_imports AS imported
  ON imported.chain_id = observation.chain_id
 AND imported.state = 'complete'
JOIN canonical_blocks AS genesis_canonical
  ON genesis_canonical.chain_id = imported.chain_id
 AND genesis_canonical.number = 0
 AND genesis_canonical.block_hash = imported.block_hash
JOIN genesis_account_observations AS account
  ON account.chain_id = imported.chain_id
 AND account.block_hash = imported.block_hash
 AND account.address = observation.address
 AND octet_length(account.code) > 0
 AND account.code_hash = observation.code_hash
 AND account.code = observation.code
WHERE observation.chain_id = sqlc.arg('chain_id')::numeric
  AND observation.address = sqlc.arg('address')
  AND observation.code_hash = sqlc.arg('code_hash')
  AND observation.block_hash = sqlc.arg('block_hash')
  AND observation.code = sqlc.arg('code')
  AND canonical.attachment = sqlc.arg('attachment')
  AND canonical.bundle_revision = sqlc.arg('bundle_revision')
FOR SHARE OF observation, canonical, imported, genesis_canonical, account;

-- name: VerifyLegacyVerificationCanonicalTarget :one
SELECT observation.block_number::text
FROM contract_code_observations AS observation
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = observation.chain_id
 AND canonical.number = observation.block_number
 AND canonical.block_hash = observation.block_hash
WHERE observation.chain_id = sqlc.arg('chain_id')::numeric
  AND observation.address = sqlc.arg('address')
  AND observation.code_hash = sqlc.arg('code_hash')
  AND observation.block_hash = sqlc.arg('block_hash')
  AND observation.code = sqlc.arg('code')
  AND canonical.attachment = sqlc.arg('attachment')
  AND canonical.bundle_revision = sqlc.arg('bundle_revision')
FOR SHARE OF observation, canonical;

-- name: VerifyLegacyVerificationProxyReplayTarget :exec
INSERT INTO proxy_replay_targets (
    chain_id, block_number, block_hash, address, target_kind,
    source_kind, source_verification_job_id
) VALUES (
    sqlc.arg('chain_id')::numeric, sqlc.arg('block_number')::numeric, sqlc.arg('block_hash'), sqlc.arg('address'), sqlc.arg('target_kind'),
    'verification_publication', sqlc.arg('source_verification_job_id')::uuid
)
ON CONFLICT DO NOTHING;

-- name: VerifyPublicationBlockIdentity :one
SELECT block.number::text AS block_number
FROM blocks AS block
WHERE block.chain_id = sqlc.arg('chain_id')::numeric
  AND block.hash = sqlc.arg('block_hash');
