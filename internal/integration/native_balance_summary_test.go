//go:build integration

package integration_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func (s *exactBalanceRPC) GetTransactionCount(_ context.Context, _ common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	if ref.BlockHash == nil || *ref.BlockHash != s.hash || !ref.RequireCanonical {
		return 0, errors.New("wrong nonce selector")
	}
	return 7, nil
}

func balanceWaiterBlock(t *testing.T) (*pgxpool.Pool, *store.PostgresRepository, chainbundle.Bundle) {
	t.Helper()
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	address := testAddress(70)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Amsterdam: true, Transactions: []integrationTransactionOptions{{To: &address}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	return db, repo, block
}

// A summary acquired before a disagreement must stop serving its balance
// even when neither the tip nor the cache entry has changed.
func TestNativeBalanceSummaryAndCoreRepairRespectQuarantine(t *testing.T) {
	db, repo, block := balanceWaiterBlock(t)
	ctx := t.Context()
	address, other, indexed := testAddress(70), testAddress(71), testAddress(72)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	api := &state.Reader{
		Reader: reader, DelegationHistory: reader, Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"},
		BalanceDemand: &state.BalanceDemand{Store: cache, Timeout: 5 * time.Second},
	}
	check := func(a common.Address) {
		t.Helper()
		summary, err := api.Address(ctx, a.Hex())
		if err != nil || summary.Balance != "42" || summary.Nonce != "7" || summary.AtBlock != block.Block.Hash().Hex() {
			t.Fatalf("address %s: %+v, %v", a, summary, err)
		}
	}
	node := &exactBalanceRPC{hash: block.Block.Hash()}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "state", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	collector := state.BalanceCollector{Store: cache, Pool: pool, Timeout: time.Second}
	stop := runSummaryCollector(t, &collector)
	check(address)
	check(other)
	stop()
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	worker := balanceTestWorker(t, db, queue, false)
	publish := func(value byte) {
		t.Helper()
		processOne(t, ctx, worker)
		projection := append(address.Bytes(), common.LeftPadBytes([]byte{value}, 32)...)
		projection = append(projection, indexed.Bytes()...)
		projection = append(projection, common.LeftPadBytes([]byte{42}, 32)...)
		execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready', observations=$1 WHERE block_number=1`, projection)
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
		processOne(t, ctx, worker)
	}
	job := enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "initial")
	publish(41)
	quarantined := func() {
		t.Helper()
		assertJobStatus(t, ctx, db, job.ID, "failed")
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE repair_generation IS NULL AND disputed_addresses=ARRAY[$1::bytea]`, 1, address.Bytes())
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE rpc_exact AND acquisition_endpoint='state'`, 2)
		var unavailable state.CapabilityError
		if summary, err := api.Address(ctx, address.Hex()); !errors.As(err, &unavailable) || unavailable.Code != "balance_integrity_conflict" || summary.Balance != "" {
			t.Errorf("disputed summary=%+v err=%v", summary, err)
		}
		check(other)
		batch, err := api.CurrentBalances(ctx, []common.Address{address, other})
		if !errors.Is(err, publicquery.ErrUnavailable) || len(batch.Items) != 2 ||
			batch.Items[0].Status != "balance_integrity_conflict" || batch.Items[1].Status != "available" ||
			batch.Items[0].Balance != nil || batch.Items[1].Balance != nil {
			t.Errorf("disputed batch=%+v err=%v", batch, err)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 0)
	}
	quarantined()
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now() WHERE published_at IS NULL`)
	executor, err := maintenance.NewReindexExecutor("1", repo, queue)
	if err != nil {
		t.Fatal(err)
	}
	request := maintenance.Request{ID: 7, ChainID: "1", Operation: maintenance.OperationReindex, Stage: "native_balance", FromBlock: 1, ToBlock: 1, OnlyMissing: true, Reason: "restore missing coverage"}
	if err := executor.Reindex(ctx, request); err != nil {
		t.Fatal(err)
	}
	quarantined()
	request.ID, request.OnlyMissing = 8, false
	if err := executor.Reindex(ctx, request); err != nil {
		t.Fatal(err)
	}
	publish(42)
	assertJobStatus(t, ctx, db, job.ID, "succeeded")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
	check(address)

	// A cached summary can also outlive its index-only proof. Withdraw it,
	// then demand a fresh exact value at the same hash.
	stop = runSummaryCollector(t, &collector)
	check(indexed)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND NOT rpc_exact`, 1, indexed.Bytes())
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	check(indexed)
	stop()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND rpc_exact AND acquisition_endpoint='state'`, 1, indexed.Bytes())
}

type blockedBalanceRPC struct {
	*exactBalanceRPC
	started chan common.Address
	release chan struct{}
}

func (s *blockedBalanceRPC) GetBalance(ctx context.Context, address common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	value, err := s.exactBalanceRPC.GetBalance(ctx, address, ref)
	if err != nil {
		return 0, err
	}
	select {
	case s.started <- address:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case <-s.release:
		if address == testAddress(70) {
			return 7, nil
		}
		return value, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

type balanceReply struct {
	values []string
	err    error
}

// Hold Sync's first exact read until the competing transaction has committed.
func blockedBalanceRead(t *testing.T, cache state.PostgresNativeBalances, ref state.CanonicalRef, addresses []common.Address) (*blockedBalanceRPC, <-chan balanceReply) {
	t.Helper()
	node := &blockedBalanceRPC{exactBalanceRPC: &exactBalanceRPC{hash: ref.Hash}, started: make(chan common.Address, len(addresses)), release: make(chan struct{})}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "state", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	runSummaryCollector(t, &state.BalanceCollector{Store: cache, Pool: pool, Timeout: 5 * time.Second})
	demand := state.BalanceDemand{Store: cache, Timeout: 5 * time.Second}
	reply := make(chan balanceReply, 1)
	go func() {
		values, err := demand.Read(t.Context(), ref, addresses)
		reply <- balanceReply{values, err}
	}()
	select {
	case address := <-node.started:
		if address != testAddress(71) {
			t.Fatalf("wrong first miss %s", address)
		}
	case result := <-reply:
		t.Fatalf("returned before acquisition: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("exact read never started")
	}
	return node, reply
}

func TestNativeBalanceWaiterConflict(t *testing.T) {
	db, _, block := balanceWaiterBlock(t)
	ctx := t.Context()
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
	address := testAddress(71)
	node, reply := blockedBalanceRead(t, cache, ref, []common.Address{address})
	if err := cache.Save(ctx, ref, map[common.Address]string{address: "7"}); err != nil {
		t.Fatal(err)
	}
	// Give the original waiter multiple polls with a complete competing hit.
	select {
	case result := <-reply:
		t.Fatalf("returned competing fill while Sync still claimed the demand: %+v", result)
	case <-time.After(350 * time.Millisecond):
	}
	close(node.release)
	got := <-reply
	var unavailable state.CapabilityError
	if len(got.values) != 0 || !errors.As(got.err, &unavailable) || unavailable.Code != "balance_integrity_conflict" {
		t.Fatalf("original waiter: %+v", got)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE disputed_addresses=ARRAY[$1::bytea]`, 1, address.Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 0)
}

func TestNativeBalanceWaiterNewMiss(t *testing.T) {
	db, repo, block := balanceWaiterBlock(t)
	ctx := t.Context()
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	indexed, missing := testAddress(70), testAddress(71)
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	worker := balanceTestWorker(t, db, queue, false)
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "initial")
	processOne(t, ctx, worker)
	projection := append(indexed.Bytes(), common.LeftPadBytes([]byte{7}, 32)...)
	execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready',observations=$1 WHERE block_number=1`, projection)
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
	processOne(t, ctx, worker)
	node, reply := blockedBalanceRead(t, cache, state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}, []common.Address{indexed, missing, indexed, missing})
	assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions WHERE addresses=$1`, 1, missing.Bytes())
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	close(node.release)
	got := <-reply
	if got.err != nil || !slices.Equal(got.values, []string{"7", "42", "7", "42"}) || node.calls.Load() != 2 {
		t.Fatalf("batch after same-hash withdrawal: %+v calls=%d", got, node.calls.Load())
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE rpc_exact AND acquisition_endpoint='state'`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 0)
}

// Seed the competing observation after Sync checked for a local hit but
// before the fresh response returns. The real database decides publication.
type lateBalanceRPC struct {
	*exactBalanceRPC
	store state.PostgresNativeBalances
}

func (s *lateBalanceRPC) GetBalance(ctx context.Context, address common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	if address == testAddress(72) {
		// This address is only filled when the batch commits, preventing
		// an early hit on just the two competing cache writes.
		return s.exactBalanceRPC.GetBalance(ctx, address, ref)
	}
	if err := s.store.Save(ctx, state.CanonicalRef{Hash: s.hash}, map[common.Address]string{address: "7"}); err != nil {
		return 0, err
	}
	return s.exactBalanceRPC.GetBalance(ctx, address, ref)
}

func TestNativeBalanceSyncConflictCount(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis}); err != nil {
		t.Fatal(err)
	}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	node := &lateBalanceRPC{exactBalanceRPC: &exactBalanceRPC{hash: genesis.Block.Hash()}, store: cache}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "state", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := testAddress(70), testAddress(71)
	metrics := observability.NewRegistry("integration", "sync")
	stop := runSummaryCollector(t, &state.BalanceCollector{
		Store: cache, Pool: pool, Timeout: time.Second, BalanceConflict: metrics.RecordNativeBalanceConflict,
	})
	demand := &state.BalanceDemand{Store: cache, Timeout: 5 * time.Second}
	var unavailable state.CapabilityError
	if _, err := demand.Read(ctx, state.CanonicalRef{Hash: node.hash}, []common.Address{a, b, testAddress(72)}); !errors.As(err, &unavailable) || unavailable.Code != "balance_integrity_conflict" {
		t.Fatalf("original waiter: %v", err)
	}
	const conflicts = "etherview_native_balance_integrity_conflicts_total"
	waitForMetrics(t, metrics, func(observed string) bool { return scalarMetricValue(observed, conflicts) == 1 })
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE cardinality(disputed_addresses)=2`, 1)

	// An independent summary acquisition repeats one of the two disputes.
	// Retire the completed claim and keep the original quarantine.
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	api := &state.Reader{
		Reader: reader, DelegationHistory: reader, Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"},
		BalanceDemand: &state.BalanceDemand{Store: cache, Timeout: 5 * time.Second},
	}
	if summary, err := api.Address(ctx, a.Hex()); !errors.As(err, &unavailable) || unavailable.Code != "balance_integrity_conflict" || summary.Balance != "" {
		t.Fatalf("repeated dispute summary=%+v err=%v", summary, err)
	}
	stop()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM account_inputs WHERE evidence IS NOT NULL AND attempts=1`, 1)
	if got := scalarMetric(t, metrics.Gather(), conflicts); got != 1 || node.calls.Load() != 4 {
		t.Fatalf("conflicts=%v calls=%d, want one commit for the batch and no duplicate", got, node.calls.Load())
	}
}

func runSummaryCollector(t *testing.T, collector *state.BalanceCollector) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := collector.Run(ctx); err != nil {
			t.Errorf("balance collector stopped: %v", err)
		}
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}
