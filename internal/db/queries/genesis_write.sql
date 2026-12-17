-- name: GenesisBalanceStatusEvent :exec
INSERT INTO runtime_events(chain_id,event_type,payload)
VALUES(sqlc.arg(chain_id)::numeric,'status',jsonb_build_object('reason', CASE WHEN EXISTS (
    SELECT 1 FROM native_balance_conflicts WHERE chain_id=sqlc.arg(chain_id)::numeric AND block_number=0
) THEN 'genesis_balance_conflict' ELSE 'genesis_balance_complete' END));

-- name: GenesisWriteCompletedRemoteImportStatement1 :one
SELECT
imported.xmin::text,
imported.state,
imported.block_hash,
imported.state_root,
imported.document_sha256,
(canonical.block_hash IS NOT NULL)::boolean AS canonical,
block.raw
FROM genesis_state_imports AS imported
		LEFT JOIN canonical_blocks AS canonical
		  ON canonical.chain_id = imported.chain_id
		 AND canonical.number = 0
		 AND canonical.block_hash = imported.block_hash
		LEFT JOIN blocks AS block
		  ON block.chain_id = canonical.chain_id
		 AND block.number = canonical.number
		 AND block.hash = canonical.block_hash
		WHERE imported.chain_id = sqlc.arg('chain_id')::numeric;

-- name: GenesisStateLock :exec
-- Serialize block-zero RPC writes with the allocation import. The second
-- writer reconciles the two sets in a fresh READ COMMITTED statement.
SELECT pg_advisory_xact_lock(hashtext('etherview:genesis-state'), hashtext(sqlc.arg(chain_id)::numeric::text));

-- name: GenesisReconcileBalances :one
-- Import inspects all previously acquired block-zero amounts. A late RPC
-- writer only needs its batch. An absent allocation is an authenticated zero.
WITH disputed AS (
    SELECT o.chain_id, o.block_hash, o.address
    FROM native_balance_genesis g
    JOIN native_balance_observations o ON o.chain_id=g.chain_id AND o.block_hash=g.block_hash
    LEFT JOIN genesis_account_observations a ON a.chain_id=g.chain_id
        AND a.block_hash=g.block_hash AND a.address=o.address
    WHERE o.chain_id=sqlc.arg(chain_id)::numeric AND o.block_number=0 AND o.rpc_exact
      AND (sqlc.narg(addresses)::bytea[] IS NULL OR o.address=ANY(sqlc.narg(addresses)::bytea[]))
      -- Replaying a retained amount that matches Genesis cannot resolve
      -- an existing RPC/RPC dispute.
      AND (o.balance<>COALESCE(a.balance,0) OR o.address=ANY(g.disputed_addresses))
), quarantined AS (
    INSERT INTO native_balance_conflicts AS x
      (chain_id, block_number, block_hash, reason, disputed_addresses)
    SELECT chain_id, 0, block_hash, 'rpc_exact', array_agg(address ORDER BY address)
    FROM disputed GROUP BY chain_id, block_hash
    ON CONFLICT (chain_id,block_number,block_hash) DO UPDATE
    SET disputed_addresses=ARRAY(
        SELECT DISTINCT a FROM unnest(x.disputed_addresses || EXCLUDED.disputed_addresses) a ORDER BY a
    )
    WHERE NOT x.disputed_addresses @> EXCLUDED.disputed_addresses
    RETURNING 1
)
SELECT EXISTS(SELECT FROM disputed) AS rejected, EXISTS(SELECT FROM quarantined) AS changed;

-- name: GenesisWriteImportOnceUsingStatement2 :one
SELECT block.hash, block.raw
		FROM canonical_blocks AS canonical
		JOIN blocks AS block
		  ON block.chain_id = canonical.chain_id
		 AND block.number = canonical.number
		 AND block.hash = canonical.block_hash
		WHERE canonical.chain_id = sqlc.arg('chain_id')::numeric AND canonical.number = 0;

-- name: GenesisWriteImportOnceUsingStatement3 :one
SELECT state, block_hash, state_root, document_sha256
		FROM genesis_state_imports
		WHERE chain_id = sqlc.arg('chain_id')::numeric
		FOR UPDATE;

-- name: GenesisWriteImportOnceUsingStatement4 :exec
INSERT INTO genesis_state_imports (
		    chain_id, block_hash, state_root, document_sha256, state,
		    account_count, last_error_code, imported_at, updated_at
		) VALUES (
		    sqlc.arg('chain_id')::numeric, sqlc.arg('block_hash'), sqlc.arg('state_root'), sqlc.arg('document_sha256'), 'complete', sqlc.arg('account_count')::numeric,
		    NULL, clock_timestamp(), clock_timestamp()
		)
		ON CONFLICT (chain_id) DO UPDATE SET
		    block_hash = EXCLUDED.block_hash,
		    state_root = EXCLUDED.state_root,
		    document_sha256 = EXCLUDED.document_sha256,
		    state = EXCLUDED.state,
		    account_count = EXCLUDED.account_count,
		    last_error_code = NULL,
		    imported_at = EXCLUDED.imported_at,
		    updated_at = EXCLUDED.updated_at
		WHERE genesis_state_imports.state <> 'complete';

-- name: GenesisWriteImportOnceUsingStatement5 :exec
INSERT INTO genesis_account_observations (
			    chain_id, address, block_hash, balance, nonce,
			    code_hash, code, storage_root
			) VALUES (
			    sqlc.arg('chain_id')::numeric, sqlc.arg('address'), sqlc.arg('block_hash'), sqlc.arg('balance')::numeric, sqlc.arg('nonce')::numeric, sqlc.arg('code_hash'), sqlc.arg('code'), sqlc.arg('storage_root')
			);

-- name: GenesisWriteImportOnceUsingStatement6 :execrows
INSERT INTO contract_code_observations AS current (
				    chain_id, address, block_number, block_hash,
				    code_hash, code, canonical
				) VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('address'), 0, sqlc.arg('block_hash'), sqlc.arg('code_hash'), sqlc.arg('code'), TRUE)
				ON CONFLICT (chain_id, address, block_hash) DO UPDATE SET
				    code = COALESCE(current.code, EXCLUDED.code),
				    canonical = TRUE
				WHERE current.code_hash = EXCLUDED.code_hash
				  AND (current.code IS NULL OR current.code = EXCLUDED.code);

-- name: GenesisWriteMarkUnavailableStatement1 :exec
INSERT INTO genesis_state_imports (chain_id, state, last_error_code)
		VALUES (sqlc.arg('chain_id')::numeric, 'unavailable', 'genesis_file_not_configured')
		ON CONFLICT (chain_id) DO UPDATE SET
		    state = 'unavailable',
		    block_hash = NULL,
		    state_root = NULL,
		    document_sha256 = NULL,
		    account_count = NULL,
		    last_error_code = 'genesis_file_not_configured',
		    imported_at = NULL,
		    updated_at = clock_timestamp()
		WHERE genesis_state_imports.state <> 'complete';

-- name: GenesisWriteRecordRemoteFailureStatement1 :exec
INSERT INTO genesis_state_imports (chain_id, state, last_error_code)
		VALUES (sqlc.arg('chain_id')::numeric, sqlc.arg('state'), sqlc.arg('last_error_code'))
		ON CONFLICT (chain_id) DO UPDATE SET
		    state = EXCLUDED.state,
		    block_hash = NULL,
		    state_root = NULL,
		    document_sha256 = NULL,
		    account_count = NULL,
		    last_error_code = EXCLUDED.last_error_code,
		    imported_at = NULL,
		    updated_at = clock_timestamp()
		WHERE genesis_state_imports.state <> 'complete';

-- name: GenesisWriteWaitForCanonicalBlockZeroStatement1 :one
SELECT EXISTS (
				    SELECT 1
				    FROM canonical_blocks
				    WHERE chain_id = sqlc.arg('chain_id')::numeric AND number = 0
				);
-- name: GenesisWriteWithRemoteSourceLockStatement1 :one
SELECT pg_advisory_unlock(
				    hashtext('etherview:genesis-remote-source'),
				    hashtext($1)
				);

-- name: GenesisWriteWithRemoteSourceLockStatement2 :one
SELECT pg_try_advisory_lock(
			    hashtext('etherview:genesis-remote-source'),
			    hashtext($1)
			);
