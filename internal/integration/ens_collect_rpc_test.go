//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enssync"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The fixture contracts retain their imported genesis code at every height.
type ensGenesisRPC struct{ db *pgxpool.Pool }

func (r *ensGenesisRPC) GetCode(ctx context.Context, address common.Address, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	if block.BlockHash == nil || !block.RequireCanonical {
		return nil, errors.New("expected an exact canonical block")
	}
	var code []byte
	err := r.db.QueryRow(ctx, `SELECT g.code FROM genesis_account_observations g
 JOIN canonical_blocks c ON c.chain_id=g.chain_id
 WHERE g.chain_id=1 AND g.address=$1 AND c.block_hash=$2`, address.Bytes(), block.BlockHash.Bytes()).Scan(&code)
	return code, err
}

type ensFixtureCollector struct {
	*enssync.Collector
	inputs *syncer.StateInputCollector
}

func newENSFixtureCollector(t *testing.T, db *pgxpool.Pool, repo *enssync.Repository, m enssync.Manifest, pool *ethrpc.Pool, opts enssync.CollectorOptions) (*ensFixtureCollector, error) {
	t.Helper()
	c, err := enssync.NewCollector(repo, m, opts)
	if err != nil {
		return nil, err
	}
	if pool == nil {
		pool, err = ethrpc.NewPool([]ethrpc.Endpoint{{Name: "genesis", Client: newIntegrationRPCClient(t, "eth", &ensGenesisRPC{db}), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
		if err != nil {
			return nil, err
		}
	}
	return &ensFixtureCollector{c, &syncer.StateInputCollector{DB: db, ChainID: m.SourceChainID, Pool: pool, Timeout: 2 * time.Second}}, nil
}

// Drive real Sync claims between Enrich attempts. Do not retry a stalled round.
func collectENSInputs(ctx context.Context, inputs *syncer.StateInputCollector) (bool, error) {
	anyWork := false
	for {
		worked, err := inputs.CollectOne(ctx)
		if err != nil || !worked {
			return anyWork, err
		}
		anyWork = true
	}
}

func (c *ensFixtureCollector) Step(ctx context.Context, enabled bool) (enssync.CollectionResult, error) {
	for {
		result, err := c.Collector.Step(ctx, enabled)
		if !errors.Is(err, chaininput.ErrPending) {
			return result, err
		}
		worked, issue := collectENSInputs(ctx, c.inputs)
		if issue != nil {
			return result, issue
		}
		if !worked {
			return result, err
		}
	}
}

type ensCollectorRPC struct {
	mu              sync.Mutex
	block           chainbundle.Bundle
	calls, logCalls int
}

func (s *ensCollectorRPC) GetCode(_ common.Address, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if block.BlockHash == nil || !block.RequireCanonical || *block.BlockHash != s.block.Block.Hash() {
		return nil, errors.New("state must be exact")
	}
	return []byte{0x60, 0, 0x00}, nil
}
func (s *ensCollectorRPC) GetLogs(filter map[string]json.RawMessage) ([]*types.Log, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.logCalls++
	var hash common.Hash
	if json.Unmarshal(filter["blockHash"], &hash) != nil || hash != s.block.Block.Hash() || len(filter) != 2 {
		return nil, errors.New("logs must be exact")
	}
	logs := []*types.Log{}
	for _, receipt := range s.block.Receipts {
		logs = append(logs, receipt.Logs...)
	}
	return logs, nil
}

func TestENSCollectorRoundOutlivesIndividualRequestBudget(t *testing.T) {
	f := newENSCollectorFixture(t)
	mainnet := f.genesis.Block.Header()
	state := &ensCollectorRPC{block: f.original}
	server := rpc.NewServer()
	if err := server.RegisterName("eth", state); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			server.ServeHTTP(w, r)
		}
	}))
	defer upstream.Close()
	client, err := rpc.DialOptions(t.Context(), upstream.URL, rpc.WithHTTPClient(&http.Client{Timeout: 2 * time.Second}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "history", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m := f.manifest
	m.Genesis = mainnet.Hash()
	m.Start, m.StartHash = 1, f.original.Block.Hash()
	m.Deployments = append([]enssync.Deployment(nil), m.Deployments...)
	for i := range m.Deployments {
		m.Deployments[i].Number, m.Deployments[i].Hash = 1, m.StartHash
	}
	repo, _ := enssync.NewRepository(f.db)
	collector, err := newENSFixtureCollector(t, f.db, repo, m, pool, enssync.CollectorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The first call submits both contracts at block 1. Advance the head
	// between their exact probes while the original target is unfinished.
	ctx := t.Context()
	result, err := collector.Collector.Step(ctx, true)
	if !errors.Is(err, chaininput.ErrPending) || result.Scanned != 0 {
		t.Fatalf("initial round: %+v %v", result, err)
	}
	started := time.Now()
	if worked, err := collector.inputs.CollectOne(ctx); err != nil || !worked {
		t.Fatalf("first probe: %t %v", worked, err)
	}
	next, err := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: f.original.Block.Hash(), ExtraData: []byte("ens-next-head")})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, f.core, next)
	result, err = collector.Step(ctx, true)
	if err != nil || result.Scanned != 1 {
		t.Fatalf("resume: %+v %v", result, err)
	}
	if time.Since(started) <= collector.inputs.Timeout {
		t.Fatal("round did not exceed an individual request deadline")
	}
	progress, err := dbgen.New(f.db).GetENSSyncProgress(ctx, result.SourceID)
	if err != nil || common.BytesToHash(progress.ScannedHash) != m.StartHash || common.BytesToHash(progress.TargetHash) != m.StartHash {
		t.Fatalf("lost original target: %+v %v", progress, err)
	}
	assertRowCount(t, t.Context(), f.db, `SELECT count(*) FROM ens_sync_events`, 5)
}

func TestENSCollectorCurrentChainPinnedStateAndCoreGap(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	mainnet := f.genesis.Block.Header()
	state := &ensCollectorRPC{block: f.original}
	server := rpc.NewServer()
	if e := server.RegisterName("eth", state); e != nil {
		t.Fatal(e)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, e := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "history", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if e != nil {
		t.Fatal(e)
	}
	m := f.manifest
	m.Genesis = mainnet.Hash()
	m.Start = 1
	m.StartHash = f.original.Block.Hash()
	m.Policy = testHash(151001)
	m.Deployments = append([]enssync.Deployment(nil), m.Deployments...)
	for i := range m.Deployments {
		m.Deployments[i].Number = 1
		m.Deployments[i].Hash = m.StartHash
	}
	repo, _ := enssync.NewRepository(f.db)
	collector, e := newENSFixtureCollector(t, f.db, repo, m, pool, enssync.CollectorOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = collector.Step(ctx, false); e != nil {
		t.Fatal(e)
	}
	if state.calls != 0 {
		t.Fatal("disabled collector called RPC")
	}
	r, e := collector.Step(ctx, true)
	if e != nil || r.Scanned != 1 {
		t.Fatalf("official %+v %v", r, e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	if state.logCalls != 0 {
		t.Fatal("ENS acquired logs independently of core sync")
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM pg_class WHERE oid IN ('ens_sync_blocks'::regclass,'ens_sync_events'::regclass) AND relkind='v'`, 2)
	if n, err := dbgen.New(f.db).PutENSSyncBlock(ctx, dbgen.PutENSSyncBlockParams{SourceID: r.SourceID, Number: ensNumber("2"), Hash: testHash(199999).Bytes(), ParentHash: f.original.Block.Hash().Bytes(), BlockTime: ensTime(time.Now()), Canonical: true}); err != nil || n != 0 {
		t.Fatalf("ENS fabricated a block: %d %v", n, err)
	}

	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_candidates WHERE direction='forward' AND lookup_key='alice.test'`, 1)
	// A core coverage gap cannot be repaired by fetching logs from this RPC.
	execFixture(t, ctx, f.db, `DELETE FROM core_coverage_ranges WHERE chain_id=1`)
	if _, err := collector.Step(ctx, true); !errors.Is(err, enssync.ErrCoverageGap) {
		t.Fatalf("missing core coverage: %v", err)
	}
}
