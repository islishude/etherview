-- Fresh-database baseline: publication-aware explorer browsing.
CREATE SEQUENCE browsing_revision_seq;

CREATE TABLE browsing_blocks (
    chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    stage text NOT NULL,
    stage_version integer NOT NULL CHECK (stage_version > 0),
    block_number numeric(78,0) NOT NULL CHECK (block_number >= 0),
    identity text NOT NULL,
    configuration_digest text NOT NULL,
    complete boolean NOT NULL,
    revision bigint NOT NULL DEFAULT nextval('browsing_revision_seq'),
    PRIMARY KEY (chain_id, stage, stage_version, block_number)
);
CREATE INDEX browsing_blocks_revision_idx ON browsing_blocks
    (chain_id, stage, stage_version, revision DESC) INCLUDE (block_number);

CREATE TABLE browsing_coverage (
    chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    stage text NOT NULL,
    stage_version integer NOT NULL CHECK (stage_version > 0),
    configuration_digest text NOT NULL,
    covered nummultirange NOT NULL DEFAULT '{}'::nummultirange,
    PRIMARY KEY (chain_id, stage, stage_version, configuration_digest)
);

-- Called only when the authoritative ABI publication identity changes. The
-- browsing ABI advisory lock serializes directory deltas across block writers.
-- Index only a completed ABI publication. Withdrawals change selection
-- and coverage without walking the old block's logs or addresses.
CREATE FUNCTION refresh_address_event_block(target_chain numeric, target_number numeric, target_hash bytea) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM address_event_blocks
    WHERE chain_id=target_chain AND block_number=target_number AND block_hash=target_hash;
    DELETE FROM address_event_logs
    WHERE chain_id=target_chain AND block_number=target_number AND block_hash=target_hash;
    INSERT INTO event_signatures(signature,signature_digest,definition,digest)
    SELECT DISTINCT d.signature,sha256(convert_to(d.signature,'UTF8')),d.event_definition,sha256(convert_to(d.signature || d.event_definition::text,'UTF8')) FROM abi_decodings d
    WHERE d.chain_id=target_chain AND d.block_number=target_number AND d.block_hash=target_hash AND d.object_kind='log'
        AND d.status='decoded' AND d.signature IS NOT NULL AND d.event_definition IS NOT NULL
    ON CONFLICT (digest) DO NOTHING;
    INSERT INTO address_event_logs(chain_id,block_number,block_hash,log_index,tx_index,address,signature_id)
    SELECT l.chain_id,l.block_number,l.block_hash,l.log_index,l.tx_index,l.address,s.id
    FROM logs l
    JOIN abi_decodings d ON d.chain_id=l.chain_id AND d.block_number=l.block_number AND d.block_hash=l.block_hash
        AND d.transaction_hash=l.tx_hash AND d.object_kind='log' AND d.object_index=l.log_index::text AND d.status='decoded'
    JOIN event_signatures s ON s.digest=sha256(convert_to(d.signature || d.event_definition::text,'UTF8')) AND s.signature=d.signature AND s.definition=d.event_definition
    WHERE l.chain_id=target_chain AND l.block_number=target_number AND l.block_hash=target_hash;
    WITH contributions AS (
        INSERT INTO address_event_blocks(chain_id,block_number,block_hash,address,signature_id)
        SELECT DISTINCT chain_id,block_number,block_hash,address,signature_id FROM address_event_logs
        WHERE chain_id=target_chain AND block_number=target_number AND block_hash=target_hash
        RETURNING address,signature_id
    )
    INSERT INTO address_event_directory(chain_id,address,signature_id,name)
    SELECT target_chain,c.address,c.signature_id,s.name
    FROM contributions c JOIN event_signatures s ON s.id=c.signature_id
    ON CONFLICT DO NOTHING;
END
$$;

CREATE VIEW browsing_stages AS SELECT * FROM (VALUES ('core', 1), ('abi', 5), ('native_balance', 2), ('state_diff', 3), ('token', 2), ('trace', 4), ('userop', 1)) AS stages(name, version);

-- Serialize before reading publication state. Record each changed height
-- (including withdrawals) but merge the coverage delta once per digest.
CREATE FUNCTION refresh_browsing_stage(target_chain numeric, heights numeric[], target_stage text, target_version integer)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    delta record;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('browsing:' || target_chain::text || ':' || target_stage, 0));
    FOR delta IN
        WITH inputs AS (
            SELECT h.n,c.block_hash,
                CASE WHEN target_stage='core' THEN c.block_hash IS NOT NULL
                     ELSE coalesce(p.state='complete' AND (target_stage<>'native_balance' OR p.details->>'outcome'='indexed'),false)
                END AS complete,
                coalesce(p.details->>'configuration_digest','') AS digest,
                coalesce(encode(c.block_hash,'hex'),'') || ':' ||
                CASE WHEN target_stage='core' THEN
                    (CASE WHEN c.block_hash IS NULL THEN 'pending' ELSE 'complete' END)
                    || '::::' || coalesce(c.attachment::text,'') || ':' || coalesce(c.bundle_revision::text,'')
                ELSE coalesce(p.state,'pending') || ':' || coalesce(p.durable_job_id::text,'') ||
                    ':' || coalesce(p.job_generation::text,'') || ':' || coalesce(p.details->>'configuration_digest','')
                END AS identity
            FROM unnest(heights) h(n)
            LEFT JOIN canonical_blocks c ON c.chain_id=target_chain AND c.number=h.n
            LEFT JOIN LATERAL (
                SELECT state,durable_job_id,job_generation,details FROM published_block_stage_results
                WHERE target_stage<>'core' AND chain_id=target_chain AND block_number=h.n
                    AND block_hash=c.block_hash AND stage=target_stage AND stage_version=target_version
                OFFSET 0
            ) p ON true
        ), changes AS MATERIALIZED (
            SELECT i.*,b.complete AS was_complete,b.configuration_digest AS previous_digest
            FROM inputs i LEFT JOIN browsing_blocks b ON b.chain_id=target_chain AND b.stage=target_stage
                AND b.stage_version=target_version AND b.block_number=i.n
            WHERE (i.complete OR b.identity IS NOT NULL) AND i.identity IS DISTINCT FROM b.identity
        ), revisions AS (
            INSERT INTO browsing_blocks(chain_id,stage,stage_version,block_number,identity,configuration_digest,complete)
            SELECT target_chain,target_stage,target_version,n,identity,digest,complete FROM changes ORDER BY n
            ON CONFLICT (chain_id,stage,stage_version,block_number) DO UPDATE
            SET identity=excluded.identity,configuration_digest=excluded.configuration_digest,
                complete=excluded.complete,revision=excluded.revision
        ), events AS (
            INSERT INTO runtime_events(chain_id,event_type,payload)
            SELECT target_chain,'status',jsonb_build_object('reason','browsing_publication','stage',target_stage,'block_number',n::text)
            FROM changes WHERE complete OR was_complete ORDER BY n
        ), edits AS (
            SELECT previous_digest AS digest,n,false AS add_height FROM changes
            WHERE was_complete AND (NOT complete OR previous_digest<>digest)
            UNION ALL
            SELECT digest,n,true FROM changes
            WHERE complete AND (was_complete IS NOT TRUE OR previous_digest<>digest)
        )
        SELECT digest,coalesce(range_agg(numrange(n,n+1,'[)')) FILTER (WHERE add_height),'{}') AS added,
            coalesce(range_agg(numrange(n,n+1,'[)')) FILTER (WHERE NOT add_height),'{}') AS removed,
            NULL::numeric AS event_number,NULL::bytea AS event_hash
        FROM edits WHERE target_stage<>'core' GROUP BY digest
        UNION ALL
        SELECT NULL,NULL,NULL,n,block_hash FROM changes WHERE target_stage='abi' AND complete
    LOOP
        IF delta.event_number IS NOT NULL THEN
            PERFORM refresh_address_event_block(target_chain,delta.event_number,delta.event_hash);
        ELSE
            INSERT INTO browsing_coverage(chain_id,stage,stage_version,configuration_digest,covered)
            VALUES (target_chain,target_stage,target_version,delta.digest,delta.added)
            ON CONFLICT (chain_id,stage,stage_version,configuration_digest) DO UPDATE
            SET covered=(browsing_coverage.covered-delta.removed)+excluded.covered;
        END IF;
    END LOOP;
END
$$;

-- Each writer records only its own transaction's affected identities. The
-- deferred drain observes final publication state once, in a stable lock order.
CREATE TABLE browsing_refresh_work (
    transaction_id xid8 NOT NULL DEFAULT pg_current_xact_id(),
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    stage text NOT NULL,
    PRIMARY KEY (transaction_id, chain_id, stage, block_number)
);

CREATE FUNCTION flush_browsing_refresh() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    target record;
BEGIN
    -- Source-table trigger order may schedule this drain before the deferred
    -- proxy/chart drains. Acquire their lock prefix before any browsing lock,
    -- including for transactions that also changed outbox publication state.
    FOR target IN SELECT DISTINCT chain_id FROM browsing_refresh_work
        WHERE transaction_id = pg_current_xact_id() ORDER BY chain_id LOOP
        PERFORM pg_advisory_xact_lock(hashtextextended('etherview:proxy-interaction-coverage:'||target.chain_id::text,0));
        IF EXISTS(SELECT FROM chart_source_refresh_work w WHERE w.transaction_id=pg_current_xact_id()
                  AND w.chain_id=target.chain_id) THEN
            PERFORM pg_advisory_xact_lock(hashtextextended('chart-source:'||target.chain_id::text,0));
        END IF;
    END LOOP;
    -- Drain the transaction in one delete. Take each stage lock once
    -- and use the same order for all writers, including multi-block repairs.
    FOR target IN
        WITH affected AS (
            DELETE FROM browsing_refresh_work WHERE transaction_id = pg_current_xact_id()
            RETURNING chain_id, block_number, stage
        )
        SELECT a.chain_id, a.stage, s.version, array_agg(a.block_number ORDER BY a.block_number) AS heights
        FROM affected a JOIN browsing_stages s ON s.name=a.stage
        GROUP BY a.chain_id, a.stage, s.version ORDER BY a.chain_id, a.stage
    LOOP
        PERFORM refresh_browsing_stage(target.chain_id, target.heights, target.stage, target.version);
    END LOOP;
    RETURN NULL;
END
$$;
CREATE CONSTRAINT TRIGGER browsing_refresh_flush AFTER INSERT ON browsing_refresh_work
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION flush_browsing_refresh();

CREATE FUNCTION refresh_browsing_source() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    source jsonb;
    target_number numeric;
    target_hash text;
BEGIN
    -- Only the first journal proves publication. Avoid converting large
    -- payloads to JSON during a batch fork switch.
    IF TG_TABLE_NAME='block_journals' THEN
        IF (TG_OP='INSERT' OR OLD.sequence<>1) AND (TG_OP='DELETE' OR NEW.sequence<>1) THEN RETURN NULL; END IF;
    END IF;
    -- A queued or leased job cannot contribute a stage publication.
    IF TG_TABLE_NAME='durable_jobs' THEN
        IF (TG_OP='INSERT' OR OLD.status NOT IN ('succeeded','failed'))
           AND (TG_OP='DELETE' OR NEW.status NOT IN ('succeeded','failed')) THEN RETURN NULL; END IF;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF TG_TABLE_NAME = 'durable_jobs' THEN
            -- Publication depends on a cleared lease, never the renewed expiry.
            IF ROW(NEW.kind, NEW.chain_id, NEW.stage, NEW.stage_version, NEW.payload,
                NEW.status, NEW.requested_generation, NEW.claimed_generation,
                NEW.completed_generation, NEW.leased_generation, NEW.leased_by,
                NEW.lease_token, NEW.lease_expires_at IS NULL, NEW.result)
               IS NOT DISTINCT FROM
               ROW(OLD.kind, OLD.chain_id, OLD.stage, OLD.stage_version, OLD.payload,
                OLD.status, OLD.requested_generation, OLD.claimed_generation,
                OLD.completed_generation, OLD.leased_generation, OLD.leased_by,
                OLD.lease_token, OLD.lease_expires_at IS NULL, OLD.result) THEN RETURN NULL; END IF;
        ELSIF TG_TABLE_NAME = 'transactional_outbox' THEN
            IF ROW(NEW.id, NEW.chain_id, NEW.topic, NEW.message_key, NEW.published_at IS NULL) IS NOT DISTINCT FROM
               ROW(OLD.id, OLD.chain_id, OLD.topic, OLD.message_key, OLD.published_at IS NULL) THEN RETURN NULL; END IF;
        ELSIF to_jsonb(OLD) - 'updated_at' IS NOT DISTINCT FROM to_jsonb(NEW) - 'updated_at' THEN
            RETURN NULL;
        END IF;
    END IF;
    FOR source IN SELECT DISTINCT value FROM jsonb_array_elements(
        CASE WHEN TG_OP = 'INSERT' THEN jsonb_build_array(to_jsonb(NEW))
             WHEN TG_OP = 'DELETE' THEN jsonb_build_array(to_jsonb(OLD))
             ELSE jsonb_build_array(to_jsonb(OLD), to_jsonb(NEW)) END
    ) LOOP
        IF TG_TABLE_NAME = 'durable_jobs' AND source->>'kind' <> 'enrichment' THEN CONTINUE; END IF;
        IF TG_TABLE_NAME = 'transactional_outbox' AND source->>'topic' <> 'core.block.canonical' THEN CONTINUE; END IF;
        target_number := COALESCE(source->>'block_number', source->>'number', source->'payload'->>'block_number')::numeric;
        IF target_number IS NULL THEN
            target_hash := COALESCE(source->>'block_hash', source->>'message_key');
            IF target_hash IS NULL OR target_hash !~ '^(0x|\\x)[0-9a-fA-F]{64}$' THEN CONTINUE; END IF;
            SELECT number INTO target_number FROM blocks WHERE chain_id = (source->>'chain_id')::numeric
              AND hash = decode(regexp_replace(target_hash, '^(0x|\\x)', ''), 'hex');
        END IF;
        IF target_number IS NULL THEN CONTINUE; END IF;
        INSERT INTO browsing_refresh_work(chain_id, block_number, stage)
        SELECT (source->>'chain_id')::numeric, target_number, name
        FROM browsing_stages
        WHERE ((TG_TABLE_NAME = 'canonical_blocks' OR TG_TABLE_NAME='transactional_outbox')
             AND ((TG_TABLE_NAME='canonical_blocks' AND name='core') OR EXISTS (
               SELECT FROM browsing_blocks b WHERE b.chain_id=(source->>'chain_id')::numeric
                 AND b.block_number=target_number AND b.stage=name AND b.stage_version=version
             ) OR EXISTS (
               SELECT FROM block_stage_results p WHERE p.chain_id=(source->>'chain_id')::numeric
                 AND p.block_number=target_number AND p.stage=name AND p.stage_version=version
             )))
           OR (name='native_balance' AND (
                TG_TABLE_NAME LIKE 'native_balance_publications%' OR TG_TABLE_NAME='native_balance_conflicts'
                OR source->>'stage' IN ('state_diff','state_diff@3')))
           OR (TG_TABLE_NAME = 'block_journals'
               AND source->>'stage' = name || '@' || version::text)
           OR (source->>'stage' = name AND (source->>'stage_version')::integer = version)
        ON CONFLICT DO NOTHING;
    END LOOP;
    RETURN NULL;
END
$$;

CREATE TRIGGER browsing_balance AFTER INSERT OR UPDATE OR DELETE ON native_balance_publications FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
CREATE TRIGGER browsing_conflicts AFTER INSERT OR UPDATE OR DELETE ON native_balance_conflicts FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
-- Core changes already arrive in batches. Transition tables avoid converting
-- every row to JSON and probing every disabled stage at every height.
CREATE FUNCTION queue_browsing_canonical() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO browsing_refresh_work(chain_id,block_number,stage)
    SELECT chain_id,number,'core' FROM changed_slots
    UNION ALL
    SELECT c.chain_id,c.number,b.stage FROM changed_slots c CROSS JOIN browsing_stages s
    JOIN browsing_blocks b ON b.chain_id=c.chain_id AND b.block_number=c.number
        AND b.stage=s.name AND b.stage_version=s.version WHERE s.name<>'core'
    UNION ALL
    SELECT c.chain_id,c.number,p.stage FROM changed_slots c JOIN block_stage_results p
      ON p.chain_id=c.chain_id AND p.block_number=c.number
    ON CONFLICT DO NOTHING;
    RETURN NULL;
END
$$;
CREATE TRIGGER browsing_canonical_insert AFTER INSERT ON canonical_blocks
REFERENCING NEW TABLE AS changed_slots FOR EACH STATEMENT EXECUTE FUNCTION queue_browsing_canonical();
CREATE TRIGGER browsing_canonical_delete AFTER DELETE ON canonical_blocks
REFERENCING OLD TABLE AS changed_slots FOR EACH STATEMENT EXECUTE FUNCTION queue_browsing_canonical();
CREATE TRIGGER browsing_canonical AFTER UPDATE ON canonical_blocks FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
CREATE TRIGGER browsing_jobs AFTER INSERT OR UPDATE OR DELETE ON durable_jobs FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
CREATE TRIGGER browsing_results AFTER INSERT OR UPDATE OR DELETE ON block_stage_results FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
CREATE TRIGGER browsing_journals AFTER INSERT OR UPDATE OR DELETE ON block_journals FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();
CREATE TRIGGER browsing_outbox AFTER INSERT OR UPDATE OR DELETE ON transactional_outbox FOR EACH ROW EXECUTE FUNCTION refresh_browsing_source();

-- Genesis absence is a proof of zero only for the verified allocation bound
-- to this chain's canonical block zero. Share the predicate with status.
CREATE VIEW native_balance_genesis AS
SELECT i.chain_id, i.block_hash, x.disputed_addresses
FROM genesis_state_imports i
JOIN chains network ON network.chain_id=i.chain_id AND network.genesis_hash=i.block_hash
JOIN canonical_blocks c ON c.chain_id=i.chain_id AND c.number=0 AND c.block_hash=i.block_hash
JOIN blocks b ON b.chain_id=c.chain_id AND b.number=0 AND b.hash=c.block_hash
LEFT JOIN native_balance_conflicts x ON x.chain_id=i.chain_id AND x.block_number=0 AND x.block_hash=i.block_hash
WHERE i.state='complete' AND lower(b.raw->>'stateRoot')='0x' || encode(i.state_root,'hex');

-- The local tip can be isolated above a gap. Count disjoint missing ranges
-- from height one, independent of the configured Core start and readiness.
CREATE VIEW native_balance_coverage AS
WITH bounds AS (
    SELECT network.chain_id, (genesis.chain_id IS NOT NULL AND genesis.disputed_addresses IS NULL) AS genesis_complete,
           COALESCE(tip.number,0) AS tip,
           nummultirange(numrange(1,COALESCE(tip.number,0)+1,'[)')) AS wanted,
           COALESCE(coverage.covered,'{}'::nummultirange) AS covered
    FROM chains network
    LEFT JOIN native_balance_genesis genesis ON genesis.chain_id=network.chain_id
    LEFT JOIN LATERAL (
        SELECT c.number FROM canonical_blocks c WHERE c.chain_id=network.chain_id
        ORDER BY c.number DESC LIMIT 1
    ) tip ON TRUE
    LEFT JOIN browsing_coverage coverage ON coverage.chain_id=network.chain_id
        AND coverage.stage='native_balance' AND coverage.stage_version=2 AND coverage.configuration_digest=''
), ranges AS (
    SELECT chain_id, genesis_complete, tip, wanted-covered AS missing, wanted*covered AS present
    FROM bounds
)
SELECT chain_id, genesis_complete,
       CASE WHEN genesis_complete THEN COALESCE(lower(missing)-1, tip)::text ELSE '' END AS indexed_through,
       COALESCE((upper(present)-1)::text, '') AS highest_indexed_block,
       (genesis_complete AND isempty(missing)) AS coverage_complete,
       COALESCE(lower(missing)::text,'') AS first_gap,
       (SELECT count(*) FROM unnest(missing))::text AS gap_ranges
FROM ranges;

CREATE INDEX native_balance_pending_inputs ON durable_jobs (chain_id, (payload->>'block_hash'))
WHERE kind='enrichment' AND status IN ('queued','leased')
  AND ((stage='native_balance' AND stage_version=2) OR (stage='state_diff' AND stage_version=3));
