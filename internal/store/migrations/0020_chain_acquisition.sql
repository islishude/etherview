-- A sorted concatenation of 20-byte addresses identifies one endpoint-pinned batch.
CREATE TABLE balance_acquisitions (
    chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL CHECK (octet_length(block_hash) = 32),
    addresses bytea NOT NULL CHECK (octet_length(addresses) BETWEEN 20 AND 5120 AND octet_length(addresses) % 20 = 0),
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    batch_digest bytea GENERATED ALWAYS AS (sha256(addresses)) STORED,
    generation bigint NOT NULL DEFAULT 0,
    available_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    UNIQUE (chain_id, block_hash, batch_digest)
);
CREATE INDEX balance_acquisitions_pending ON balance_acquisitions(chain_id, available_at, id);

-- Only a block with a BAL commitment needs acquisition.
CREATE TABLE bal_acquisitions (
    observations bytea CHECK (octet_length(observations)<=33554432 AND octet_length(observations)%52=0),
    CHECK ((code='ready')=(observations IS NOT NULL)),
    CHECK (generation>0),
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    generation bigint NOT NULL,
    endpoint text NOT NULL DEFAULT '',
    attempts integer NOT NULL DEFAULT 0,
    claim_token uuid,
    lease_until timestamptz NOT NULL DEFAULT clock_timestamp(),
    code text NOT NULL DEFAULT 'pending' CHECK (code IN ('pending','ready','unavailable','invalid')),
    PRIMARY KEY (chain_id,block_number,block_hash),
    FOREIGN KEY (chain_id,block_number,block_hash) REFERENCES blocks(chain_id,number,hash)
);
CREATE INDEX bal_acquisitions_recent ON bal_acquisitions(chain_id,block_number DESC) WHERE code='pending';
CREATE INDEX bal_acquisitions_pending ON bal_acquisitions(chain_id,lease_until,block_number) WHERE code='pending';

-- Retire abandoned work on replay or cancellation, at most one handoff
-- per job. Active leases consume their own generation when they terminate.
CREATE FUNCTION retire_balance_input() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM bal_acquisitions b
    WHERE b.chain_id=NEW.chain_id AND b.block_number=(NEW.payload->>'block_number')::numeric
      AND b.block_hash=decode(substr(NEW.payload->>'block_hash',3),'hex')
      AND (b.generation<NEW.requested_generation OR NEW.status='cancelled')
      AND b.generation IS DISTINCT FROM NEW.leased_generation;
    -- Superseded queued generations have no worker left to consume them.
    -- An active owner keeps its group until it releases the lease.
    DELETE FROM state_input_groups g
    WHERE g.chain_id=NEW.chain_id AND g.block_hash=decode(substr(NEW.payload->>'block_hash',3),'hex')
      AND g.consumer IN ('native_balance@2/' || OLD.requested_generation::text,
                         'native_balance@2/' || OLD.leased_generation::text)
      AND (NEW.status='cancelled' OR g.consumer <> 'native_balance@2/' || NEW.requested_generation::text)
      AND g.consumer IS DISTINCT FROM 'native_balance@2/' || NEW.leased_generation::text;
    RETURN NULL;
END
$$;
CREATE TRIGGER retire_balance_input AFTER UPDATE OF requested_generation,status,leased_generation ON durable_jobs
FOR EACH ROW WHEN (NEW.kind='enrichment' AND NEW.stage='native_balance' AND NEW.stage_version=2
    AND (OLD.requested_generation<>NEW.requested_generation OR NEW.status='cancelled'
         OR (OLD.leased_generation < NEW.requested_generation AND OLD.leased_generation IS DISTINCT FROM NEW.leased_generation)))
EXECUTE FUNCTION retire_balance_input();

CREATE TABLE block_inputs (
    claim_token uuid,
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    kind text NOT NULL CHECK (kind IN ('requests','consensus','blob','trace@4','state_diff@3','full_prestate@1')),
    version integer NOT NULL CHECK (version=1),
    generation bigint NOT NULL CHECK (generation>0),
    attempts integer NOT NULL DEFAULT 0,
    lease_until timestamptz NOT NULL DEFAULT clock_timestamp(),
    error_code text NOT NULL DEFAULT '',
    evidence jsonb,
    PRIMARY KEY (chain_id,block_number,block_hash,kind,version),
    FOREIGN KEY (chain_id,block_number,block_hash) REFERENCES blocks(chain_id,number,hash)
);
CREATE INDEX block_inputs_recent ON block_inputs(chain_id,kind,block_number DESC)
WHERE evidence IS NULL AND error_code='';
CREATE INDEX block_inputs_pending ON block_inputs(chain_id,kind,lease_until,block_number)
WHERE evidence IS NULL AND error_code='';

-- Preserve the source and exact response when a repair or a new State Diff
-- observation replaces execution inputs. Retired inputs cannot serve reads.
CREATE TABLE execution_input_history (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    kind text NOT NULL,
    version integer NOT NULL,
    generation bigint NOT NULL,
    evidence jsonb NOT NULL,
    error_code text NOT NULL,
    retired_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX execution_input_history_block ON execution_input_history(chain_id,block_hash,kind);

CREATE FUNCTION retain_execution_input() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO execution_input_history(chain_id,block_number,block_hash,kind,version,generation,evidence,error_code)
    VALUES(OLD.chain_id,OLD.block_number,OLD.block_hash,OLD.kind,OLD.version,OLD.generation,OLD.evidence,OLD.error_code);
    RETURN NULL;
END
$$;
CREATE TRIGGER retain_execution_input AFTER DELETE OR UPDATE OF generation ON block_inputs
FOR EACH ROW WHEN (OLD.evidence IS NOT NULL AND OLD.kind IN ('trace@4','state_diff@3','full_prestate@1'))
EXECUTE FUNCTION retain_execution_input();

CREATE TABLE account_inputs (
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    operation text NOT NULL CHECK (operation IN ('summary@1','delegation@1','code@1','balanceOf@1','totalSupply@1','tokenBatch@1')),
    address bytea NOT NULL CHECK (octet_length(address)=20),
    argument bytea NOT NULL CHECK (CASE operation WHEN 'balanceOf@1' THEN octet_length(argument)=20 WHEN 'tokenBatch@1' THEN octet_length(argument) BETWEEN 53 AND 13568 AND octet_length(argument)%53=0 ELSE octet_length(argument)=0 END),
    argument_hash bytea GENERATED ALWAYS AS (sha256(argument)) STORED,
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    attempts integer NOT NULL DEFAULT 0,
    lease_until timestamptz NOT NULL DEFAULT '-infinity',
    expires_at timestamptz NOT NULL,
    evidence jsonb,
    UNIQUE(chain_id,block_hash,operation,address,argument_hash),
    FOREIGN KEY (chain_id,block_number,block_hash) REFERENCES blocks(chain_id,number,hash)
);
CREATE INDEX account_inputs_pending ON account_inputs(chain_id,lease_until,id) WHERE evidence IS NULL;
CREATE INDEX account_inputs_expiry ON account_inputs(chain_id,expires_at);

CREATE TABLE state_input_groups (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chain_id numeric(78,0) NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    consumer text NOT NULL CHECK(length(consumer) BETWEEN 1 AND 240),
    endpoint text NOT NULL DEFAULT '',
    UNIQUE(chain_id,block_hash,consumer),
    FOREIGN KEY(chain_id,block_number,block_hash) REFERENCES blocks(chain_id,number,hash)
);
CREATE TABLE stage_state_inputs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    group_id bigint NOT NULL REFERENCES state_input_groups(id) ON DELETE CASCADE,
    -- NULL uses shared retry expiry. Balance requests live until generation
    -- cleanup and remember their original Diff (zero for protocol-only).
    balance_diff_generation bigint CHECK(balance_diff_generation >= 0),
    request bytea NOT NULL CHECK(octet_length(request) BETWEEN 1 AND 263168),
    request_hash bytea GENERATED ALWAYS AS (sha256(request)) STORED,
    lease_generation bigint NOT NULL DEFAULT 0,
    attempts integer NOT NULL DEFAULT 0,
    lease_until timestamptz NOT NULL DEFAULT '-infinity',
    outcome text NOT NULL DEFAULT '' CHECK(outcome IN ('','ready','reverted','failed','exact_unavailable')),
    result bytea CHECK(octet_length(result)<=1048576),
    UNIQUE(group_id,request_hash)
);
CREATE INDEX stage_state_inputs_pending ON stage_state_inputs(lease_until,id) WHERE outcome='';

CREATE FUNCTION retire_holder_inputs() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    DELETE FROM state_input_groups WHERE chain_id=OLD.chain_id AND block_hash=OLD.block_hash
      AND consumer='holder/'||OLD.id::text;
    RETURN NEW;
END
$$;
CREATE TRIGGER retire_holder_inputs AFTER UPDATE OF state ON erc20_holder_snapshots
FOR EACH ROW WHEN (OLD.state='balances' AND NEW.state<>'balances') EXECUTE FUNCTION retire_holder_inputs();

CREATE TABLE sync_capabilities (
    chain_id numeric(78,0) PRIMARY KEY REFERENCES chains(chain_id),
    historical_state text NOT NULL CHECK(historical_state IN ('pending','complete','unavailable')),
    trace text NOT NULL CHECK(trace IN ('pending','unavailable')),
    state_diff text NOT NULL CHECK(state_diff IN ('pending','complete','unavailable'))
);
