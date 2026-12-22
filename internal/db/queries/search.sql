-- name: QuerySearchBlockNumber :one
SELECT c.block_hash, COALESCE(height.label, by_hash.label, '')::text AS label
FROM canonical_blocks c
LEFT JOIN operator_labels height ON height.chain_id=c.chain_id AND height.object_kind='block'
 AND height.object_key=c.number::text
LEFT JOIN operator_labels by_hash ON by_hash.chain_id=c.chain_id AND by_hash.object_kind='block'
 AND by_hash.object_key='0x'||encode(c.block_hash,'hex')
WHERE c.chain_id = @chain_id::numeric AND c.number = @height::numeric;

-- name: QuerySearchHash :many
-- Only past or current attachments are public. A height label must never
-- describe an orphan that happened to occupy that height.
SELECT 'block'::text AS kind, b.number::text AS height,
       COALESCE(l.label,'')::text AS label, (c.block_hash IS NOT NULL)::boolean AS canonical
FROM blocks b
LEFT JOIN canonical_blocks c ON c.chain_id=b.chain_id AND c.number=b.number AND c.block_hash=b.hash
LEFT JOIN operator_labels l ON l.chain_id=b.chain_id AND l.object_kind='block'
 AND l.object_key='0x'||encode(b.hash,'hex')
WHERE b.chain_id = @chain_id::numeric AND b.hash = @hash::bytea
 AND EXISTS (SELECT FROM canonical_attachments a WHERE a.chain_id=b.chain_id AND a.block_hash=b.hash)
UNION ALL
SELECT 'transaction'::text, ''::text, COALESCE(l.label,'')::text,
       EXISTS (SELECT FROM transaction_inclusions i JOIN canonical_blocks c
               ON c.chain_id=i.chain_id AND c.number=i.block_number AND c.block_hash=i.block_hash
               WHERE i.chain_id=t.chain_id AND i.tx_hash=t.hash)
FROM transactions t
LEFT JOIN operator_labels l ON l.chain_id=t.chain_id AND l.object_kind='transaction'
 AND l.object_key='0x'||encode(t.hash,'hex')
WHERE t.chain_id = @chain_id::numeric AND t.hash = @hash::bytea
 AND EXISTS (SELECT FROM transaction_inclusions i JOIN canonical_attachments a
             ON a.chain_id=i.chain_id AND a.block_hash=i.block_hash
             WHERE i.chain_id=t.chain_id AND i.tx_hash=t.hash);

-- name: QuerySearchDirectory :many
-- Each seek starts at the literal prefix. In byte order all matches are
-- contiguous, so checking starts_with after LIMIT also bounds misses and
-- works with generic prepared plans. Exact addresses skip every prefix seek.
WITH RECURSIVE labels AS MATERIALIZED (
    SELECT object_kind, object_key, label
    FROM operator_labels
    WHERE @address::bytea IS NULL AND chain_id = @chain_id::numeric
      AND lower(label) COLLATE "C" >= @term::text
    ORDER BY lower(label) COLLATE "C", object_kind, object_key
    LIMIT @candidate_limit
), names AS MATERIALIZED (
    SELECT c.source_id, c.lookup_key
    FROM ens_effective_policies p
    JOIN ens_sync_candidates c ON c.source_id=p.source_id AND c.coin_type=p.coin_type
    WHERE @address::bytea IS NULL AND p.target_chain_id = @chain_id::numeric
      AND p.policy_digest = @name_policy::bytea AND c.direction='forward'
      AND c.lookup_key COLLATE "C" >= @term::text
    ORDER BY c.lookup_key COLLATE "C"
    LIMIT @candidate_limit
), matches(source,term,address,depth) AS (
    -- Seek past every observation of a pair in one step. DISTINCT followed
    -- by LIMIT still reads the full history of a common symbol. Empty bytea
    -- sorts before every address, including the all-zero address.
    SELECT unnest(ARRAY['name','symbol','contract']) AS source,
           sqlc.arg(term)::text COLLATE "C" AS term, ''::bytea AS address, 0 AS depth
    WHERE @address::bytea IS NULL
    UNION ALL
    SELECT m.source, candidate.term, candidate.address, m.depth+1
    FROM matches m CROSS JOIN LATERAL (
        (SELECT lower(left(name,256)) COLLATE "C" AS term, address
         FROM token_contracts
         WHERE m.source='name' AND chain_id = @chain_id::numeric
           AND (lower(left(name,256)) COLLATE "C",address) > (m.term,m.address)
         ORDER BY term,address LIMIT 1)
        UNION ALL
        (SELECT lower(left(symbol,256)) COLLATE "C" AS term, address
         FROM token_contracts
         WHERE m.source='symbol' AND chain_id = @chain_id::numeric
           AND (lower(left(symbol,256)) COLLATE "C",address) > (m.term,m.address)
         ORDER BY term,address LIMIT 1)
        UNION ALL
        (SELECT lower(contract_name) COLLATE "C" AS term, address
         FROM verified_contracts
         WHERE m.source='contract' AND chain_id = @chain_id::numeric
           AND (lower(contract_name) COLLATE "C",address) > (m.term,m.address)
         ORDER BY term,address LIMIT 1)
    ) candidate
    WHERE m.depth < @candidate_limit::int AND starts_with(candidate.term,@term::text)
), token_addresses AS (
    SELECT @address::bytea AS address WHERE @address::bytea IS NOT NULL
    UNION SELECT address FROM matches WHERE source IN ('name','symbol') AND depth>0
), contract_addresses AS (
    SELECT @address::bytea AS address WHERE @address::bytea IS NOT NULL
    UNION SELECT address FROM matches WHERE source='contract' AND depth>0
), candidates AS (
    SELECT object_kind AS kind, lower(object_key) AS key, label,
           'operator_label'::text AS source,
           CASE WHEN lower(label) = @term::text THEN 110 ELSE 80 END::int AS rank
    FROM labels WHERE starts_with(lower(label),@term::text)
    UNION ALL
    SELECT object_kind, object_key, label, 'operator_label', 110
    FROM operator_labels
    WHERE @address::bytea IS NOT NULL AND chain_id = @chain_id::numeric
      AND object_kind IN ('address','token','contract') AND object_key = @term::text
    UNION ALL
    SELECT 'name', lookup_key, lookup_key, 'ens',
           CASE WHEN lookup_key = @term::text THEN 100 ELSE 70 END
    FROM names WHERE starts_with(lookup_key,@term::text) AND ens_name_known(source_id,lookup_key)
    UNION ALL
    SELECT CASE WHEN t.standard IN ('erc721','erc1155') THEN 'nft' ELSE 'token' END,
           '0x'||encode(a.address,'hex'),
           COALESCE(NULLIF(t.name,''), NULLIF(t.symbol,''), '0x'||encode(a.address,'hex')),
           'token_metadata',
           CASE WHEN @address::bytea IS NOT NULL THEN 105
                WHEN @term::text IN (lower(t.name),lower(t.symbol)) THEN 95 ELSE 65 END
    FROM token_addresses a
    JOIN LATERAL (
        SELECT tc.name,tc.symbol,tc.standard
        FROM (
            -- Suggestions may underfill when recent observations have been
            -- withdrawn. Exact addresses retain the complete lookup.
            SELECT address,chain_id,observed_block_number,observed_block_hash,code_hash,name,symbol,standard
            FROM token_contracts
            WHERE chain_id = @chain_id::numeric AND address=a.address AND observed_block_number <= @tip::numeric
            ORDER BY observed_block_number DESC,observed_block_hash,code_hash
            LIMIT CASE WHEN @address::bytea IS NULL THEN @candidate_limit::int END
        ) tc
        JOIN canonical_blocks cb ON cb.chain_id=tc.chain_id AND cb.number=tc.observed_block_number
          AND cb.block_hash=tc.observed_block_hash
        JOIN current_block_stage_results r ON r.chain_id=tc.chain_id AND r.block_number=tc.observed_block_number
          AND r.block_hash=tc.observed_block_hash AND r.stage='token' AND r.stage_version=2 AND r.state='complete'
        ORDER BY tc.observed_block_number DESC,tc.code_hash DESC LIMIT 1
    ) t ON TRUE
    WHERE @address::bytea IS NOT NULL OR starts_with(lower(t.name),@term::text)
       OR starts_with(lower(t.symbol),@term::text)
    UNION ALL
    SELECT 'contract', '0x'||encode(a.address,'hex'), v.contract_name, 'verified_contract',
           CASE WHEN @address::bytea IS NOT NULL THEN 104
                WHEN lower(v.contract_name) = @term::text THEN 94 ELSE 64 END
    FROM contract_addresses a
    JOIN LATERAL (
        SELECT o.code_hash FROM contract_code_observations o
        JOIN canonical_blocks cb ON cb.chain_id=o.chain_id AND cb.number=o.block_number AND cb.block_hash=o.block_hash
        WHERE o.chain_id = @chain_id::numeric AND o.address=a.address AND o.block_number <= @tip::numeric
        ORDER BY o.block_number DESC LIMIT 1
    ) code ON TRUE
    JOIN LATERAL (
        SELECT vc.contract_name
        FROM verified_contracts vc
        LEFT JOIN verified_contract_proxy_artifacts pa ON pa.chain_id=vc.chain_id AND pa.address=vc.address
          AND pa.code_hash=vc.code_hash AND pa.valid_from_block=vc.valid_from_block
          AND pa.verification_job_id=vc.verification_job_id AND pa.request_digest=vc.request_digest
        WHERE vc.chain_id = @chain_id::numeric AND vc.address=a.address AND vc.code_hash=code.code_hash
          AND vc.valid_from_block <= @tip::numeric AND (vc.valid_to_block IS NULL OR vc.valid_to_block >= @tip::numeric)
          AND verification_deployment_at(vc.verification_job_id,@tip::numeric)
          AND (@address::bytea IS NOT NULL OR starts_with(lower(vc.contract_name),@term::text))
        ORDER BY (lower(vc.contract_name) = @term::text) DESC, (pa.verification_job_id IS NOT NULL) DESC,
                 (vc.match_type='full') DESC,vc.valid_from_block DESC,vc.request_digest,vc.verification_job_id
        LIMIT 1
    ) v ON TRUE
)
SELECT ranked.kind::text AS kind, ranked.key::text AS key, ranked.label::text AS label,
       ranked.source::text AS source, ranked.rank::int AS rank
FROM (
    SELECT DISTINCT ON (kind,key) kind,key,label,source,rank
    FROM candidates ORDER BY kind,key,rank DESC,label
) ranked
ORDER BY ranked.rank DESC,ranked.kind,ranked.key COLLATE "C"
LIMIT @result_limit;
