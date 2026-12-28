//go:build integration

package integration_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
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

func TestStoredTokenProbesPinOneEndpointPerBlock(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	first := testBundle(0, testHash(101), testHash(0), testHash(201), "first")
	second := testBundle(1, testHash(102), first.Block.Hash(), testHash(202), "second")
	evidence := map[common.Address]enrich.TokenLogEvidence{testAddress(1): {ERC20: true}, testAddress(2): {ERC721Or1155: true}}
	states := make(map[string]map[string]proxyContractState)
	calls := make(map[string][]string)
	var mu sync.Mutex
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		proxyStateEndpoint(t, "state-a", states, nil, &mu, calls),
		proxyStateEndpoint(t, "state-b", states, nil, &mu, calls),
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	collector := syncer.StateInputCollector{DB: db, Pool: pool, ChainID: "1", Timeout: time.Second}
	detector := enrich.NewStoredTokenDetector(db)
	for i, b := range []chainbundle.Bundle{first, second} {
		commitCanonical(t, ctx, repo, b)
		hash := b.Block.Hash()
		states[hash.Hex()] = map[string]proxyContractState{}
		for address := range evidence {
			states[hash.Hex()][address.Hex()] = proxyContractState{code: []byte{0x60, 0}, beaconImplementation: new(common.Address)}
		}
		job := enrich.Job{ID: "probe", ChainID: "1", BlockNumber: uint64(i), BlockHash: hash, Stage: enrich.TokenStage}
		for _, count := range []int{2, 12} {
			if _, err := detector.DetectBlock(ctx, job, evidence); !errors.Is(err, chaininput.ErrPending) {
				t.Fatalf("pending: %v", err)
			}
			for range count {
				if ok, err := collector.CollectOne(ctx); !ok || err != nil {
					t.Fatalf("collection: %t %v", ok, err)
				}
			}
		}
		if results, err := detector.DetectBlock(ctx, job, evidence); err != nil || len(results) != 2 {
			t.Fatalf("results=%v err=%v", results, err)
		}
		got := calls[hash.Hex()]
		if len(got) != 14 {
			t.Fatalf("block %d calls %v", i, got)
		}
		want := []string{"state-a:", "state-b:"}[i]
		for _, call := range got {
			if !strings.HasPrefix(call, want) {
				t.Fatalf("block %d calls %v", i, got)
			}
		}
	}
}
