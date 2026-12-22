-- name: GetAddressDelegationHistory :one
SELECT EXISTS (
           SELECT 1
           FROM canonical_blocks AS reference
           WHERE reference.chain_id = sqlc.arg('chain_id')::numeric
             AND reference.number = sqlc.arg('reference_number')::numeric
             AND reference.block_hash = sqlc.arg('reference_hash')
       ) AS reference_canonical,
       EXISTS (
           SELECT 1
           FROM eip7702_authorizations AS authz
           JOIN canonical_blocks AS canonical
             ON canonical.chain_id = authz.chain_id
            AND canonical.number = authz.block_number
            AND canonical.block_hash = authz.block_hash
           JOIN current_block_stage_results AS diff
             ON diff.chain_id = authz.chain_id
            AND diff.block_number = authz.block_number
            AND diff.block_hash = authz.block_hash
            AND diff.stage = 'state_diff' AND diff.stage_version = 3 AND diff.state = 'complete'
           WHERE authz.chain_id = sqlc.arg('chain_id')::numeric
             AND authz.authority = sqlc.arg('authority')
             AND authz.application_status = 'applied'
             AND authz.block_number <= sqlc.arg('reference_number')::numeric
       ) AS has_history;

-- name: ListAddressWithdrawalsFirst :many
SELECT withdrawal.withdrawal_index::text,
       withdrawal.validator_index::text,
       withdrawal.address,
       withdrawal.amount::text,
       withdrawal.block_number::text,
       withdrawal.block_hash,
       block.timestamp::text
FROM withdrawals AS withdrawal
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = withdrawal.chain_id
 AND canonical.number = withdrawal.block_number
 AND canonical.block_hash = withdrawal.block_hash
JOIN blocks AS block
  ON block.chain_id = withdrawal.chain_id
 AND block.number = withdrawal.block_number
 AND block.hash = withdrawal.block_hash
WHERE withdrawal.chain_id = sqlc.arg('chain_id')::numeric
  AND withdrawal.address = sqlc.arg('address')
  AND withdrawal.block_number <= sqlc.arg('max_block_number')::numeric
ORDER BY withdrawal.withdrawal_index DESC
LIMIT sqlc.arg('limit');

-- name: ListAddressWithdrawalsAfter :many
SELECT withdrawal.withdrawal_index::text,
       withdrawal.validator_index::text,
       withdrawal.address,
       withdrawal.amount::text,
       withdrawal.block_number::text,
       withdrawal.block_hash,
       block.timestamp::text
FROM withdrawals AS withdrawal
JOIN canonical_blocks AS canonical
  ON canonical.chain_id = withdrawal.chain_id
 AND canonical.number = withdrawal.block_number
 AND canonical.block_hash = withdrawal.block_hash
JOIN blocks AS block
  ON block.chain_id = withdrawal.chain_id
 AND block.number = withdrawal.block_number
 AND block.hash = withdrawal.block_hash
WHERE withdrawal.chain_id = sqlc.arg('chain_id')::numeric
  AND withdrawal.address = sqlc.arg('address')
  AND withdrawal.block_number <= sqlc.arg('max_block_number')::numeric
  AND withdrawal.withdrawal_index < sqlc.arg('max_withdrawal_index')::numeric
  AND withdrawal.block_number >= sqlc.arg('min_block_number')::numeric
ORDER BY withdrawal.withdrawal_index DESC
LIMIT sqlc.arg('limit');

-- name: ValidateAddressWithdrawalCursor :one
SELECT EXISTS (
           SELECT 1 FROM canonical_blocks AS snapshot
           WHERE snapshot.chain_id = sqlc.arg('chain_id')::numeric
             AND snapshot.number = sqlc.arg('snapshot_number')::numeric
             AND snapshot.block_hash = sqlc.arg('snapshot_hash')
       )
       AND EXISTS (
           SELECT 1
           FROM withdrawals AS withdrawal
           JOIN canonical_blocks AS canonical
             ON canonical.chain_id = withdrawal.chain_id
            AND canonical.number = withdrawal.block_number
            AND canonical.block_hash = withdrawal.block_hash
           WHERE withdrawal.chain_id = sqlc.arg('chain_id')::numeric
             AND withdrawal.address = sqlc.arg('address')
             AND withdrawal.withdrawal_index = sqlc.arg('before_index')::numeric
             AND withdrawal.block_number = sqlc.arg('before_number')::numeric
             AND withdrawal.block_hash = sqlc.arg('before_hash')
       ) AS valid;

-- name: GetBlockTransactionTargetByHash :one
SELECT a.number::text AS block_number, a.block_hash, a.attached_seq AS attachment,
       s.revision AS bundle_revision, (a.detached_seq IS NULL)::boolean AS canonical
FROM canonical_attachments a
JOIN core_bundle_seals s ON s.chain_id = a.chain_id AND s.number = a.number AND s.block_hash = a.block_hash
WHERE a.chain_id = sqlc.arg('chain_id')::numeric AND a.block_hash = sqlc.arg('hash')
ORDER BY a.attached_seq DESC
LIMIT 1;

-- name: GetBlockTransactionTargetByNumber :one
SELECT number::text AS block_number, block_hash, attachment, bundle_revision, true AS canonical
FROM canonical_blocks
WHERE chain_id = sqlc.arg('chain_id')::numeric AND number = sqlc.arg('number')::numeric;

-- name: ListBlockTransactions :many
SELECT
    inclusion.raw AS raw,
    receipt.raw AS receipt_raw,
    inclusion.block_number::text AS block_number,
    inclusion.block_hash AS block_hash,
    inclusion.tx_index AS tx_index,
    inclusion.tx_hash AS tx_hash,
    ((canonical.block_hash IS NOT NULL))::boolean AS canonical,
    finality.safe_number AS safe_number,
    finality.finalized_number AS finalized_number,
    block.timestamp::text AS block_timestamp,
    block.base_fee_per_gas_quantity AS block_base_fee_per_gas
FROM transaction_inclusions AS inclusion
JOIN blocks AS block
  ON block.chain_id = inclusion.chain_id
 AND block.number = inclusion.block_number
 AND block.hash = inclusion.block_hash
JOIN receipts AS receipt
  ON receipt.chain_id = inclusion.chain_id
 AND receipt.block_number = inclusion.block_number
 AND receipt.block_hash = inclusion.block_hash
 AND receipt.tx_index = inclusion.tx_index
LEFT JOIN canonical_blocks AS canonical
  ON canonical.chain_id = inclusion.chain_id
 AND canonical.number = inclusion.block_number
 AND canonical.block_hash = inclusion.block_hash
LEFT JOIN chain_finality AS finality ON finality.chain_id = inclusion.chain_id
WHERE inclusion.chain_id = sqlc.arg('chain_id')::numeric
  AND inclusion.block_number = sqlc.arg('block_number')::numeric
  AND inclusion.block_hash = sqlc.arg('block_hash')
  AND inclusion.tx_index > sqlc.arg('tx_index')
ORDER BY inclusion.tx_index ASC
LIMIT sqlc.arg('limit');

-- name: GetCurrentQueryTip :one
SELECT canonical.number::text, canonical.block_hash
FROM canonical_blocks AS canonical
WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric
ORDER BY canonical.number DESC, canonical.block_hash DESC
LIMIT 1;

-- name: ValidateBlockCursor :one
SELECT EXISTS (
           SELECT 1 FROM canonical_blocks AS snapshot
           WHERE snapshot.chain_id = sqlc.arg('chain_id')::numeric
             AND snapshot.number = sqlc.arg('snapshot_number')::numeric
             AND snapshot.block_hash = sqlc.arg('snapshot_hash')
       )
       AND EXISTS (
           SELECT 1 FROM canonical_blocks AS boundary
           WHERE boundary.chain_id = sqlc.arg('chain_id')::numeric
             AND boundary.number = sqlc.arg('boundary_number')::numeric
             AND boundary.block_hash = sqlc.arg('boundary_hash')
       ) AS valid;

-- name: GetHomeRuntimeEventID :one
SELECT COALESCE(MAX(id),0)::bigint AS event_id
FROM runtime_events
WHERE chain_id = sqlc.arg('chain_id')::numeric;

-- name: GetHomeRuntimeStatus :one
SELECT latest_number,
       indexed_number,
       highest_covered_number,
       backfill_complete, last_poll_at,
       ready::boolean AS ready
FROM current_sync_status
WHERE chain_id = sqlc.arg('chain_id')::numeric;

-- name: CoreHistoryComplete :one
SELECT EXISTS (
    SELECT FROM core_coverage_ranges r
    LEFT JOIN sync_runtime_status s USING (chain_id)
    WHERE r.chain_id = sqlc.arg(chain_id)::numeric AND r.range_start = 0
      AND (s.latest_number IS NULL OR r.range_end >= s.latest_number)
) AS complete;
