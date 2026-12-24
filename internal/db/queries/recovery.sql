-- A serve connection holds this shared lock for the life of the physical
-- writer session. Recovery takes the exclusive side before changing identity.
-- name: PinServingDataset :one
SELECT pg_try_advisory_lock_shared(hashtextextended(current_schema() || ':etherview-dataset', 0)) AS acquired;

-- name: LockRestoredDataset :one
SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':etherview-dataset', 0)) AS acquired;

-- name: RotateRestoredDataset :one
-- Compilation jobs and bytecode lookups can be independent of a chain.
-- Only rotate an isolated, single-chain database.
UPDATE chains SET dataset_id=gen_random_uuid()
WHERE chain_id=sqlc.arg(chain_id)::text::numeric
  AND genesis_hash=sqlc.arg(genesis_hash)::bytea
  AND dataset_id=sqlc.arg(expected_id)::text::uuid
  AND NOT EXISTS (SELECT FROM chains other WHERE other.chain_id<>sqlc.arg(chain_id)::text::numeric)
RETURNING dataset_id::text AS dataset_id;

-- name: ExpireRestoredLeases :exec
-- Leave claimed work to the ordinary timeout and retry paths. Preserve
-- attempts, generations, completed evidence and business operation IDs.
WITH live_status AS (
    UPDATE sync_runtime_status
    SET ready=false,backfill_complete=false,latest_number=NULL,updated_at=statement_timestamp()
), writer AS (
    UPDATE chain_writers SET expires_at=statement_timestamp()
    WHERE expires_at>statement_timestamp()
), backfill AS (
    DELETE FROM core_backfill_leases
), jobs AS (
    UPDATE durable_jobs SET lease_expires_at=statement_timestamp()
    WHERE status='leased' AND lease_expires_at>statement_timestamp()
), bal AS (
    UPDATE bal_acquisitions SET claim_token=NULL,lease_until=statement_timestamp()
    WHERE code='pending' AND claim_token IS NOT NULL
), blocks AS (
    UPDATE block_inputs SET claim_token=NULL,lease_until=statement_timestamp()
    WHERE evidence IS NULL AND error_code='' AND claim_token IS NOT NULL
), accounts AS (
    UPDATE account_inputs SET lease_until=statement_timestamp()
    WHERE evidence IS NULL AND lease_until>statement_timestamp()
), stage AS (
    UPDATE stage_state_inputs SET lease_until=statement_timestamp()
    WHERE outcome='' AND lease_until>statement_timestamp()
), consensus AS (
    UPDATE consensus_overviews SET lease_until=statement_timestamp()
    WHERE lease_until>statement_timestamp()
), holders AS (
    UPDATE erc20_holder_snapshots SET claim_token=NULL,due_at=statement_timestamp()
    WHERE state IN ('scan','balances') AND claim_token IS NOT NULL
), defi AS (
    UPDATE defi_sources SET lease_token=NULL,lease_until=NULL WHERE lease_token IS NOT NULL
), ens AS (
    UPDATE ens_sync_jobs SET lease_until=statement_timestamp()
    WHERE state='leased' AND lease_until>statement_timestamp()
), verification AS (
    UPDATE verification_jobs SET lease_expires_at=statement_timestamp()
    WHERE status='running' AND lease_expires_at>statement_timestamp()
), forward AS (
    UPDATE derived_verification_forward_blocks SET lease_expires_at=statement_timestamp()
    WHERE status='running' AND lease_expires_at>statement_timestamp()
), scans AS (
    UPDATE derived_verification_scans SET lease_expires_at=statement_timestamp()
    WHERE status='running' AND lease_expires_at>statement_timestamp()
), targets AS (
    UPDATE bytecode_db_targets SET lease_token=NULL,lease_expires_at=NULL WHERE lease_token IS NOT NULL
), lookups AS (
    UPDATE bytecode_db_lookups SET lease_token=NULL,lease_expires_at=NULL WHERE lease_token IS NOT NULL
)
UPDATE address_export_admissions SET released=true WHERE NOT released AND expires_at>statement_timestamp();

-- name: ResumeHaltedWriter :execrows
-- Offline operator action. Record the exact halt and release it atomically.
WITH stopped AS MATERIALIZED (
    SELECT w.chain_id,c.dataset_id,w.term,w.halt_code,w.halted_at
    FROM chain_writers w JOIN chains c USING(chain_id)
    WHERE c.chain_id=sqlc.arg(chain_id)::text::numeric AND c.dataset_id=sqlc.arg(expected_id)::text::uuid
      AND c.genesis_hash=sqlc.arg(genesis_hash)::bytea
      AND w.term=sqlc.arg(term) AND w.halt_code IS NOT NULL
      AND pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':etherview-dataset', 0))
    FOR UPDATE OF w
), resumed AS (
    UPDATE chain_writers w SET halt_code=NULL,halted_at=NULL,expires_at=clock_timestamp()
    FROM stopped s WHERE w.chain_id=s.chain_id AND w.term=s.term
    RETURNING w.chain_id
)
INSERT INTO sync_resumptions(chain_id,dataset_id,term,halt_code,halted_at,reason)
SELECT s.chain_id,s.dataset_id,s.term,s.halt_code,s.halted_at,sqlc.arg(reason)::text
FROM stopped s JOIN resumed USING(chain_id);
