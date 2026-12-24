-- Current-chain DeFi publications. Historical and orphan observations are retained.
CREATE TABLE defi_sources (
 id text PRIMARY KEY,
 chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
 deployment text NOT NULL,
 protocol text NOT NULL CHECK (protocol IN ('uniswap-v2','uniswap-v3','uniswap-v4','aave-v3','curve','lido')),
 manifest_digest text NOT NULL,
 lease_token text,
 lease_until timestamptz,
 failure_code text NOT NULL DEFAULT '',
 failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
 next_run_at timestamptz NOT NULL DEFAULT now(),
 CHECK ((lease_token IS NULL) = (lease_until IS NULL))
);
CREATE TABLE defi_runs (
 id text PRIMARY KEY,
 source_id text NOT NULL REFERENCES defi_sources(id),
 previous_run text REFERENCES defi_runs(id),
 block_number numeric(78,0) NOT NULL CHECK (block_number >= 0),
 block_hash bytea NOT NULL CHECK (octet_length(block_hash)=32),
 attachment bigint NOT NULL CHECK (attachment>0),
 coverage_start numeric(78,0) NOT NULL CHECK (coverage_start BETWEEN 0 AND block_number),
 state text NOT NULL CHECK (state IN ('seed_instruments','instruments','seed_candidates','candidates','observations','complete','invalid')),
 instrument_offset bigint NOT NULL DEFAULT 0 CHECK (instrument_offset >= 0),
 scan_number numeric(78,0) NOT NULL DEFAULT 0,
 scan_index bigint NOT NULL DEFAULT -1,
 after_candidate text NOT NULL DEFAULT '',
 failure_code text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 published_at timestamptz,
 UNIQUE (source_id,id)
);
CREATE UNIQUE INDEX defi_one_active_run ON defi_runs(source_id) WHERE state IN ('seed_instruments','instruments','seed_candidates','candidates','observations');
CREATE INDEX defi_published_runs ON defi_runs(source_id,block_number DESC,published_at DESC) WHERE state='complete';
CREATE INDEX defi_discovery_range ON defi_runs(source_id,block_number DESC) WHERE state<>'invalid';

-- Discovery uses every canonical Transfer since the reviewed start. A
-- correction inside that span can change the candidate set without changing
-- the target hash. Preserve the observations but retire the affected runs.
CREATE FUNCTION withdraw_defi_history() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    IF TG_OP='UPDATE' AND (OLD.block_hash,OLD.attachment,OLD.bundle_revision)
        IS NOT DISTINCT FROM (NEW.block_hash,NEW.attachment,NEW.bundle_revision) THEN
        RETURN NULL;
    END IF;
    UPDATE defi_runs r SET state='invalid'
    FROM defi_sources s
    WHERE s.chain_id=OLD.chain_id AND r.source_id=s.id AND r.state<>'invalid'
      AND OLD.number BETWEEN r.coverage_start AND r.block_number;
    RETURN NULL;
END
$$;
CREATE TRIGGER withdraw_defi_history AFTER DELETE OR UPDATE OF block_hash,attachment,bundle_revision
ON canonical_blocks FOR EACH ROW EXECUTE FUNCTION withdraw_defi_history();

CREATE TABLE defi_instruments (
 run_id text NOT NULL REFERENCES defi_runs(id),
 address bytea NOT NULL CHECK (octet_length(address)=20),
 pool bytea NOT NULL CHECK (octet_length(pool)=20),
 kind text NOT NULL,
 PRIMARY KEY(run_id,address)
);
CREATE TABLE defi_candidates (
 run_id text NOT NULL REFERENCES defi_runs(id),
 key text NOT NULL,
 owner bytea NOT NULL CHECK (octet_length(owner)=20),
 candidate jsonb NOT NULL CHECK (jsonb_typeof(candidate)='object'),
 attempted_at timestamptz NOT NULL DEFAULT '-infinity',
 observed_at timestamptz,
 PRIMARY KEY(run_id,key)
);
CREATE INDEX defi_pending_candidates ON defi_candidates(run_id,attempted_at,key) WHERE observed_at IS NULL;
CREATE INDEX defi_candidates_owner ON defi_candidates(run_id,owner,observed_at DESC);
CREATE TABLE defi_observations (
 run_id text NOT NULL,
 key text NOT NULL,
 owner bytea NOT NULL CHECK (octet_length(owner)=20),
 state text NOT NULL CHECK (state IN ('available','closed','pending','claimable','claimed','transferred','unsupported','unavailable')),
 position jsonb NOT NULL CHECK (jsonb_typeof(position)='object'),
 PRIMARY KEY(run_id,key),
 FOREIGN KEY(run_id,key) REFERENCES defi_candidates(run_id,key)
);
CREATE INDEX defi_observations_owner ON defi_observations(run_id,owner,key) WHERE state<>'closed';
CREATE INDEX defi_unresolved ON defi_observations(run_id,owner) WHERE state IN ('unavailable','unsupported');
CREATE FUNCTION etherview_defi_immutable() RETURNS trigger LANGUAGE plpgsql SET search_path TO 'pg_catalog' AS $$
BEGIN
 IF NEW IS DISTINCT FROM OLD THEN
  RAISE EXCEPTION 'DeFi observation is immutable' USING ERRCODE='integrity_constraint_violation';
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER defi_observation_immutable BEFORE UPDATE ON defi_observations FOR EACH ROW EXECUTE FUNCTION etherview_defi_immutable();
