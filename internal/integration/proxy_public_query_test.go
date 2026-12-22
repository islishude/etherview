//go:build integration

package integration_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/abidecode"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	pgxpool "github.com/jackc/pgx/v5/pgxpool"
)

func TestProxyPublicQueryReadinessBoundaries(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	address := testAddress(9_900)

	if _, err := reader.Proxy(ctx, address.Hex()); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("proxy detail without a canonical tip error=%v, want ErrNotReady", err)
	}
	if _, err := reader.ProxyUpgrades(ctx, address.Hex(), "", 20); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("proxy upgrades without a canonical tip error=%v, want ErrNotReady", err)
	}
	if _, err := reader.ProxyInitializations(ctx, address.Hex(), "", 20); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("proxy initializations without a canonical tip error=%v, want ErrNotReady", err)
	}

	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(99_000), testHash(0), testHash(99_100), "proxy-query-readiness")
	commitCanonical(t, ctx, repository, genesis)

	if _, err := reader.Proxy(ctx, address.Hex()); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("unpublished browsing snapshot error=%v, want ErrNotReady", err)
	}
	if _, err := reader.ProxyUpgrades(ctx, address.Hex(), "", 20); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("proxy upgrades without proxy@2 publication error=%v, want ErrNotReady", err)
	}
	if _, err := reader.ProxyInitializations(ctx, address.Hex(), "", 20); !errors.Is(err, httpapi.ErrNotReady) {
		t.Fatalf("proxy initializations without proxy@2 publication error=%v, want ErrNotReady", err)
	}
}

func TestProxyPublicQueryKeepsLatestCompletePublication(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(99_399), testHash(0), testHash(99_499), "proxy-complete-snapshot")
	commitCanonical(t, ctx, repository, genesis)
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		proxyStateEndpoint(t, "proxy-snapshot", map[string]map[string]proxyContractState{}, nil, &sync.Mutex{}, make(map[string][]string)),
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	processor, err := enrich.NewPostgresProxyProcessor(db, pool, enrich.ProxyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "proxy-snapshot", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	runDurableProxyBlock(t, ctx, db, queue, worker, genesis)
	parent := genesis.Block.Hash()
	for i, state := range []enrich.ResultState{enrich.ResultUnavailable, enrich.ResultFailed} {
		block := testBundle(uint64(i+1), testHash(99_400+uint64(i)), parent, testHash(99_500+uint64(i)), "proxy-terminal-snapshot")
		commitCanonical(t, ctx, repository, block)
		execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
		ref := mustBlockRef(t, block)
		if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.ProxyStage, ChainID: "1", BlockHash: ref.Hash, BlockNumber: ref.Number}); err != nil {
			t.Fatal(err)
		}
		lease, found, err := queue.Claim(ctx, "proxy-terminal-snapshot", []enrich.StageID{enrich.ProxyStage}, time.Minute)
		if err != nil || !found {
			t.Fatalf("claim terminal: found=%v error=%v", found, err)
		}
		if err := queue.Finish(ctx, lease, enrich.StageResult{State: state, Error: "fixture terminal"}); err != nil {
			t.Fatal(err)
		}
		detail, err := reader.Proxy(ctx, testAddress(9_900).Hex())
		if err != nil || detail.Snapshot.Hash != genesis.Block.Hash().Hex() || detail.Status != query.ProxyStatusNotDetected {
			t.Fatalf("newer failed processing replaced complete snapshot: %+v error=%v", detail, err)
		}
		parent = block.Block.Hash()
	}
}

func TestProxyPublicQueryHistoryCursorReplacementAndClone(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	repository, err := watchRepository(t, db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(99_200), testHash(0), testHash(99_300), "proxy-query-genesis")
	commitCanonical(t, ctx, repository, genesis)

	proxy := integrationContractAddress(0)
	implementationOne := testAddress(9_901)
	implementationTwo := testAddress(9_902)
	implementationThree := testAddress(9_903)
	fakeImplementation := testAddress(9_904)
	clone := testAddress(9_920)
	cloneImplementation := testAddress(9_921)
	cloneImplementationCode := []byte{0x60, 0x55}
	cloneCode := cloneRuntime(cloneImplementation)

	blockOne := proxyCreationBundle(
		t, 1, testHash(99_201), genesis.Block.Hash(), testHash(99_301), proxy,
	)
	blockTwo := proxyUpgradeBundle(
		t, 2, testHash(99_202), blockOne.Block.Hash(), testHash(99_302), proxy, implementationTwo,
	)
	blockThree := proxyUpgradeBundle(
		t, 3, testHash(99_203), blockTwo.Block.Hash(), testHash(99_303), proxy, implementationThree,
	)
	blockFour, err := newIntegrationBundle(integrationBundleOptions{
		Number: 4, ParentHash: blockThree.Block.Hash(), ExtraData: []byte("proxy-code-replacement"),
		Transactions: []integrationTransactionOptions{{
			Type: types.DynamicFeeTxType, To: &proxy, Data: []byte{0x04},
			Logs: []*types.Log{
				{Address: proxy, Topics: []common.Hash{
					abidecode.SignatureHash("Upgraded(address)"), common.BytesToHash(fakeImplementation.Bytes()),
				}},
				{Address: proxy, Topics: []common.Hash{abidecode.SignatureHash("Initialized(uint64)")}, Data: initializedVersionWord(7)},
			},
		}},
		Withdrawals: []*types.Withdrawal{},
		RawExtra:    map[string]any{"integrationVariant": "proxy-code-replacement"},
	})
	if err != nil {
		t.Fatal(err)
	}
	blockFive, err := newIntegrationBundle(integrationBundleOptions{
		Number: 5, ParentHash: blockFour.Block.Hash(), ExtraData: []byte("clone-history"),
		Transactions: []integrationTransactionOptions{{
			Type: types.DynamicFeeTxType, To: &clone, Data: []byte{0x05},
			Logs: []*types.Log{
				{Address: clone, Topics: []common.Hash{abidecode.SignatureHash("Initialized(uint64)")}, Data: initializedVersionWord(9)},
				{Address: clone, Topics: []common.Hash{
					abidecode.SignatureHash("Upgraded(address)"), common.BytesToHash(fakeImplementation.Bytes()),
				}},
			},
		}},
		Withdrawals: []*types.Withdrawal{},
		RawExtra:    map[string]any{"integrationVariant": "clone-history"},
	})
	if err != nil {
		t.Fatal(err)
	}

	states := map[string]map[string]proxyContractState{
		blockOne.Block.Hash().String(): {
			proxy.String():             {code: []byte{0x60, 0x01}, implementation: &implementationOne},
			implementationOne.String(): {code: []byte{0x60, 0x11}},
		},
		blockTwo.Block.Hash().String(): {
			proxy.String():             {code: []byte{0x60, 0x01}, implementation: &implementationTwo},
			implementationTwo.String(): {code: []byte{0x60, 0x22}},
		},
		blockThree.Block.Hash().String(): {
			proxy.String():               {code: []byte{0x60, 0x01}, implementation: &implementationThree},
			implementationThree.String(): {code: []byte{0x60, 0x33}},
		},
		blockFour.Block.Hash().String(): {
			proxy.String():              {code: []byte{0x60, 0x44}, beaconImplementation: &proxy},
			fakeImplementation.String(): {code: []byte{0x60, 0x45}},
		},
		blockFive.Block.Hash().String(): {
			clone.String():               {code: cloneCode, beaconImplementation: &clone},
			cloneImplementation.String(): {code: cloneImplementationCode},
			fakeImplementation.String():  {code: []byte{0x60, 0x45}},
		},
	}
	var callMu sync.Mutex
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		proxyStateEndpoint(t, "proxy-query-a", states, nil, &callMu, make(map[string][]string)),
		proxyStateEndpoint(t, "proxy-query-b", states, nil, &callMu, make(map[string][]string)),
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	processor, err := enrich.NewPostgresProxyProcessorWithOptions(
		db, pool, enrich.ProxyLimits{}, enrich.ProxyDetectionOptions{
			SafeEnabled: true,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{
		ID: "proxy-public-query", LeaseDuration: 2 * time.Second, PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	jobs := make(map[uint64]enrich.EnqueueResult)
	for _, fixture := range []struct {
		number uint64
		bundle chainbundle.Bundle
	}{
		{number: 1, bundle: blockOne},
		{number: 2, bundle: blockTwo},
		{number: 3, bundle: blockThree},
	} {
		commitCanonical(t, ctx, repository, fixture.bundle)
		if fixture.number == 3 {
			publishProxyVerificationInteractionCoverage(t, ctx, db, mustBlockRef(t, fixture.bundle))
		}
		jobs[fixture.number] = runDurableProxyBlock(t, ctx, db, queue, worker, fixture.bundle)
	}

	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	watchLive(t, db)
	detail, err := reader.Proxy(ctx, proxy.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if detail.InteractionID == "" || detail.Status != query.ProxyStatusDetectedUnverified || detail.Implementation == nil ||
		common.HexToAddress(detail.Implementation.Address) != implementationThree ||
		len(detail.Detection) == 0 {
		t.Fatalf("current positive proxy detail=%+v", detail)
	}

	firstPage, err := reader.ProxyUpgrades(ctx, proxy.Hex(), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(firstPage.Items) != 1 || firstPage.NextCursor == "" ||
		common.HexToAddress(firstPage.Items[0].NewImplementation.Address) != implementationThree {
		t.Fatalf("first proxy upgrade page=%+v", firstPage)
	}
	secondPage, err := reader.ProxyUpgrades(ctx, proxy.Hex(), firstPage.NextCursor, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondPage.Items) != 1 || firstPage.Snapshot != secondPage.Snapshot ||
		common.HexToAddress(secondPage.Items[0].NewImplementation.Address) != implementationTwo {
		t.Fatalf("second proxy upgrade page=%+v first_snapshot=%+v", secondPage, firstPage.Snapshot)
	}

	commitCanonical(t, ctx, repository, blockFour)
	watchLive(t, db)
	published, err := reader.Proxy(ctx, proxy.Hex())
	if err != nil || published.InteractionID != "" || published.Snapshot != detail.Snapshot || published.Implementation == nil ||
		published.Implementation.Address != detail.Implementation.Address || string(published.Detection) != string(detail.Detection) {
		t.Fatalf("published detail changed before newer core publication: %+v error=%v", published, err)
	}
	runDurableProxyBlock(t, ctx, db, queue, worker, blockFour)
	afterNewHead, err := reader.ProxyUpgrades(ctx, proxy.Hex(), firstPage.NextCursor, 1)
	if err != nil {
		t.Fatalf("snapshot-bounded cursor after a newer head: %v", err)
	}
	if afterNewHead.Snapshot != firstPage.Snapshot || len(afterNewHead.Items) != 1 ||
		common.HexToAddress(afterNewHead.Items[0].NewImplementation.Address) != implementationTwo {
		t.Fatalf("snapshot-bounded page after newer head=%+v want_snapshot=%+v", afterNewHead, firstPage.Snapshot)
	}

	// Reservation order is independent of the transaction that commits first.
	slow, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	const epoch = `INSERT INTO proxy_history_epochs(epoch_id,chain_id,block_number,block_hash,durable_job_id,requested_generation,phase)
	OVERRIDING SYSTEM VALUE SELECT $1,chain_id,block_number,block_hash,durable_job_id,$1,'requested'
	FROM proxy_history_epochs WHERE block_number=$2 LIMIT 1`
	if _, err = slow.Exec(ctx, epoch, 100, 1); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, epoch, 101, 2)
	between, err := reader.ProxyUpgrades(ctx, proxy.Hex(), "", 1)
	if err != nil || between.NextCursor == "" {
		t.Fatalf("between publications %+v %v", between, err)
	}
	if err = slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.ProxyUpgrades(ctx, proxy.Hex(), between.NextCursor, 1); !errors.Is(err, query.ErrInvalidCursor) {
		t.Fatalf("reverse commit accepted stale cursor: %v", err)
	}
	firstPage, err = reader.ProxyUpgrades(ctx, proxy.Hex(), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.ProxyStage, ChainID: "1", BlockHash: blockTwo.Block.Hash(), BlockNumber: 2,
		Replay: enrich.ReplaySource{Kind: "proxy-public-query", Key: jobs[2].Job.ID},
	})
	if err != nil || !replayed.Replayed {
		t.Fatalf("enqueue snapshot-contained replay: result=%+v error=%v", replayed, err)
	}
	if _, err := reader.ProxyUpgrades(ctx, proxy.Hex(), firstPage.NextCursor, 1); !errors.Is(err, query.ErrInvalidCursor) {
		t.Fatalf("cursor after snapshot-contained requested replay error=%v, want ErrInvalidCursor", err)
	}
	processOne(t, ctx, worker)

	replaced, err := reader.Proxy(ctx, proxy.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Status != query.ProxyStatusNotDetected || replaced.Proxy != nil || len(replaced.Evidence) == 0 ||
		len(replaced.Detection) == 0 {
		t.Fatalf("proxy detail after code replacement=%+v", replaced)
	}
	replayFour, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.ProxyStage, ChainID: "1", BlockHash: blockFour.Block.Hash(), BlockNumber: 4,
		Replay: enrich.ReplaySource{Kind: "proxy-snapshot-regression", Key: jobs[3].Job.ID},
	})
	if err != nil || !replayFour.Replayed {
		t.Fatalf("replay latest: %+v %v", replayFour, err)
	}
	duringReplay, err := reader.Proxy(ctx, proxy.Hex())
	if err != nil || duringReplay.Snapshot.Hash != blockThree.Block.Hash().Hex() ||
		duringReplay.Implementation == nil || common.HexToAddress(duringReplay.Implementation.Address) != implementationThree {
		t.Fatalf("replay mixed newer code/negative evidence into older snapshot: %+v %v", duringReplay, err)
	}
	processOne(t, ctx, worker)
	initializations, err := reader.ProxyInitializations(ctx, proxy.Hex(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(initializations.Items) == 0 || initializations.Items[0].Version != "7" ||
		initializations.Items[0].BlockNumber != "4" ||
		common.HexToAddress(initializations.Items[0].Implementation.Address) != proxy {
		t.Fatalf("standalone initialization after proxy code replacement=%+v", initializations)
	}
	upgradesAfterReplacement, err := reader.ProxyUpgrades(ctx, proxy.Hex(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(upgradesAfterReplacement.Items) != 2 {
		t.Fatalf("upgrade history after standalone fake event=%+v", upgradesAfterReplacement)
	}
	for _, upgrade := range upgradesAfterReplacement.Items {
		if upgrade.BlockNumber == "4" || common.HexToAddress(upgrade.NewImplementation.Address) == fakeImplementation {
			t.Fatalf("standalone fake Upgraded event became public: %+v", upgradesAfterReplacement)
		}
	}

	commitCanonical(t, ctx, repository, blockFive)
	blockFiveRef := mustBlockRef(t, blockFive)
	publishProxyVerificationInteractionCoverage(t, ctx, db, blockFiveRef, proxyVerificationCodeChange{
		address: clone,
		after:   cloneCode,
	})
	runDurableProxyBlock(t, ctx, db, queue, worker, blockFive)
	cloneImplementationHash := crypto.Keccak256Hash(cloneImplementationCode)
	insertProxyVerificationSource(
		t, ctx, db, cloneImplementation, cloneImplementationHash, "CloneImplementation",
	)
	var cloneInteractionCovered bool
	if err := db.QueryRow(ctx, `
		SELECT proxy_interaction_coverage_contains(1, 5, $1, 5, $1)`,
		blockFiveRef.Hash.Bytes(),
	).Scan(&cloneInteractionCovered); err != nil {
		t.Fatalf("query Clone interaction coverage: %v", err)
	}
	if !cloneInteractionCovered {
		t.Fatal("Clone interaction coverage at block 5 is incomplete")
	}
	unboundClone, err := reader.Proxy(ctx, clone.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if unboundClone.Status != query.ProxyStatusDetectedUnverified ||
		unboundClone.Pattern != "clone" || unboundClone.EvidenceState != "exact" ||
		unboundClone.Proxy == nil || unboundClone.Proxy.Verified ||
		unboundClone.Implementation == nil || !unboundClone.Implementation.Verified ||
		common.HexToAddress(unboundClone.Implementation.Address) != cloneImplementation {
		t.Fatalf("exact unbound Clone detail=%+v", unboundClone)
	}
	bindingID := bindCloneProxy(t, ctx, db, clone, cloneImplementation)

	cloneDetail, err := reader.Proxy(ctx, clone.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if cloneDetail.Status != query.ProxyStatusVerified || cloneDetail.Pattern != "clone" ||
		cloneDetail.Mechanism != "eip1167" || cloneDetail.StandardVersion != "" ||
		cloneDetail.EvidenceState != "exact" || cloneDetail.BindingID != bindingID ||
		cloneDetail.Proxy == nil || cloneDetail.Proxy.Verified || cloneDetail.Implementation == nil ||
		!cloneDetail.Implementation.Verified ||
		common.HexToAddress(cloneDetail.Implementation.Address) != cloneImplementation {
		t.Fatalf("exact verified Clone detail=%+v", cloneDetail)
	}
	cloneUpgrades, err := reader.ProxyUpgrades(ctx, clone.Hex(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if cloneUpgrades.Coverage.State != query.ProxyCoverageComplete || len(cloneUpgrades.Items) != 0 {
		t.Fatalf("Clone upgrade history=%+v", cloneUpgrades)
	}
	cloneInitializations, err := reader.ProxyInitializations(ctx, clone.Hex(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(cloneInitializations.Items) != 1 || cloneInitializations.Items[0].Version != "9" ||
		common.HexToAddress(cloneInitializations.Items[0].Implementation.Address) != cloneImplementation ||
		!cloneInitializations.Items[0].Implementation.Verified {
		t.Fatalf("Clone initialization history=%+v", cloneInitializations)
	}
	blockSix := testBundle(6, testHash(99_206), blockFive.Block.Hash(), testHash(99_306), "proxy-unpublished-tip")
	commitCanonical(t, ctx, repository, blockSix)
	publishedClone, err := reader.Proxy(ctx, clone.Hex())
	if err != nil || publishedClone.Snapshot != cloneDetail.Snapshot || publishedClone.BindingID != cloneDetail.BindingID {
		t.Fatalf("published binding lost to newer tip: %+v %v", publishedClone, err)
	}
	replacementFive := testBundle(5, testHash(99_215), blockFour.Block.Hash(), testHash(99_315), "proxy-replacement-fork")
	applyDerivedReorg(t, ctx, repository, blockFour, []chainbundle.Bundle{blockFive, blockSix}, []chainbundle.Bundle{replacementFive}, "published proxy snapshot reorg")
	afterReorg, err := reader.Proxy(ctx, clone.Hex())
	if err != nil || afterReorg.Snapshot.Hash != blockFour.Block.Hash().Hex() || afterReorg.BindingID != "" || afterReorg.Implementation != nil {
		t.Fatalf("orphan snapshot leaked after reorg: %+v %v", afterReorg, err)
	}
	firstPage, err = reader.ProxyUpgrades(ctx, proxy.Hex(), "", 1)
	if err != nil || firstPage.NextCursor == "" {
		t.Fatalf("withdrawal cursor: %+v %v", firstPage, err)
	}
	corrected, err := withIntegrationBlockRawField(blockTwo, "providerNote", "withdraw middle")
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.RefreshCanonical(ctx, "1", corrected, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ProxyUpgrades(ctx, proxy.Hex(), firstPage.NextCursor, 1); !errors.Is(err, query.ErrInvalidCursor) {
		t.Fatalf("cursor after withdrawal: %v", err)
	}

}

func bindCloneProxy(
	t *testing.T,
	ctx context.Context,
	db *pgxpool.Pool,
	clone common.Address,
	implementation common.Address,
) string {
	t.Helper()
	repository, client := newProxyVerificationClient(t, db)
	bindingID := client.submit(t, ctx, clone, &implementation).jobID(t, http.StatusAccepted)
	completeProxyVerification(t, ctx, repository, bindingID)
	return bindingID
}
