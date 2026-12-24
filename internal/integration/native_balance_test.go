//go:build integration

package integration_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"math/big"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"
)

type balanceRPC struct {
	bodies           map[common.Hash]hexutil.Bytes
	calls            int
	transportFailure bool
}

func (s *balanceRPC) GetBlockAccessListRaw(_ context.Context, hash common.Hash) (hexutil.Bytes, error) {
	s.calls++
	if s.transportFailure {
		return nil, errors.New("temporary transport failure")
	}
	return s.bodies[hash], nil
}

func TestNativeBalancePublicationCoverageReplayAndReorg(t *testing.T) {
	const restartSchema = "ETHERVIEW_TEST_BALANCE_RESTART_SCHEMA"
	if schema := os.Getenv(restartSchema); schema != "" {
		cfg, err := pgxpool.ParseConfig(os.Getenv(testDatabaseEnvironment))
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		restarted, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer restarted.Close()
		queue, err := enrich.NewPostgresJobQueue(restarted)
		if err != nil {
			t.Fatal(err)
		}
		processOne(t, t.Context(), balanceTestWorker(t, restarted, queue, false))
		return
	}
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, _ := store.NewPostgresRepository(db)
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{ExtraData: []byte("balance-genesis")})
	if err != nil {
		t.Fatal(err)
	}
	service := &balanceRPC{bodies: map[common.Hash]hexutil.Bytes{}}
	server := rpc.NewServer()
	if err := server.RegisterName("eth", service); err != nil {
		t.Fatal(err)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, _ := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "state", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	address := common.HexToAddress("0x1234")
	unknown := common.HexToAddress("0x5678")
	makeBlock := func(parent chainbundle.Bundle, extra string, change bool) chainbundle.Bundle {
		list := []any{}
		if change {
			list = append(list, []any{address.Bytes(), []any{}, []any{}, []any{[]any{uint64(0), big.NewInt(42)}, []any{uint64(1), big.NewInt(0)}}, []any{}, []any{}})
		}
		if change {
			list = append(list, []any{unknown.Bytes(), []any{}, []any{}, []any{}, []any{}, []any{}})
		}
		encoded, err := rlp.EncodeToBytes(list)
		if err != nil {
			t.Fatal(err)
		}
		hash := crypto.Keccak256Hash(encoded)
		b, err := newIntegrationBundle(integrationBundleOptions{Number: parent.Block.NumberU64() + 1, ParentHash: parent.Block.Hash(), ExtraData: []byte(extra), Amsterdam: true, BALHash: &hash})
		if err != nil {
			t.Fatal(err)
		}
		service.bodies[b.Block.Hash()] = encoded
		return b
	}
	one := makeBlock(genesis, "one", true)
	two := makeBlock(one, "two", false)
	three := makeBlock(two, "three", false)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, one, two, three}); err != nil {
		t.Fatal(err)
	}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	ref := func(b chainbundle.Bundle) state.CanonicalRef {
		return state.CanonicalRef{Number: b.Block.NumberU64(), Hash: b.Block.Hash()}
	}
	read := func(b chainbundle.Bundle, a common.Address, want string) {
		t.Helper()
		values, err := cache.Read(ctx, ref(b), []common.Address{a})
		if err != nil {
			t.Fatal(err)
		}
		value, found := values[a]
		if value != want || found != (want != "") {
			t.Fatalf("block %d balance=%q found=%t want=%q", b.Block.NumberU64(), value, found, want)
		}
	}
	queue, _ := enrich.NewPostgresJobQueue(db)
	collector := syncer.BALCollector{DB: db, ChainID: "1", Fetcher: &ethrpc.BALFetcher{Pool: pool}, Timeout: time.Second}
	processor, _ := enrich.NewPostgresNativeBalanceProcessor(db, false)
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "balance-test", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	enqueue := func(b chainbundle.Bundle, key string) enrich.Job {
		t.Helper()
		word, _ := enrich.ParseWord(b.Block.Hash().Hex())
		result, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.NativeBalanceStage, ChainID: "1", BlockHash: word, BlockNumber: b.Block.NumberU64(), Replay: enrich.ReplaySource{Kind: "balance-test", Key: key}})
		if err != nil {
			t.Fatal(err)
		}
		return result.Job
	}
	process := func() {
		t.Helper()
		if found, err := worker.ProcessOne(ctx); err != nil || !found {
			t.Fatalf("process found=%t err=%v", found, err)
		}
	}
	publish := func(b chainbundle.Bundle, key string) {
		t.Helper()
		execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
		enqueue(b, key)
		process()
		found, err := collector.CollectOne(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if found {
			execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
			process()
		}
	}
	guardedJob := enqueue(genesis, "genesis")
	if _, err := db.Exec(ctx, `UPDATE durable_jobs SET status='succeeded' WHERE id=$1`, guardedJob.ID); err == nil {
		t.Fatal("unfenced native balance publication accepted")
	}

	publish(genesis, "genesis")
	if service.calls != 0 {
		t.Fatal("pre-BAL block fetched BAL")
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_blocks WHERE stage='native_balance' AND complete`, 0)
	read(one, address, "")
	enqueue(one, "one")
	process()
	if found, err := collector.CollectOne(ctx); err != nil || !found {
		t.Fatalf("collect before restart: %v, %v", found, err)
	}
	body := service.bodies[one.Block.Hash()]
	// Inspect handoff, input and job payloads for the complete RLP body in
	// either JSON encoding. The child receives only the schema and database.
	rawHex, rawBase64 := hex.EncodeToString(body), base64.StdEncoding.EncodeToString(body)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions
     WHERE code='ready' AND observations=$1 AND octet_length(observations)=52`, 1, append(address.Bytes(), make([]byte, 32)...))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM (
      SELECT to_jsonb(j)::text AS data FROM durable_jobs j
      UNION ALL SELECT to_jsonb(b)::text FROM block_inputs b
      UNION ALL SELECT to_jsonb(a)::text FROM bal_acquisitions a
      UNION ALL SELECT to_jsonb(s)::text FROM stage_state_inputs s
      UNION ALL SELECT to_jsonb(a)::text FROM account_inputs a
    ) inputs WHERE strpos(data,$1)>0 OR strpos(data,$2)>0`, 0, rawHex, rawBase64)
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, binary, "-test.run=^TestNativeBalancePublicationCoverageReplayAndReorg$")
	child.Env = append(os.Environ(), restartSchema+"="+db.Config().ConnConfig.RuntimeParams["search_path"])
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("restart: %v %s", err, output)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
	read(one, address, "0")
	read(three, address, "")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE indexed_generation IS NOT NULL`, 1)
	publish(three, "three")
	read(three, address, "") // a missing middle block is not continuity
	publish(two, "two")
	read(three, address, "0")
	read(three, unknown, "") // read-only/absent account is not a zero baseline
	if err := cache.Save(ctx, ref(three), map[common.Address]string{unknown: "0"}); err != nil {
		t.Fatal(err)
	}
	read(three, unknown, "0")
	for _, statement := range []string{
		`UPDATE native_balance_observations SET balance=1 WHERE balance=0`,
	} {
		if _, err := db.Exec(ctx, statement); err == nil {
			t.Fatalf("mutable evidence: %s", statement)
		}
	}
	// Coverage follows every publication prerequisite, including pending Core
	// attachment and retained journal identity, not just the stage result row.
	if _, err := db.Exec(ctx, `UPDATE transactional_outbox SET published_at=NULL WHERE topic='core.block.canonical' AND message_key=$1`, two.Block.Hash().Hex()); err != nil {
		t.Fatal(err)
	}
	read(three, address, "")
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	read(three, address, "0")
	var journal json.RawMessage
	var jobID, generation int64
	if err := db.QueryRow(ctx, `DELETE FROM block_journals WHERE block_hash=$1 AND stage='native_balance@2' RETURNING payload,durable_job_id,job_generation`, two.Block.Hash().Bytes()).Scan(&journal, &jobID, &generation); err != nil {
		t.Fatal(err)
	}
	read(three, address, "")
	if _, err := db.Exec(ctx, `INSERT INTO block_journals(chain_id,block_hash,stage,sequence,payload,canonical,durable_job_id,job_generation) VALUES(1,$1,'native_balance@2',1,$2,true,$3,$4)`, two.Block.Hash().Bytes(), journal, jobID, generation); err != nil {
		t.Fatal(err)
	}
	read(three, address, "0")

	refresh := func() {
		t.Helper()
		calls := service.calls
		read(three, address, "0")
		process()
		read(three, address, "0")
		if found, err := collector.CollectOne(ctx); err != nil || !found || service.calls != calls+1 {
			t.Fatalf("refresh acquisition found=%v err=%v calls=%d", found, err, service.calls)
		}
		read(three, address, "0")
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
		process()
		read(three, address, "0")
		assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
	}
	job := enqueue(two, "replay")
	refresh()
	if _, err := processor.Process(ctx, job); !errors.Is(err, enrich.ErrAtomicPublicationRequired) {
		t.Fatalf("unleased=%v", err)
	}
	executor, err := maintenance.NewExecutor("1", &maintenanceBundleSource{bundle: two},
		&indexer.Canonicalizer{ChainID: "1", Repository: repository}, repository, queue)
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Reindex(ctx, maintenance.Request{
		ID: 1, ChainID: "1", Operation: maintenance.OperationReindex, Stage: "native_balance",
		FromBlock: 2, ToBlock: 2, Reason: "rebuild BAL balances",
	}); err != nil {
		t.Fatal(err)
	}
	refresh()
	// A complete empty block needs no trace after the BAL transport budget
	// runs out. A new request must not reuse this terminal acquisition.
	enqueue(two, "transient")
	process()
	service.transportFailure = true
	for attempt := 1; attempt <= 4; attempt++ {
		found, err := collector.CollectOne(ctx)
		if !found || (attempt < 4 && !errors.Is(err, ethrpc.ErrTransport)) || (attempt == 4 && err != nil) {
			t.Fatalf("transport attempt %d: %v, %v", attempt, found, err)
		}
		execFixture(t, ctx, db, `UPDATE bal_acquisitions SET lease_until='-infinity' WHERE code='pending'`)
	}
	service.transportFailure = false
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	process()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_number=2 AND details->>'source'='protocol_only'`, 1)
	read(three, address, "0")
	replacement := makeBlock(genesis, "replacement", false)
	// Hold a query on a genuinely missing address while its chosen tip is replaced.
	waiting := make(chan error, 1)
	go func() {
		demand := state.BalanceDemand{Store: cache, Timeout: 5 * time.Second}
		_, err := demand.Read(ctx, ref(three), []common.Address{common.HexToAddress("0xfeed")})
		waiting <- err
	}()
	for deadline := time.Now().Add(3 * time.Second); ; {
		var queued bool
		if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM balance_acquisitions WHERE block_hash=$1)`, three.Block.Hash().Bytes()).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("balance acquisition was not submitted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	enqueue(one, "detach-with-active-lease")
	process()
	if found, err := collector.CollectOne(ctx); err != nil || !found {
		t.Fatal("collect before reorg", err)
	}
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	stale, found, err := queue.Claim(ctx, "reorg", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
	if err != nil || !found {
		t.Fatal("claim before reorg", err)
	}
	read(three, address, "0")
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{one, two, three}, []chainbundle.Bundle{replacement}, "balance replacement")
	if result, err := processor.ProcessLease(ctx, stale, queue); err != nil || result.Details["outcome"] != "stale_canonical_skipped" {
		t.Fatalf("stale publication=%v,err=%v", result, err)
	}

	if err := <-waiting; !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("query returned stale branch: %v", err)
	}
	read(three, address, "")
	read(replacement, address, "")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_publications`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE indexed_generation IS NOT NULL`, 1)
	publish(replacement, "replacement")
	read(replacement, address, "")
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{one, two, three}, "balance reattach")
	read(one, address, "")
	dispatcher, err := enrich.NewOutboxDispatcher(db, queue, enrich.OutboxDispatcherOptions{Stages: []enrich.StageID{enrich.NativeBalanceStage}})
	if err != nil {
		t.Fatal(err)
	}
	for range 12 {
		dispatch, err := dispatcher.DispatchOne(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if dispatch.State == enrich.OutboxIdle {
			break
		}
		if dispatch.State != enrich.OutboxPublished {
			t.Fatalf("reattach dispatch: %+v", dispatch)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM transactional_outbox WHERE topic='core.block.canonical' AND generation>1 AND published_at IS NOT NULL`, 3)
	read(one, address, "")
	for range 6 {
		process()
		if _, err := collector.CollectOne(ctx); err != nil {
			t.Fatal(err)
		}
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation>1`, 3)
	read(three, address, "0")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM pg_class WHERE relname IN ('native_balance_blocks','native_balance_changes') AND relnamespace=current_schema()::regnamespace`, 0)

}

type exactBalanceRPC struct {
	hash  common.Hash
	calls atomic.Int64
	codes atomic.Int64
}

func (s *exactBalanceRPC) GetBalance(_ context.Context, _ common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	if ref.BlockHash == nil || *ref.BlockHash != s.hash || !ref.RequireCanonical {
		return 0, errors.New("unexpected block selector")
	}
	s.calls.Add(1)
	return 42, nil
}

func (s *exactBalanceRPC) GetCode(_ context.Context, address common.Address, ref rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	if ref.BlockHash == nil || *ref.BlockHash != s.hash || !ref.RequireCanonical {
		return nil, errors.New("wrong code selector")
	}
	s.codes.Add(1)
	if address == common.HexToAddress("0xb16") {
		return make(hexutil.Bytes, (1<<20)+1), nil
	}
	return hexutil.Bytes{}, nil
}

func TestAccountInputAdmissionWithRetainedEvidence(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	block, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	hash := block.Block.Hash().Bytes()
	execFixture(t, ctx, db, `INSERT INTO account_inputs(chain_id,block_number,block_hash,operation,address,argument,evidence,expires_at)
		SELECT 1,0,$1,'code@1',decode(lpad(to_hex(i),40,'0'),'hex'),''::bytea,'{}'::jsonb,now()+interval '1 hour' FROM generate_series(1,8193) i`, hash)
	q := dbgen.New(db)
	var chain, height pgtype.Numeric
	_ = chain.Scan("1")
	_ = height.Scan("0")
	if err := q.AccountInputExpire(ctx, chain); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM account_inputs`, 8192)
	key := dbgen.AccountInputSubmitParams{ChainID: chain, BlockNumber: height, BlockHash: hash, Operation: "code@1", Address: common.Address{}.Bytes(), Argument: []byte{}}
	if n, err := q.AccountInputSubmit(ctx, key); err != nil || n != 1 {
		t.Fatalf("admit missing account with a full evidence cache: rows=%d err=%v", n, err)
	}
	execFixture(t, ctx, db, `INSERT INTO account_inputs(chain_id,block_number,block_hash,operation,address,argument,expires_at)
		SELECT 1,0,$1,'summary@1',decode(lpad(to_hex(i),40,'0'),'hex'),''::bytea,now()+interval '2 minutes' FROM generate_series(1,8191) i`, hash)
	if n, err := q.AccountInputSubmit(ctx, key); err != nil || n != 1 {
		t.Fatalf("coalesce existing request at capacity: rows=%d err=%v", n, err)
	}
	demand := state.BalanceDemand{Store: state.PostgresNativeBalances{DB: db, ChainID: "1"}, Timeout: time.Minute}
	reader := state.Reader{Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"}, BalanceDemand: &demand}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// An unadmitted request returns immediately even with a long remaining budget.
	result := make(chan error, 1)
	go func() {
		_, _, _, err := reader.AccountKind(requestCtx, common.HexToAddress("0xf00d").Hex())
		result <- err
	}()
	select {
	case err := <-result:
		var unavailable state.CapabilityError
		if !errors.As(err, &unavailable) || unavailable.Code != "endpoint_unavailable" {
			t.Fatalf("full acquisition queue error=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waited for an account input that was never admitted")
	}
}

func TestSyncBalanceDemandReplay(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{ExtraData: []byte("acquisition")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis}); err != nil {
		t.Fatal(err)
	}
	ref := state.CanonicalRef{Hash: genesis.Block.Hash()}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	demand := state.BalanceDemand{Store: cache, Timeout: 300 * time.Millisecond}
	account := common.HexToAddress("0x1234")
	addresses := []common.Address{account, account}
	// Both waiters time out independently, leaving one durable request.
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := demand.Read(ctx, ref, addresses); errs <- err }()
	}
	for range 2 {
		var unavailable state.CapabilityError
		if err := <-errs; !errors.As(err, &unavailable) || unavailable.Code != "endpoint_unavailable" {
			t.Fatalf("timed out balance demand: %v", err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 1)
	node := &exactBalanceRPC{hash: ref.Hash}
	server := rpc.NewServer()
	if err := server.RegisterName("eth", node); err != nil {
		t.Fatal(err)
	}
	client := rpc.DialInProc(server)
	defer client.Close()
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "state", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	collector := state.BalanceCollector{Store: cache, Pool: pool, Timeout: time.Second}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- collector.Run(workerCtx) }()
	demand.Timeout = 5 * time.Second
	values, err := demand.Read(ctx, ref, addresses)
	api := &state.Reader{Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"}, BalanceDemand: &demand}
	kind, _, hash, kindErr := api.AccountKind(ctx, account.Hex())
	if kindErr != nil || kind != "eoa" || common.HexToHash(hash) != ref.Hash {
		stop()
		t.Fatalf("account kind=%s hash=%s err=%v", kind, hash, kindErr)
	}
	stop()
	if workerErr := <-done; workerErr != nil {
		t.Fatal(workerErr)
	}
	if err != nil || !slices.Equal(values, []string{"42", "42"}) {
		t.Fatalf("values=%v err=%v", values, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations
		WHERE chain_id=1 AND block_hash=$1 AND address=$2 AND acquisition_endpoint='state'`, 1, ref.Hash[:], account[:])
	values, err = demand.Read(ctx, ref, addresses)
	if err != nil || !slices.Equal(values, []string{"42", "42"}) || node.calls.Load() != 1 {
		t.Fatalf("replay=%v calls=%d err=%v", values, node.calls.Load(), err)
	}
	if _, _, _, err = api.AccountKind(ctx, account.Hex()); err != nil || node.codes.Load() != 1 {
		t.Fatalf("offline account read err=%v calls=%d", err, node.codes.Load())
	}

	var chain, height pgtype.Numeric
	if err := chain.Scan("1"); err != nil {
		t.Fatal(err)
	}
	if err := height.Scan("0"); err != nil {
		t.Fatal(err)
	}
	open := func() *chaininput.Session {
		session, err := chaininput.Open(ctx, db, chain, height, ref.Hash, "integration@1")
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	selector := rpc.BlockNumberOrHashWithHash(ref.Hash, true)
	var code hexutil.Bytes
	for range 2 {
		if err := open().CallContext(ctx, &code, "eth_getCode", account, selector); !errors.Is(err, chaininput.ErrPending) {
			t.Fatalf("first probe = %v", err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 1)
	q := dbgen.New(db)
	abandoned, err := q.StageInputClaim(ctx, 10, chain)
	if err != nil {
		t.Fatal(err)
	}
	collectorCtx, finish := context.WithCancel(ctx)
	unavailable := rpc.NewServer()
	if err := unavailable.RegisterName("eth", &exactBalanceRPC{}); err != nil {
		t.Fatal(err)
	}
	badClient := rpc.DialInProc(unavailable)
	t.Cleanup(badClient.Close)
	stagePool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		{Name: "outage", Client: badClient, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}},
		{Name: "state", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}},
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stage := &syncer.StateInputCollector{DB: db, ChainID: "1", Pool: stagePool, Timeout: time.Second, PollInterval: 10 * time.Millisecond}
	go func() { done <- stage.Run(collectorCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := open().CallContext(ctx, &code, "eth_getCode", account, selector)
		if !errors.Is(err, chaininput.ErrPending) || time.Now().After(deadline) {
			finish()
			if workerErr := <-done; workerErr != nil {
				t.Fatal(workerErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := open().CallContext(ctx, &code, "eth_getCode", account, selector); err != nil || node.codes.Load() != 2 {
		t.Fatalf("stage replay = %v calls=%d", err, node.codes.Load())
	}
	changed, err := q.StageInputFinish(ctx, dbgen.StageInputFinishParams{ID: abandoned.ID, LeaseGeneration: abandoned.LeaseGeneration, Endpoint: "state", Outcome: "failed"})
	if err != nil || changed != 0 {
		t.Fatalf("expired lease publication rows=%d error=%v", changed, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE attempts=3 AND outcome='ready'`, 1)
	// A value beyond the acquisition wire budget cannot become a successful
	// empty code observation. The rest of this group stays on its pinned endpoint.
	oversize := common.HexToAddress("0xb16")
	if err := open().CallContext(ctx, &code, "eth_getCode", oversize, selector); !errors.Is(err, chaininput.ErrPending) {
		t.Fatal(err)
	}
	largeCtx, stopLarge := context.WithTimeout(ctx, 4*time.Second)
	go func() { done <- stage.Run(largeCtx) }()
	for largeCtx.Err() == nil {
		err = open().CallContext(ctx, &code, "eth_getCode", oversize, selector)
		if !errors.Is(err, chaininput.ErrPending) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopLarge()
	if workerErr := <-done; workerErr != nil {
		t.Fatal(workerErr)
	}
	if !errors.Is(err, chaininput.ErrUnavailable) {
		t.Fatalf("oversize input = %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 0)
}

// Model the authenticated Sync handoff independently of the BAL codec. The
// worker and database use production leases and the real publication protocol.
func TestNativeBalanceFencedRefresh(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	address, other := testAddress(70), testAddress(71)
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Amsterdam: true, Transactions: []integrationTransactionOptions{{To: &address}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	queue, _ := enrich.NewPostgresJobQueue(db)
	metrics := observability.NewRegistry("test", "enrich")
	queue.BalanceCommitted = metrics.ObserveNativeBalanceCommit
	worker := balanceTestWorker(t, db, queue, false)
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
	read := func(want string) {
		t.Helper()
		got, err := cache.Read(ctx, ref, []common.Address{address, other})
		if err != nil || got[address] != want || got[other] != "31" {
			t.Fatalf("read %v, err %v want %q and 31", got, err, want)
		}
	}
	if err := cache.Save(ctx, ref, map[common.Address]string{other: "31"}); err != nil {
		t.Fatal(err)
	}
	member := func(a common.Address, b byte) []byte { return append(a.Bytes(), common.LeftPadBytes([]byte{b}, 32)...) }
	prepare := func(code string, body []byte) {
		t.Helper()
		processOne(t, ctx, worker)
		execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code=$1,observations=$2`, code, body)
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	}
	run := func(key, code string, body []byte) enrich.Job {
		t.Helper()
		job := enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, key)
		prepare(code, body)
		processOne(t, ctx, worker)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
		return job
	}
	initial := run("initial", "ready", member(address, 43))
	read("43")
	for _, code := range []string{"unavailable", "invalid"} {
		run(code, code, nil)
		assertJobStatus(t, ctx, db, initial.ID, "failed")
		assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=1`, 1)
		read("43")
	}
	// A successful verification can use the original journal even though
	// multiple later attempts failed. Disabled acquisition permits retained data.
	diff := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x2a"}},"post":{"%s":{"balance":"0x2b"}}}`, address, address))
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: diff})
	run("verify", "unavailable", nil)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_stage_publications WHERE details->>'outcome'='verified_existing' AND details->>'retained_generation'='1'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=1`, 1)
	read("43")
	// The verification exception in the deferred terminal constraint is
	// conditional on the retained proof still being present at commit.
	verifyTx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verifyTx.Rollback(context.Background()) }()
	if _, err = verifyTx.Exec(ctx, `SET LOCAL etherview.enrichment_publication_protocol = '2';
        DELETE FROM block_journals WHERE stage='native_balance@2';
        UPDATE durable_jobs SET updated_at=now() WHERE stage='native_balance'`); err != nil {
		t.Fatal(err)
	}
	if err = verifyTx.Commit(ctx); err == nil || !strings.Contains(err.Error(), "verified balance lacks retained BAL proof") {
		t.Fatalf("missing retained proof: %v", err)
	}
	read("43")
	run("invalid-with-complete-diff", "invalid", nil)
	assertJobStatus(t, ctx, db, initial.ID, "failed")
	read("43")
	// Refresh must not hide a difference when cardinality happens to match.
	bad := run("mismatch", "ready", member(other, 31))
	assertJobStatus(t, ctx, db, bad.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='membership'`, 1)
	read("")
	executor, err := maintenance.NewReindexExecutor("1", repo, queue)
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Reindex(ctx, maintenance.Request{ID: 7, ChainID: "1", Operation: maintenance.OperationReindex, Stage: "native_balance", FromBlock: 1, ToBlock: 1, OnlyMissing: true, Reason: "fill gaps"}); err != nil {
		t.Fatal(err)
	}
	assertJobStatus(t, ctx, db, bad.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE repair_generation IS NULL`, 1)
	run("automatic", "ready", member(address, 43))
	read("")
	var repairID int64 = 7
	repair := func(body []byte) {
		t.Helper()
		repairID++
		if err := executor.Reindex(ctx, maintenance.Request{ID: repairID, ChainID: "1", Operation: maintenance.OperationReindex,
			Stage: "native_balance", FromBlock: 1, ToBlock: 1, Reason: "reconcile conflicting proof"}); err != nil {
			t.Fatal(err)
		}
		prepare("ready", body)
		processOne(t, ctx, worker)
	}
	// Repeating the omission cannot prove the old member unchanged.
	repair(member(other, 31))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='balance_repair_incomplete'`, 1, bad.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_coverage WHERE stage='native_balance' AND covered @> 1::numeric`, 0)
	read("")
	repair(member(address, 43))
	read("43")
	if err := cache.Save(ctx, ref, map[common.Address]string{address: "43"}); err != nil {
		t.Fatal(err)
	}
	run("exact-conflict", "ready", member(address, 42))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='rpc_exact' AND disputed_addresses=ARRAY[$1::bytea]`, 1, address.Bytes())
	read("")
	repair(member(address, 43))
	read("43")
	// An expired collector and a previous generation cannot mutate a fresh claim.
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "fences")
	processOne(t, ctx, worker)
	q := dbgen.New(db)
	var chain pgtype.Numeric
	if err := chain.Scan("1"); err != nil {
		t.Fatal(err)
	}
	first, err := q.BALDemandClaim(ctx, 60000, chain, false)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE bal_acquisitions SET lease_until=now()-interval '1 second'`)
	second, err := q.BALDemandClaim(ctx, 60000, chain, false)
	if err != nil {
		t.Fatal(err)
	}
	finish := dbgen.BALDemandFinishParams{ChainID: chain, BlockHash: first.BlockHash, BlockNumber: first.BlockNumber, ClaimToken: first.ClaimToken, Attempts: first.Attempts, Generation: first.Generation, Code: "ready", Observations: member(address, 42)}
	if n, err := q.BALDemandFinish(ctx, finish); err != nil || n != 0 {
		t.Fatalf("old attempt affected %d rows: %v", n, err)
	}
	finish.ClaimToken = second.ClaimToken
	finish.Attempts = second.Attempts
	finish.Generation--
	if n, err := q.BALDemandFinish(ctx, finish); err != nil || n != 0 {
		t.Fatalf("old generation affected %d rows: %v", n, err)
	}
	finish.Generation++
	if n, err := q.BALDemandFinish(ctx, finish); err != nil || n != 1 {
		t.Fatalf("current attempt affected %d rows: %v", n, err)
	}
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	lease, ok, err := queue.Claim(ctx, "late", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	processor, _ := enrich.NewPostgresNativeBalanceProcessor(db, false)
	lease.Token = "wrong"
	if _, err := processor.ProcessLease(ctx, lease, queue); !errors.Is(err, enrich.ErrLeaseLost) {
		t.Fatalf("wrong token: %v", err)
	}
	read("43")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions WHERE code='ready'`, 1)
	snapshot := metrics.Gather()
	for _, want := range []string{
		`etherview_native_balance_publications_total{source="bal"} 3`,
		`etherview_native_balance_refresh_total{result="verified_existing"} 1`,
		`etherview_native_balance_refresh_total{result="integrity_conflict"} 2`,
		`etherview_native_balance_integrity_conflicts_total 2`,
	} {
		if !strings.Contains(snapshot, want+"\n") {
			t.Fatalf("missing metric %s:\n%s", want, snapshot)
		}
	}
	// Stop the statement between observation writes and the final CAS. The
	// first worker loses its lease. Neither its new membership nor its input
	// cleanup may become visible. A replacement consumes the retained projection.
	execFixture(t, ctx, db, `UPDATE bal_acquisitions SET observations=$1`, member(address, 43))
	execFixture(t, ctx, db, `UPDATE durable_jobs SET lease_expires_at=now()-interval '1 second' WHERE stage='native_balance'`)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	claim := func() enrich.Lease {
		t.Helper()
		l, found, err := queue.Claim(ctx, "balance-restart", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
		if err != nil || !found {
			t.Fatalf("reclaim=%v err=%v", found, err)
		}
		return l
	}
	old := claim()
	const barrier = 715237
	lock, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err = lock.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, barrier); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `CREATE FUNCTION pause_balance_write() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_advisory_xact_lock(715237); RETURN NEW; END $$`)
	execFixture(t, ctx, db, `CREATE TRIGGER pause_balance_write AFTER UPDATE ON native_balance_observations
 FOR EACH ROW WHEN (NEW.indexed_generation IS DISTINCT FROM OLD.indexed_generation)
 EXECUTE FUNCTION pause_balance_write()`)
	done := make(chan error, 1)
	go func() {
		_, err := processor.ProcessLease(ctx, old, queue)
		done <- err
	}()
	waitForAdvisoryWaiter(t, ctx, db, barrier)
	read("43")
	execFixture(t, ctx, db, `UPDATE durable_jobs SET lease_expires_at=now()-interval '1 second' WHERE stage='native_balance'`)
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, enrich.ErrLeaseLost) {
		t.Fatalf("expired publication: %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions WHERE code='ready'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE indexed_generation=$1`, 0, old.Job.Generation)
	read("43")
	replacement := claim()
	// Race the independent save and upstream replay with BAL replacement. The
	// block remains covered, whichever operation takes its lock first.
	var group errgroup.Group
	group.Go(func() error {
		_, err := processor.ProcessLease(ctx, replacement, queue)
		return err
	})
	group.Go(func() error { return cache.Save(ctx, ref, map[common.Address]string{address: "43"}) })
	group.Go(func() error {
		_, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StateDiffStage, ChainID: "1", BlockHash: ref.Hash, BlockNumber: 1, Replay: enrich.ReplaySource{Kind: "balance-test", Key: "simultaneous-withdrawal"}})
		return err
	})
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations o JOIN effective_native_balances p USING(chain_id,block_number,block_hash) WHERE o.rpc_exact AND o.indexed_generation=p.job_generation AND p.job_generation=$1`, 1, replacement.Job.Generation)
	read("43")
	// Exhaustion records a failed attempt without discarding the last
	// complete generation, even when the input had already been acquired.
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "exhaust")
	prepare("ready", member(address, 43))
	expired := claim()
	execFixture(t, ctx, db, `UPDATE durable_jobs SET max_attempts=attempts,lease_expires_at=now()-interval '1 second' WHERE id=$1`, expired.Job.ID)
	if _, ok, err := queue.Claim(ctx, "balance-reap", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute); err != nil || ok {
		t.Fatalf("reaped lease claim=%v err=%v", ok, err)
	}
	assertJobStatus(t, ctx, db, expired.Job.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=$1`, 1, replacement.Job.Generation)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM bal_acquisitions`, 0)
	read("43")

	// A failed explicit repair can dispute another independent RPC value.
	// Neither baseline is safe until one authorized candidate covers both.
	run("repeated-conflict", "ready", member(address, 42))
	repair(member(other, 32))
	assertJobStatus(t, ctx, db, initial.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts
		WHERE previous_generation=$1 AND disputed_addresses=ARRAY[$2::bytea,$3::bytea]`,
		1, replacement.Job.Generation, address.Bytes(), other.Bytes())
	if got, err := cache.Read(ctx, ref, []common.Address{address, other}); err != nil || len(got) != 0 {
		t.Fatalf("disputed exact balances after failed repair: %v, %v", got, err)
	}
	repair(append(member(address, 43), member(other, 32)...))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE cardinality(disputed_addresses)=2`, 1)
	repair(member(address, 43))
	assertJobStatus(t, ctx, db, initial.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	repair(append(member(address, 43), member(other, 31)...))
	assertJobStatus(t, ctx, db, initial.ID, "succeeded")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
	read("43")
}

func TestNativeBalanceRecoveryAfterMissingDiff(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, _ := store.NewPostgresRepository(db)
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	address := testAddress(75)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &address}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	queue, _ := enrich.NewPostgresJobQueue(db)
	job := enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "missing")
	worker := balanceTestWorker(t, db, queue, true)
	processOne(t, ctx, worker)
	assertJobStatus(t, ctx, db, job.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	diff := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x2a"}},"post":{"%s":{"balance":"0x2b"}}}`, address, address))
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: diff})
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=2 AND details->>'source'='state_diff'`, 1)

	// Superseding the active generation must discard every candidate write,
	// while retaining the serving generation for ordinary replay.
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "refresh")
	lease, ok, err := queue.Claim(ctx, "balance-superseded", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "supersede")
	processor, _ := enrich.NewPostgresNativeBalanceProcessor(db, true)
	if _, err := processor.ProcessLease(ctx, lease, queue); err != nil {
		t.Fatal(err)
	}
	assertJobStatus(t, ctx, db, job.ID, "queued")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_stage_publications WHERE job_id=$1 AND job_generation=3 AND state='superseded'`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE indexed_generation=2`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=2`, 1)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE job_generation=4`, 1)

	// A maintenance request can retain a snapshot from before a competing
	// repair. Both replays must withdraw the generation actually serving.
	captured, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.StateDiffStage, ChainID: "1", BlockNumber: 1, BlockHash: block.Block.Hash(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for generation := 2; generation <= 3; generation++ {
		if err := queue.Requeue(ctx, captured.Job); err != nil {
			t.Fatal(err)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_publications`, 0)
		assertJobStatus(t, ctx, db, job.ID, "queued")
		publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: diff})
		processOne(t, ctx, worker)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances
			WHERE (details->>'state_diff_generation')::bigint=$1`, 1, generation)
	}

	// State Diff recovers between the balance worker's missing-input read
	// and its terminal failure. Neither side may lose the recovery wake.
	if err := queue.Requeue(ctx, captured.Job); err != nil {
		t.Fatal(err)
	}
	diffLease, ok, err := queue.Claim(ctx, "diff-unavailable", []enrich.StageID{enrich.StateDiffStage}, time.Minute)
	if err != nil || !ok {
		t.Fatal("claim State Diff", err)
	}
	if err := queue.Finish(ctx, diffLease, enrich.StageResult{State: enrich.ResultUnavailable, Error: "fixture unavailable"}); err != nil {
		t.Fatal(err)
	}
	balanceLease, ok, err := queue.Claim(ctx, "balance-racing-recovery", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
	if err != nil || !ok {
		t.Fatal("claim balance", err)
	}
	_, missing := processor.ProcessLease(ctx, balanceLease, queue)
	if missing == nil || missing.Error() != "native_balance_state_diff_unavailable" {
		t.Fatalf("missing dependency: %v", missing)
	}
	if err := queue.Requeue(ctx, captured.Job); err != nil {
		t.Fatal(err)
	}
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: diff})
	if err := queue.Finish(ctx, balanceLease, enrich.StageResult{State: enrich.ResultUnavailable, Error: missing.Error()}); err != nil {
		t.Fatal(err)
	}
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'state_diff_generation'='5'`, 1)
}
