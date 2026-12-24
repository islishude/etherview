-- name: BalanceStateDiffDependency :one
SELECT j.status, COALESCE(p.state, '')::text AS state,
       COALESCE(p.details->>'outcome', '')::text AS outcome,
       COALESCE(p.details->>'transactions', '')::text AS transactions,
       j.id, j.completed_generation
FROM durable_jobs j
LEFT JOIN published_block_stage_results p
  ON p.durable_job_id=j.id AND p.chain_id=j.chain_id
 AND p.block_hash=sqlc.arg(block_hash)::bytea AND p.block_number=sqlc.arg(block_number)::numeric
 AND p.stage=j.stage AND p.stage_version=j.stage_version
WHERE j.kind='enrichment' AND j.chain_id=sqlc.arg(chain_id)::numeric
  AND j.stage='state_diff' AND j.stage_version=sqlc.arg(stage_version)
  AND j.idempotency_key=sqlc.arg(idempotency_key);

-- name: BalanceTransactionChanges :many
-- Normalization rejects missing pre-balances on existing accounts with a
-- balance delta or possible deletion. Only creation can have NULL before.
SELECT address, transaction_index, transaction_hash,
       COALESCE(before_value,'0')::text AS before_balance,
       after_value AS after_balance
FROM canonical_transaction_state_changes
WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=sqlc.arg(block_number)::numeric
  AND block_hash=sqlc.arg(block_hash) AND field_kind='balance'
ORDER BY address, transaction_index DESC
LIMIT sqlc.arg(max_rows);

-- name: BalanceProtocolExact :many
SELECT o.address, o.balance::text AS balance
FROM native_balance_observations o
JOIN canonical_blocks b ON b.chain_id=o.chain_id AND b.number=o.block_number AND b.block_hash=o.block_hash
WHERE o.chain_id=sqlc.arg(chain_id)::numeric AND o.block_number=sqlc.arg(block_number)::numeric
  AND o.block_hash=sqlc.arg(block_hash) AND o.rpc_exact
  AND o.address=ANY(sqlc.arg(addresses)::bytea[])
  AND NOT EXISTS (
    SELECT 1 FROM native_balance_conflicts c
    WHERE c.chain_id=o.chain_id AND c.block_number=o.block_number
      AND c.block_hash=o.block_hash AND o.address=ANY(c.disputed_addresses)
  );

-- name: BalanceSubmittedInputs :many
-- Keep an in-flight exact request authoritative across lease yields. An RPC
-- baseline that arrived meanwhile must be compared against its result.
SELECT s.request, COALESCE(s.balance_diff_generation, 0)::bigint AS diff_generation
FROM stage_state_inputs s JOIN state_input_groups g ON g.id=s.group_id
WHERE g.chain_id=$1 AND g.block_number=$2 AND g.block_hash=$3 AND g.consumer=$4;
