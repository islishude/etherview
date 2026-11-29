//go:build integration

package integration_test

import (
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/store"
)

func TestStoredTokenProbesSubmitIndependentInputsAndReplay(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	block := testBundle(0, testHash(1), testHash(0), testHash(2), "token-batch")
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	job := enrich.Job{ID: "probe", ChainID: "1", BlockHash: block.Block.Hash(), Stage: enrich.TokenStage}
	evidence := map[common.Address]enrich.TokenLogEvidence{
		testAddress(1): {ERC20: true}, testAddress(2): {ERC721: true},
	}
	detector := enrich.NewStoredTokenDetector(db)
	checkPending := func(count int) {
		t.Helper()
		results, err := detector.DetectBlock(ctx, job, evidence)
		if !errors.Is(err, chaininput.ErrPending) || results != nil {
			t.Fatalf("results=%v err=%v", results, err)
		}
		assertRowCount(t, ctx, db, "SELECT count(*) FROM stage_state_inputs WHERE outcome=''", count)
	}
	checkPending(2)
	execFixture(t, ctx, db, "UPDATE stage_state_inputs SET outcome='ready', result=decode('6001','hex')")
	checkPending(12)
	checkPending(12)
	execFixture(t, ctx, db, "UPDATE stage_state_inputs SET outcome='reverted' WHERE outcome=''")
	results, err := detector.DetectBlock(ctx, job, evidence)
	if err != nil || len(results) != 2 {
		t.Fatalf("replayed results=%v err=%v", results, err)
	}
}
