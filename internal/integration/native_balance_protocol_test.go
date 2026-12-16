//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

type gethBalanceBlock struct {
	Block           json.RawMessage
	Receipts        []json.RawMessage
	BAL, Diff, Full json.RawMessage
	Balances        map[common.Address]hexutil.Big
}

type gethBalanceNode struct {
	blocks           map[common.Hash]gethBalanceBlock
	pruned           atomic.Bool
	traces, requests atomic.Int32
}

func (n *gethBalanceNode) TraceBlockByHash(_ context.Context, hash common.Hash, options map[string]any) (json.RawMessage, error) {
	n.traces.Add(1)
	if options["tracerConfig"].(map[string]any)["diffMode"] == true {
		return n.blocks[hash].Diff, nil
	}
	return n.blocks[hash].Full, nil
}

func (n *gethBalanceNode) GetBlockAccessListRaw(_ context.Context, hash common.Hash) (json.RawMessage, error) {
	n.requests.Add(1)
	if n.pruned.Load() {
		return json.RawMessage("null"), nil
	}
	return n.blocks[hash].BAL, nil
}

func enqueueBalanceStage(t *testing.T, q *enrich.PostgresJobQueue, chain string, b chainbundle.Bundle, stage enrich.StageID, replay string) enrich.Job {
	t.Helper()
	job, err := q.Enqueue(t.Context(), enrich.EnqueueRequest{Stage: stage, ChainID: chain, BlockHash: b.Block.Hash(), BlockNumber: b.Block.NumberU64(), Replay: enrich.ReplaySource{Kind: "balance-test", Key: replay}})
	if err != nil {
		t.Fatal(err)
	}
	return job.Job
}

func balanceTestWorker(t *testing.T, db *pgxpool.Pool, q *enrich.PostgresJobQueue, enabled bool) *enrich.Worker {
	t.Helper()
	native, err := enrich.NewPostgresNativeBalanceProcessor(db, enabled)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(q, []enrich.Processor{native}, enrich.WorkerOptions{ID: "native", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

// Geth 1.17.11 cf1cfbf9, isolated --dev --override.amsterdam=0. The five
// consecutive blocks transfer ETH, create a contract, revert creation,
// self-destruct during creation and send ETH via an internal CALL. Capture
// the rawdb BAL RLP, both debug_traceBlockByHash prestateTracer modes,
// eth_getBlockByHash, receipts and independent EIP-1898 eth_getBalance
// responses for the addresses affected by each operation.
func TestNativeBalanceGethFallbackAndBAL(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	raw, err := os.ReadFile("testdata/geth-balance-amsterdam.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []gethBalanceBlock
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	node := &gethBalanceNode{blocks: make(map[common.Hash]gethBalanceBlock)}
	blocks := make([]chainbundle.Bundle, len(fixtures))
	for i, f := range fixtures {
		b, err := chainbundle.DecodeBlock(f.Block, nil)
		if err != nil {
			t.Fatal(err)
		}
		blocks[i], err = b.WithReceipts(f.Receipts)
		if err != nil {
			t.Fatal(err)
		}
		node.blocks[b.Block.Hash()] = f
	}
	const chain = "1337"
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, chain, blocks[0].Block.NumberU64()); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, chain, blocks); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	q, _ := enrich.NewPostgresJobQueue(db)
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		{Name: "geth-state", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}},
		{Name: "geth-diff", Client: newIntegrationRPCClient(t, "debug", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeTrace: true}},
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	diff, err := enrich.NewStateDiffRPCProcessor(db, pool, enrich.StateDiffLimits{})
	if err != nil {
		t.Fatal(err)
	}
	diffWorker, err := enrich.NewWorker(q, []enrich.Processor{diff}, enrich.WorkerOptions{ID: "traces", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	bal := syncer.BALCollector{DB: db, ChainID: chain, Fetcher: &ethrpc.BALFetcher{Pool: pool}, Timeout: time.Second}
	worker := balanceTestWorker(t, db, q, true)
	collect := func() {
		t.Helper()
		processOne(t, ctx, worker)
		if found, err := bal.CollectOne(ctx); err != nil || !found {
			t.Fatalf("BAL acquisition: found=%t err=%v", found, err)
		}
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	}
	verify := func(i int, source string) {
		t.Helper()
		hash := blocks[i].Block.Hash()
		var got string
		if err := db.QueryRow(ctx, `SELECT details->>'source' FROM effective_native_balances WHERE block_hash=$1`, hash[:]).Scan(&got); err != nil || got != source {
			t.Fatalf("block %d source %q, want %s, err=%v", i, got, source, err)
		}
		rows, err := db.Query(ctx, `SELECT address,balance::text FROM native_balance_observations o JOIN effective_native_balances p USING(chain_id,block_number,block_hash) WHERE block_hash=$1 AND o.indexed_generation=p.job_generation`, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var addr []byte
			var amount string
			if err := rows.Scan(&addr, &amount); err != nil {
				t.Fatal(err)
			}
			expected, ok := fixtures[i].Balances[common.BytesToAddress(addr)]
			if !ok || expected.ToInt().String() != amount {
				t.Fatalf("block %d unexpected address %x or balance %s", i, addr, amount)
			}
			count++
		}
		if err := rows.Err(); err != nil || count != len(fixtures[i].Balances) {
			t.Fatalf("block %d address count %d want %d err=%v", i, count, len(fixtures[i].Balances), err)
		}
	}

	// First generation in reverse order, with no parent observations. Force
	// one wait on a scheduled diff and check it consumes no failure budget.
	node.pruned.Store(true)
	for i, b := range slices.Backward(blocks) {
		d := enqueueBalanceStage(t, q, chain, b, enrich.StateDiffStage, "diff")
		n := enqueueBalanceStage(t, q, chain, b, enrich.NativeBalanceStage, "reverse")
		collect()
		if i == len(blocks)-1 {
			processOne(t, ctx, worker)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='queued' AND attempts=0`, 1, n.ID)
		}
		processOne(t, ctx, diffWorker)
		assertJobStatus(t, ctx, db, d.ID, "succeeded")
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, n.ID, "succeeded")
		verify(i, "state_diff")
	}
	if node.requests.Load() != int32(len(blocks)) {
		t.Fatalf("BAL requests across yield=%d", node.requests.Load())
	}
	// Replacing a published upstream generation withdraws only the affected
	// block, including its coverage. Completion rebuilds from the new proof.
	replaced := blocks[2].Block.Hash()
	d := enqueueBalanceStage(t, q, chain, blocks[2], enrich.StateDiffStage, "new-diff")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_hash=$1`, 0, replaced[:])
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_blocks WHERE stage='native_balance' AND complete`, len(blocks)-1)
	processOne(t, ctx, diffWorker)
	assertJobStatus(t, ctx, db, d.ID, "succeeded")
	collect()
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_publications WHERE block_hash=$1 AND state_diff_generation=2`, 1, replaced[:])
	verify(2, "state_diff")
	traces := node.traces.Load()
	node.pruned.Store(false)
	for i, b := range blocks {
		n := enqueueBalanceStage(t, q, chain, b, enrich.NativeBalanceStage, "forward")
		collect()
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, n.ID, "succeeded")
		verify(i, "bal")
	}

	// An explicit refresh with disabled acquisition uses the retained
	// publication. Shuffled concurrent backfill must agree with every BAL.
	node.pruned.Store(true)
	worker = balanceTestWorker(t, db, q, false)
	for _, i := range []int{2, 0, 4, 1, 3} {
		enqueueBalanceStage(t, q, chain, blocks[i], enrich.NativeBalanceStage, "concurrent")
		processOne(t, ctx, worker)
		if ok, err := bal.CollectOne(ctx); err != nil || !ok {
			t.Fatalf("acquire for refresh: %v found=%v", err, ok)
		}
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now()+interval '1 hour' WHERE stage='native_balance' AND status='queued'`)
	}
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	var group errgroup.Group
	for range blocks {
		group.Go(func() error {
			ok, err := worker.ProcessOne(ctx)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("no balance job claimed")
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_stage_results WHERE stage='native_balance' AND details->>'outcome'='verified_existing'`, len(blocks))
	for i := range blocks {
		verify(i, "bal")
	}
	if node.traces.Load() != traces {
		t.Fatalf("trace repeated on refresh: %d -> %d", traces, node.traces.Load())
	}
	enqueueBalanceStage(t, q, chain, blocks[2], enrich.StateDiffStage, "after-bal")
	verify(2, "bal")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='native_balance' AND status='queued'`, 0)
}

type protocolBalanceRPC struct {
	values   map[common.Hash]map[common.Address]hexutil.Big
	requests atomic.Int32
}

func (r *protocolBalanceRPC) GetBalance(_ context.Context, a common.Address, ref rpc.BlockNumberOrHash) (*hexutil.Big, error) {
	r.requests.Add(1)
	if ref.BlockHash == nil || !ref.RequireCanonical || ref.BlockNumber != nil {
		return nil, errors.New("expected exact canonical hash")
	}
	value, ok := r.values[*ref.BlockHash][a]
	if !ok {
		return nil, &integrationRPCError{code: -32602, message: "missing trie node"}
	}
	return &value, nil
}

func TestNativeBalanceProtocolExactInputs(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	// Mainnet 1005 has no transactions. Its only balance changes are the
	// miner and one uncle, checked against independent current-hash reads.
	raw, err := os.ReadFile("testdata/mainnet-pow-1005.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample struct {
		Block    json.RawMessage
		Uncles   []json.RawMessage
		Balances map[common.Address]hexutil.Big
	}
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	pow, err := chainbundle.DecodeBlock(sample.Block, sample.Uncles)
	if err != nil {
		t.Fatal(err)
	}
	pow, err = pow.WithReceipts([]json.RawMessage{})
	if err != nil {
		t.Fatal(err)
	}
	a, b, c, d, e := testAddress(11), testAddress(12), testAddress(13), testAddress(14), testAddress(15)
	withdrawals, err := newIntegrationBundle(integrationBundleOptions{
		Number: 1006, ParentHash: pow.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &a}},
		Withdrawals: types.Withdrawals{{Address: a, Amount: 3}, {Index: 1, Address: b, Amount: 4}, {Index: 2, Address: b, Amount: 5}, {Index: 3, Address: c, Amount: 6}},
	})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := newIntegrationBundle(integrationBundleOptions{Number: 1007, ParentHash: withdrawals.Block.Hash(), Withdrawals: types.Withdrawals{{Address: b, Amount: 9}, {Index: 1, Address: a, Amount: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	const chain = "1"
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, chain, 1005); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, chain, []chainbundle.Bundle{pow, withdrawals, missing}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	diff, err := json.Marshal(map[string]map[common.Address]map[string]any{
		"pre":  {a: {"balance": "0x1"}, d: {"balance": "0x2"}, e: {"balance": "0x3"}},
		"post": {a: {"balance": "0x7"}, e: {"nonce": 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, withdrawals), &abiStateDiffService{db: db, raw: diff})
	cache := state.PostgresNativeBalances{DB: db, ChainID: chain}
	ref := state.CanonicalRef{Hash: withdrawals.Block.Hash(), Number: 1006}
	if err := cache.Save(ctx, ref, map[common.Address]string{a: "3000000007", c: "6000000001"}); err != nil {
		t.Fatal(err)
	}
	node := &protocolBalanceRPC{values: map[common.Hash]map[common.Address]hexutil.Big{
		pow.Block.Hash():     sample.Balances,
		ref.Hash:             {b: hexutil.Big(*hexutil.MustDecodeBig("0x218711a0d"))},
		missing.Block.Hash(): {b: hexutil.Big(*hexutil.MustDecodeBig("0x218711a0d"))},
	}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	collector := syncer.StateInputCollector{DB: db, ChainID: chain, Pool: pool, Timeout: time.Second, PollInterval: time.Millisecond}
	collectorCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- collector.Run(collectorCtx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	q, _ := enrich.NewPostgresJobQueue(db)
	worker := balanceTestWorker(t, db, q, false)
	run := func(block chainbundle.Bundle, expectedStatus string, n int) {
		t.Helper()
		job := enqueueBalanceStage(t, q, chain, block, enrich.NativeBalanceStage, "protocol")
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, job.ID, "queued")
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		for {
			var ready bool
			if err := db.QueryRow(wait, `SELECT count(*)=$1 FROM stage_state_inputs WHERE outcome<>''`, n).Scan(&ready); err != nil {
				t.Fatal(err)
			}
			if ready {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, job.ID, expectedStatus)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups`, 0)
	}
	// A private chain reusing chain ID 1 cannot infer issuance from
	// positive difficulty. Only a bound Ethereum identity enables it.
	unknown := enqueueBalanceStage(t, q, chain, pow, enrich.NativeBalanceStage, "unbound")
	processOne(t, ctx, worker)
	assertJobStatus(t, ctx, db, unknown.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_number=1005`, 0)
	if err := store.BindChainIdentity(ctx, db, chain, params.MainnetGenesisHash); err != nil {
		t.Fatal(err)
	}
	run(pow, "succeeded", 2)
	for addr, value := range sample.Balances {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1005 AND address=$1 AND balance::text=$2 AND rpc_exact AND acquisition_endpoint='exact' AND indexed_generation IS NOT NULL`, 1, addr[:], value.ToInt().String())
	}
	run(withdrawals, "succeeded", 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1006 AND indexed_generation IS NOT NULL`, 4)
	for addr, want := range map[common.Address]string{a: "3000000007", b: "9000000013", c: "6000000001", d: "0"} {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1006 AND address=$1 AND balance::text=$2`, 1, addr[:], want)
	}
	run(missing, "failed", 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1007`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_number=1007`, 0)
	if got := node.requests.Load(); got != 5 {
		t.Fatalf("exact requests %d, want 5", got)
	}
}
