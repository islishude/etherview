-- name: StoreAcquireWriter :one
INSERT INTO chain_writers(chain_id, owner, term, expires_at)
VALUES (sqlc.arg(chain_id)::text::numeric, sqlc.arg(owner)::text::uuid, 1,
        clock_timestamp() + sqlc.arg(ttl_us)::bigint * interval '1 microsecond')
ON CONFLICT (chain_id) DO UPDATE
SET owner=EXCLUDED.owner, term=chain_writers.term+1,
    expires_at=clock_timestamp() + sqlc.arg(ttl_us)::bigint * interval '1 microsecond'
WHERE chain_writers.halt_code IS NULL AND chain_writers.expires_at <= clock_timestamp()
RETURNING term;

-- name: StoreRenewWriter :execrows
UPDATE chain_writers
SET expires_at=clock_timestamp() + sqlc.arg(ttl_us)::bigint * interval '1 microsecond'
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND owner=sqlc.arg(owner)::text::uuid
  AND term=sqlc.arg(term) AND expires_at>clock_timestamp();

-- name: StoreReleaseWriter :execrows
UPDATE chain_writers SET expires_at=clock_timestamp()
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND owner=sqlc.arg(owner)::text::uuid
  AND term=sqlc.arg(term) AND expires_at>clock_timestamp();

-- name: StoreHaltWriter :execrows
-- Independent of status/event persistence. An expired but unsuperseded
-- writer can still report a safety violation, never clear one.
UPDATE chain_writers SET halt_code=sqlc.arg(code)::text, halted_at=clock_timestamp()
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND owner=sqlc.arg(owner)::text::uuid
  AND term=sqlc.arg(term) AND halt_code IS NULL;

-- name: StoreFenceWriter :one
-- PostgreSQL may evaluate a lock predicate before waiting, then return
-- the unchanged row without evaluating it again. Read the clock outside.
WITH locked AS MATERIALIZED (
    SELECT expires_at,halt_code FROM chain_writers
    WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND owner=sqlc.arg(owner)::text::uuid
      AND term=sqlc.arg(term)
    FOR UPDATE
)
SELECT (halt_code IS NOT NULL)::boolean AS halted FROM locked
WHERE expires_at>clock_timestamp();

-- name: StoreNewView :one
SELECT nextval('chain_view_seq')::bigint AS seq,
       w.range_start AS old_low, w.range_end AS old_high, tip.block_hash AS old_tip
FROM chains AS c
LEFT JOIN core_coverage_ranges AS w ON w.chain_id=c.chain_id
LEFT JOIN canonical_blocks AS tip ON tip.chain_id=c.chain_id AND tip.number=w.range_end
WHERE c.chain_id=sqlc.arg(chain_id)::text::numeric;

-- name: StoreRecordChange :execrows
INSERT INTO chain_changes(view_seq,chain_id,writer_term,kind,old_low,old_high,old_tip,
                          new_low,new_high,new_tip,ancestor_hash,safe_hash,finalized_hash)
SELECT sqlc.arg(seq), w.chain_id, sqlc.arg(term), sqlc.arg(kind),
       sqlc.narg(old_low),sqlc.narg(old_high),sqlc.narg(old_tip),
       w.range_start,w.range_end,tip.block_hash,sqlc.narg(ancestor_hash),f.safe_hash,f.finalized_hash
FROM core_coverage_ranges w
JOIN canonical_blocks tip ON tip.chain_id=w.chain_id AND tip.number=w.range_end
LEFT JOIN chain_finality f ON f.chain_id=w.chain_id
WHERE w.chain_id=sqlc.arg(chain_id)::text::numeric;

-- name: StoreCanonicalAnchor :one
SELECT block_hash, attachment FROM canonical_blocks
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND number=sqlc.arg(height)::text::numeric;

-- name: StoreReserveBundles :many
INSERT INTO core_bundle_seals(chain_id,number,block_hash,rule_version,receipt_count)
SELECT sqlc.arg(chain_id)::text::numeric, b.number::numeric, decode(b.hash,'hex'),sqlc.arg(rule_version),b.receipts
FROM jsonb_to_recordset(sqlc.arg(bundles)::jsonb) b(number text,hash text,receipts bigint)
ORDER BY b.number::numeric
ON CONFLICT (chain_id,block_hash) DO NOTHING
RETURNING block_hash;

-- name: StoreCheckBundle :one
SELECT s.revision, (s.rule_version=sqlc.arg(rule_version) AND b.raw=sqlc.arg(raw)::jsonb
   AND COALESCE((SELECT jsonb_agg(r.raw ORDER BY r.tx_index) FROM receipts r
                 WHERE r.chain_id=s.chain_id AND r.block_number=s.number AND r.block_hash=s.block_hash),'[]'::jsonb)
       =sqlc.arg(receipts)::jsonb)::boolean AS matches
FROM core_bundle_seals s JOIN blocks b ON b.chain_id=s.chain_id AND b.number=s.number AND b.hash=s.block_hash
WHERE s.chain_id=sqlc.arg(chain_id)::text::numeric AND s.block_hash=sqlc.arg(block_hash)
FOR SHARE OF s;

-- name: StoreRecordBundleConflict :exec
INSERT INTO core_bundle_evidence(chain_id,block_hash,revision,reason,raw,receipts)
VALUES (sqlc.arg(chain_id)::text::numeric,sqlc.arg(block_hash),sqlc.arg(revision),'conflict',
        sqlc.arg(raw)::jsonb,sqlc.arg(receipts)::jsonb)
ON CONFLICT DO NOTHING;

-- name: StoreArchiveBundle :one
WITH old AS (
    INSERT INTO core_bundle_evidence(chain_id,block_hash,revision,reason,raw,receipts)
    SELECT s.chain_id,s.block_hash,s.revision,'repair',b.raw,
           COALESCE((SELECT jsonb_agg(r.raw ORDER BY r.tx_index) FROM receipts r
                     WHERE r.chain_id=s.chain_id AND r.block_number=s.number AND r.block_hash=s.block_hash),'[]'::jsonb)
    FROM core_bundle_seals s JOIN blocks b ON b.chain_id=s.chain_id AND b.number=s.number AND b.hash=s.block_hash
    WHERE s.chain_id=sqlc.arg(chain_id)::text::numeric AND s.block_hash=sqlc.arg(block_hash)
    RETURNING chain_id,block_hash
), reschedule AS (
    UPDATE transactional_outbox o SET inputs_pending=true,generation=generation+1,
        available_at=clock_timestamp(),published_at=NULL,attempts=0,last_error=NULL
    FROM old WHERE o.chain_id=old.chain_id AND o.topic='core.block.canonical'
        AND o.message_key='0x'||encode(old.block_hash,'hex')
), changed AS (
    UPDATE core_bundle_seals s SET revision=nextval('core_bundle_revision_seq'),receipt_count=sqlc.arg(receipts)
    FROM old WHERE s.chain_id=old.chain_id AND s.block_hash=old.block_hash
    RETURNING s.chain_id,s.block_hash,s.revision
)
UPDATE canonical_blocks c SET bundle_revision=changed.revision FROM changed
WHERE c.chain_id=changed.chain_id AND c.block_hash=changed.block_hash RETURNING c.attachment;

-- name: StoreSealPreparedRange :one
INSERT INTO core_prepared_ranges(chain_id,first_height,last_height,first_parent,last_hash,revisions,rule_version)
SELECT sqlc.arg(chain_id)::text::numeric,sqlc.arg(first_height)::text::numeric,sqlc.arg(last_height)::text::numeric,
       sqlc.arg(first_parent),sqlc.arg(last_hash),array_agg(s.revision ORDER BY s.number),sqlc.arg(rule_version)
FROM jsonb_to_recordset(sqlc.arg(rows)::jsonb) AS input(number text,hash text)
JOIN core_bundle_seals s ON s.chain_id=sqlc.arg(chain_id)::text::numeric
    AND s.block_hash=decode(input.hash,'hex') AND s.number=input.number::numeric AND s.rule_version=sqlc.arg(rule_version)
HAVING count(*)=jsonb_array_length(sqlc.arg(rows)::jsonb)
ON CONFLICT (chain_id,last_hash,first_height) DO UPDATE
SET revisions=EXCLUDED.revisions,rule_version=EXCLUDED.rule_version
RETURNING id, revisions;

-- name: StoreLoadPreparedRange :many
SELECT p.id, p.first_height::text AS lo,p.last_height::text AS hi,p.first_parent,
       s.number::text AS height,s.block_hash,b.parent_hash,s.revision
FROM core_prepared_ranges p
JOIN core_bundle_seals s ON s.revision = ANY(p.revisions) AND s.chain_id=p.chain_id AND s.rule_version=p.rule_version
JOIN blocks b ON b.chain_id=s.chain_id AND b.number=s.number AND b.hash=s.block_hash
WHERE p.chain_id=sqlc.arg(chain_id)::text::numeric AND p.last_hash=sqlc.arg(last_hash)
  AND p.first_height=sqlc.arg(first_height)::text::numeric AND p.rule_version=sqlc.arg(rule_version)
ORDER BY s.number;

-- name: StoreValidRevisions :one
SELECT count(*)::bigint FROM core_bundle_seals
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND rule_version=sqlc.arg(rule_version)
  AND revision=ANY(sqlc.arg(revisions)::bigint[]);

-- name: StoreBackfillAnchor :one
SELECT c.attachment FROM canonical_blocks c JOIN core_backfill_leases l
  ON l.chain_id=c.chain_id AND l.range_end+1=c.number AND l.left_attachment=c.attachment
WHERE c.chain_id=sqlc.arg(chain_id)::text::numeric AND l.lease_token=sqlc.arg(token)::text::uuid
  AND l.expires_at>clock_timestamp() AND l.writer_term=sqlc.arg(writer_term)::bigint;

-- name: StoreWriterCurrent :one
SELECT term FROM chain_writers
WHERE chain_id=sqlc.arg(chain_id)::text::numeric AND owner=sqlc.arg(owner)::text::uuid
  AND term=sqlc.arg(term) AND expires_at>clock_timestamp();

-- name: StoreFlushDeferred :exec
SET CONSTRAINTS ALL IMMEDIATE;

-- name: StoreReorgDependencies :one
-- The old slots are locked. A fresh snapshot includes business publishers
-- that committed while we waited. Stop at the first over-budget row.
SELECT count(*)::bigint AS affected FROM (
    SELECT 1 FROM block_journals j
    WHERE j.chain_id=sqlc.arg(chain_id)::text::numeric AND j.block_hash=ANY(sqlc.arg(hashes)::bytea[])
    UNION ALL
    SELECT 1 FROM erc20_holder_snapshots s
    WHERE s.chain_id=sqlc.arg(chain_id)::text::numeric AND s.block_number>=sqlc.narg(first_detached)::numeric
      AND s.state IN ('scan','balances','published','failed')
    UNION ALL
    SELECT 1 FROM erc4337_covered_blocks u
    WHERE u.chain_id=sqlc.arg(chain_id)::text::numeric AND u.block_number>=sqlc.narg(first_detached)::numeric
      AND u.block_hash=ANY(sqlc.arg(hashes)::bytea[])
    LIMIT sqlc.arg(row_limit)::bigint
) work;
