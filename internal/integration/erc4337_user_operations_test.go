//go:build integration

package integration_test

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	gethabi "github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/config"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/erc4337"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
)

const integrationEntryPointABI = `[
  {"type":"function","name":"handleOps","inputs":[
    {"name":"ops","type":"tuple[]","components":[
      {"name":"sender","type":"address"},{"name":"nonce","type":"uint256"},
      {"name":"initCode","type":"bytes"},{"name":"callData","type":"bytes"},
      {"name":"accountGasLimits","type":"bytes32"},{"name":"preVerificationGas","type":"uint256"},
      {"name":"gasFees","type":"bytes32"},{"name":"paymasterAndData","type":"bytes"},
      {"name":"signature","type":"bytes"}
    ]},{"name":"beneficiary","type":"address"}
  ],"outputs":[]},
  {"type":"event","name":"AccountDeployed","anonymous":false,"inputs":[
    {"name":"userOpHash","type":"bytes32","indexed":true},
    {"name":"sender","type":"address","indexed":true},
    {"name":"factory","type":"address","indexed":false},
    {"name":"paymaster","type":"address","indexed":false}
  ]},
  {"type":"event","name":"UserOperationEvent","anonymous":false,"inputs":[
    {"name":"userOpHash","type":"bytes32","indexed":true},
    {"name":"sender","type":"address","indexed":true},
    {"name":"paymaster","type":"address","indexed":true},
    {"name":"nonce","type":"uint256","indexed":false},
    {"name":"success","type":"bool","indexed":false},
    {"name":"actualGasCost","type":"uint256","indexed":false},
    {"name":"actualGasUsed","type":"uint256","indexed":false}
  ]}
]`

type integrationPackedUserOperation struct {
	Sender             common.Address
	Nonce              *big.Int
	InitCode           []byte
	CallData           []byte
	AccountGasLimits   [32]byte
	PreVerificationGas *big.Int
	GasFees            [32]byte
	PaymasterAndData   []byte
	Signature          []byte
}

func TestERC4337StagePublishesCanonicalAPIsAndWithdrawsOnReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	entryPoint := common.HexToAddress("0x433709009B8330FDa32311DF1C2AFA402eD8D009")
	sender, beneficiary := testAddress(101), testAddress(102)
	userOpHash := testHash(76_001)
	genesis := testBundle(0, testHash(76_000), testHash(0), testHash(77_000), "userop-genesis")
	userOperationBlock := integrationUserOperationBundle(
		t, 1, genesis.Block.Hash(), []byte("userop-old"), entryPoint, sender, beneficiary, userOpHash,
	)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, userOperationBlock}); err != nil {
		t.Fatalf("commit UserOperation canonical segment: %v", err)
	}
	registry := integrationUserOperationRegistry(t, entryPoint)
	processUserOperationOutbox(t, ctx, db, registry)
	reader, err := query.NewPostgresReader(db, query.Options{
		ChainID: 1, StartBlock: 0,
		OptionalStages:        gen.Completeness{UserOperations: gen.StageStatePending},
		UserOperationRegistry: &registry,
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.UserOperations(ctx, "", 25)
	if err != nil || len(page.Items) != 1 || page.CoverageStart != 1 || page.CoverageEnd != 1 {
		t.Fatalf("UserOperation page=%+v err=%v", page, err)
	}
	item := page.Items[0]
	if item.Hash != strings.ToLower(userOpHash.Hex()) || item.Sender != sender.Hex() ||
		item.EntryPoint != entryPoint.Hex() || item.EntryPointVersion != gen.N09 || !item.Success ||
		item.EventLogIndex != 1 {
		t.Fatalf("UserOperation item=%+v", item)
	}
	detail, err := reader.UserOperation(ctx, userOpHash.Hex())
	if err != nil || detail.Request.CallData != "0xdeadbeef" || detail.ActualGasCost != "1000" ||
		len(detail.Events) != 1 || detail.Events[0].Kind != gen.AccountDeployed {
		t.Fatalf("UserOperation detail=%+v err=%v", detail, err)
	}
	txHash := userOperationBlock.Block.Transactions()[0].Hash()
	txPage, err := reader.TransactionUserOperations(ctx, txHash.Hex(), "", 25)
	if err != nil || len(txPage.Items) != 1 {
		t.Fatalf("transaction UserOperations=%+v err=%v", txPage, err)
	}
	addressPage, err := reader.AddressUserOperations(ctx, sender.Hex(), "", 25)
	if err != nil || len(addressPage.Items) != 1 || addressPage.Items[0].ParticipatingRoles == nil ||
		len(*addressPage.Items[0].ParticipatingRoles) != 1 || (*addressPage.Items[0].ParticipatingRoles)[0] != gen.UserOperationRoleSender {
		t.Fatalf("address UserOperations=%+v err=%v", addressPage, err)
	}
	results, err := reader.Search(ctx, userOpHash.Hex(), 20)
	if err != nil || !containsSearchKind(results, gen.SearchResultKindUserOperation) {
		t.Fatalf("UserOperation search=%+v err=%v", results, err)
	}
	status, err := reader.Status(ctx)
	if err != nil || status.Completeness.UserOperations != gen.StageStateComplete {
		t.Fatalf("UserOperation status=%+v err=%v", status.Completeness, err)
	}
	// A second inclusion on the selected branch must still conflict.
	if _, err := db.Exec(ctx, `INSERT INTO erc4337_user_operations
		SELECT (jsonb_populate_record(op, '{"operation_index":1}')).*
		FROM erc4337_user_operations op`); err == nil || !strings.Contains(err.Error(), "canonical userOpHash already belongs") {
		t.Fatalf("duplicate selected UserOperation error=%v", err)
	}
	var publication string
	if err := db.QueryRow(ctx, "SELECT xmin::text FROM erc4337_user_operations").Scan(&publication); err != nil {
		t.Fatal(err)
	}
	checkRetained := func() {
		t.Helper()
		var total, rewritten int
		if err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE xmin::text <> $1)
			FROM (SELECT xmin FROM erc4337_user_operations UNION ALL SELECT xmin FROM erc4337_user_operation_events
			  UNION ALL SELECT xmin FROM erc4337_user_operation_participants) f`, publication).Scan(&total, &rewritten); err != nil {
			t.Fatal(err)
		}
		if total != 7 || rewritten != 0 {
			t.Errorf("UserOperation rows=%d rewritten=%d", total, rewritten)
		}
	}
	replacement := testBundle(1, testHash(86_001), genesis.Block.Hash(), testHash(87_001), "userop-new")
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{userOperationBlock}, []chainbundle.Bundle{replacement}, "replace UserOperation block")
	checkRetained()
	processUserOperationOutbox(t, ctx, db, registry)
	page, err = reader.UserOperations(ctx, "", 25)
	if err != nil || len(page.Items) != 0 || page.CoverageEnd != 1 {
		t.Fatalf("replacement UserOperation page=%+v err=%v", page, err)
	}
	watchLive(t, db)
	if _, err := reader.UserOperation(ctx, userOpHash.Hex()); !errors.Is(err, publicquery.ErrNotFound) {
		t.Fatalf("orphan UserOperation detail error=%v", err)
	}

	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{userOperationBlock}, "reattach UserOperation block")
	checkRetained()
	processUserOperationOutbox(t, ctx, db, registry)
	page, err = reader.UserOperations(ctx, "", 25)
	if err != nil || len(page.Items) != 1 || page.CoverageEnd != 1 || page.Items[0].Hash != strings.ToLower(userOpHash.Hex()) {
		t.Fatalf("reattached UserOperation page=%+v err=%v", page, err)
	}
	if _, err := reader.UserOperation(ctx, userOpHash.Hex()); err != nil {
		t.Fatalf("reattached UserOperation detail: %v", err)
	}

	// The same hash can be included on a competing branch. Only the
	// selected inclusion and its events may be visible.
	competing := integrationUserOperationBundle(t, 1, genesis.Block.Hash(), []byte("userop-fork"), entryPoint, sender, beneficiary, userOpHash)
	applyDerivedReorg(t, ctx, repository, genesis, []chainbundle.Bundle{userOperationBlock}, []chainbundle.Bundle{competing}, "move UserOperation to competing branch")
	processUserOperationOutbox(t, ctx, db, registry)
	detail, err = reader.UserOperation(ctx, userOpHash.Hex())
	if err != nil || detail.BlockHash != competing.Block.Hash().Hex() || len(detail.Events) != 1 {
		t.Fatalf("competing UserOperation detail=%+v error=%v", detail, err)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM erc4337_user_operations", 2)
}

func integrationUserOperationBundle(
	t *testing.T,
	number uint64,
	parent common.Hash,
	extra []byte,
	entryPoint, sender, beneficiary common.Address,
	userOpHash common.Hash,
) chainbundle.Bundle {
	t.Helper()
	definition, err := gethabi.JSON(strings.NewReader(integrationEntryPointABI))
	if err != nil {
		t.Fatal(err)
	}
	operation := integrationPackedUserOperation{
		Sender: sender, Nonce: big.NewInt(1), InitCode: append(testAddress(103).Bytes(), 0xaa),
		CallData:           []byte{0xde, 0xad, 0xbe, 0xef},
		PreVerificationGas: big.NewInt(30_000), Signature: []byte{0x01},
	}
	operation.AccountGasLimits[15], operation.AccountGasLimits[31] = 2, 1
	operation.GasFees[15], operation.GasFees[31] = 1, 2
	calldata, err := definition.Pack("handleOps", []integrationPackedUserOperation{operation}, beneficiary)
	if err != nil {
		t.Fatal(err)
	}
	event := definition.Events["UserOperationEvent"]
	data, err := event.Inputs.NonIndexed().Pack(big.NewInt(1), true, big.NewInt(1000), big.NewInt(25_000))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := newIntegrationBundle(integrationBundleOptions{
		Number: number, ParentHash: parent, ExtraData: extra,
		Transactions: []integrationTransactionOptions{{
			Type: types.DynamicFeeTxType, To: &entryPoint, Data: calldata,
			Logs: integrationUserOperationLogs(t, definition, entryPoint, sender, userOpHash, data),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func integrationUserOperationLogs(
	t *testing.T,
	definition gethabi.ABI,
	entryPoint, sender common.Address,
	userOpHash common.Hash,
	outcomeData []byte,
) []*types.Log {
	t.Helper()
	deployment := definition.Events["AccountDeployed"]
	deploymentData, err := deployment.Inputs.NonIndexed().Pack(testAddress(103), common.Address{})
	if err != nil {
		t.Fatal(err)
	}
	outcome := definition.Events["UserOperationEvent"]
	return []*types.Log{
		{Address: entryPoint, Index: 0, Topics: []common.Hash{
			deployment.ID, userOpHash, common.BytesToHash(sender.Bytes()),
		}, Data: deploymentData},
		{Address: entryPoint, Index: 1, Topics: []common.Hash{
			outcome.ID, userOpHash, common.BytesToHash(sender.Bytes()), {},
		}, Data: outcomeData},
	}
}

func integrationUserOperationRegistry(t *testing.T, entryPoint common.Address) erc4337.Registry {
	t.Helper()
	registry, err := erc4337.NewRegistry(config.ERC4337Config{EntryPoints: []config.ERC4337EntryPointConfig{{
		Address: entryPoint.Hex(), Version: "0.9", FromBlock: 1,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func processUserOperationOutbox(t *testing.T, ctx context.Context, db *pgxpool.Pool, registry erc4337.Registry) {
	t.Helper()
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := enrich.NewOutboxDispatcher(db, queue, enrich.OutboxDispatcherOptions{
		Stages: []enrich.StageID{enrich.UserOperationStage},
	})
	if err != nil {
		t.Fatal(err)
	}
	for {
		result, dispatchErr := dispatcher.DispatchOne(ctx)
		if dispatchErr != nil {
			t.Fatal(dispatchErr)
		}
		if result.State == enrich.OutboxIdle {
			break
		}
		if result.State == enrich.OutboxRetry {
			t.Fatalf("UserOperation outbox retry: %+v", result)
		}
	}
	processor, err := enrich.NewPostgresUserOperationProcessor(db, registry)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{
		ID: "userop-integration", LeaseDuration: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	for idlePolls := 0; idlePolls < 3; {
		processed, processErr := worker.ProcessOne(ctx)
		if processErr != nil {
			t.Fatal(processErr)
		}
		if !processed {
			idlePolls++
			time.Sleep(10 * time.Millisecond)
			continue
		}
		idlePolls = 0
	}
}

func containsSearchKind(results []gen.SearchResult, kind gen.SearchResultKind) bool {
	for _, result := range results {
		if result.Kind == kind {
			return true
		}
	}
	return false
}

func TestERC4337BundleUsesOnlyItsOwnPublication(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	entryPoint := common.HexToAddress("0x433709009B8330FDa32311DF1C2AFA402eD8D009")
	registry := integrationUserOperationRegistry(t, entryPoint)
	genesis := testBundle(0, testHash(78101), common.Hash{}, testHash(78102), "userop-genesis")
	first := testBundle(1, testHash(78103), genesis.Block.Hash(), testHash(78104), "userop-gap")
	block := integrationUserOperationBundle(t, 2, first.Block.Hash(), []byte("bundle"), entryPoint, testAddress(103), testAddress(104), testHash(78105))
	if _, err = repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, first, block}); err != nil {
		t.Fatal(err)
	}
	processUserOperationOutbox(t, ctx, db, registry)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1, UserOperationRegistry: &registry})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	replay := func(bundle chainbundle.Bundle) {
		t.Helper()
		if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.UserOperationStage, ChainID: "1", BlockHash: bundle.Block.Hash(), BlockNumber: bundle.Block.NumberU64(), Replay: enrich.ReplaySource{Kind: "test", Key: "repair-userops"}}); err != nil {
			t.Fatal(err)
		}
	}
	txHash := block.Block.Transactions()[0].Hash().Hex()
	replay(first)
	global, err := reader.UserOperations(ctx, "", 25)
	if err != nil || global.Browsing == nil || global.Browsing.State != "partial" || len(global.Items) != 1 {
		t.Fatalf("global %+v %v", global, err)
	}
	page, err := reader.TransactionUserOperations(ctx, txHash, "", 25)
	if err != nil || page.Browsing == nil || page.Browsing.State != "complete" || page.CoverageStart != 2 || page.CoverageEnd != 2 ||
		page.Browsing.BlockHash != block.Block.Hash().Hex() || len(page.Items) != 1 {
		t.Fatalf("independent bundle %+v %v", page, err)
	}
	hash := page.Items[0].Hash
	hits, err := reader.Search(ctx, hash, 1)
	if err != nil || len(hits) != 1 || hits[0].Key != hash || hits[0].Source != gen.SearchResultSourceUserOperation {
		t.Fatalf("exact operation during unrelated gap %+v %v", hits, err)
	}
	revision := page.Browsing.Revision
	processUserOperationOutbox(t, ctx, db, registry)
	tip := testBundle(3, testHash(78108), block.Block.Hash(), testHash(78109), "userop-tip")
	commitCanonical(t, ctx, repo, tip)
	page, err = reader.TransactionUserOperations(ctx, txHash, "", 25)
	if err != nil || page.Browsing == nil || page.Browsing.Revision != revision || page.CoverageEnd != 2 {
		t.Fatalf("unrelated progress changed bundle %+v %v", page, err)
	}
	replay(block)
	if hits, err = reader.Search(ctx, hash, 1); !errors.Is(err, publicquery.ErrNotReady) || len(hits) != 0 {
		t.Fatalf("withdrawn operation %+v %v", hits, err)
	}
	page, err = reader.TransactionUserOperations(ctx, txHash, "", 25)
	if err != nil || page.Browsing == nil || page.Browsing.State != "pending" || len(page.Items) > 0 {
		t.Fatalf("replayed bundle %+v %v", page, err)
	}
}

func TestUserOperationPagesPinConnectedRange(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	entryPoint := common.HexToAddress("0x433709009B8330FDa32311DF1C2AFA402eD8D009")
	registry := integrationUserOperationRegistry(t, entryPoint)
	sender := testAddress(101)
	blocks := []chainbundle.Bundle{testBundle(0, testHash(78200), common.Hash{}, testHash(78210), "genesis")}
	for n := uint64(1); n <= 3; n++ {
		blocks = append(blocks, integrationUserOperationBundle(t, n, blocks[n-1].Block.Hash(), []byte{byte(n)}, entryPoint, sender, testAddress(110+n), testHash(78220+n)))
	}
	if _, err = repo.CommitCanonicalSegment(ctx, "1", blocks[2:]); err != nil {
		t.Fatal(err)
	}
	processUserOperationOutbox(t, ctx, db, registry)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1, UserOperationRegistry: &registry})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reader.BlockTransactions(ctx, "1", "", 10); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("pre-window block: %v", err)
	}
	pages := map[string]func(string) (publicquery.UserOperationPage, error){
		"global": func(cursor string) (publicquery.UserOperationPage, error) {
			return reader.UserOperations(ctx, cursor, 1)
		},
		"participant": func(cursor string) (publicquery.UserOperationPage, error) {
			return reader.AddressUserOperations(ctx, sender.Hex(), cursor, 1)
		},
	}
	cursors := map[string]string{}
	for name, read := range pages {
		first, err := read("")
		if err != nil || first.NextCursor == "" || first.Browsing.State != "partial" || len(first.Items) != 1 || first.Items[0].BlockNumber != "3" {
			t.Fatalf("%s first=%+v err=%v", name, first, err)
		}
		cursors[name] = first.NextCursor
	}
	prependHistory(t, ctx, repo, blocks[:2])
	processUserOperationOutbox(t, ctx, db, registry)
	for name, read := range pages {
		second, err := read(cursors[name])
		if err != nil || second.NextCursor != "" || second.CoverageStart != 2 || second.Browsing.State != "partial" || len(second.Items) != 1 || second.Items[0].BlockNumber != "2" {
			t.Errorf("%s after backfill=%+v err=%v", name, second, err)
		}
		fresh, err := read("")
		if err != nil || fresh.CoverageStart != 1 || fresh.Browsing.State != "complete" {
			t.Fatalf("%s fresh=%+v err=%v", name, fresh, err)
		}
		cursors[name] = fresh.NextCursor
	}
	watchLive(t, db)
	miss := testHash(78224).Hex()
	if _, err := reader.UserOperation(ctx, miss); !errors.Is(err, publicquery.ErrNotFound) {
		t.Fatalf("complete miss: %v", err)
	}
	execFixture(t, ctx, db, "UPDATE sync_runtime_status SET latest_number=5,ready=false,backfill_complete=false")
	checkGap := func(step string) {
		t.Helper()
		_, op := reader.UserOperation(ctx, miss)
		_, search := reader.Search(ctx, miss, 10)
		_, tx := reader.Transaction(ctx, miss)
		_, block := reader.Block(ctx, "4")
		_, _, page := reader.BlockTransactions(ctx, "4", "", 10)
		for name, got := range map[string]error{"operation": op, "search": search, "transaction": tx, "block": block, "block transactions": page} {
			if !errors.Is(got, publicquery.ErrNotReady) {
				t.Errorf("%s %s miss: %v", step, name, got)
			}
		}
		if _, err := reader.UserOperation(ctx, testHash(78222).Hex()); err != nil {
			t.Fatalf("%s known operation: %v", step, err)
		}
	}
	checkGap("lag")
	if err := dbgen.New(db).ExpireRestoredLeases(ctx); err != nil {
		t.Fatal(err)
	}
	checkGap("restored")
	status, err := events.NewPostgresStore(db, "1", events.PostgresOptions{})
	if err != nil {
		t.Fatal(err)
	}
	service := syncer.Service{ChainID: "1", Source: unavailableHead{&replicaHeadSource{}}, Repository: repo, Tracker: &syncer.Tracker{}, Status: status, Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err := service.Cycle(ctx); err == nil {
		t.Fatal("missing head accepted")
	}
	checkGap("failed first poll")
	watchLive(t, db)
	repaired, err := withIntegrationBlockRawField(blocks[2], "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	for name, read := range pages {
		if _, err = read(cursors[name]); !errors.Is(err, publicquery.ErrInvalidCursor) {
			t.Errorf("%s after repair: %v", name, err)
		}
	}

	other, err := withIntegrationBlockRawField(blocks[1], "providerNote", "withdraw earlier")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RefreshCanonical(ctx, "1", other, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		id := testHash(78222).Hex()
		if i == 0 {
			if _, err := reader.UserOperation(ctx, testHash(78221).Hex()); !errors.Is(err, publicquery.ErrNotReady) {
				t.Fatalf("earlier withdrawal: %v", err)
			}
		}
		if _, err := reader.UserOperation(ctx, id); !errors.Is(err, publicquery.ErrNotReady) {
			t.Errorf("withdrawn operation: %v", err)
		}
		if _, err := reader.Search(ctx, id, 10); !errors.Is(err, publicquery.ErrNotReady) {
			t.Errorf("withdrawn search: %v", err)
		}
		for name, read := range pages {
			page, err := read("")
			if err != nil || page.Browsing.State != "partial" {
				t.Errorf("%s expected partial: %+v err=%v", name, page, err)
			}
		}
		processUserOperationOutbox(t, ctx, db, registry)
		if _, err := reader.UserOperation(ctx, testHash(78221).Hex()); err != nil {
			t.Fatalf("earlier recovery: %v", err)
		}
		for name, read := range pages {
			if page, err := read(""); err != nil || page.Browsing.State != "complete" {
				t.Fatalf("%s after recovery: %+v err=%v", name, page, err)
			}
		}
		if _, err := reader.UserOperation(ctx, id); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err = repo.RefreshCanonical(ctx, "1", blocks[2], store.RefreshOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type unavailableHead struct{ *replicaHeadSource }

func (unavailableHead) ObserveHead(context.Context) (syncer.HeadObservation, error) {
	return syncer.HeadObservation{}, errors.New("head unavailable")
}
