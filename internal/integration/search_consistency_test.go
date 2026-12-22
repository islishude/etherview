//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pgx "github.com/jackc/pgx/v5"
	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/testpgx"
)

func TestPostgresCatalogMaintenanceUsesTryLockAndBoundedAdapterBatch(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	execFixture(t, ctx, db, `INSERT INTO chains (chain_id) VALUES (1), (2)`)
	now := time.Now().UTC().Truncate(time.Second)
	execFixture(t, ctx, db, `INSERT INTO external_adapter_observations (
		chain_id, capability, observation_key, state, code, observed_at, expires_at
	)
	SELECT 1, 'price', 'expired-' || value::text, 'unavailable', 'temporary',
		$1::timestamptz - interval '2 hours', $1::timestamptz - interval '1 hour'
	FROM generate_series(1, 4) AS value`, now)
	execFixture(t, ctx, db, `INSERT INTO external_adapter_observations (
		chain_id, capability, observation_key, state, code, observed_at, expires_at
	) VALUES (1, 'price', 'fresh', 'unavailable', 'temporary',
		$1::timestamptz - interval '1 minute', $1::timestamptz + interval '1 hour')`, now)
	execFixture(t, ctx, db, `INSERT INTO external_adapter_observations (
		chain_id, capability, observation_key, state, code, observed_at, expires_at
	) VALUES (2, 'price', 'other-chain-expired', 'unavailable', 'temporary',
		$1::timestamptz - interval '4 hours', $1::timestamptz - interval '3 hours')`, now)
	cleaner, err := maintenance.NewPostgresCatalogCleaner(db)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background()) //nolint:errcheck
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_xact_lock(
		hashtext('etherview:catalog-maintenance'), hashtext('1'))`); err != nil {
		t.Fatal(err)
	}
	result, err := cleaner.Sweep(ctx, 1, 2, now)
	if err != nil || result.Ran || result.Deleted != 0 {
		t.Fatalf("locked sweep result=%+v error=%v", result, err)
	}
	assertAdapterObservationCounts(t, ctx, db, 1, now, 4, 1)
	if err := lock.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}

	result, err = cleaner.Sweep(ctx, 1, 2, now)
	if err != nil || !result.Ran || result.Deleted != 2 {
		t.Fatalf("first sweep result=%+v error=%v", result, err)
	}
	assertAdapterObservationCounts(t, ctx, db, 1, now, 2, 1)
	result, err = cleaner.Sweep(ctx, 1, 2, now)
	if err != nil || !result.Ran || result.Deleted != 2 {
		t.Fatalf("second sweep result=%+v error=%v", result, err)
	}
	assertAdapterObservationCounts(t, ctx, db, 1, now, 0, 1)
	assertAdapterObservationCounts(t, ctx, db, 2, now, 1, 0)
}

func assertAdapterObservationCounts(
	t *testing.T,
	ctx context.Context,
	db *pgxpool.Pool,
	chainID uint64,
	now time.Time,
	expired, fresh int,
) {
	t.Helper()
	var gotExpired, gotFresh int
	if err := db.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE expires_at <= $1),
		count(*) FILTER (WHERE expires_at > $1)
		FROM external_adapter_observations
		WHERE chain_id = $2`, now, chainID).Scan(&gotExpired, &gotFresh); err != nil {
		t.Fatal(err)
	}
	if gotExpired != expired || gotFresh != fresh {
		t.Fatalf("adapter observations expired=%d fresh=%d want=%d/%d", gotExpired, gotFresh, expired, fresh)
	}
}

// A popular token can have many more observations than the suggestion
// budget. Count rows visited even when no publication can be returned.
// Both misses and hits used to read every occurrence before deduplication.
func TestSearchSkipsRepeatedObservations(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	execFixture(t, ctx, db, `INSERT INTO chains(chain_id) VALUES(1)`)
	execFixture(t, ctx, db, `INSERT INTO blocks(chain_id,number,hash,parent_hash,timestamp,raw)
		SELECT 1,n,decode(lpad(to_hex(n),64,'0'),'hex'),decode(repeat('00',32),'hex'),n,'{}'
		FROM generate_series(1,20000) AS n`)
	execFixture(t, ctx, db, `INSERT INTO token_contracts (
		chain_id,address,code_hash,standard,confidence,name,symbol,observed_block_number,observed_block_hash)
		SELECT 1, decode(lpad(to_hex(CASE WHEN number<=16000 THEN 1 ELSE number::int END),40,'0'),'hex'),
		       parent_hash,'erc20','high','Zebras','ZEB',number,hash
		FROM blocks`)
	execFixture(t, ctx, db, "ANALYZE token_contracts")
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	_, err = tx.Exec(ctx, "SET LOCAL plan_cache_mode=force_generic_plan")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, "PREPARE find_search AS "+testpgx.Statement("QuerySearchDirectory"))
	if err != nil {
		t.Fatal(err)
	}

	type node struct {
		Table    string  `json:"Relation Name"`
		Rows     float64 `json:"Actual Rows"`
		Loops    int     `json:"Actual Loops"`
		Children []node  `json:"Plans"`
	}
	for _, prefix := range []string{"aa", "ze"} {
		var raw []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF) EXECUTE find_search(20, NULL, 1, '"+prefix+"',20,NULL,20000)").Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct{ Plan node }
		if err := json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		var visited float64
		var visit func(node)
		visit = func(n node) {
			if n.Table == "token_contracts" {
				visited += n.Rows * float64(n.Loops)
			}
			for _, child := range n.Children {
				visit(child)
			}
		}
		visit(plans[0].Plan)
		if visited >= 1000 {
			t.Fatalf("prefix %q read %.0f token observations for 20 suggestions", prefix, visited)
		}
	}
}
