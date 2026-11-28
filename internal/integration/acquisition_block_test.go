//go:build integration

package integration_test

import (
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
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
