//go:build integration

package integration_test

import (
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
)

// The row key can match the demand while its stored execution block does not.
// Neither collector may contact an upstream or publish evidence for that row.
func TestAcquisitionRejectsMismatchedStoredBlock(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	source, err := newIntegrationBundle(integrationBundleOptions{Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		number int
		hash   common.Hash
	}{
		{"wrong hash at same height", 1, common.HexToHash("0x1234")},
		{"wrong height with matching hash", 2, source.Block.Hash()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execFixture(t, ctx, db, `INSERT INTO blocks(chain_id,number,hash,parent_hash,timestamp,raw)
				VALUES(1,$1,$2,$3,1,$4)`, tc.number, tc.hash.Bytes(), source.Block.ParentHash().Bytes(), source.RawBlock)
			execFixture(t, ctx, db, `INSERT INTO bal_acquisitions(chain_id,block_number,block_hash,generation)
				VALUES(1,$1,$2,1)`, tc.number, tc.hash.Bytes())
			execFixture(t, ctx, db, `INSERT INTO block_inputs(chain_id,block_number,block_hash,kind,version,generation)
				VALUES(1,$1,$2,'consensus',1,1)`, tc.number, tc.hash.Bytes())
			bal := syncer.BALCollector{DB: db, ChainID: "1", Timeout: time.Second}
			if found, err := bal.CollectOne(ctx); err != nil || !found {
				t.Fatalf("BAL collection found=%v error=%v", found, err)
			}
			beacon := syncer.BeaconCollector{DB: db, ChainID: 1, Timeout: time.Second}
			if found, err := beacon.CollectOne(ctx); err != nil || !found {
				t.Fatalf("Beacon collection found=%v error=%v", found, err)
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions WHERE block_hash=$1 AND code='invalid'`, 1, tc.hash.Bytes())
			assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE block_hash=$1 AND error_code='consensus_execution_identity' AND evidence IS NULL`, 1, tc.hash.Bytes())
		})
	}
}

// No dispatcher, computation job or worker is running. Publication of the
// outbox message and acquisition of its inputs have independent lifetimes.
func TestExecutionInputsBeforeJobsAndAcrossRepair(t *testing.T) {
	ctx := t.Context()
	db, repo, _, block := balanceReplayBlock(t, true)
	schedule := syncer.ExecutionInputs{DB: db, ChainID: "1", Trace: true, StateDiff: true}
	q := dbgen.New(db)
	chain := dbaccess.NumericFromUint64(1)
	claim := func() dbgen.BlockInputClaimRow {
		t.Helper()
		if found, err := schedule.Schedule(ctx); err != nil || !found {
			t.Fatalf("schedule found=%v err=%v", found, err)
		}
		if found, err := schedule.Schedule(ctx); err != nil || found {
			t.Fatalf("duplicate schedule found=%v err=%v", found, err)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs`, 2)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions WHERE block_number=1 AND code='pending'`, 1)
		j, err := q.BlockInputClaim(ctx, dbgen.BlockInputClaimParams{LeaseMs: 60000, ChainID: chain, Kinds: []string{"trace@4"}, PreferRecent: true})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	before := claim()
	execFixture(t, ctx, db, `UPDATE block_inputs SET evidence='{"endpoint":"old"}' WHERE kind='state_diff@3'`)
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	after := claim()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE evidence IS NOT NULL`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM execution_input_history WHERE evidence->>'endpoint'='old'`, 1)
	finish := dbgen.BlockInputFinishParams{ChainID: chain, BlockHash: before.BlockHash, BlockNumber: before.BlockNumber,
		Kind: before.Kind, Attempts: before.Attempts, Generation: before.Generation, ClaimToken: before.ClaimToken, Evidence: []byte(`{"endpoint":"fresh"}`)}
	if n, err := q.BlockInputFinish(ctx, finish); err != nil || n != 0 {
		t.Fatalf("late reply changed %d rows: %v", n, err)
	}
	finish.ClaimToken = after.ClaimToken
	if n, err := q.BlockInputFinish(ctx, finish); err != nil || n != 1 {
		t.Fatalf("new reply changed %d rows: %v", n, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_coverage WHERE stage IN ('trace','state_diff','native_balance')`, 0)
}

// Head acquisition must be possible before enrichment dispatch, without
// starving a previously scheduled historical block.
func TestExecutionInputsServeHeadAndBacklog(t *testing.T) {
	ctx := t.Context()
	db, repo, _, block := balanceReplayBlock(t, true)
	schedule := syncer.ExecutionInputs{DB: db, ChainID: "1", Trace: true}
	if _, err := schedule.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	tx := testAddress(2)
	blocks := make([]chainbundle.Bundle, 0, 2)
	for number := uint64(2); number <= 3; number++ {
		next, err := newIntegrationBundle(integrationBundleOptions{Number: number, ParentHash: block.Block.Hash(), Amsterdam: true, Transactions: []integrationTransactionOptions{{To: &tx}}})
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, next)
		block = next
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", blocks); err != nil {
		t.Fatal(err)
	}
	if found, err := schedule.Schedule(ctx); err != nil || !found {
		t.Fatalf("head scheduling found=%v err=%v", found, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE kind='state_diff@3'`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM transactional_outbox WHERE published_at IS NULL AND topic='core.block.canonical'`, 2)
	q := dbgen.New(db)
	chain := dbaccess.NumericFromUint64(1)
	for _, want := range []int64{3, 1, 2} {
		recent := want == 3
		trace, err := q.BlockInputClaim(ctx, dbgen.BlockInputClaimParams{LeaseMs: 60000, ChainID: chain, Kinds: []string{"trace@4"}, PreferRecent: recent})
		if err != nil {
			t.Fatal(err)
		}
		bal, err := q.BALDemandClaim(ctx, 60000, chain, recent)
		if err != nil {
			t.Fatal(err)
		}
		if trace.BlockNumber.Int.Int64() != want || bal.BlockNumber.Int.Int64() != want {
			t.Fatalf("trace=%v BAL=%v want height %d", trace.BlockNumber, bal.BlockNumber, want)
		}
	}
}
