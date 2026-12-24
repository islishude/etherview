//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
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
	beaconCode       hexutil.Bytes
	blocks           map[common.Hash]gethBalanceBlock
	unsupportedRaw   atomic.Bool
	jsonCalls        atomic.Int32
	jsonBlock        common.Hash
	jsonBAL          json.RawMessage
	pruned           atomic.Bool
	traces, requests atomic.Int32
}

func (n *gethBalanceNode) GetCode(_ context.Context, address common.Address, at rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	if at.BlockHash == nil || !at.RequireCanonical {
		return nil, errors.New("unbound code query")
	}
	if _, ok := n.blocks[*at.BlockHash]; !ok {
		return nil, errors.New("wrong block")
	}
	if address == params.BeaconRootsAddress {
		return n.beaconCode, nil
	}
	return hexutil.Bytes{}, nil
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
	if n.unsupportedRaw.Load() {
		return nil, &integrationRPCError{code: -32601, message: "unsupported"}
	}
	if n.pruned.Load() {
		return json.RawMessage("null"), nil
	}
	return n.blocks[hash].BAL, nil
}

func (n *gethBalanceNode) GetBlockAccessList(_ context.Context, hash common.Hash) (json.RawMessage, error) {
	n.jsonCalls.Add(1)
	if hash != n.jsonBlock {
		return nil, &integrationRPCError{code: -32601, message: "unsupported"}
	}
	return n.jsonBAL, nil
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

// Return the matching request ID even when sending deliberately ambiguous
// members that a map-based JSON encoder cannot express.
func malformedBalanceRPC(t *testing.T, reply string) *rpc.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,%s}`, req.ID, reply)
	}))
	t.Cleanup(server.Close)
	client, err := ethrpc.NewClient(t.Context(), server.URL, ethrpc.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

// Geth 1.17.11 cf1cfbf9, isolated --dev --override.amsterdam=0. The five
// consecutive blocks transfer ETH, create a contract, revert creation,
// self-destruct during creation and send ETH via an internal CALL. Capture
// the rawdb BAL RLP, both debug_traceBlockByHash prestateTracer modes,
// eth_getBlockByHash, receipts and independent EIP-1898 eth_getBalance
// responses for the addresses affected by each operation.
func TestNativeBalanceCustomSystemCalls(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	// A private chain can reuse Mainnet's ID while its EIP-4788 hook sends
	// one wei to 0x1133 before the (empty) transaction list.
	const chain = "1"
	b, err := newIntegrationBundle(integrationBundleOptions{
		Number: 1, BeaconRoot: &common.Hash{}, Withdrawals: types.Withdrawals{},
		BlobGasUsed: new(uint64), ExcessBlobGas: new(uint64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BindChainIdentity(ctx, db, chain, testHash(42)); err != nil {
		t.Fatal(err)
	}
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, chain, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, chain, []chainbundle.Bundle{b}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	node := &gethBalanceNode{
		blocks:     map[common.Hash]gethBalanceBlock{b.Block.Hash(): {}},
		beaconCode: hexutil.MustDecode("0x600060006000600060017300000000000000000000000000000000000011335af15000"),
	}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "custom", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := enrich.NewPostgresJobQueue(db)
	worker := balanceTestWorker(t, db, q, false)
	n := enqueueBalanceStage(t, q, chain, b, enrich.NativeBalanceStage, "custom")
	processOne(t, ctx, worker)
	assertJobStatus(t, ctx, db, n.ID, "queued")
	startExactCollector(t, db, pool, chain)
	waitExactInputs(t, db, 1)
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='native_balance_protocol_unsupported'`, 1, n.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_blocks WHERE stage='native_balance' AND complete`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
}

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
	node := &gethBalanceNode{blocks: make(map[common.Hash]gethBalanceBlock), beaconCode: params.BeaconRootsCode}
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
	// Execution-APIs JSON representation of the same captured first-block RLP.
	node.jsonBlock = blocks[0].Block.Hash()
	node.jsonBAL, err = os.ReadFile("testdata/geth-balance-2-bal.json")
	if err != nil {
		t.Fatal(err)
	}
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
	startExactCollector(t, db, pool, chain)
	const systemCalls = 6 // Cancun, Prague and Amsterdam system contracts
	finishFallback := func() {
		t.Helper()
		processOne(t, ctx, worker)
		waitExactInputs(t, db, systemCalls)
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
		processOne(t, ctx, worker)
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
		node.unsupportedRaw.Store(i == len(blocks)-1)
		d := enqueueBalanceStage(t, q, chain, b, enrich.StateDiffStage, "diff")
		n := enqueueBalanceStage(t, q, chain, b, enrich.NativeBalanceStage, "reverse")
		collect()
		if i == len(blocks)-1 {
			if node.jsonCalls.Load() != 1 {
				t.Fatal("did not exhaust both unsupported BAL methods")
			}
			// The next block uses a provider supporting raw BAL again.
			bal.Fetcher = &ethrpc.BALFetcher{Pool: pool}
			processOne(t, ctx, worker)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='queued' AND attempts=0`, 1, n.ID)
		}
		processOne(t, ctx, diffWorker)
		assertJobStatus(t, ctx, db, d.ID, "succeeded")
		finishFallback()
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
	finishFallback()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_publications WHERE block_hash=$1 AND state_diff_generation=2`, 1, replaced[:])
	verify(2, "state_diff")
	// A complete diff cannot turn an ambiguous RPC reply into a successful
	// refresh. Sync must finish the first claim as invalid, without retries.
	for name, reply := range map[string]string{"missing-message": `"error":{"code":-32601}`, "duplicate-result": `"result":"0xff","result":null`} {
		client := malformedBalanceRPC(t, reply)
		invalid, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "malformed", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
		if err != nil {
			t.Fatal(err)
		}
		bal.Fetcher = &ethrpc.BALFetcher{Pool: invalid}
		n := enqueueBalanceStage(t, q, chain, blocks[2], enrich.NativeBalanceStage, name)
		collect()
		assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions WHERE code='invalid' AND attempts=1 AND block_hash=$1`, 1, replaced[:])
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, n.ID, "failed")
		verify(2, "state_diff")
	}
	bal.Fetcher = &ethrpc.BALFetcher{Pool: pool}
	traces := node.traces.Load()
	node.pruned.Store(false)
	for i, b := range blocks {
		node.unsupportedRaw.Store(i == 0)
		n := enqueueBalanceStage(t, q, chain, b, enrich.NativeBalanceStage, "forward")
		collect()
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, n.ID, "succeeded")
		verify(i, "bal")
		if i == 0 {
			if node.jsonCalls.Load() != 2 {
				t.Fatal("JSON BAL did not win over retained State Diff")
			}
			bal.Fetcher = &ethrpc.BALFetcher{Pool: pool}
		}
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
	for pass := range 2 {
		if pass == 1 {
			waitExactInputs(t, db, len(blocks)*systemCalls)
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
	processOne(t, ctx, diffWorker)
	assertJobStatus(t, ctx, db, d.ID, "succeeded")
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
	// c is deleted, then credited 6 Gwei by a withdrawal. Its exact
	// balance equals its pre balance, but it is still a changed address.
	diff, err := json.Marshal(map[string]map[common.Address]map[string]any{
		"pre":  {a: {"balance": "0x1"}, c: {"balance": "0x165a0bc00"}, d: {"balance": "0x2"}, e: {"balance": "0x3"}},
		"post": {a: {"balance": "0x7"}, e: {"nonce": 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, withdrawals), &abiStateDiffService{db: db, raw: diff})
	cache := state.PostgresNativeBalances{DB: db, ChainID: chain}
	ref := state.CanonicalRef{Hash: withdrawals.Block.Hash(), Number: 1006}
	if err := cache.Save(ctx, ref, map[common.Address]string{a: "3000000007", c: "6000000000"}); err != nil {
		t.Fatal(err)
	}
	node := &protocolBalanceRPC{values: map[common.Hash]map[common.Address]hexutil.Big{
		pow.Block.Hash():     sample.Balances,
		ref.Hash:             {b: hexutil.Big(*hexutil.MustDecodeBig("0x218711a0d")), d: {}},
		missing.Block.Hash(): {b: hexutil.Big(*hexutil.MustDecodeBig("0x218711a0d"))},
	}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	startExactCollector(t, db, pool, "1")
	q, _ := enrich.NewPostgresJobQueue(db)
	worker := balanceTestWorker(t, db, q, false)
	run := func(block chainbundle.Bundle, expectedStatus string, n int) {
		t.Helper()
		job := enqueueBalanceStage(t, q, chain, block, enrich.NativeBalanceStage, "protocol")
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, job.ID, "queued")
		waitExactInputs(t, db, n)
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
	run(withdrawals, "succeeded", 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1006 AND indexed_generation IS NOT NULL`, 4)
	for addr, want := range map[common.Address]string{a: "3000000007", b: "9000000013", c: "6000000000", d: "0"} {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1006 AND address=$1 AND balance::text=$2 AND rpc_exact`, 1, addr[:], want)
	}
	run(missing, "failed", 2)
	// B remains independently provable even though A prevents publication.
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_number=1007 AND address=$1 AND rpc_exact AND acquisition_endpoint='exact' AND indexed_generation IS NULL`, 1, b[:])
	history := state.BalanceHistory{DB: db, ChainID: 1}
	got, err := history.HistoricalBalance(ctx, publicquery.HistoricalBalanceRequest{BlockNumber: 1007, Address: b})
	if err != nil || got.Balance != "9000000013" {
		t.Fatalf("independent proof %v err=%v", got, err)
	}
	if _, err := history.HistoricalBalance(ctx, publicquery.HistoricalBalanceRequest{BlockNumber: 1007, Address: a}); err == nil {
		t.Fatal("missing withdrawal inherited a stale balance")
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_coverage WHERE stage='native_balance' AND covered @> 1007::numeric`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_number=1007`, 0)
	if got := node.requests.Load(); got != 6 {
		t.Fatalf("exact requests %d, want 6", got)
	}
}

// Geth 1.17.11, mainnet Paris rules, synthetic block 16100000. Capture both
// native prestateTracer modes around ApplyTransactionWithEVM and read the
// child's end balance from StateDB. Its parent CALLs the child, which executes
// SELFDESTRUCT, then REVERTs. In the second transaction a grandparent catches
// the failure. Both traces omit the child from post, even with receipt status 1.
func TestNativeBalanceRevertedSelfDestruct(t *testing.T) {
	raw, err := os.ReadFile("testdata/geth-reverted-selfdestruct.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []gethBalanceBlock
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	child := common.HexToAddress("0x1002")
	for _, tc := range []struct {
		name           string
		fixture        gethBalanceBlock
		pruned, repair bool
	}{
		{name: "reverted", fixture: fixtures[0]},
		{name: "caught", fixture: fixtures[1]},
		{name: "exact-unavailable", fixture: fixtures[1], pruned: true},
		{name: "repair", fixture: fixtures[1], repair: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newMigratedPostgres(t)
			block, err := chainbundle.DecodeBlock(tc.fixture.Block, nil)
			if err != nil {
				t.Fatal(err)
			}
			block, err = block.WithReceipts(tc.fixture.Receipts)
			if err != nil {
				t.Fatal(err)
			}
			repo, _ := store.NewPostgresRepository(db)
			if err := repo.ConfigureIndex(ctx, "1", block.Block.NumberU64()); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
			hash := block.Block.Hash()
			q, _ := enrich.NewPostgresJobQueue(db)
			worker := balanceTestWorker(t, db, q, true)
			if tc.repair {
				// An earlier source explicitly reported zero. Replacing its Diff
				// withdraws the publication but leaves the old index-only row.
				bad := fmt.Appendf(nil, `{"pre":{"%s":{"balance":"0xb26e"}},"post":{"%s":{"balance":"0x0"}}}`, child, child)
				publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: bad})
				initial := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "initial")
				processOne(t, ctx, worker)
				assertJobStatus(t, ctx, db, initial.ID, "succeeded")
				enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "corrected")
			}
			network := &gethBalanceNode{blocks: map[common.Hash]gethBalanceBlock{hash: tc.fixture}}
			publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), network)
			job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "verify")
			processOne(t, ctx, worker)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
			assertJobStatus(t, ctx, db, job.ID, "queued")

			node := &protocolBalanceRPC{}
			if !tc.pruned {
				node.values = map[common.Hash]map[common.Address]hexutil.Big{hash: tc.fixture.Balances}
			}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "geth-exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			startExactCollector(t, db, pool, "1")
			waitExactInputs(t, db, 1)
			execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
			processOne(t, ctx, worker)
			if tc.pruned {
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
				return
			}
			wantRequests := int32(1)
			if tc.repair {
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='rpc_exact' AND $1::bytea=ANY(disputed_addresses)`, 1, child[:])
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements`, 0)
				executor, err := maintenance.NewReindexExecutor("1", repo, q)
				if err != nil {
					t.Fatal(err)
				}
				number := block.Block.NumberU64()
				if err := executor.Reindex(ctx, maintenance.Request{ID: 1, Operation: maintenance.OperationReindex, Stage: "native_balance", ChainID: "1", FromBlock: number, ToBlock: number, Reason: "repair reverted deletion"}); err != nil {
					t.Fatal(err)
				}
				processOne(t, ctx, worker)
				waitExactInputs(t, db, 1)
				execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
				processOne(t, ctx, worker)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements WHERE address=$1 AND balance=0`, 1, child[:])
				wantRequests++
			}
			assertJobStatus(t, ctx, db, job.ID, "succeeded")
			// Only the sender and fee recipient changed. Reuse the independent
			// exact proof on the next generation without promoting it to a member.
			replay := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "replay")
			processOne(t, ctx, worker)
			assertJobStatus(t, ctx, db, replay.ID, "succeeded")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'addresses'='2'`, 1)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND rpc_exact AND indexed_generation IS NULL`, 1, child[:])
			history := state.BalanceHistory{DB: db, ChainID: 1}
			got, err := history.HistoricalBalance(ctx, publicquery.HistoricalBalanceRequest{Address: child, BlockHash: &hash})
			if err != nil || got.Balance != "45678" || node.requests.Load() != wantRequests {
				t.Fatalf("reverted child balance=%q requests=%d err=%v", got.Balance, node.requests.Load(), err)
			}
		})
	}
}

// Anvil 1.10.1, Paris. Fund a pre-existing contract with 45,678 Wei and
// execute SELFDESTRUCT before EIP-6780. The parent and child reference values
// are independent eth_getBalance({blockHash,requireCanonical:true}) reads.
func TestNativeBalanceStateDiffReacquisition(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	raw, err := os.ReadFile("testdata/anvil-paris-deletion.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture gethBalanceBlock
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	block, err := chainbundle.DecodeBlock(fixture.Block, nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err = block.WithReceipts(fixture.Receipts)
	if err != nil {
		t.Fatal(err)
	}
	const chain = "31337"
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, chain, block.Block.NumberU64()); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, chain, []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	hash := block.Block.Hash()
	q, _ := enrich.NewPostgresJobQueue(db)
	processor, _ := enrich.NewStateDiffRPCProcessor(db, nil, enrich.StateDiffLimits{})
	diffs, err := enrich.NewWorker(q, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "diff", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	balances := balanceTestWorker(t, db, q, true)
	runClient := func(phase string, client *rpc.Client, want string) {
		t.Helper()
		pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: phase, Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeTrace: true}}}, ethrpc.PoolOptions{})
		if err != nil {
			t.Fatal(err)
		}
		collector := enrich.TraceInputCollector{DB: db, ChainID: chain, StateDiff: true, Pool: pool, Timeout: time.Second}
		job := enqueueBalanceStage(t, q, chain, block, enrich.StateDiffStage, phase)
		processOne(t, ctx, diffs)
		if found, err := collector.CollectOne(ctx); err != nil || !found {
			t.Fatalf("%s did not acquire fresh input: %v", phase, err)
		}
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='state_diff'`)
		processOne(t, ctx, diffs)
		assertJobStatus(t, ctx, db, job.ID, want)
	}
	run := func(phase string, response json.RawMessage, want string) {
		t.Helper()
		f := fixture
		f.Diff = response
		node := &gethBalanceNode{blocks: map[common.Hash]gethBalanceBlock{hash: f}}
		runClient(phase, newIntegrationRPCClient(t, "debug", node), want)
	}
	run("pruned", json.RawMessage(fmt.Sprintf(`[{"txHash":"%s","error":"historical state pruned"}]`, block.Block.Transactions()[0].Hash())), "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE error_code='trace_input_unavailable' AND NOT (evidence ? 'calls')`, 1)
	job := enqueueBalanceStage(t, q, chain, block, enrich.NativeBalanceStage, "expired")
	processOne(t, ctx, balances)
	assertJobStatus(t, ctx, db, job.ID, "failed")
	// The HTTP guard rejects the duplicate envelope before the tracer
	// decoder runs. Sync must record that rejection on the first claim.
	runClient("duplicate-envelope", malformedBalanceRPC(t, `"result":null,"result":`+string(fixture.Diff)), "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE error_code='trace_input_invalid' AND attempts=1 AND NOT (evidence ? 'calls')`, 1)
	// Last-value-wins decoding would accept the original, valid result
	// after silently discarding the contradictory first member.
	run("duplicate-hash", bytes.Replace(fixture.Diff, []byte(`"txHash":`), []byte(`"txHash":"`+testHash(1).Hex()+`","txHash":`), 1), "failed")
	run("duplicate-result", bytes.Replace(fixture.Diff, []byte(`"result":`), []byte(`"result":null,"result":`), 1), "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE error_code='trace_input_invalid' AND NOT (evidence ? 'calls')`, 1)
	run("balance-alias", bytes.Replace(fixture.Diff, []byte(`"balance":`), []byte(`"Balance":"0x0","balance":`), 1), "failed")
	run("malformed", bytes.Replace(fixture.Diff, []byte(`"0xb26e"`), []byte("null"), 1), "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	run("restored", fixture.Diff, "succeeded")
	// Independently confirm the real deletion at this exact block. It
	// remains an indexed change as well as a reusable RPC observation.
	child := common.HexToAddress("0x8800000000000000000000000000000000000088")
	cache := state.PostgresNativeBalances{DB: db, ChainID: chain}
	if err := cache.Save(ctx, state.CanonicalRef{Number: block.Block.NumberU64(), Hash: hash}, map[common.Address]string{child: "0"}); err != nil {
		t.Fatal(err)
	}
	// A real Sync publication must wake the terminal balance job.
	processOne(t, ctx, balances)
	assertJobStatus(t, ctx, db, job.ID, "succeeded")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'source'='state_diff'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations`, len(fixture.Balances))
	for address, value := range fixture.Balances {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_hash=$1 AND address=$2 AND balance::text=$3 AND indexed_generation IS NOT NULL`, 1, hash[:], address[:], value.ToInt().String())
	}
}

// Mainnet #1010, one uncle (#1008) with the same beneficiary. dRPC
// hash-pinned balances at #1009 and #1010 include both issuance credits.
func TestNativeBalanceOverlappingPoWRewards(t *testing.T) {
	raw, err := os.ReadFile("testdata/mainnet-pow-1010.json")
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
	miner, hash := pow.Block.Coinbase(), pow.Block.Hash()
	expected := sample.Balances[miner]
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%v", conflict), func(t *testing.T) {
			ctx := t.Context()
			db := newMigratedPostgres(t)
			const chain = "1"
			repo, _ := store.NewPostgresRepository(db)
			if err := repo.ConfigureIndex(ctx, chain, 1010); err != nil {
				t.Fatal(err)
			}
			if err := store.BindChainIdentity(ctx, db, chain, params.MainnetGenesisHash); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.CommitCanonicalSegment(ctx, chain, []chainbundle.Bundle{pow}); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
			q, _ := enrich.NewPostgresJobQueue(db)
			w := balanceTestWorker(t, db, q, false)
			job := enqueueBalanceStage(t, q, chain, pow, enrich.NativeBalanceStage, "overlap")
			processOne(t, ctx, w)
			if !conflict {
				// Supersede while queued on a pending request, before Sync claims it.
				assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 1)
				enqueueBalanceStage(t, q, chain, pow, enrich.NativeBalanceStage, "supersede-waiter")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
				processOne(t, ctx, w)
			}
			node := &protocolBalanceRPC{values: map[common.Hash]map[common.Address]hexutil.Big{hash: sample.Balances}}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			startExactCollector(t, db, pool, "1")
			waitExactInputs(t, db, 1)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome='ready'`, 1)
			if conflict {
				cache := state.PostgresNativeBalances{DB: db, ChainID: chain}
				if err := cache.Save(ctx, state.CanonicalRef{Number: 1010, Hash: hash}, map[common.Address]string{miner: "1"}); err != nil {
					t.Fatal(err)
				}
			}
			execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
			processOne(t, ctx, w)
			if conflict {
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE $1=ANY(disputed_addresses)`, 1, miner[:])
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
				return
			}
			assertJobStatus(t, ctx, db, job.ID, "succeeded")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE block_hash=$1 AND address=$2 AND balance::text=$3 AND rpc_exact AND indexed_generation IS NOT NULL`, 1, hash[:], miner[:], expected.ToInt().String())
		})
	}
}

func startExactCollector(t *testing.T, db *pgxpool.Pool, pool *ethrpc.Pool, chain string) func() {
	t.Helper()
	ctx := t.Context()
	collector := syncer.StateInputCollector{DB: db, ChainID: chain, Pool: pool, Timeout: time.Second, PollInterval: time.Millisecond}
	collectorCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- collector.Run(collectorCtx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return stop
}
func waitExactInputs(t *testing.T, db *pgxpool.Pool, n int) {
	t.Helper()
	ctx := t.Context()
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
}

// Measure the exact generated query against unrelated block data. A single
// block still needs an address/index sort, but it must not scan the partition.
func TestNativeBalanceTransactionPlan(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, _ := store.NewPostgresRepository(db)
	const chain = "1"
	if err := repo.ConfigureIndex(ctx, chain, 1); err != nil {
		t.Fatal(err)
	}
	blocks := make([]chainbundle.Bundle, 32)
	var parent common.Hash
	for i := range blocks {
		recipient := testAddress(uint64(i + 1))
		b, err := newIntegrationBundle(integrationBundleOptions{Number: uint64(i + 1), ParentHash: parent, Transactions: []integrationTransactionOptions{{To: &recipient}}})
		if err != nil {
			t.Fatal(err)
		}
		blocks[i], parent = b, b.Block.Hash()
	}
	if _, err := repo.CommitCanonicalSegment(ctx, chain, blocks); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `INSERT INTO transaction_state_changes
	(chain_id,block_number,block_hash,transaction_hash,transaction_index,address,field_kind,before_value,after_value)
	SELECT chain_id,block_number,block_hash,tx_hash,tx_index,substring(sha256(n::text::bytea),1,20),'balance','0','1'
	FROM transaction_inclusions CROSS JOIN LATERAL generate_series(1,CASE block_number WHEN 1 THEN 2 WHEN 2 THEN 2048 ELSE 1024 END) AS n;
	ANALYZE transaction_state_changes;
	ANALYZE transaction_state_changes_p_0_1000000;`)
	statement := testpgx.Statement("BalanceTransactionChanges")
	for i, want := range []int{2, 2048} {
		b := blocks[i].Block
		args := []any{chain, fmt.Sprint(b.NumberU64()), b.Hash().Bytes(), enrich.DefaultStateDiffLimits().MaxBlockAccounts + 1}
		rows, err := db.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+statement, args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("%d changes:\n%s", want, plan)
		if strings.Contains(plan, "Seq Scan on transaction_state_changes") {
			t.Fatal("full transaction partition scanned")
		}
	}
}

// A chain with State Diff disabled has no peer job. Its accumulated
// terminal jobs must not be scanned once per balance publication.
func TestNativeBalancePeerPlan(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, tx)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE durable_jobs (LIKE durable_jobs INCLUDING ALL) ON COMMIT DROP;
		INSERT INTO durable_jobs(chain_id,kind,stage,stage_version,idempotency_key,payload,status)
		SELECT 1,'enrichment','native_balance',2,md5(i::text),
			jsonb_build_object('block_number',i::text,'block_hash','0x'||lpad(to_hex(i),64,'0')),'succeeded'
		FROM generate_series(1,10000) i;
		ANALYZE durable_jobs`)
	if err != nil {
		t.Fatal(err)
	}
	peer := enrich.Job{ID: "lookup", ChainID: "1", BlockHash: testHash(1), Stage: enrich.StateDiffStage}
	key, err := peer.IdempotencyKey()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+testpgx.Statement("EnrichLegacySelectDependentReplayTargetID"), "1", key)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	t.Log(plan)
	if strings.Contains(plan, "Seq Scan on durable_jobs") {
		t.Fatal("peer lookup scanned terminal job history")
	}
}
