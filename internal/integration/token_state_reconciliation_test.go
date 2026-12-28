//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
)

// Scope each mock Sync service to one read. Tests switch providers between
// requests and can overlap distinct batches on the same database.
type tokenTestReader struct {
	reader    *state.TokenReconciler
	collector state.BalanceCollector
}

func tokenFixture(db *pgxpool.Pool, pool *ethrpc.Pool) *tokenTestReader {
	store := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	demand := &state.BalanceDemand{Store: store, Timeout: 10 * time.Second}
	return &tokenTestReader{
		reader:    state.NewStoredTokenReconciler(demand, state.PostgresCanonicalSource{DB: db, ChainID: "1"}),
		collector: state.BalanceCollector{Store: store, Pool: pool, Timeout: time.Second},
	}
}

func (r *tokenTestReader) start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.collector.Run(ctx) }()
	return func() { cancel(); <-done }
}
func (r *tokenTestReader) Owner(ctx context.Context, snapshot catalog.Snapshot, token, id string) (catalog.NFTOwnerObservation, error) {
	defer r.start(ctx)()
	return r.reader.Owner(ctx, snapshot, token, id)
}
func (r *tokenTestReader) Balances(ctx context.Context, snapshot catalog.Snapshot, owner string, candidates []catalog.NFTBalanceCandidate) ([]catalog.NFTBalanceObservation, error) {
	defer r.start(ctx)()
	return r.reader.Balances(ctx, snapshot, owner, candidates)
}
func (r *tokenTestReader) ERC20Balances(ctx context.Context, snapshot catalog.Snapshot, owner string, candidates []catalog.ERC20BalanceCandidate) ([]catalog.ERC20BalanceObservation, error) {
	defer r.start(ctx)()
	return r.reader.ERC20Balances(ctx, snapshot, owner, candidates)
}

func TestDeveloperERC20HoldingsUseExactPostgresCache(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}

	genesis := testBundle(0, testHash(150_000), testHash(0), testHash(151_000), "developer-holding-genesis")
	// Cross the decimal-width boundary so a text-sorted snapshot would select
	// block 9 instead of the numerically latest block 10.
	segment := []chainbundle.Bundle{genesis}
	for number := uint64(1); number <= 10; number++ {
		segment = append(segment, testBundle(number, testHash(150_000+number),
			testHash(150_000+number-1), testHash(151_000+number), "developer-holding-tip"))
	}
	tip := segment[len(segment)-1]
	if _, err := repository.CommitCanonicalSegment(ctx, "1", segment); err != nil {
		t.Fatal(err)
	}
	for _, bundle := range segment {
		markTokenStageComplete(t, ctx, db, bundle)
	}

	contract, owner := testAddress(3), testAddress(150_100)
	insertTokenObservation(t, ctx, db, tip, contract, testHash(150_200), "Holding Token")
	reference := mustBlockRef(t, tip)
	transactionHash := tip.Block.Transactions()[0].Hash()
	execFixture(t, ctx, db, `
		INSERT INTO token_events (
			chain_id, block_number, block_hash, log_index, sub_index,
			transaction_hash, token_address, standard, event_kind,
			from_address, to_address, amount, confidence, raw
		) VALUES (1, 10, $1, 0, 0, $2, $3, 'erc20', 'mint',
			$4, $5, 7, 'high', '{}'::jsonb)`,
		mustBytes(t, reference.Hash), mustBytes(t, transactionHash), mustBytes(t, contract),
		make([]byte, common.AddressLength), mustBytes(t, owner),
	)
	execFixture(t, ctx, db, `
		INSERT INTO token_balance_deltas (
			chain_id, block_number, block_hash, log_index, sub_index,
			token_address, owner_address, token_id, delta
		) VALUES (1, 10, $1, 0, 0, $2, $3, NULL, 7)`,
		mustBytes(t, reference.Hash), mustBytes(t, contract), mustBytes(t, owner),
	)

	caller := &exactERC20Caller{balances: map[common.Address]string{contract: "7"}}
	reconciler := tokenFixture(db, newExactStatePool(t, caller))
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.Activity(ctx, publicquery.ActivityFilter{Kind: publicquery.ERC20, Contract: contract.Hex(), To: owner.Hex()}, "", 10)
	if err != nil || len(page.Transfers) != 1 {
		t.Fatalf("ERC-20 transfers=%+v err=%v", page.Transfers, err)
	}
	transfer := page.Transfers[0].Transfer
	if transfer.TokenAddress != contract.Hex() || *transfer.To != owner.Hex() || *transfer.Amount != "7" {
		t.Fatalf("ERC-20 transfer=%+v", transfer)
	}
	holdings := func(source catalog.ERC20StateReconciler) []catalog.Holding {
		t.Helper()
		tokens, err := catalog.NewPostgres(db, catalog.Options{ERC20State: source})
		if err != nil {
			t.Fatal(err)
		}
		result, err := tokens.Holdings(ctx, catalog.HoldingRequest{ChainID: "1", Owner: owner.Hex(), Kind: catalog.ERC20Holdings, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return result.Items
	}
	rows := holdings(reconciler)
	if len(rows) != 1 || rows[0].TokenAddress != contract.Hex() || rows[0].Balance != "7" || *rows[0].Name != "Holding Token" {
		t.Fatalf("exact holdings=%+v", rows)
	}
	if caller.calls != 1 {
		t.Fatalf("exact holding RPC calls=%d, want 1", caller.calls)
	}
	assertRowCount(t, ctx, db, `
		SELECT count(*) FROM erc20_balance_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND owner_address = $2 AND block_hash = $3`,
		1, mustBytes(t, contract), mustBytes(t, owner), mustBytes(t, reference.Hash),
	)

	failing := &exactERC20Caller{err: errors.New("cached holding must not call RPC")}
	cached := tokenFixture(db, newExactStatePool(t, failing))
	if cachedRows := holdings(cached); len(cachedRows) != 1 || cachedRows[0].Balance != "7" {
		t.Fatalf("cached holdings=%+v", cachedRows)
	}
	if failing.calls != 0 {
		t.Fatalf("cached holding made %d RPC calls", failing.calls)
	}

	next := testBundle(11, testHash(160_002), reference.Hash, testHash(161_002), "developer-holding-reclassified")
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{next}); err != nil {
		t.Fatal(err)
	}
	markTokenStageComplete(t, ctx, db, next)
	nextReference := mustBlockRef(t, next)
	execFixture(t, ctx, db, `
		INSERT INTO token_contracts (
			chain_id, address, code_hash, standard, confidence,
			name, symbol, decimals, total_supply, metadata_state,
			observed_block_number, observed_block_hash
		) VALUES (1, $1, $2, 'unknown', 'high',
			NULL, NULL, NULL, NULL, 'complete', 11, $3)`,
		mustBytes(t, contract), mustBytes(t, testHash(160_200)), mustBytes(t, nextReference.Hash),
	)
	if other := holdings(cached); len(other) != 0 {
		t.Fatalf("reclassified holdings=%+v", other)
	}
	if failing.calls != 0 {
		t.Fatalf("reclassified token reused stale ERC-20 classification; RPC calls=%d", failing.calls)
	}
}

func TestExactNFTObservationsRejectConcurrentConflictsAndPreserveIdenticalWrites(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(110_000), testHash(0), testHash(111_000), "immutable-nft-genesis")
	tip := testBundle(1, testHash(110_001), testHash(110_000), testHash(111_001), "immutable-nft-tip")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, tip)
	reference := mustBlockRef(t, tip)
	snapshot := catalog.Snapshot{
		ChainID: "1", BlockNumber: fmt.Sprint(reference.Number), BlockHash: reference.Hash.String(),
	}
	newReconciler := func(service any) *tokenTestReader {
		return tokenFixture(db, newExactStatePool(t, service))
	}

	contract721 := testAddress(1_721)
	firstOwner, conflictingOwner := testAddress(1_001), testAddress(1_002)
	blockedOwner := newGatedExactStateCaller(&exactNFTCaller{owner: conflictingOwner})
	conflictingReconciler := newReconciler(blockedOwner)
	type ownerResult struct {
		observation catalog.NFTOwnerObservation
		err         error
	}
	conflictingResult := make(chan ownerResult, 1)
	go func() {
		observation, ownerErr := conflictingReconciler.Owner(ctx, snapshot, contract721.String(), "42")
		conflictingResult <- ownerResult{observation: observation, err: ownerErr}
	}()
	blockedOwner.waitUntilStarted(t, ctx)

	firstReconciler := newReconciler(&exactNFTCaller{owner: firstOwner})
	// Identical input requests coalesce in Sync. Race overlapping facts from
	// distinct requests so both readers miss the reconciliation cache.
	firstObservation, err := firstReconciler.Balances(ctx, snapshot, firstOwner.Hex(), []catalog.NFTBalanceCandidate{
		{Standard: "erc721", TokenAddress: contract721.Hex(), TokenID: "42"},
	})
	if err != nil || len(firstObservation) != 1 || firstObservation[0].Balance != "1" {
		t.Fatalf("persist first exact ERC-721 owner=%+v error=%v", firstObservation, err)
	}
	blockedOwner.releaseCall()
	second := <-conflictingResult
	if !errors.Is(second.err, state.ErrExactNFTObservationConflict) {
		t.Fatalf("conflicting ERC-721 observation=%+v error=%v", second.observation, second.err)
	}

	var storedOwner []byte
	if err := db.QueryRow(ctx, `
		SELECT owner_address FROM erc721_owner_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND token_id = 42 AND block_hash = $2`,
		mustBytes(t, contract721), mustBytes(t, reference.Hash),
	).Scan(&storedOwner); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(storedOwner, mustBytes(t, firstOwner)) {
		t.Fatalf("stored ERC-721 owner=%x, want first immutable owner", storedOwner)
	}
	if _, err := db.Exec(ctx, `
		UPDATE erc721_owner_reconciliations SET owner_address = $1
		WHERE chain_id = 1 AND token_address = $2 AND token_id = 42 AND block_hash = $3`,
		mustBytes(t, conflictingOwner), mustBytes(t, contract721), mustBytes(t, reference.Hash),
	); err == nil {
		t.Fatal("direct mutation of an exact ERC-721 observation succeeded")
	}

	contract1155, balanceOwner := testAddress(2_115), testAddress(2_001)
	blockedBalance := newGatedExactStateCaller(&exactNFTCaller{erc1155Balance: "9"})
	conflictingBalanceReconciler := newReconciler(blockedBalance)
	type balanceResult struct {
		observations []catalog.NFTBalanceObservation
		err          error
	}
	conflictingBalance := make(chan balanceResult, 1)
	candidate := []catalog.NFTBalanceCandidate{{
		Standard: "erc1155", TokenAddress: contract1155.String(), TokenID: "7",
	}}
	go func() {
		observations, balanceErr := conflictingBalanceReconciler.Balances(ctx, snapshot, balanceOwner.String(), candidate)
		conflictingBalance <- balanceResult{observations: observations, err: balanceErr}
	}()
	blockedBalance.waitUntilStarted(t, ctx)
	firstBalanceReconciler := newReconciler(&exactNFTCaller{erc1155Balance: "7"})
	firstBalances, err := firstBalanceReconciler.Balances(ctx, snapshot, balanceOwner.String(), append(candidate, catalog.NFTBalanceCandidate{Standard: "erc1155", TokenAddress: contract1155.Hex(), TokenID: "8"}))
	if err != nil || len(firstBalances) != 2 || firstBalances[0].Balance != "7" {
		t.Fatalf("persist first exact ERC-1155 balance=%+v error=%v", firstBalances, err)
	}
	blockedBalance.releaseCall()
	secondBalance := <-conflictingBalance
	if !errors.Is(secondBalance.err, state.ErrExactNFTObservationConflict) {
		t.Fatalf("conflicting ERC-1155 observations=%+v error=%v", secondBalance.observations, secondBalance.err)
	}
	var storedBalance string
	if err := db.QueryRow(ctx, `
		SELECT balance::text FROM erc1155_balance_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND token_id = 7
		  AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, contract1155), mustBytes(t, balanceOwner), mustBytes(t, reference.Hash),
	).Scan(&storedBalance); err != nil {
		t.Fatal(err)
	}
	if storedBalance != "7" {
		t.Fatalf("stored ERC-1155 balance=%s, want first immutable balance", storedBalance)
	}
	if _, err := db.Exec(ctx, `
		UPDATE erc1155_balance_reconciliations SET balance = 9
		WHERE chain_id = 1 AND token_address = $1 AND token_id = 7
		  AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, contract1155), mustBytes(t, balanceOwner), mustBytes(t, reference.Hash),
	); err == nil {
		t.Fatal("direct mutation of an exact ERC-1155 observation succeeded")
	}

	// Force two identical observations to miss the cache before either write.
	// The second INSERT must take the conditional no-op path without changing
	// the first observation's audit timestamp.
	identicalTokenID := "43"
	blockedIdentical := newGatedExactStateCaller(&exactNFTCaller{owner: firstOwner})
	identicalReconciler := newReconciler(blockedIdentical)
	identicalResult := make(chan ownerResult, 1)
	go func() {
		observation, ownerErr := identicalReconciler.Owner(ctx, snapshot, contract721.String(), identicalTokenID)
		identicalResult <- ownerResult{observation: observation, err: ownerErr}
	}()
	blockedIdentical.waitUntilStarted(t, ctx)
	if _, err := firstReconciler.Balances(ctx, snapshot, firstOwner.Hex(), []catalog.NFTBalanceCandidate{{Standard: "erc721", TokenAddress: contract721.Hex(), TokenID: identicalTokenID}}); err != nil {
		t.Fatalf("persist first identical ERC-721 observation: %v", err)
	}
	var firstObservedAt time.Time
	if err := db.QueryRow(ctx, `
		SELECT observed_at FROM erc721_owner_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND token_id = 43 AND block_hash = $2`,
		mustBytes(t, contract721), mustBytes(t, reference.Hash),
	).Scan(&firstObservedAt); err != nil {
		t.Fatal(err)
	}
	blockedIdentical.releaseCall()
	identical := <-identicalResult
	if identical.err != nil || !identical.observation.Exists {
		t.Fatalf("second identical ERC-721 observation=%+v error=%v", identical.observation, identical.err)
	}
	var secondObservedAt time.Time
	if err := db.QueryRow(ctx, `
		SELECT observed_at FROM erc721_owner_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND token_id = 43 AND block_hash = $2`,
		mustBytes(t, contract721), mustBytes(t, reference.Hash),
	).Scan(&secondObservedAt); err != nil {
		t.Fatal(err)
	}
	if !secondObservedAt.Equal(firstObservedAt) {
		t.Fatalf("identical observation changed observed_at from %s to %s", firstObservedAt, secondObservedAt)
	}
}

func TestExactERC20BalanceObservationsRejectConcurrentConflictsAndPreserveIdenticalWrites(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(120_000), testHash(0), testHash(121_000), "immutable-erc20-genesis")
	tip := testBundle(1, testHash(120_001), testHash(120_000), testHash(121_001), "immutable-erc20-tip")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, tip)
	reference := mustBlockRef(t, tip)
	snapshot := catalog.Snapshot{
		ChainID: "1", BlockNumber: fmt.Sprint(reference.Number), BlockHash: reference.Hash.String(),
	}
	newReconciler := func(service any) *tokenTestReader {
		return tokenFixture(db, newExactStatePool(t, service))
	}

	contract, owner := testAddress(20_001), testAddress(20_002)
	candidates := []catalog.ERC20BalanceCandidate{{TokenAddress: contract.String()}}
	blocked := newGatedExactStateCaller(&exactERC20Caller{balance: "9"})
	type balanceResult struct {
		observations []catalog.ERC20BalanceObservation
		err          error
	}
	conflicting := make(chan balanceResult, 1)
	go func() {
		observations, balanceErr := newReconciler(blocked).ERC20Balances(ctx, snapshot, owner.String(), candidates)
		conflicting <- balanceResult{observations: observations, err: balanceErr}
	}()
	blocked.waitUntilStarted(t, ctx)
	// Use overlapping batches. Identical demand keys share one acquisition.
	first, err := newReconciler(&exactERC20Caller{balance: "7"}).ERC20Balances(ctx, snapshot, owner.String(), append(candidates, catalog.ERC20BalanceCandidate{TokenAddress: testAddress(20_004).Hex()}))
	if err != nil || len(first) != 2 || first[0].Balance != "7" {
		t.Fatalf("persist first exact ERC-20 balance=%+v error=%v", first, err)
	}
	blocked.releaseCall()
	second := <-conflicting
	if !errors.Is(second.err, state.ErrExactERC20BalanceObservationConflict) {
		t.Fatalf("conflicting ERC-20 balance=%+v error=%v", second.observations, second.err)
	}
	var storedBalance string
	if err := db.QueryRow(ctx, `
		SELECT balance::text FROM erc20_balance_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, contract), mustBytes(t, owner), mustBytes(t, reference.Hash),
	).Scan(&storedBalance); err != nil {
		t.Fatal(err)
	}
	if storedBalance != "7" {
		t.Fatalf("stored ERC-20 balance=%s, want first immutable balance", storedBalance)
	}
	if _, err := db.Exec(ctx, `
		UPDATE erc20_balance_reconciliations SET balance = 9
		WHERE chain_id = 1 AND token_address = $1 AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, contract), mustBytes(t, owner), mustBytes(t, reference.Hash),
	); err == nil {
		t.Fatal("direct mutation of an exact ERC-20 balance observation succeeded")
	}

	identicalContract := testAddress(20_003)
	identicalCandidates := []catalog.ERC20BalanceCandidate{{TokenAddress: identicalContract.String()}}
	blockedIdentical := newGatedExactStateCaller(&exactERC20Caller{balance: "11"})
	identicalResult := make(chan balanceResult, 1)
	go func() {
		observations, balanceErr := newReconciler(blockedIdentical).ERC20Balances(
			ctx, snapshot, owner.String(), identicalCandidates,
		)
		identicalResult <- balanceResult{observations: observations, err: balanceErr}
	}()
	blockedIdentical.waitUntilStarted(t, ctx)
	if _, err := newReconciler(&exactERC20Caller{balance: "11"}).ERC20Balances(
		ctx, snapshot, owner.String(), append(identicalCandidates, catalog.ERC20BalanceCandidate{TokenAddress: testAddress(20_005).Hex()}),
	); err != nil {
		t.Fatalf("persist first identical ERC-20 balance: %v", err)
	}
	var firstObservedAt time.Time
	if err := db.QueryRow(ctx, `
		SELECT observed_at FROM erc20_balance_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, identicalContract), mustBytes(t, owner), mustBytes(t, reference.Hash),
	).Scan(&firstObservedAt); err != nil {
		t.Fatal(err)
	}
	blockedIdentical.releaseCall()
	identical := <-identicalResult
	if identical.err != nil || len(identical.observations) != 1 || identical.observations[0].Balance != "11" {
		t.Fatalf("second identical ERC-20 balance=%+v error=%v", identical.observations, identical.err)
	}
	var secondObservedAt time.Time
	if err := db.QueryRow(ctx, `
		SELECT observed_at FROM erc20_balance_reconciliations
		WHERE chain_id = 1 AND token_address = $1 AND owner_address = $2 AND block_hash = $3`,
		mustBytes(t, identicalContract), mustBytes(t, owner), mustBytes(t, reference.Hash),
	).Scan(&secondObservedAt); err != nil {
		t.Fatal(err)
	}
	if !secondObservedAt.Equal(firstObservedAt) {
		t.Fatalf("identical ERC-20 observation changed observed_at from %s to %s", firstObservedAt, secondObservedAt)
	}
}

func TestExactERC20BalanceCacheSurvivesRestartAndRejectsOrphanedSnapshots(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(130_000), testHash(0), testHash(131_000), "erc20-cache-genesis")
	oldTip := testBundle(1, testHash(130_001), testHash(130_000), testHash(131_001), "erc20-cache-old")
	replacement := testBundle(1, testHash(140_001), testHash(130_000), testHash(141_001), "erc20-cache-new")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, oldTip)
	owner := testAddress(30_001)
	contracts := []common.Address{testAddress(30_002), testAddress(30_003)}
	candidates := []catalog.ERC20BalanceCandidate{
		{TokenAddress: contracts[0].String()}, {TokenAddress: contracts[1].String()},
	}
	oldReference := mustBlockRef(t, oldTip)
	oldSnapshot := catalog.Snapshot{
		ChainID: "1", BlockNumber: fmt.Sprint(oldReference.Number), BlockHash: oldReference.Hash.String(),
	}
	firstCaller := &exactERC20Caller{balances: map[common.Address]string{
		contracts[0]: "7", contracts[1]: "0",
	}}
	observer := &exactNFTObserver{}
	first := tokenFixture(db, newExactStatePool(t, firstCaller, observer))
	balances, err := first.ERC20Balances(ctx, oldSnapshot, owner.String(), candidates)
	if err != nil || len(balances) != 2 || balances[0].Balance != "7" || balances[1].Balance != "0" {
		t.Fatalf("first exact ERC-20 balances=%+v error=%v", balances, err)
	}
	if len(observer.observations) != 1 || observer.observations[0].BatchSize != 2 || firstCaller.calls != 2 {
		t.Fatalf("first exact ERC-20 RPC observations=%+v calls=%d", observer.observations, firstCaller.calls)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_balance_reconciliations WHERE block_hash = $1`, 2, mustBytes(t, oldReference.Hash))

	directCaller := &exactERC20Caller{balance: "9"}
	directReader := &state.Reader{
		Pool: newExactStatePool(t, directCaller), Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"},
	}
	amount, err := directReader.TokenAmount(ctx, contracts[0], &owner)
	if err != nil || amount.Value != "9" || amount.BlockHash != oldSnapshot.BlockHash || directCaller.calls != 1 {
		t.Fatalf("direct ERC-20 balance=%+v calls=%d error=%v", amount, directCaller.calls, err)
	}

	failing := &exactERC20Caller{err: errors.New("RPC must not be called for cached exact ERC-20 state")}
	cached := tokenFixture(db, newExactStatePool(t, failing))
	cachedBalances, err := cached.ERC20Balances(ctx, oldSnapshot, owner.String(), candidates)
	if err != nil || len(cachedBalances) != 2 || cachedBalances[0].Balance != "7" || cachedBalances[1].Balance != "0" {
		t.Fatalf("cached exact ERC-20 balances=%+v error=%v", cachedBalances, err)
	}
	if failing.calls != 0 {
		t.Fatalf("cached ERC-20 reconciliation made %d RPC calls", failing.calls)
	}

	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{oldTip}, []chainbundle.Bundle{replacement}, "orphan ERC-20 balance cache")
	newReference := mustBlockRef(t, replacement)
	newSnapshot := catalog.Snapshot{
		ChainID: "1", BlockNumber: fmt.Sprint(newReference.Number), BlockHash: newReference.Hash.String(),
	}
	if _, err := cached.ERC20Balances(ctx, newSnapshot, owner.String(), candidates); !errors.Is(err, httpapi.ErrUnavailable) {
		t.Fatalf("replacement exact ERC-20 balance error=%v, want unavailable", err)
	}
	// The collector retries the entire two-address batch four times.
	if failing.calls != 4*len(candidates) {
		t.Fatalf("replacement acquisition calls=%d", failing.calls)
	}
	// Advance the failed input past its short retention window before retrying.
	execFixture(t, ctx, db, "UPDATE account_inputs SET expires_at=now() WHERE operation='tokenBatch@1' AND block_hash=$1", newReference.Hash.Bytes())
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_balance_reconciliations WHERE block_hash = $1`, 2, mustBytes(t, oldReference.Hash))

	replacementCaller := &exactERC20Caller{balances: map[common.Address]string{
		contracts[0]: "8",
	}}
	replacementReconciler := tokenFixture(db, newExactStatePool(t, replacementCaller))
	partial, err := replacementReconciler.ERC20Balances(ctx, newSnapshot, owner.String(), candidates)
	if err != nil || len(partial) != 2 || partial[0].Balance != "8" || partial[1].Confidence != catalog.BalanceUnverified || partial[1].Balance != "" {
		t.Fatalf("partial results %+v %v", partial, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_balance_reconciliations WHERE block_hash=$1`, 1, mustBytes(t, newReference.Hash))
	replacementCaller.balances[contracts[1]] = "1"
	replacementBalances, err := replacementReconciler.ERC20Balances(ctx, newSnapshot, owner.String(), candidates)
	if replacementCaller.calls != 3 {
		t.Fatalf("retried verified balance: %d calls", replacementCaller.calls)
	}
	if err != nil || len(replacementBalances) != 2 || replacementBalances[0].Balance != "8" || replacementBalances[1].Balance != "1" {
		t.Fatalf("replacement exact ERC-20 balances=%+v error=%v", replacementBalances, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_balance_reconciliations`, 4)
}

func TestTokenObservationsAndExactNFTStateSurviveRealPostgresReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(80_000), testHash(0), testHash(81_000), "token-genesis")
	oldTip := testBundle(1, testHash(80_001), testHash(80_000), testHash(81_001), "token-old")
	replacement := testBundle(1, testHash(90_001), testHash(80_000), testHash(91_001), "token-new")
	thirdTip := testBundle(1, testHash(100_001), testHash(80_000), testHash(101_001), "token-third")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, oldTip)
	markTokenStageComplete(t, ctx, db, oldTip)

	contract, codeHash := testAddress(700), testHash(70_000)
	markTokenStageComplete(t, ctx, db, genesis)
	insertTokenObservation(t, ctx, db, genesis, contract, codeHash, "Genesis observation")
	insertTokenObservation(t, ctx, db, oldTip, contract, codeHash, "Old-tip observation")
	assertRowCount(t, ctx, db, `
		SELECT count(*) FROM token_contracts
		WHERE chain_id = 1 AND address = $1 AND code_hash = $2`,
		2, mustBytes(t, contract), mustBytes(t, codeHash),
	)

	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	current, err := reader.TokenContract(ctx, "1", contract.String())
	if err != nil || current.Name == nil || *current.Name != "Old-tip observation" || current.ObservedBlockNumber != "1" {
		t.Fatalf("old-tip token observation=%+v error=%v", current, err)
	}

	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{oldTip}, []chainbundle.Bundle{replacement}, "token observation reorg")
	markTokenStageComplete(t, ctx, db, replacement)
	current, err = reader.TokenContract(ctx, "1", contract.String())
	if err != nil || current.Name == nil || *current.Name != "Genesis observation" || current.ObservedBlockNumber != "0" {
		t.Fatalf("post-reorg token observation=%+v error=%v", current, err)
	}

	owner := testAddress(900)
	erc721, erc1155 := testAddress(721), testAddress(1155)
	rpc := &exactNFTCaller{owner: owner, erc1155Balance: "7"}
	observer := &exactNFTObserver{}
	pool := newExactStatePool(t, rpc, observer)
	reconciler := tokenFixture(db, pool)
	reference := mustBlockRef(t, replacement)
	snapshot := catalog.Snapshot{
		ChainID: "1", BlockNumber: fmt.Sprint(reference.Number), BlockHash: reference.Hash.String(),
	}
	balances, err := reconciler.Balances(ctx, snapshot, owner.String(), []catalog.NFTBalanceCandidate{
		{Standard: "erc721", TokenAddress: erc721.String(), TokenID: "42"},
		{Standard: "erc1155", TokenAddress: erc1155.String(), TokenID: "9"},
	})
	if err != nil || len(balances) != 2 || balances[0].Balance != "1" || balances[1].Balance != "7" ||
		balances[0].Confidence != catalog.NFTStateConfidenceRPCExact || balances[1].Confidence != catalog.NFTStateConfidenceRPCExact {
		t.Fatalf("exact balances=%+v error=%v", balances, err)
	}
	if rpc.calls != 2 {
		t.Fatalf("exact NFT RPC calls=%d, want ownerOf plus balanceOf", rpc.calls)
	}
	if len(observer.observations) != 1 || observer.observations[0].Method != "eth_call" ||
		observer.observations[0].BatchSize != 2 || observer.observations[0].SuccessCount != 2 ||
		observer.observations[0].ErrorCount != 0 {
		t.Fatalf("exact NFT RPC observations=%+v", observer.observations)
	}
	ownership, err := reconciler.Owner(ctx, snapshot, erc721.String(), "42")
	if err != nil || !ownership.Exists || ownership.Confidence != catalog.NFTStateConfidenceRPCExact {
		t.Fatalf("cached exact owner=%+v error=%v", ownership, err)
	}
	if rpc.calls != 2 || len(observer.observations) != 1 {
		t.Fatalf("cached exact owner made an RPC call: calls=%d observations=%+v", rpc.calls, observer.observations)
	}
	for _, selector := range rpc.selectors {
		if selector["blockHash"] != reference.Hash.String() || selector["requireCanonical"] != true {
			t.Fatalf("NFT selector=%#v", selector)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc721_owner_reconciliations WHERE block_hash = $1`, 1, mustBytes(t, reference.Hash))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc1155_balance_reconciliations WHERE block_hash = $1`, 1, mustBytes(t, reference.Hash))

	// A fresh process can serve the exact canonical snapshot from PostgreSQL;
	// it does not need the RPC endpoint again.
	failing := &exactNFTCaller{err: errors.New("RPC must not be called for cached exact state")}
	cached := tokenFixture(db, newExactStatePool(t, failing))
	if _, err := cached.Owner(ctx, snapshot, erc721.String(), "42"); err != nil {
		t.Fatalf("cached owner: %v", err)
	}
	if _, err := cached.Balances(ctx, snapshot, owner.String(), []catalog.NFTBalanceCandidate{
		{Standard: "erc721", TokenAddress: erc721.String(), TokenID: "42"},
		{Standard: "erc1155", TokenAddress: erc1155.String(), TokenID: "9"},
	}); err != nil {
		t.Fatalf("cached balances: %v", err)
	}
	if failing.calls != 0 {
		t.Fatalf("cached reconciliation made %d RPC calls", failing.calls)
	}

	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{thirdTip}, "orphan exact NFT observations")
	if _, err := cached.Owner(ctx, snapshot, erc721.String(), "42"); !errors.Is(err, httpapi.ErrUnavailable) {
		t.Fatalf("orphan cached owner error=%v, want unavailable before collection", err)
	}
	if failing.calls != 0 {
		t.Fatalf("requested state for a known orphan; RPC calls=%d", failing.calls)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc721_owner_reconciliations WHERE block_hash = $1`, 1, mustBytes(t, reference.Hash))
}

func markTokenStageComplete(t *testing.T, ctx context.Context, db *pgxpool.Pool, block chainbundle.Bundle) {
	t.Helper()
	publishTokenStage(t, ctx, db, block, fixtureTokenDetector{})
}

func publishTokenStage(t *testing.T, ctx context.Context, db *pgxpool.Pool, block chainbundle.Bundle, detector fixtureTokenDetector) {
	t.Helper()
	reference := mustBlockRef(t, block)
	if _, err := db.Exec(ctx, `
		UPDATE transactional_outbox
		SET published_at = clock_timestamp()
		WHERE chain_id = 1 AND topic = 'core.block.canonical' AND message_key = $1`,
		reference.Hash.String(),
	); err != nil {
		t.Fatalf("acknowledge token block outbox: %v", err)
	}
	word, err := enrich.ParseWord(reference.Hash.String())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.TokenStage, ChainID: "1", BlockHash: word, BlockNumber: reference.Number,
	}); err != nil {
		t.Fatal(err)
	}
	lease, found, err := queue.Claim(ctx, "token-state-fixture", []enrich.StageID{enrich.TokenStage}, time.Minute)
	if err != nil || !found {
		t.Fatalf("claim token state stage=%+v found=%t err=%v", lease, found, err)
	}
	processor, err := enrich.NewPostgresTokenProcessor(db, detector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := processor.ProcessLease(ctx, lease, queue); err != nil {
		t.Fatalf("publish token state stage: %v", err)
	}
}

func insertTokenObservation(
	t *testing.T,
	ctx context.Context,
	db *pgxpool.Pool,
	block chainbundle.Bundle,
	contract common.Address,
	codeHash common.Hash,
	name string,
) {
	t.Helper()
	reference := mustBlockRef(t, block)
	execFixture(t, ctx, db, `
		INSERT INTO token_contracts (
			chain_id, address, code_hash, standard, confidence,
			name, symbol, decimals, total_supply, metadata_state,
			observed_block_number, observed_block_hash
		) VALUES (
			1, $1, $2, 'erc20', 'high',
			$3, 'TOK', 18, 1000, 'complete',
			$4, $5
		)`,
		mustBytes(t, contract), mustBytes(t, codeHash), name,
		reference.Number, mustBytes(t, reference.Hash),
	)
}

type exactNFTCaller struct {
	owner          common.Address
	erc1155Balance string
	err            error
	calls          int
	selectors      []map[string]any
}

type exactERC20Caller struct {
	balance  string
	balances map[common.Address]string
	err      error
	calls    int
}

type exactStateCaller interface {
	Call(context.Context, map[string]any, rpc.BlockNumberOrHash) (hexutil.Bytes, error)
}

type gatedExactStateCaller struct {
	delegate exactStateCaller
	started  chan struct{}
	release  chan struct{}
	once     sync.Once
}

func newGatedExactStateCaller(delegate exactStateCaller) *gatedExactStateCaller {
	return &gatedExactStateCaller{
		delegate: delegate,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
	}
}

func (caller *gatedExactStateCaller) Call(
	ctx context.Context,
	request map[string]any,
	selector rpc.BlockNumberOrHash,
) (hexutil.Bytes, error) {
	caller.once.Do(func() { close(caller.started) })
	select {
	case <-caller.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return caller.delegate.Call(ctx, request, selector)
}

func (caller *gatedExactStateCaller) waitUntilStarted(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-caller.started:
	case <-ctx.Done():
		t.Fatalf("wait for gated exact state call: %v", ctx.Err())
	}
}

func (caller *gatedExactStateCaller) releaseCall() { close(caller.release) }

func (caller *exactERC20Caller) Call(
	_ context.Context,
	request map[string]any,
	selector rpc.BlockNumberOrHash,
) (hexutil.Bytes, error) {
	caller.calls++
	if caller.err != nil {
		return nil, caller.err
	}
	if selector.BlockHash == nil || !selector.RequireCanonical {
		return nil, fmt.Errorf("unexpected exact ERC-20 selector %#v", selector)
	}
	inputText, ok := request["data"].(string)
	if !ok {
		return nil, errors.New("exact ERC-20 calldata is not a hex string")
	}
	input, err := hexutil.Decode(inputText)
	if err != nil {
		return nil, err
	}
	if len(input) != 36 || fmt.Sprintf("%x", input[:4]) != "70a08231" {
		return nil, errors.New("exact ERC-20 calldata is not balanceOf(address)")
	}
	tokenText, ok := request["to"].(string)
	if !ok || !common.IsHexAddress(tokenText) {
		return nil, errors.New("exact ERC-20 call target is invalid")
	}
	balance := caller.balance
	if caller.balances != nil {
		var found bool
		balance, found = caller.balances[common.HexToAddress(tokenText)]
		if !found {
			return nil, errors.New("exact ERC-20 fixture has no token balance")
		}
	}
	value, ok := new(big.Int).SetString(balance, 10)
	if !ok || value.Sign() < 0 {
		return nil, errors.New("invalid fixture ERC-20 balance")
	}
	output := make([]byte, 32)
	value.FillBytes(output)
	return hexutil.Bytes(output), nil
}

type exactNFTObserver struct {
	observations []ethrpc.Observation
}

func (observer *exactNFTObserver) RecordRPC(observation ethrpc.Observation) {
	observer.observations = append(observer.observations, observation)
}

func (caller *exactNFTCaller) Call(
	_ context.Context,
	request map[string]any,
	selector rpc.BlockNumberOrHash,
) (hexutil.Bytes, error) {
	caller.calls++
	if caller.err != nil {
		return nil, caller.err
	}
	if selector.BlockHash == nil || !selector.RequireCanonical {
		return nil, fmt.Errorf("unexpected exact NFT selector %#v", selector)
	}
	caller.selectors = append(caller.selectors, map[string]any{
		"blockHash":        selector.BlockHash.String(),
		"requireCanonical": selector.RequireCanonical,
	})
	inputText, ok := request["data"].(string)
	if !ok {
		return nil, errors.New("exact NFT calldata is not a hex string")
	}
	input, err := hexutil.Decode(inputText)
	if err != nil {
		return nil, err
	}
	if len(input) < 4 {
		return nil, errors.New("exact NFT calldata is too short")
	}
	output := make([]byte, 32)
	switch fmt.Sprintf("%x", input[:4]) {
	case "6352211e":
		copy(output[12:], caller.owner.Bytes())
	case "00fdd58e":
		balance, ok := new(big.Int).SetString(caller.erc1155Balance, 10)
		if !ok {
			return nil, errors.New("invalid fixture ERC-1155 balance")
		}
		balance.FillBytes(output)
	default:
		return nil, fmt.Errorf("unexpected exact NFT selector 0x%x", input[:4])
	}
	return hexutil.Bytes(output), nil
}

func newExactStatePool(t *testing.T, service any, observers ...ethrpc.Observer) *ethrpc.Pool {
	t.Helper()
	var observer ethrpc.Observer
	if len(observers) > 0 {
		observer = observers[0]
	}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{
		Name: "exact-state", Client: newIntegrationRPCClient(t, "eth", service),
		Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true},
	}}, ethrpc.PoolOptions{Observer: observer})
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestLatestCompletedNFTOwnerSnapshot(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(190000), testHash(0), testHash(191000), "nft-completed")
	next := testBundle(1, testHash(190001), testHash(190000), testHash(191001), "nft-pending")
	commitCanonical(t, ctx, repository, genesis)
	markTokenStageComplete(t, ctx, db, genesis)
	token, owner := testAddress(190010), testAddress(190011)
	insertTokenObservation(t, ctx, db, genesis, token, testHash(190012), "NFT completed snapshot")
	execFixture(t, ctx, db, `UPDATE token_contracts SET standard='erc721' WHERE chain_id=1 AND address=$1`, mustBytes(t, token))
	caller := &exactNFTCaller{owner: owner}
	reconciler := tokenFixture(db, newExactStatePool(t, caller, nil))
	reader, err := catalog.NewPostgres(db, catalog.Options{NFTState: reconciler})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repository, next)
	retained, err := reader.NFTOwner(ctx, "1", token.Hex(), "42")
	if err != nil || retained.Snapshot.BlockNumber != "0" || retained.Owner != owner.Hex() {
		t.Fatalf("pending owner=%+v err=%v", retained, err)
	}
	if caller.selectors[0]["blockHash"] != genesis.Block.Hash().Hex() {
		t.Fatalf("owner selector=%+v", caller.selectors)
	}
	markTokenStageComplete(t, ctx, db, next)
	refreshed, err := reader.NFTOwner(ctx, "1", token.Hex(), "42")
	if err != nil || refreshed.Snapshot.BlockNumber != "1" || refreshed.Snapshot.BlockHash != next.Block.Hash().Hex() {
		t.Fatalf("refreshed owner=%+v err=%v", refreshed, err)
	}
	replacement := testBundle(1, testHash(190002), testHash(190000), testHash(191002), "nft-replacement-pending")
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{next}, []chainbundle.Bundle{replacement}, "nft completed snapshot reorg")
	retained, err = reader.NFTOwner(ctx, "1", token.Hex(), "42")
	if err != nil || retained.Snapshot.BlockNumber != "0" {
		t.Fatalf("reorg owner=%+v err=%v", retained, err)
	}
}

func TestAssetDirectoryRejectsReplayDuringExactRead(t *testing.T) {
	t.Run("first page", func(t *testing.T) { assetDirectoryReplay(t, false, false) })
	t.Run("continuation", func(t *testing.T) { assetDirectoryReplay(t, true, false) })
	t.Run("verified holdings", func(t *testing.T) { assetDirectoryReplay(t, false, true) })
}

func assetDirectoryReplay(t *testing.T, continuation, holdings bool) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	owner, from := testAddress(401), testAddress(402)
	first, second := testAddress(403), testAddress(404)
	left := derivedTokenBundle(t, 0, testHash(210400), testHash(0), testHash(210401), "left", first, from, owner, 5)
	right := derivedTokenBundle(t, 1, testHash(210402), left.Block.Hash(), testHash(210403), "right", second, from, owner, 7)
	for i, block := range []chainbundle.Bundle{left, right} {
		commitCanonical(t, ctx, core, block)
		address := []common.Address{first, second}[i]
		name := []string{"first", "second"}[i]
		publishTokenStage(t, ctx, db, block, fixtureTokenDetector{
			address: {
				Standard: enrich.TokenERC20, Confidence: enrich.ConfidenceHigh, CodeHash: testHash(uint64(405 + i)),
				Name: &name, Symbol: new("TOK"), Decimals: new(uint8(18)),
				TotalSupply: new("1000"), MetadataState: enrich.TokenMetadataComplete,
			},
		})
	}
	catalogFor := func(caller exactStateCaller) *catalog.Postgres {
		t.Helper()
		reconciler := tokenFixture(db, newExactStatePool(t, caller))
		reader, err := catalog.NewPostgres(db, catalog.Options{ERC20State: reconciler})
		if err != nil {
			t.Fatal(err)
		}
		return reader
	}
	request := catalog.ERC20BalanceRequest{ChainID: "1", Owner: owner.Hex(), Limit: 1}
	if continuation {
		firstPage, err := catalogFor(&exactERC20Caller{balance: "5"}).ERC20Balances(ctx, request)
		if err != nil || firstPage.NextCursor == "" {
			t.Fatalf("first page=%+v err=%v", firstPage, err)
		}
		request.Cursor = firstPage.NextCursor
	}
	// The canonical hash is unchanged. Withdrawing the second candidate
	// changes the first page's continuation and the second page's contents.
	gate := newGatedExactStateCaller(&exactERC20Caller{balance: "7"})
	reader := catalogFor(gate)
	done := make(chan error, 1)
	go func() {
		if holdings {
			_, readErr := reader.Holdings(ctx, catalog.HoldingRequest{Kind: catalog.ERC20Holdings, ChainID: request.ChainID, Owner: request.Owner, Limit: request.Limit})
			done <- readErr
			return
		}
		_, readErr := reader.ERC20Balances(ctx, request)
		done <- readErr
	}()
	gate.waitUntilStarted(t, ctx)
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	word, _ := enrich.ParseWord(right.Block.Hash().Hex())
	_, err = queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.TokenStage, ChainID: "1", BlockHash: word, BlockNumber: 1, Replay: enrich.ReplaySource{Kind: "asset-test", Key: "replay"}})
	gate.releaseCall()
	readErr := <-done
	if err != nil {
		t.Fatal(err)
	}
	if continuation {
		if !errors.Is(readErr, catalog.ErrInvalidCursor) {
			t.Fatalf("stale continuation err=%v", readErr)
		}
		return
	}
	var stale catalog.StageUnavailableError
	if !errors.As(readErr, &stale) || stale.Stage != catalog.StageToken {
		t.Fatalf("stale first page err=%v", readErr)
	}
	page, err := reader.ERC20Balances(ctx, request)
	if err != nil || page.NextCursor != "" || len(page.Items) != 1 || page.Items[0].TokenAddress != first.Hex() || page.Snapshot.Browsing.State != "partial" {
		t.Fatalf("refreshed page=%+v err=%v", page, err)
	}
}
