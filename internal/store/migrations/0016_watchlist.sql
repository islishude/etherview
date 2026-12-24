-- Fresh-database baseline: watchlist.

-- Tables

CREATE TABLE address_export_admissions (
    token uuid NOT NULL,
    user_id uuid NOT NULL,
    started_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    expires_at timestamp with time zone DEFAULT (clock_timestamp() + '00:00:20'::interval) NOT NULL,
    released boolean DEFAULT false NOT NULL,
    CONSTRAINT address_export_admissions_pkey PRIMARY KEY (token),
    CONSTRAINT address_export_admissions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE address_watches (
    id uuid NOT NULL,
    user_id uuid NOT NULL,
    chain_id numeric(78,0) NOT NULL,
    address bytea NOT NULL,
    label text DEFAULT ''::text NOT NULL,
    kinds text[] NOT NULL,
    direction text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    effective_version bigint NOT NULL DEFAULT 1,
    start_number numeric(78,0),
    CHECK ((start_number IS NULL) = (start_hash IS NULL)),
    start_hash bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT address_watches_address_check CHECK ((octet_length(address) = 20)),
    CONSTRAINT address_watches_direction_check CHECK ((direction = ANY (ARRAY['in'::text, 'out'::text, 'both'::text]))),
    CONSTRAINT address_watches_kinds_check CHECK (((cardinality(kinds) BETWEEN 1 AND 4) AND (kinds <@ ARRAY['transaction'::text, 'erc20'::text, 'erc721'::text, 'erc1155'::text]))),
    CONSTRAINT address_watches_label_check CHECK (((char_length(label) <= 64) AND (label !~ '[[:cntrl:]]'::text))),
    CONSTRAINT address_watches_start_hash_check CHECK ((octet_length(start_hash) = 32)),
    CONSTRAINT address_watches_pkey PRIMARY KEY (id),
    CONSTRAINT address_watches_chain_id_fkey FOREIGN KEY (chain_id) REFERENCES chains(chain_id),
    CONSTRAINT address_watches_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE push_subscriptions (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id),
    session_id uuid NOT NULL REFERENCES user_sessions(id) ON DELETE CASCADE,
    endpoint text NOT NULL UNIQUE CHECK (octet_length(endpoint) <= 2048),
    endpoint_hash text NOT NULL CHECK(length(endpoint_hash)=64),
    p256dh text NOT NULL CHECK(length(p256dh)=87),
    auth text NOT NULL CHECK(length(auth)=22),
    language text NOT NULL CHECK (language IN ('en','zh')),
    start_number numeric(78,0),
    CHECK ((start_number IS NULL) = (start_hash IS NULL)),
    start_hash bytea CHECK (octet_length(start_hash)=32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Each watch and device starts after both enrollment boundaries. Token
-- families share one input publication, independent of ordinary transactions.
CREATE TABLE push_scans (
    watch_id uuid NOT NULL REFERENCES address_watches(id) ON DELETE CASCADE,
    subscription_id uuid NOT NULL REFERENCES push_subscriptions(id) ON DELETE CASCADE,
    token boolean NOT NULL,
    watch_version bigint NOT NULL,
    next_number numeric(78,0),
    after_source text NOT NULL DEFAULT '',
    revision bigint,
    generation bigint,
    PRIMARY KEY(watch_id, subscription_id, token)
);

-- Retain deduplication and outcomes independently of mutable permissions.
-- No private label, endpoint, session secret or message body is copied here.
CREATE TABLE push_deliveries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chain_id numeric(78,0) NOT NULL REFERENCES chains(chain_id),
    watch_id uuid NOT NULL,
    watch_version bigint NOT NULL,
    subscription_id uuid NOT NULL,
    block_number numeric(78,0) NOT NULL,
    block_hash bytea NOT NULL,
    attachment bigint NOT NULL,
    bundle_revision bigint NOT NULL,
    source_key text NOT NULL,
    source_kind text NOT NULL,
    source_generation bigint NOT NULL,
    outcome text NOT NULL DEFAULT 'pending'
        CHECK (outcome IN ('pending','unknown','sent','failed','expired','cancelled')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (watch_id, watch_version, subscription_id, block_hash, source_key, source_kind)
);

CREATE INDEX address_watches_pending ON address_watches(chain_id,id) WHERE enabled AND start_number IS NULL;
CREATE INDEX push_subscriptions_pending ON push_subscriptions(id) WHERE start_number IS NULL;
CREATE INDEX push_deliveries_pending ON push_deliveries(chain_id,id) WHERE outcome='pending';
CREATE INDEX push_scans_progress ON push_scans(token,next_number);
CREATE INDEX push_scans_subscription ON push_scans(subscription_id);

-- Enrollment uses the last successful live observation, never the backfill tip.
CREATE VIEW watch_live_tips AS
SELECT c.chain_id,c.number,c.block_hash
FROM current_sync_status s
JOIN core_coverage_ranges r ON r.chain_id=s.chain_id AND r.range_end=s.latest_number
JOIN canonical_blocks c ON c.chain_id=r.chain_id AND c.number=r.range_end
WHERE s.ready;

-- A closed export needs a canonical, covered finalized marker. Enrollment
-- and external delivery additionally require a current observation.
CREATE VIEW export_finality AS
SELECT c.chain_id,c.number,c.block_hash,b.timestamp,r.range_start
FROM chain_finality f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.finalized_number AND c.block_hash=f.finalized_hash
JOIN blocks b ON b.chain_id=c.chain_id AND b.number=c.number AND b.hash=c.block_hash
JOIN core_coverage_ranges r ON r.chain_id=c.chain_id AND c.number BETWEEN r.range_start AND r.range_end
WHERE NOT EXISTS (SELECT FROM chain_writers w WHERE w.chain_id=c.chain_id AND w.halt_code IS NOT NULL);

CREATE VIEW watch_finality AS
SELECT f.* FROM export_finality f JOIN watch_live_tips t ON t.chain_id=f.chain_id;

-- Indexes

CREATE INDEX address_export_admissions_active ON address_export_admissions USING btree (expires_at) WHERE (NOT released);

CREATE INDEX address_export_admissions_user ON address_export_admissions USING btree (user_id, started_at);

CREATE INDEX address_watches_match ON address_watches USING btree (chain_id, address, id) WHERE enabled;

CREATE UNIQUE INDEX address_watches_owner_address ON address_watches USING btree (user_id, chain_id, address);

CREATE INDEX push_subscriptions_owner ON push_subscriptions(user_id,session_id,id);
CREATE INDEX push_subscriptions_session ON push_subscriptions(session_id);
