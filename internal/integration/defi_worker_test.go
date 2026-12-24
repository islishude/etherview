//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"bytes"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/defi"
	"github.com/islishude/etherview/internal/deficontract"
	"github.com/islishude/etherview/internal/defiread"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
)

type defiWorkerRPC struct {
	mu                           sync.Mutex
	hash                         common.Hash
	factory, pair, owner, t0, t1 common.Address
	calls                        int
	withdrawalCalls              int
	balance                      int64
	reserve                      int64
	failBalance                  bool
}

func (f *defiWorkerRPC) GetCode(_ common.Address, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if block.BlockHash == nil || *block.BlockHash != f.hash || !block.RequireCanonical {
		return nil, errors.New("wrong code snapshot")
	}
	return []byte{1}, nil
}
func (f *defiWorkerRPC) Call(request map[string]json.RawMessage, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if block.BlockHash == nil || *block.BlockHash != f.hash || !block.RequireCanonical {
		return nil, errors.New("wrong state snapshot")
	}
	var input hexutil.Bytes
	var to common.Address
	if json.Unmarshal(request["data"], &input) != nil || json.Unmarshal(request["to"], &to) != nil || len(input) < 4 {
		return nil, errors.New("invalid call")
	}
	selector := hexutil.Encode(input[:4])
	is := func(sig string) bool { return selector == hexutil.Encode(crypto.Keccak256([]byte(sig))[:4]) }
	word := func(n int64) []byte { return big.NewInt(n).FillBytes(make([]byte, 32)) }
	addr := func(a common.Address) []byte { return common.LeftPadBytes(a[:], 32) }
	switch {
	case is("getWithdrawalStatus(uint256[])"):
		f.withdrawalCalls++
		return bytes.Join([][]byte{word(32), word(1), word(9), word(1), addr(f.owner), word(10), word(1), word(1)}, nil), nil
	case is("allPairsLength()"), is("pool_count()"):
		return word(1), nil
	case is("allPairs(uint256)"), is("getPair(address,address)"), is("pool_list(uint256)"):
		return addr(f.pair), nil
	case is("get_lp_token(address)"):
		return addr(f.t0), nil
	case is("factory()"):
		return addr(f.factory), nil
	case is("token0()"):
		return addr(f.t0), nil
	case is("token1()"):
		return addr(f.t1), nil
	case is("totalSupply()"):
		return word(100), nil
	case is("getReserves()"):
		return append(append(word(f.reserve), word(2000)...), word(1)...), nil
	case is("balanceOf(address)"):
		if f.failBalance {
			return nil, errors.New("temporary state failure")
		}
		if common.BytesToAddress(input[4:]) != f.owner {
			return word(0), nil
		}
		return word(f.balance), nil
	case is("symbol()"):
		return common.RightPadBytes([]byte("UNI-V2"), 32), nil
	case is("decimals()"):
		return word(18), nil
	}
	return nil, errors.New("unknown selector")
}

func TestDeFiWorkerIsolatesMissingOwnerInput(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	missing := testAddress(90)
	service := &defiWorkerRPC{factory: testAddress(91), pair: testAddress(92), owner: testAddress(93), t0: testAddress(94), t1: testAddress(95), balance: 10, reserve: 1000}
	block := derivedTokenBundle(t, 0, testHash(907), testHash(0), testHash(908), "defi-owners", service.pair, missing, service.owner, 10)
	commitCanonical(t, ctx, repo, block)
	service.hash = block.Block.Hash()
	execFixture(t, ctx, db, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, service.hash[:])
	deployment := defi.Deployment{ID: "v2", Protocol: deficontract.UniswapV2, StartHash: service.hash, Contracts: []defi.Contract{{Role: "factory", Address: service.factory, CodeHash: crypto.Keccak256Hash([]byte{1})}}}
	manifest := defi.Manifest{Version: 1, ChainID: "1", Genesis: service.hash, Deployments: []defi.Deployment{deployment}}
	source := manifest.Digest() + ":v2"
	reader := defiread.Reader{DB: db, Digest: manifest.Digest(), Sources: []defiread.Source{{ID: source, Protocol: deployment.Protocol, Deployment: deployment.ID}}}
	read := func(owner common.Address) deficontract.Page {
		t.Helper()
		page, err := reader.Positions(ctx, deficontract.Request{Owner: owner.Hex(), Protocol: deployment.Protocol})
		if err != nil || len(page.Deployments) != 1 {
			t.Fatal(page, err)
		}
		return page
	}
	q := dbgen.New(db)
	var held dbgen.StageInputFinishParams
	step := func() {
		t.Helper()
		execFixture(t, ctx, db, `UPDATE defi_sources SET next_run_at=now() WHERE id=$1`, source)
		worker := defi.Worker{DB: db, Manifest: manifest}
		if err := worker.Step(ctx, deployment); err != nil && !errors.Is(err, chaininput.ErrPending) {
			t.Fatal(err)
		}
		// Answer Sync's exact requests except for the first owner's balance.
		for {
			job, err := q.StageInputClaim(ctx, 60000, defiNumeric("1"))
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			var req chaininput.Request
			if err := json.Unmarshal(job.Request, &req); err != nil {
				t.Fatal(err)
			}
			pin, err := q.StateInputPin(ctx, job.GroupID, "defi")
			if err != nil {
				t.Fatal(err)
			}
			reply := dbgen.StageInputFinishParams{ID: job.ID, LeaseGeneration: job.LeaseGeneration, Endpoint: pin, Outcome: "ready"}
			selector := rpc.BlockNumberOrHashWithHash(common.BytesToHash(job.BlockHash), true)
			if req.Kind == "code" {
				reply.Result, err = service.GetCode(req.Address, selector)
			} else {
				data, _ := json.Marshal(req.Data)
				to, _ := json.Marshal(req.Address)
				reply.Result, err = service.Call(map[string]json.RawMessage{"data": data, "to": to}, selector)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(req.Data) == 36 && common.BytesToAddress(req.Data[4:]) == missing {
				held = reply
				continue
			}
			if n, err := q.StageInputFinish(ctx, reply); err != nil || n != 1 {
				t.Fatal(n, err)
			}
		}
	}
	for range 24 {
		step()
		if held.ID != 0 && read(service.owner).Summary.Positions == 1 {
			break
		}
	}
	ready := read(service.owner)
	if held.ID == 0 || ready.Deployments[0].State != "complete" || len(ready.Positions) != 1 ||
		len(ready.Positions[0].Assets) == 0 || ready.Positions[0].Assets[0].Amount != "100" {
		t.Fatalf("unrelated balance blocked publication: %+v", ready)
	}
	if page := read(missing); page.Deployments[0].State != "scanning" || len(page.Positions) != 0 {
		t.Fatalf("missing evidence became a zero balance: %+v", page)
	}
	if page := read(testAddress(96)); page.Deployments[0].State != "complete" || page.Summary.Positions != 0 {
		t.Fatalf("empty discovery: %+v", page)
	}
	held.Outcome, held.Result = "failed", nil
	if n, err := q.StageInputFinish(ctx, held); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	step()
	if page := read(missing); page.Deployments[0].State != "partial" || page.Summary.Unresolved != 1 {
		t.Fatalf("owner failure was not explicit: %+v", page)
	}
	if page := read(service.owner); page.Deployments[0] != ready.Deployments[0] || page.Summary != ready.Summary {
		t.Fatalf("late failure changed a published partition: %+v", page)
	}
}

func TestDeFiWorkerYieldsToCoreAtDeploymentStart(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	g := testBundle(0, testHash(1), testHash(0), testHash(10), "genesis")
	if err := store.BindChainIdentity(ctx, db, "1", g.Block.Hash()); err != nil {
		t.Fatal(err)
	}
	start := testBundle(1, testHash(2), g.Block.Hash(), testHash(11), "deployment")
	tip := testBundle(2, testHash(3), start.Block.Hash(), testHash(12), "tip")
	commitCanonical(t, ctx, repo, g)
	commitCanonical(t, ctx, repo, start)
	commitCanonical(t, ctx, repo, tip)
	d := defi.Deployment{ID: "lido", Protocol: deficontract.Lido, Start: 1, StartHash: start.Block.Hash()}
	w := defi.Worker{DB: db, Manifest: defi.Manifest{Version: 1, ChainID: "1", Genesis: g.Block.Hash(), Deployments: []defi.Deployment{d}}}
	core, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, core)
	q := dbgen.New(core)
	if _, err = q.StoreLockCanonicalBlock(ctx, "1", "1"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := w.Step(bounded, d); err != nil {
		t.Fatalf("worker did not yield: %v", err)
	}
	if _, err = q.StoreLockCanonicalTip(bounded, "1"); err != nil {
		t.Fatal(err)
	}
	if err := core.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM defi_runs", 0)
	assertRowCount(t, ctx, db, "SELECT count(*) FROM defi_sources WHERE failures=0 AND lease_token IS NULL", 1)
	execFixture(t, ctx, db, "UPDATE defi_sources SET next_run_at=now()")
	if err := w.Step(ctx, d); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM defi_runs WHERE block_number=2", 1)
}

func TestDeFiWorkerPublishesBeforeHTTPAndRefreshesIdleHoldings(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, e := store.NewPostgresRepository(db)
	if e != nil {
		t.Fatal(e)
	}
	if e = repo.ConfigureIndex(ctx, "1", 0); e != nil {
		t.Fatal(e)
	}
	service := &defiWorkerRPC{factory: testAddress(91), pair: testAddress(92), owner: testAddress(93), t0: testAddress(94), t1: testAddress(95), balance: 10, reserve: 1000}
	block := derivedTokenBundle(t, 0, testHash(901), testHash(0), testHash(902), "defi-worker", service.pair, common.Address{}, service.owner, 10)
	if _, e = repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); e != nil {
		t.Fatal(e)
	}
	service.hash = block.Block.Hash()
	if _, e = db.Exec(ctx, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, service.hash.Bytes()); e != nil {
		t.Fatal(e)
	}
	manifest := defi.Manifest{Version: 1, ChainID: "1", Genesis: service.hash, Deployments: []defi.Deployment{{ID: "v2", Protocol: deficontract.UniswapV2, StartHash: service.hash, Contracts: []defi.Contract{{Role: "factory", Address: service.factory, CodeHash: crypto.Keccak256Hash([]byte{1})}}}}}
	server := rpc.NewServer()
	if e = server.RegisterName("eth", service); e != nil {
		t.Fatal(e)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, e := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "defi", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if e != nil {
		t.Fatal(e)
	}
	source := manifest.Digest() + ":v2"
	reader := &defiread.Reader{DB: db, Digest: manifest.Digest(), Sources: []defiread.Source{{ID: source, Protocol: deficontract.UniswapV2, Deployment: "v2"}}}
	run := func() {
		for range 12 {
			if _, e = db.Exec(ctx, `UPDATE defi_sources SET next_run_at=clock_timestamp()-interval '1 second' WHERE id=$1`, source); e != nil {
				t.Fatal(e)
			}
			// Construct a fresh worker for every step to exercise durable restart progress.
			restarted := &defi.Worker{DB: db, Pool: pool, Manifest: manifest}
			if e = restarted.Step(ctx, manifest.Deployments[0]); e != nil {
				t.Fatal(e)
			}
		}
	}
	// A deployment in a future block must remain pending, even after many attempts.
	future := manifest
	future.Deployments = append([]defi.Deployment{}, manifest.Deployments...)
	future.Deployments[0].Start = 1
	future.Deployments[0].StartHash = testHash(999)
	pending := &defi.Worker{DB: db, Pool: pool, Manifest: future}
	pendingSource := future.Digest() + ":v2"
	for range 6 {
		if _, e = db.Exec(ctx, `UPDATE defi_sources SET next_run_at=clock_timestamp()-interval '1 second' WHERE id=$1`, pendingSource); e != nil {
			t.Fatal(e)
		}
		if e = pending.Step(ctx, future.Deployments[0]); e != nil {
			t.Fatal(e)
		}
	}
	var failures int
	if e = db.QueryRow(ctx, `SELECT failures FROM defi_sources WHERE id=$1`, pendingSource).Scan(&failures); e != nil || failures != 0 {
		t.Fatalf("pending source exhausted retries: %d, %v", failures, e)
	}
	service.mu.Lock()
	service.failBalance = true
	service.mu.Unlock()
	run()
	failed, err := reader.Positions(ctx, deficontract.Request{Owner: service.owner.Hex()})
	if err != nil || len(failed.Positions) != 1 || failed.Positions[0].State != "unavailable" || len(failed.Positions[0].Assets) != 0 {
		t.Fatalf("partial publication=%+v error=%v", failed, err)
	}
	// Repair the same block without requiring new transfers, a new head or HTTP writes.
	service.mu.Lock()
	service.failBalance = false
	service.mu.Unlock()
	run()
	service.mu.Lock()
	calls := service.calls
	service.mu.Unlock()
	page, e := reader.Positions(ctx, deficontract.Request{Owner: service.owner.Hex()})
	if e != nil || len(page.Positions) != 1 || page.Positions[0].Assets[0].Amount != "100" {
		t.Fatalf("page=%+v error=%v", page, e)
	}
	receipt := page.Positions[0].ReceiptAsset
	if receipt == nil || receipt.Address != service.pair.Hex() || receipt.Amount != "10" || receipt.Decimals == nil || *receipt.Decimals != 18 || receipt.Symbol != "UNI-V2" {
		t.Fatalf("published receipt did not round trip: %+v", receipt)
	}
	service.mu.Lock()
	if service.calls != calls {
		t.Fatal("reader issued RPC")
	}
	service.mu.Unlock()
	// No LP transfer: changing pool reserves alone must still update underlying assets.
	next := derivedTokenBundle(t, 1, testHash(903), block.Block.Hash(), testHash(904), "defi-next", testAddress(99), common.Address{}, testAddress(98), 1)
	if _, e = repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{next}); e != nil {
		t.Fatal(e)
	}
	service.mu.Lock()
	service.hash = next.Block.Hash()
	service.reserve = 2000
	service.mu.Unlock()
	run()
	page, e = reader.Positions(ctx, deficontract.Request{Owner: service.owner.Hex()})
	if e != nil || len(page.Positions) != 1 || page.Positions[0].Assets[0].Amount != "200" || page.Positions[0].BlockNumber != "1" {
		t.Fatalf("refresh=%+v error=%v", page, e)
	}
	// Unknown pool accounting cannot establish an empty portfolio, even with no LP transfers.
	curveManifest := manifest
	curveManifest.Deployments = []defi.Deployment{{ID: "curve", Protocol: deficontract.Curve, StartHash: manifest.Genesis, Contracts: []defi.Contract{{Role: "metaregistry", Address: service.factory, CodeHash: crypto.Keccak256Hash([]byte{1})}}}}
	curveSource := curveManifest.Digest() + ":curve"
	for range 12 {
		if _, e = db.Exec(ctx, `UPDATE defi_sources SET next_run_at=clock_timestamp()-interval '1 second' WHERE id=$1`, curveSource); e != nil {
			t.Fatal(e)
		}
		if e = (&defi.Worker{DB: db, Pool: pool, Manifest: curveManifest}).Step(ctx, curveManifest.Deployments[0]); e != nil {
			t.Fatal(e)
		}
	}
	curveReader := &defiread.Reader{DB: db, Digest: curveManifest.Digest(), Sources: []defiread.Source{{ID: curveSource, Protocol: deficontract.Curve, Deployment: "curve"}}}
	unknown, err := curveReader.Positions(ctx, deficontract.Request{Owner: service.owner.Hex(), Protocol: deficontract.Curve})
	if err != nil || len(unknown.Positions) != 0 || len(unknown.Deployments) != 1 || unknown.Deployments[0].State != "partial" {
		t.Fatal("unknown pool treated as complete empty coverage", unknown, err)
	}
	// A persistently unavailable position gets a bounded retry budget per attachment.
	stalled := derivedTokenBundle(t, 2, testHash(905), next.Block.Hash(), testHash(906), "defi-stalled", testAddress(99), common.Address{}, testAddress(98), 1)
	if _, e = repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{stalled}); e != nil {
		t.Fatal(e)
	}
	service.mu.Lock()
	service.hash = stalled.Block.Hash()
	service.failBalance = true
	service.mu.Unlock()
	for range 5 {
		run()
	}
	var publications int
	if e = db.QueryRow(ctx, `SELECT count(*) FROM defi_runs WHERE source_id=$1 AND block_hash=$2 AND state='complete'`, source, stalled.Block.Hash().Bytes()).Scan(&publications); e != nil || publications != 5 {
		t.Fatalf("repair budget: publications=%d error=%v", publications, e)
	}
	service.mu.Lock()
	calls = service.calls
	service.mu.Unlock()
	run()
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.calls != calls {
		t.Fatal("exhausted repair budget kept issuing RPC")
	}

}

func TestLidoSettlementRetainsOnlyProvenClaims(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(4510), common.Hash{}, testHash(4511), "lido")
	commitCanonical(t, ctx, repo, genesis)
	execFixture(t, ctx, db, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, genesis.Block.Hash().Bytes())
	owner, old, queue, receiver := testAddress(45), testAddress(46), testAddress(47), testAddress(48)
	svc := &defiWorkerRPC{owner: owner}
	client := newIntegrationRPCClient(t, "eth", svc)
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "lido", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d := defi.Deployment{ID: "queue", Protocol: deficontract.Lido, StartHash: genesis.Block.Hash()}
	for role, address := range map[string]common.Address{"withdrawal_queue": queue, "steth": testAddress(49), "wsteth": testAddress(50)} {
		d.Contracts = append(d.Contracts, defi.Contract{Role: role, Address: address, CodeHash: crypto.Keccak256Hash([]byte{1})})
	}
	m := defi.Manifest{Version: 1, ChainID: "1", Genesis: genesis.Block.Hash(), Deployments: []defi.Deployment{d}}
	source := m.Digest() + ":" + d.ID
	claim := func() *types.Log {
		return &types.Log{Address: queue, Topics: []common.Hash{crypto.Keccak256Hash([]byte("WithdrawalClaimed(uint256,address,address,uint256)")), {31: 8}, common.BytesToHash(owner[:]), common.BytesToHash(receiver[:])}, Data: common.Hash{31: 7}.Bytes()}
	}
	mint := func(holder common.Address, id byte) *types.Log {
		return &types.Log{Address: queue, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)")), {}, common.BytesToHash(holder[:]), {31: id}}}
	}
	parent := genesis.Block.Hash()
	for i, logs := range [][]*types.Log{{mint(owner, 8), mint(old, 9), claim()}, nil, {claim()}, nil} {
		block, err := newIntegrationBundle(integrationBundleOptions{Number: uint64(i + 1), ParentHash: parent, Transactions: []integrationTransactionOptions{{To: &queue, Logs: logs}}})
		if err != nil {
			t.Fatal(err)
		}
		commitCanonical(t, ctx, repo, block)
		parent = block.Block.Hash()
		svc.mu.Lock()
		svc.hash = parent
		svc.withdrawalCalls = 0
		svc.mu.Unlock()
		for range 10 {
			execFixture(t, ctx, db, `UPDATE defi_sources SET next_run_at=clock_timestamp()-interval '1 second' WHERE id=$1`, source)
			w := defi.Worker{DB: db, Pool: pool, Manifest: m}
			if err := w.Step(ctx, d); err != nil {
				t.Fatal(err)
			}
			var done bool
			if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM defi_runs WHERE source_id=$1 AND block_hash=$2 AND state='complete')`, source, parent.Bytes()).Scan(&done); err != nil {
				t.Fatal(err)
			}
			if done {
				break
			}
		}
		want := []int{2, 1, 1, 2}[i]
		svc.mu.Lock()
		calls := svc.withdrawalCalls
		svc.mu.Unlock()
		if calls != want {
			t.Fatalf("block %d observed %d positions, want %d", i+1, calls, want)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM defi_observations o JOIN defi_runs r ON r.id=o.run_id WHERE r.state='complete' AND r.block_hash=$1 AND o.position->>'block_hash'=$2 AND ((o.owner=$3 AND o.state='transferred' AND NOT o.position?'claim') OR (o.owner=$4 AND o.state='claimed' AND (o.position?'claim')=$5))`, 2, parent.Bytes(), parent.Hex(), old.Bytes(), owner.Bytes(), i < 2)
	}
}
