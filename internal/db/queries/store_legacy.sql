-- name: StoreLegacyAppendJournalStatement1 :execrows
INSERT INTO block_journals (
			chain_id, block_hash, stage, sequence, payload, canonical, created_at
		)
		SELECT sqlc.arg('chain_id')::numeric, sqlc.arg('block_hash'), sqlc.arg('stage'), sqlc.arg('sequence')::numeric, sqlc.arg('payload')::jsonb,
		       EXISTS (
		           SELECT 1 FROM canonical_blocks
		           WHERE chain_id = sqlc.arg('chain_id')::numeric AND block_hash = sqlc.arg('block_hash')
		       ), sqlc.arg('created_at')
		WHERE EXISTS (
		    SELECT 1 FROM blocks WHERE chain_id = sqlc.arg('chain_id')::numeric AND hash = sqlc.arg('block_hash')
			);
-- name: StoreLegacyApplyReorgStatement5 :exec
DELETE FROM index_checkpoints
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND stage = sqlc.arg('stage');

-- name: StoreLegacyBindChainIdentityStatement1 :one
SELECT genesis_hash
		FROM chains
		WHERE chain_id = sqlc.arg('chain_id')::numeric
		FOR NO KEY UPDATE;

-- name: StoreLegacyBindChainIdentityStatement2 :one
INSERT INTO chains (chain_id, genesis_hash)
			VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('genesis_hash'))
			RETURNING genesis_hash;

-- name: StoreLegacyBindChainIdentityStatement3 :one
UPDATE chains
			SET genesis_hash = sqlc.arg('genesis_hash')
			WHERE chain_id = sqlc.arg('chain_id')::numeric AND genesis_hash IS NULL
			RETURNING genesis_hash;

-- name: StoreLegacyBundleByHashStatement1 :one
SELECT raw FROM blocks b WHERE b.chain_id = sqlc.arg('chain_id')::numeric AND b.hash = sqlc.arg('hash')
  AND EXISTS (SELECT 1 FROM canonical_attachments a WHERE a.chain_id=b.chain_id AND a.block_hash=b.hash);

-- name: StoreLegacyBundleByHashStatement2 :many
SELECT raw
		FROM receipts
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND block_hash = sqlc.arg('block_hash')
		ORDER BY tx_index;

-- name: StoreLegacyCheckCheckpointTxStatement1 :one
SELECT contiguous_through::text, block_hash
		FROM index_checkpoints
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND stage = sqlc.arg('stage')
		FOR UPDATE;

-- name: StoreLegacyCheckpointStatement1 :one
SELECT contiguous_through::text, block_hash, updated_at
		FROM index_checkpoints
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND stage = sqlc.arg('stage');

-- name: StoreLegacyDeleteBundleFactsTxStatement1 :exec
DELETE FROM block_journals
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND block_hash = sqlc.arg('block_hash');

-- name: StoreLegacyEnsureChainStatement1 :exec
INSERT INTO chains (chain_id) VALUES (sqlc.arg('chain_id')::numeric) ON CONFLICT (chain_id) DO NOTHING;

-- name: StoreLegacyInsertReorgEventStatement1 :exec
INSERT INTO reorg_events (
			chain_id, ancestor_number, ancestor_hash, old_tip_number, old_tip_hash,
			new_tip_number, new_tip_hash, detached, attached, reason
		) VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('ancestor_number')::numeric, sqlc.arg('ancestor_hash'), sqlc.arg('old_tip_number')::numeric, sqlc.arg('old_tip_hash'), sqlc.arg('new_tip_number')::numeric, sqlc.arg('new_tip_hash'), sqlc.arg('detached')::jsonb, sqlc.arg('attached')::jsonb, sqlc.arg('reason'));

-- name: StoreLegacyInsertRuntimeEventTxStatement1 :exec
INSERT INTO runtime_events (chain_id, event_type, payload)
		VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('event_type'), sqlc.arg('payload')::jsonb);

-- name: StoreLegacyJournalsByBlockStatement1 :many
SELECT stage, sequence::text, payload, canonical, created_at
		FROM block_journals
		WHERE chain_id = sqlc.arg('chain_id')::numeric AND block_hash = sqlc.arg('block_hash')
		ORDER BY stage, sequence;

-- name: StoreLegacyLockChainStatement1 :exec
SELECT pg_advisory_xact_lock(hashtext('etherview:chain:' || sqlc.arg('chain_id')));

-- name: StoreLegacyReadSchemaStatusStatement1 :one
SELECT (to_regclass('etherview_schema_migrations') IS NOT NULL)::boolean AS ledger_exists;

-- name: StoreLegacyReadSchemaStatusStatement2 :many
SELECT version, checksum
		FROM etherview_schema_migrations
		ORDER BY version;

-- name: StoreLegacyUpdateFinalityStatement1 :exec
INSERT INTO chain_finality (
			chain_id, safe_number, safe_hash, finalized_number, finalized_hash, updated_at
		) VALUES (sqlc.arg('chain_id')::numeric, sqlc.narg('safe_number')::numeric, sqlc.arg('safe_hash'), sqlc.narg('finalized_number')::numeric, sqlc.arg('finalized_hash'), sqlc.arg('updated_at'))
		ON CONFLICT (chain_id) DO UPDATE SET
			safe_number = EXCLUDED.safe_number,
			safe_hash = EXCLUDED.safe_hash,
			finalized_number = EXCLUDED.finalized_number,
			finalized_hash = EXCLUDED.finalized_hash,
			updated_at = EXCLUDED.updated_at;

-- name: StoreLegacyUpsertCheckpointTxStatement1 :exec
INSERT INTO index_checkpoints (
			chain_id, stage, contiguous_through, block_hash, updated_at
		) VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('stage'), sqlc.arg('contiguous_through')::numeric, sqlc.arg('block_hash'), sqlc.arg('updated_at'))
		ON CONFLICT (chain_id, stage) DO UPDATE SET
			contiguous_through = EXCLUDED.contiguous_through,
			block_hash = EXCLUDED.block_hash,
			updated_at = EXCLUDED.updated_at;

-- name: StoreLegacyValidateRefreshParentTxStatement1 :one
SELECT EXISTS (
			SELECT 1 FROM canonical_blocks
			WHERE chain_id = sqlc.arg('chain_id')::numeric AND number < sqlc.arg('max_number')::numeric
		);
