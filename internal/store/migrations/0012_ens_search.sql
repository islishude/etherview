-- Fresh-database baseline: ens search.

CREATE TABLE operator_labels (
    id bigint NOT NULL GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME operator_labels_id_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    chain_id numeric(78,0) NOT NULL,
    object_kind text NOT NULL,
    object_key text NOT NULL,
    label text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT operator_labels_label_check CHECK (((length(label) >= 1) AND (length(label) <= 256))),
    CONSTRAINT operator_labels_object_key_check CHECK (((length(object_key) >= 1) AND (length(object_key) <= 256))),
    CONSTRAINT operator_labels_object_kind_check CHECK ((object_kind = ANY (ARRAY['address'::text, 'block'::text, 'transaction'::text, 'token'::text, 'contract'::text]))),
    CONSTRAINT operator_labels_chain_id_object_kind_object_key_key UNIQUE (chain_id, object_kind, object_key),
    CONSTRAINT operator_labels_pkey PRIMARY KEY (id),
    CONSTRAINT operator_labels_chain_id_fkey FOREIGN KEY (chain_id) REFERENCES chains(chain_id)
);

-- ADR-0058 background ENS facts and publications. No request-time cache tables.
CREATE TABLE ens_sync_sources (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target_chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    source_chain_id numeric(78,0) NOT NULL CHECK (source_chain_id > 0),
    genesis_hash bytea NOT NULL CHECK (octet_length(genesis_hash) = 32),
    policy_digest bytea NOT NULL CHECK (octet_length(policy_digest) = 32),
    manifest_digest bytea NOT NULL CHECK (octet_length(manifest_digest) = 32),
    start_number numeric(78,0) NOT NULL CHECK (start_number >= 0),
    start_hash bytea NOT NULL CHECK (octet_length(start_hash) = 32),
    CHECK (source_chain_id = target_chain_id),
    CHECK (start_number <> 0 OR start_hash = genesis_hash),
    UNIQUE (id, source_chain_id),
    UNIQUE (target_chain_id, source_chain_id, genesis_hash, policy_digest)
);

-- ENS stores only references and attachment evidence, never a second chain.
CREATE TABLE ens_sync_block_refs (
    source_id bigint NOT NULL,
    chain_id numeric(78,0) NOT NULL,
    hash bytea NOT NULL,
    core_attachment bigint NOT NULL,
    core_bundle_revision bigint NOT NULL,
    PRIMARY KEY (source_id, hash),
    FOREIGN KEY (source_id, chain_id) REFERENCES ens_sync_sources(id, source_chain_id),
    FOREIGN KEY (chain_id, hash) REFERENCES blocks(chain_id, hash)
);

CREATE VIEW ens_sync_blocks AS
SELECT r.source_id,b.number,b.hash,b.parent_hash,
       to_timestamp(b.timestamp::double precision)::timestamptz AS block_time,
       COALESCE(c.block_hash=b.hash AND c.attachment=r.core_attachment AND c.bundle_revision=r.core_bundle_revision,false)::boolean AS canonical
FROM ens_sync_block_refs r JOIN blocks b ON b.chain_id=r.chain_id AND b.hash=r.hash
LEFT JOIN canonical_blocks c ON c.chain_id=b.chain_id AND c.number=b.number;

-- A cursor is evidence only from the manifest's exact start through consecutive
-- parent-linked blocks. A target or successful poll alone is not coverage.
CREATE TABLE ens_sync_progress (
    source_id bigint PRIMARY KEY REFERENCES ens_sync_sources(id),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    projection_revision bigint NOT NULL DEFAULT 1 CHECK (projection_revision > 0),
    history_revision bigint NOT NULL DEFAULT 1,
    target_number numeric(78,0),
    target_hash bytea,
    scanned_number numeric(78,0),
    scanned_hash bytea,
    healthy_until timestamptz,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'active', 'unsupported', 'halted')),
    failure_code text CHECK (failure_code ~ '^[a-z][a-z0-9_]{0,63}$'),
    CHECK ((target_number IS NULL) = (target_hash IS NULL)),
    CHECK ((scanned_number IS NULL) = (scanned_hash IS NULL)),
    CHECK (scanned_number IS NULL OR (target_number IS NOT NULL AND scanned_number <= target_number)),
    FOREIGN KEY (source_id, target_hash) REFERENCES ens_sync_block_refs(source_id, hash),
    FOREIGN KEY (source_id, scanned_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);

-- A same-hash correction can be below the scanned tip. Resume at the
-- affected block without revoking exact observations at unrelated targets.
-- A reorg instead follows the old branch through the bounded rewind cursor.
CREATE FUNCTION rewind_repaired_ens_history() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    UPDATE ens_sync_progress p
    SET scanned_number=CASE WHEN OLD.number>s.start_number THEN OLD.number-1 END,
        scanned_hash=CASE WHEN OLD.number>s.start_number THEN b.parent_hash END,
        history_revision=p.history_revision+1, healthy_until=NULL, failure_code='core_repair'
    FROM ens_sync_sources s JOIN blocks b ON b.chain_id=s.source_chain_id
    WHERE p.source_id=s.id AND b.chain_id=OLD.chain_id AND b.hash=OLD.block_hash
      AND OLD.number BETWEEN s.start_number AND p.scanned_number
      AND EXISTS (SELECT FROM ens_sync_block_refs r WHERE r.source_id=s.id
          AND r.hash=OLD.block_hash AND r.core_attachment=OLD.attachment)
      AND p.state IN ('active','pending');
    RETURN NULL;
END
$$;
CREATE TRIGGER rewind_repaired_ens_history AFTER UPDATE OF bundle_revision ON canonical_blocks
FOR EACH ROW WHEN (OLD.attachment=NEW.attachment AND OLD.bundle_revision<>NEW.bundle_revision)
EXECUTE FUNCTION rewind_repaired_ens_history();

CREATE TABLE ens_sync_deployments (
    source_id bigint NOT NULL REFERENCES ens_sync_sources(id),
    address bytea NOT NULL CHECK (octet_length(address) = 20),
    protocol text NOT NULL CHECK (protocol IN ('v1', 'v2')),
    block_hash bytea NOT NULL,
    code_hash bytea NOT NULL CHECK (octet_length(code_hash) = 32),
    abi_digest bytea NOT NULL CHECK (octet_length(abi_digest) = 32),
    implementation_address bytea CHECK (octet_length(implementation_address) = 20),
    implementation_code_hash bytea CHECK (octet_length(implementation_code_hash) = 32),
    CHECK ((implementation_address IS NULL) = (implementation_code_hash IS NULL)),
    PRIMARY KEY (source_id, address),
    FOREIGN KEY (source_id, block_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);

CREATE FUNCTION valid_ens_sync_topics(topics bytea[]) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path = pg_catalog AS $$
    SELECT cardinality(topics) BETWEEN 0 AND 4
      AND (cardinality(topics) = 0 OR array_ndims(topics) = 1)
      AND NOT EXISTS (SELECT 1 FROM unnest(topics) AS topic WHERE topic IS NULL OR octet_length(topic) <> 32)
$$;

-- Core replaces logs in one transaction on repair. Validate each retained
-- position against the rewritten set at commit, not between delete and insert.
CREATE TABLE ens_sync_event_refs (
    source_id bigint NOT NULL,
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    log_index bigint NOT NULL,
    PRIMARY KEY (source_id, block_hash, log_index),
    FOREIGN KEY (source_id, chain_id) REFERENCES ens_sync_sources(id, source_chain_id),
    FOREIGN KEY (source_id, block_hash) REFERENCES ens_sync_block_refs(source_id, hash),
    FOREIGN KEY (chain_id, block_number, block_hash, log_index) REFERENCES logs(chain_id, block_number, block_hash, log_index) DEFERRABLE INITIALLY DEFERRED
);

CREATE VIEW ens_sync_events AS
SELECT r.source_id,r.block_hash,r.log_index,l.tx_hash AS transaction_hash,
       l.tx_index AS transaction_index,l.address AS emitter
FROM ens_sync_event_refs r JOIN logs l ON l.chain_id=r.chain_id
 AND l.block_number=r.block_number AND l.block_hash=r.block_hash AND l.log_index=r.log_index;

-- Event-time history, retaining core log identity and bounded decoded values.
CREATE TABLE ens_history_events (
    source_id bigint NOT NULL,
    block_hash bytea NOT NULL,
    log_index bigint NOT NULL,
    block_number numeric(78,0) NOT NULL,
    event_name text NOT NULL CHECK (octet_length(event_name) BETWEEN 1 AND 128),
    action text NOT NULL CHECK (action ~ '^[a-z_]{1,32}$'),
    fields jsonb NOT NULL CHECK (jsonb_typeof(fields) = 'array' AND octet_length(fields::text) <= 65536),
    PRIMARY KEY(source_id, block_hash, log_index),
    FOREIGN KEY(source_id, block_hash, log_index) REFERENCES ens_sync_event_refs(source_id, block_hash, log_index)
);
CREATE TABLE ens_history_states (
    source_id bigint NOT NULL,
    block_hash bytea NOT NULL,
    log_index bigint NOT NULL,
    kind text NOT NULL,
    key text NOT NULL,
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 65536),
    PRIMARY KEY(source_id, block_hash, log_index, kind, key),
    FOREIGN KEY(source_id, block_hash, log_index) REFERENCES ens_sync_event_refs(source_id, block_hash, log_index)
);
CREATE INDEX ens_history_states_key ON ens_history_states(source_id, kind, key);
CREATE INDEX ens_history_states_payload ON ens_history_states USING gin(payload jsonb_path_ops);
CREATE TABLE ens_history_subjects (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_id bigint NOT NULL,
    block_hash bytea NOT NULL,
    log_index bigint NOT NULL,
    node bytea NOT NULL CHECK(octet_length(node) = 32),
    UNIQUE(source_id, block_hash, log_index, node),
    FOREIGN KEY(source_id, block_hash, log_index) REFERENCES ens_history_events(source_id, block_hash, log_index)
);
CREATE INDEX ens_history_subjects_node ON ens_history_subjects(source_id, node);
CREATE TABLE ens_history_pending (
    source_id bigint NOT NULL,
    block_hash bytea NOT NULL,
    log_index bigint NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 8),
    retry_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(source_id, block_hash, log_index),
    FOREIGN KEY(source_id, block_hash, log_index) REFERENCES ens_history_events(source_id, block_hash, log_index)
);

-- Versioned protocol facts include graph edges, record bundles, lifecycle and
-- preimages. Projectors own each bounded payload's protocol-specific shape.
-- Versions advance independently of the source epoch. Jobs pin only the
-- projection keys they actually depend on; changes invalidate those jobs.
CREATE TABLE ens_sync_projections (
    source_id bigint NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    kind text NOT NULL CHECK (kind IN ('registration', 'control', 'registry_link', 'resolver_record', 'name_link', 'preimage', 'lifecycle')),
    key text NOT NULL CHECK (octet_length(key) BETWEEN 1 AND 512),
    deployment bytea NOT NULL,
    block_hash bytea NOT NULL,
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 65536),
    PRIMARY KEY (source_id, kind, key, revision),
    FOREIGN KEY (source_id, deployment) REFERENCES ens_sync_deployments(source_id, address),
    FOREIGN KEY (source_id, block_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);

CREATE TABLE ens_sync_candidates (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_id bigint NOT NULL REFERENCES ens_sync_sources(id),
    direction text NOT NULL CHECK (direction IN ('forward', 'primary', 'profile')),
    lookup_key text NOT NULL CHECK (octet_length(lookup_key) BETWEEN 1 AND 512),
    coin_type numeric(78,0) NOT NULL CHECK (coin_type >= 0),
    requested_generation bigint NOT NULL DEFAULT 1 CHECK (requested_generation > 0),
    discovery_revision bigint NOT NULL DEFAULT 1 CHECK (discovery_revision > 0),
    minimum_generation bigint NOT NULL DEFAULT 1 CHECK (minimum_generation BETWEEN 1 AND requested_generation),
    discovered_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    refresh_at timestamptz,
    UNIQUE (source_id, direction, lookup_key, coin_type),
    UNIQUE (source_id, id)
);
CREATE TABLE ens_sync_candidate_origins (
    source_id bigint NOT NULL,
    candidate_id bigint NOT NULL,
    kind text NOT NULL CHECK (kind IN ('event', 'indexed_address', 'import', 'genesis', 'reverse_result')),
    identity text NOT NULL CHECK (octet_length(identity) BETWEEN 1 AND 512),
    discovered_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (source_id, candidate_id, kind, identity),
    FOREIGN KEY (source_id, candidate_id) REFERENCES ens_sync_candidates(source_id, id)
);

CREATE TABLE ens_sync_jobs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_id bigint NOT NULL,
    candidate_id bigint NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    source_revision bigint NOT NULL CHECK (source_revision > 0),
    target_hash bytea NOT NULL,
    core_attachment bigint,
    core_bundle_revision bigint,
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'leased', 'complete', 'failed')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL CHECK (max_attempts BETWEEN 1 AND 100),
    retry_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    queued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    deadline timestamptz NOT NULL,
    lease_token uuid,
    lease_until timestamptz,
    failure_code text CHECK (failure_code ~ '^[a-z][a-z0-9_]{0,63}$'),
    CHECK (attempts <= max_attempts),
    CHECK ((state = 'leased') = (lease_token IS NOT NULL AND lease_until IS NOT NULL)),
    CHECK ((lease_token IS NULL) = (lease_until IS NULL)),
    CHECK (state <> 'failed' OR failure_code IS NOT NULL),
    UNIQUE (source_id, candidate_id, generation),
    UNIQUE (source_id, candidate_id, id, generation),
    UNIQUE (source_id, id),
    FOREIGN KEY (source_id, candidate_id) REFERENCES ens_sync_candidates(source_id, id),
    FOREIGN KEY (source_id, target_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);
CREATE INDEX ens_sync_jobs_due ON ens_sync_jobs(source_id, retry_at, id) WHERE state IN ('queued', 'leased');
CREATE INDEX ens_sync_candidates_refresh ON ens_sync_candidates(source_id, refresh_at, id);

CREATE TABLE ens_sync_job_dependencies (
    source_id bigint NOT NULL,
    job_id bigint NOT NULL,
    kind text NOT NULL,
    key text NOT NULL,
    revision bigint NOT NULL,
    PRIMARY KEY (source_id, job_id, kind, key),
    FOREIGN KEY (source_id, job_id) REFERENCES ens_sync_jobs(source_id, id),
    FOREIGN KEY (source_id, kind, key, revision) REFERENCES ens_sync_projections(source_id, kind, key, revision)
);

-- Exact-state observations watch relevant core log emitters. These references
-- are independent of the historical projection cursor and never copy logs.
CREATE TABLE ens_sync_job_watches (
 source_id bigint NOT NULL, job_id bigint NOT NULL, address bytea NOT NULL CHECK(octet_length(address)=20),
 PRIMARY KEY(source_id,job_id,address),
 FOREIGN KEY(source_id,job_id) REFERENCES ens_sync_jobs(source_id,id) ON DELETE CASCADE
);


CREATE TABLE ens_sync_observations (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_id bigint NOT NULL,
    candidate_id bigint NOT NULL,
    job_id bigint NOT NULL,
    lease_token uuid NOT NULL,
    generation bigint NOT NULL,
    source_revision bigint NOT NULL CHECK (source_revision > 0),
    block_hash bytea NOT NULL,
    deployment bytea NOT NULL CHECK(octet_length(deployment)=20),
    endpoint text NOT NULL CHECK (endpoint ~ '^[a-zA-Z0-9_-]{1,64}$'),
    evidence text NOT NULL CHECK (evidence IN ('projection', 'resolver')),
    outcome text NOT NULL CHECK (outcome IN ('resolved', 'not_found')),
    name text CHECK (octet_length(name) BETWEEN 1 AND 255),
    address bytea CHECK (octet_length(address) = 20),
    resolver bytea CHECK (octet_length(resolver) = 20),
    reverse_resolver bytea CHECK (octet_length(reverse_resolver) = 20),
    profile_data jsonb CHECK (profile_data IS NULL OR (jsonb_typeof(profile_data)='object' AND octet_length(profile_data::text)<8192)),
    observed_at timestamptz NOT NULL,
    valid_until timestamptz NOT NULL,
    CHECK (valid_until > observed_at),
    CHECK ((profile_data IS NOT NULL AND outcome='resolved' AND name IS NOT NULL AND address IS NULL AND resolver IS NULL) OR (outcome = 'resolved' AND name IS NOT NULL AND address IS NOT NULL AND resolver IS NOT NULL)
        OR (outcome = 'not_found' AND resolver IS NULL AND reverse_resolver IS NULL)),
    UNIQUE (source_id, candidate_id, generation),
    UNIQUE (source_id, candidate_id, id),
    FOREIGN KEY (source_id, candidate_id, job_id, generation) REFERENCES ens_sync_jobs(source_id, candidate_id, id, generation),
    FOREIGN KEY (source_id, block_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);

CREATE FUNCTION ens_sync_job_current(job bigint) RETURNS boolean LANGUAGE sql STABLE AS $$
 -- Bound join planning before expanding the core-backed block views. This
 -- predicate also runs during publication while the chain lock is held.
 WITH candidate_job AS MATERIALIZED (
  SELECT j.id,j.source_id,j.candidate_id,j.generation,p.scanned_number,j.target_hash,j.core_attachment,j.core_bundle_revision,s.source_chain_id,s.genesis_hash
  FROM ens_sync_jobs j
  JOIN ens_sync_sources s ON s.id=j.source_id
  JOIN ens_sync_progress p ON p.source_id=s.id AND p.revision=j.source_revision
  JOIN ens_sync_candidates c ON c.id=j.candidate_id AND c.source_id=s.id
  WHERE j.id=job AND j.generation>=c.minimum_generation AND p.state NOT IN ('halted','unsupported')
 )
 SELECT EXISTS(SELECT 1 FROM candidate_job j
 JOIN ens_sync_blocks b ON b.source_id=j.source_id AND b.hash=j.target_hash AND b.canonical
 JOIN canonical_blocks cb ON cb.chain_id=j.source_chain_id AND cb.number=b.number AND cb.block_hash=b.hash AND cb.attachment=j.core_attachment AND cb.bundle_revision=j.core_bundle_revision
 JOIN chains ch ON ch.chain_id=j.source_chain_id AND ch.genesis_hash=j.genesis_hash
 WHERE (j.scanned_number>=b.number OR NOT EXISTS (
  SELECT 1 FROM ens_sync_observations o WHERE o.source_id=j.source_id AND o.candidate_id=j.candidate_id
  AND o.generation=j.generation AND o.evidence='projection'))
 AND NOT EXISTS(SELECT 1 FROM ens_sync_job_watches w
  JOIN logs l ON l.chain_id=j.source_chain_id AND l.address=w.address AND l.block_number>b.number
  JOIN canonical_blocks live ON live.chain_id=l.chain_id AND live.number=l.block_number AND live.block_hash=l.block_hash
  WHERE w.source_id=j.source_id AND w.job_id=j.id)
 AND NOT EXISTS(SELECT 1 FROM ens_sync_job_dependencies d
  JOIN ens_sync_projections f ON f.source_id=d.source_id AND f.kind=d.kind AND f.key=d.key AND f.revision=d.revision
  JOIN ens_sync_blocks fb ON fb.source_id=f.source_id AND fb.hash=f.block_hash
  WHERE d.source_id=j.source_id AND d.job_id=j.id AND (NOT fb.canonical OR fb.number>b.number OR EXISTS(
   SELECT 1 FROM ens_sync_projections n JOIN ens_sync_blocks nb ON nb.source_id=n.source_id AND nb.hash=n.block_hash AND nb.canonical
   WHERE n.source_id=d.source_id AND n.kind=d.kind AND n.key=d.key AND n.revision>d.revision)))
 );
$$;

-- Source publications are immutable building blocks for effective
-- effective selection and durable names-event publication.
CREATE TABLE ens_sync_publications (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_id bigint NOT NULL,
    candidate_id bigint NOT NULL,
    observation_id bigint NOT NULL,
    published_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    retain_until timestamptz NOT NULL CHECK (retain_until > published_at),
    UNIQUE (observation_id),
    FOREIGN KEY (source_id, candidate_id, observation_id) REFERENCES ens_sync_observations(source_id, candidate_id, id)
);
CREATE INDEX ens_sync_publications_lookup ON ens_sync_publications(source_id, candidate_id, id DESC);

CREATE FUNCTION reject_ens_sync_mutation() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF OLD IS DISTINCT FROM NEW THEN
        RAISE EXCEPTION 'ENS synchronization evidence is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER ens_sync_sources_immutable BEFORE UPDATE ON ens_sync_sources FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_sync_deployments_immutable BEFORE UPDATE ON ens_sync_deployments FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_history_events_immutable BEFORE UPDATE ON ens_history_events FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_history_states_immutable BEFORE UPDATE ON ens_history_states FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_history_subjects_immutable BEFORE UPDATE ON ens_history_subjects FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_sync_events_immutable BEFORE UPDATE ON ens_sync_event_refs FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_sync_projections_immutable BEFORE UPDATE ON ens_sync_projections FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_sync_observations_immutable BEFORE UPDATE ON ens_sync_observations FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TRIGGER ens_sync_publications_immutable BEFORE UPDATE ON ens_sync_publications FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

CREATE TRIGGER ens_sync_job_dependencies_immutable BEFORE UPDATE ON ens_sync_job_dependencies FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

-- Completed collector blocks are separate from headers observed as targets or
-- deployment identities. Their attachment stamps fence disabled-period reorgs.
CREATE TABLE ens_sync_scans (
    source_id bigint NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    core_attachment bigint NOT NULL,
    core_bundle_revision bigint NOT NULL,
    PRIMARY KEY (source_id, block_hash),
    FOREIGN KEY (source_id, block_hash) REFERENCES ens_sync_block_refs(source_id, hash)
);
CREATE INDEX ens_sync_scans_rewind ON ens_sync_scans(source_id, block_number DESC);

CREATE TABLE ens_sync_address_cursors (
    source_id bigint PRIMARY KEY REFERENCES ens_sync_sources(id),
    after_address bytea NOT NULL DEFAULT '\x' CHECK (octet_length(after_address) IN (0,20)),
    cycle bigint NOT NULL DEFAULT 0 CHECK (cycle >= 0)
);

-- A genesis contract has authenticated deployment/code evidence, not a set of
-- fabricated registration events. Preallocated resolver records still require
-- a verified state baseline or background resolution before proving absence.
CREATE TABLE ens_sync_genesis_baselines (
    source_id bigint NOT NULL,
    deployment bytea NOT NULL,
    genesis_hash bytea NOT NULL CHECK (octet_length(genesis_hash)=32),
    document_digest bytea NOT NULL CHECK (octet_length(document_digest)=32),
    PRIMARY KEY (source_id, deployment),
    FOREIGN KEY (source_id, deployment) REFERENCES ens_sync_deployments(source_id,address)
);
CREATE TRIGGER ens_sync_genesis_baselines_immutable BEFORE UPDATE ON ens_sync_genesis_baselines FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

-- Registry changes invalidate projection dependencies immediately. This cursor
-- bounds subsequent name-path discovery without discarding concurrent dirties.
CREATE TABLE ens_sync_graph_work (
    source_id bigint PRIMARY KEY REFERENCES ens_sync_sources(id),
    requested_revision bigint NOT NULL DEFAULT 1 CHECK (requested_revision > 0),
    running_revision bigint NOT NULL DEFAULT 1 CHECK (running_revision > 0),
    after_key text NOT NULL DEFAULT '' CHECK (octet_length(after_key) <= 512),
    pending boolean NOT NULL DEFAULT true
);

CREATE TABLE ens_effective_policies (
    target_chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    policy_digest bytea NOT NULL CHECK (octet_length(policy_digest)=32),
    source_id bigint NOT NULL REFERENCES ens_sync_sources(id),
    coin_type numeric(78,0) NOT NULL CHECK (coin_type>=0),
    PRIMARY KEY(target_chain_id,policy_digest)
);
CREATE TRIGGER ens_effective_policies_immutable BEFORE UPDATE ON ens_effective_policies FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

CREATE TABLE ens_effective_publications (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target_chain_id numeric(78,0) NOT NULL,
    policy_digest bytea NOT NULL,
    direction text NOT NULL CHECK (direction IN ('forward','primary','profile')),
    lookup_key text NOT NULL CHECK (octet_length(lookup_key) BETWEEN 1 AND 512),
    selected_publication_id bigint REFERENCES ens_sync_publications(id),
    state text NOT NULL CHECK (state IN ('resolved','not_found','unavailable')),
    code text CHECK (code ~ '^[a-z][a-z0-9_]{0,63}$'),
    name text CHECK (octet_length(name) BETWEEN 1 AND 255),
    address bytea CHECK (octet_length(address)=20),
    valid_until timestamptz,
    retain_until timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(target_chain_id,policy_digest) REFERENCES ens_effective_policies(target_chain_id,policy_digest),
    CHECK (retain_until>created_at),
    CHECK ((state='unavailable' AND selected_publication_id IS NULL AND name IS NULL AND address IS NULL AND valid_until IS NULL AND code IS NOT NULL)
      OR (state<>'unavailable' AND selected_publication_id IS NOT NULL AND valid_until IS NOT NULL AND code IS NULL)),
    CHECK (state<>'resolved' OR (name IS NOT NULL AND (address IS NOT NULL OR direction='profile'))),
    CHECK (valid_until IS NULL OR retain_until>=valid_until)
);
CREATE INDEX ens_effective_publications_lookup ON ens_effective_publications(target_chain_id,policy_digest,direction,lookup_key,id DESC);
CREATE TRIGGER ens_effective_publications_immutable BEFORE UPDATE ON ens_effective_publications FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

-- Effective publication validity is shared by catalog reads and housekeeping.
-- No network state or request-time mutation participates in these predicates.
CREATE FUNCTION ens_sync_publication_current(publication bigint) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT EXISTS(SELECT 1 FROM ens_sync_publications pub
 JOIN ens_sync_observations o ON o.id=pub.observation_id
 JOIN ens_sync_jobs j ON j.id=o.job_id AND j.state='complete'
 WHERE pub.id=publication AND pub.retain_until>clock_timestamp() AND o.valid_until>clock_timestamp()
 AND ens_sync_job_current(j.id));
$$;
CREATE FUNCTION ens_effective_publication_current(publication bigint) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT EXISTS(SELECT 1 FROM ens_effective_publications e
 JOIN ens_effective_policies p ON p.target_chain_id=e.target_chain_id AND p.policy_digest=e.policy_digest
 WHERE e.id=publication AND e.state<>'unavailable' AND e.valid_until>clock_timestamp() AND e.retain_until>clock_timestamp()
 AND ens_sync_publication_current(e.selected_publication_id));
$$;

-- Directory membership is canonical discovery evidence, independent of resolver
-- success and registration lifecycle. Imports remain explicitly operator facts.
CREATE FUNCTION ens_name_known(source bigint, requested_name text) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT EXISTS(SELECT 1 FROM ens_sync_candidates c JOIN ens_sync_candidate_origins o ON o.source_id=c.source_id AND o.candidate_id=c.id
 WHERE c.source_id=source AND c.direction='forward' AND c.lookup_key=requested_name AND (
 o.kind IN ('import','genesis') OR (o.kind='event' AND EXISTS(SELECT 1 FROM ens_sync_blocks b WHERE b.source_id=source AND b.canonical AND '0x'||encode(b.hash,'hex')=split_part(o.identity,'/',1)))
 OR (o.kind='reverse_result' AND EXISTS(SELECT 1 FROM ens_sync_observations r JOIN ens_sync_blocks b ON b.source_id=r.source_id AND b.hash=r.block_hash AND b.canonical WHERE r.source_id=source AND r.candidate_id::text=o.identity AND r.name=requested_name))));
$$;
-- Forward discovery changes the list of names even before a resolution
-- exists. Effective publications already emit their own names event.
CREATE FUNCTION notify_ens_discovered_name() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 INSERT INTO runtime_events(chain_id,event_type,payload)
 SELECT s.target_chain_id,'names',jsonb_build_object('directory',c.id::text)
 FROM ens_sync_candidates c JOIN ens_sync_sources s ON s.id=c.source_id
 WHERE c.source_id=NEW.source_id AND c.id=NEW.candidate_id AND c.direction='forward';
 RETURN NEW;
END;
$$;
CREATE TRIGGER ens_discovered_name AFTER INSERT ON ens_sync_candidate_origins FOR EACH ROW EXECUTE FUNCTION notify_ens_discovered_name();

CREATE FUNCTION notify_ens_source_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.revision IS DISTINCT FROM OLD.revision OR NEW.state IS DISTINCT FROM OLD.state THEN
  INSERT INTO runtime_events(chain_id,event_type,payload)
  SELECT DISTINCT target_chain_id,'names',jsonb_build_object('source',NEW.source_id::text,'invalidated',true)
  FROM ens_effective_policies WHERE source_id=NEW.source_id;
 ELSIF (NEW.target_hash IS DISTINCT FROM NEW.scanned_hash) IS DISTINCT FROM (OLD.target_hash IS DISTINCT FROM OLD.scanned_hash) THEN
  INSERT INTO runtime_events(chain_id,event_type,payload)
  SELECT DISTINCT target_chain_id,'status',jsonb_build_object('source',NEW.source_id::text,'reason','names_progress')
  FROM ens_effective_policies WHERE source_id=NEW.source_id;
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER ens_source_change AFTER UPDATE ON ens_sync_progress FOR EACH ROW EXECUTE FUNCTION notify_ens_source_change();

CREATE TABLE ens_effective_retention (
 target_chain_id numeric(78,0) NOT NULL, policy_digest bytea NOT NULL,
 min_publication bigint NOT NULL CHECK(min_publication>=0),
 PRIMARY KEY(target_chain_id,policy_digest),
 FOREIGN KEY(target_chain_id,policy_digest) REFERENCES ens_effective_policies(target_chain_id,policy_digest)
);

-- ENS can publish while the core status reporter is idle. Retain the same
-- 256-event window as the application's durable broker in that case too.
CREATE FUNCTION prune_ens_event_window() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM runtime_events WHERE chain_id=NEW.chain_id AND id<COALESCE((
  SELECT id FROM runtime_events WHERE chain_id=NEW.chain_id ORDER BY id DESC OFFSET 255 LIMIT 1),0);
 RETURN NEW;
END;
$$;
CREATE TRIGGER ens_event_window AFTER INSERT ON runtime_events FOR EACH ROW
 WHEN (NEW.event_type='names') EXECUTE FUNCTION prune_ens_event_window();

CREATE TABLE ens_sync_imports (
 source_id bigint NOT NULL REFERENCES ens_sync_sources(id), batch_id text NOT NULL CHECK(batch_id ~ '^[a-zA-Z0-9_-]{1,64}$'),
 digest bytea NOT NULL CHECK(octet_length(digest)=32), count integer NOT NULL CHECK(count BETWEEN 1 AND 1000),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(source_id,batch_id)
);
CREATE TRIGGER ens_sync_imports_immutable BEFORE UPDATE ON ens_sync_imports FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();
CREATE TABLE ens_sync_replays (
 batch_id text NOT NULL CHECK(batch_id ~ '^[a-zA-Z0-9_-]{1,64}$'),
 row_limit integer NOT NULL CHECK(row_limit BETWEEN 1 AND 1000),
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, source_id bigint NOT NULL REFERENCES ens_sync_sources(id),
 after_candidate bigint NOT NULL CHECK(after_candidate>=0), through_candidate bigint NOT NULL CHECK(through_candidate>=after_candidate),
 count integer NOT NULL CHECK(count BETWEEN 0 AND 1000),reason text NOT NULL CHECK(octet_length(reason) BETWEEN 1 AND 128),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(source_id,batch_id)
);
CREATE TRIGGER ens_sync_replays_immutable BEFORE UPDATE ON ens_sync_replays FOR EACH ROW EXECUTE FUNCTION reject_ens_sync_mutation();

-- Prefix seeks use byte ordering independent of the database locale.
-- Only the searchable prefix of on-chain metadata belongs in a B-tree.
CREATE INDEX operator_labels_prefix ON operator_labels (chain_id, lower(label) COLLATE "C", object_kind, object_key);
CREATE INDEX ens_names_prefix ON ens_sync_candidates (source_id, coin_type, lookup_key COLLATE "C") WHERE direction='forward';
CREATE INDEX token_names_prefix ON token_contracts (chain_id, lower(left(name,256)) COLLATE "C", address);
CREATE INDEX token_symbols_prefix ON token_contracts (chain_id, lower(left(symbol,256)) COLLATE "C", address);
CREATE INDEX verified_names_prefix ON verified_contracts (chain_id, lower(contract_name) COLLATE "C", address);

-- A correction can replace a label or observation within its chain only.
CREATE FUNCTION reject_search_chain_change() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
 RAISE EXCEPTION 'search source chain_id is immutable';
END;
$$;
CREATE TRIGGER operator_labels_chain_guard BEFORE UPDATE OF chain_id ON operator_labels
FOR EACH ROW WHEN (OLD.chain_id IS DISTINCT FROM NEW.chain_id) EXECUTE FUNCTION reject_search_chain_change();
CREATE TRIGGER token_contracts_chain_guard BEFORE UPDATE OF chain_id ON token_contracts
FOR EACH ROW WHEN (OLD.chain_id IS DISTINCT FROM NEW.chain_id) EXECUTE FUNCTION reject_search_chain_change();
CREATE TRIGGER contract_code_observations_chain_guard BEFORE UPDATE OF chain_id ON contract_code_observations
FOR EACH ROW WHEN (OLD.chain_id IS DISTINCT FROM NEW.chain_id) EXECUTE FUNCTION reject_search_chain_change();
CREATE TRIGGER verified_contracts_chain_guard BEFORE UPDATE OF chain_id ON verified_contracts
FOR EACH ROW WHEN (OLD.chain_id IS DISTINCT FROM NEW.chain_id) EXECUTE FUNCTION reject_search_chain_change();

-- Bounded address-keyset discovery consumes core inclusions and receipts.
CREATE INDEX ens_core_sender_discovery ON transaction_inclusions(chain_id,lower(raw->>'from'));
CREATE INDEX ens_core_recipient_discovery ON transaction_inclusions(chain_id,lower(raw->>'to'));
CREATE INDEX ens_core_creation_discovery ON receipts(chain_id,lower(raw->>'contractAddress'));
