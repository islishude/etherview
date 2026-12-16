//go:build integration

package integration_test

import (
	"context"
	"errors"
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
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
)

func (s *exactBalanceRPC) GetTransactionCount(_ context.Context, _ common.Address, ref rpc.BlockNumberOrHash) (hexutil.Uint64, error) {
	if ref.BlockHash == nil || *ref.BlockHash != s.hash || !ref.RequireCanonical {
		return 0, errors.New("wrong nonce selector")
	}
	return 7, nil
}

// A summary acquired before a disagreement must stop serving its balance
// even when neither the tip nor the cache entry has changed.
func TestNativeBalanceSummaryAndCoreRepairRespectQuarantine(t *testing.T) {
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
	address, other, indexed := testAddress(70), testAddress(71), testAddress(72)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Amsterdam: true, Transactions: []integrationTransactionOptions{{To: &address}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	api := &state.Reader{
		Base: reader, DelegationHistory: reader, Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"},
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
		assertRowCount(t, ctx, db, `SELECT count(*) FROM balance_acquisitions`, 0)
	}
	quarantined()
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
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
		Base: reader, DelegationHistory: reader, Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"},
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
