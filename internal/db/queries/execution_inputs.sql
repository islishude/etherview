-- name: ScheduleExecutionInputs :execrows
-- Read both ends of the pending index. Only Core populates this bit. A
-- published outbox message can still need inputs, and vice versa.
WITH picked AS (
    (SELECT id FROM transactional_outbox WHERE chain_id=sqlc.arg(chain_id)::numeric AND inputs_pending ORDER BY id LIMIT 64)
    UNION
    (SELECT id FROM transactional_outbox WHERE chain_id=sqlc.arg(chain_id)::numeric AND inputs_pending ORDER BY id DESC LIMIT 64)
), pending AS (
    SELECT o.id,o.chain_id,decode(substr(o.message_key,3),'hex') AS block_hash
    FROM picked p JOIN transactional_outbox o ON o.id=p.id
    WHERE o.inputs_pending ORDER BY o.id FOR UPDATE OF o SKIP LOCKED
), targets AS (
    SELECT c.chain_id,c.number,c.block_hash,s.receipt_count,b.block_access_list_hash_raw
    FROM pending p JOIN canonical_blocks c ON c.chain_id=p.chain_id AND c.block_hash=p.block_hash
    JOIN core_bundle_seals s ON s.chain_id=c.chain_id AND s.block_hash=c.block_hash AND s.revision=c.bundle_revision
    JOIN blocks b ON b.chain_id=c.chain_id AND b.number=c.number AND b.hash=c.block_hash
), execution AS (
    INSERT INTO block_inputs(chain_id,block_number,block_hash,kind,version,generation)
    SELECT t.chain_id,t.number,t.block_hash,source.kind,1,1 FROM targets t
    CROSS JOIN (VALUES ('trace@4',sqlc.arg(trace_enabled)::boolean),('state_diff@3',sqlc.arg(diff_enabled)::boolean)) AS source(kind,enabled)
    WHERE t.receipt_count>0 AND source.enabled
    ON CONFLICT DO NOTHING
), balances AS (
    INSERT INTO bal_acquisitions(chain_id,block_number,block_hash,generation)
    SELECT chain_id,number,block_hash,1 FROM targets
    WHERE number>0 AND jsonb_typeof(block_access_list_hash_raw)='string'
    ON CONFLICT DO NOTHING
)
UPDATE transactional_outbox o SET inputs_pending=false FROM pending p WHERE o.id=p.id;
