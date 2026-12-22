-- name: CatalogTokenContract :one
SELECT
tc.chain_id::text AS chain_id,
tc.address AS address,
tc.code_hash AS code_hash,
tc.standard AS standard,
tc.confidence AS confidence,
tc.name AS name,
tc.symbol AS symbol,
tc.decimals AS decimals,
tc.total_supply AS total_supply,
tc.metadata_state AS metadata_state,
tc.observed_block_number::text AS observed_block_number,
tc.observed_block_hash AS observed_block_hash,
tc.updated_at AS updated_at
FROM token_contracts AS tc
JOIN published_block_stage_results AS published
 ON published.chain_id = tc.chain_id AND published.block_number = tc.observed_block_number
 AND published.block_hash = tc.observed_block_hash AND published.stage = 'token'
 AND published.stage_version = 2 AND published.state = 'complete'

JOIN canonical_blocks AS cb
  ON cb.chain_id = tc.chain_id
 AND cb.number = tc.observed_block_number
 AND cb.block_hash = tc.observed_block_hash
WHERE tc.chain_id = sqlc.arg('chain_id')::numeric
  AND tc.address = sqlc.arg('address')
  AND tc.observed_block_number <= sqlc.arg('max_observed_block_number')::numeric
ORDER BY tc.observed_block_number DESC, tc.code_hash DESC
LIMIT 1;

-- name: CatalogTokenContracts :many
WITH current_tokens AS (
    SELECT DISTINCT ON (tc.address)
tc.chain_id::text AS chain_id, tc.address, tc.code_hash, tc.standard, tc.confidence,
tc.name, tc.symbol, tc.decimals, tc.total_supply AS total_supply, tc.metadata_state,
tc.observed_block_number::text AS observed_block_number, tc.observed_block_hash, tc.updated_at
    FROM token_contracts AS tc
JOIN published_block_stage_results AS published
 ON published.chain_id = tc.chain_id AND published.block_number = tc.observed_block_number
 AND published.block_hash = tc.observed_block_hash AND published.stage = 'token'
 AND published.stage_version = 2 AND published.state = 'complete'

    JOIN canonical_blocks AS cb
      ON cb.chain_id = tc.chain_id
     AND cb.number = tc.observed_block_number
     AND cb.block_hash = tc.observed_block_hash
    WHERE tc.chain_id = sqlc.arg('chain_id')::numeric
      AND tc.observed_block_number <= sqlc.arg('max_observed_block_number')::numeric
    ORDER BY tc.address, tc.observed_block_number DESC, tc.code_hash DESC
)
SELECT
chain_id::text AS chain_id,
address AS address,
code_hash AS code_hash,
standard AS standard,
confidence AS confidence,
name AS name,
symbol AS symbol,
decimals AS decimals,
total_supply AS total_supply,
metadata_state AS metadata_state,
observed_block_number::text AS observed_block_number,
observed_block_hash AS observed_block_hash,
updated_at AS updated_at
FROM current_tokens
WHERE sqlc.arg('has_cursor')::boolean = false
   OR observed_block_number::numeric < sqlc.arg('before_observed_block_number')::numeric
   OR (observed_block_number::numeric = sqlc.arg('before_observed_block_number')::numeric AND address > sqlc.arg('address'))
ORDER BY observed_block_number::numeric DESC, address ASC
LIMIT sqlc.arg('limit');

-- name: CatalogERC20HoldingCandidates :many
WITH candidates AS (
    SELECT delta.token_address
    FROM token_balance_deltas AS delta
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = delta.chain_id
     AND canonical.number = delta.block_number
     AND canonical.block_hash = delta.block_hash
    WHERE delta.chain_id = sqlc.arg('chain_id')::numeric
      AND delta.block_number <= sqlc.arg('max_block_number')::numeric
      AND delta.owner_address = sqlc.arg('owner_address')
      AND delta.token_id IS NULL
    GROUP BY delta.token_address
)
SELECT candidates.token_address, metadata.name, metadata.symbol,
       metadata.decimals
FROM candidates
JOIN LATERAL (
    SELECT token.standard, token.name, token.symbol, token.decimals
    FROM token_contracts AS token
    JOIN canonical_blocks AS observed
      ON observed.chain_id = token.chain_id
     AND observed.number = token.observed_block_number
     AND observed.block_hash = token.observed_block_hash
    WHERE token.chain_id = sqlc.arg('chain_id')::numeric
      AND token.address = candidates.token_address
      AND token.observed_block_number <= sqlc.arg('max_block_number')::numeric
    ORDER BY token.observed_block_number DESC, token.updated_at DESC,
             token.code_hash DESC
    LIMIT 1
) AS metadata ON TRUE
WHERE metadata.standard = 'erc20'
ORDER BY candidates.token_address
LIMIT sqlc.arg('limit');

-- name: CatalogERC721HoldingCandidates :many
WITH candidates AS (
    SELECT delta.token_address, delta.token_id
    FROM token_balance_deltas AS delta
    JOIN canonical_blocks AS canonical
      ON canonical.chain_id = delta.chain_id
     AND canonical.number = delta.block_number
     AND canonical.block_hash = delta.block_hash
    WHERE delta.chain_id = sqlc.arg('chain_id')::numeric
      AND delta.block_number <= sqlc.arg('max_block_number')::numeric
      AND delta.owner_address = sqlc.arg('owner_address')
      AND delta.token_id IS NOT NULL
      AND (sqlc.arg('token_address')::bytea IS NULL OR delta.token_address = sqlc.arg('token_address')::bytea)
    GROUP BY delta.token_address, delta.token_id
)
SELECT candidates.token_address, candidates.token_id::text AS token_id,
       metadata.name, metadata.symbol
FROM candidates
JOIN LATERAL (
    SELECT token.standard, token.name, token.symbol
    FROM token_contracts AS token
    JOIN canonical_blocks AS observed
      ON observed.chain_id = token.chain_id
     AND observed.number = token.observed_block_number
     AND observed.block_hash = token.observed_block_hash
    WHERE token.chain_id = sqlc.arg('chain_id')::numeric
      AND token.address = candidates.token_address
      AND token.observed_block_number <= sqlc.arg('max_block_number')::numeric
    ORDER BY token.observed_block_number DESC, token.updated_at DESC,
             token.code_hash DESC
    LIMIT 1
) AS metadata ON TRUE
WHERE metadata.standard = 'erc721'
ORDER BY candidates.token_address, candidates.token_id
LIMIT sqlc.arg('limit');
