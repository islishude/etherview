//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/config"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestReviewedHolderReleases(t *testing.T) {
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
	token, a, b := testAddress(180010), testAddress(180011), testAddress(180012)
	code := hexutil.Bytes{0x60, 0x01, 0x00}
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	appendBlock := func(parent chainbundle.Bundle, from, to common.Address) chainbundle.Bundle {
		t.Helper()
		block, err := newIntegrationBundle(integrationBundleOptions{Number: parent.Block.NumberU64() + 1, ParentHash: parent.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &token, Logs: []*types.Log{{
			Address: token, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)")), common.BytesToHash(from[:]), common.BytesToHash(to[:])}, Data: common.LeftPadBytes([]byte{7}, 32),
		}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
			t.Fatal(err)
		}
		return block
	}
	finalize := func(block chainbundle.Bundle) {
		t.Helper()
		ref := mustBlockRef(t, block)
		if err := repository.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis}); err != nil {
		t.Fatal(err)
	}
	one := appendBlock(genesis, common.Address{}, a)
	two := appendBlock(one, a, b)
	three := appendBlock(two, b, a)
	rule := config.HolderRule{ChainID: 1, Token: token, RuntimeCodeHash: crypto.Keccak256Hash(code), Review: "direct-token", InitialHolders: []common.Address{b}}
	pub := enrich.HolderPublisher{DB: db, ChainID: 1, Rules: []config.HolderRule{rule}, PollInterval: time.Millisecond, LeaseDuration: time.Minute}
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if worked, err := pub.Step(ctx); worked || err != nil {
		t.Fatalf("published before finality: %t %v", worked, err)
	}
	finalize(one)
	reader, err := catalog.NewPostgres(newMigratedPostgres(t), catalog.Options{PositionDB: db})
	if err != nil {
		t.Fatal(err)
	}
	request := catalog.TokenHolderRequest{ChainID: "1", TokenAddress: token.Hex(), Limit: 1}
	if _, err := reader.TokenHolderCount(ctx, "1", a.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("unregistered %v", err)
	}
	for range 2 {
		if _, err := pub.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("pending inputs %v", err)
	}
	// Only the reviewed initial distribution discloses B at the first target.
	state := &holderIntegrationState{token: token, code: code, supply: big.NewInt(10), byHash: map[common.Hash]map[common.Address]*big.Int{
		one.Block.Hash():   {a: big.NewInt(7), b: big.NewInt(3)},
		two.Block.Hash():   {a: big.NewInt(0), b: big.NewInt(10)},
		three.Block.Hash(): {a: big.NewInt(9), b: big.NewInt(0)},
	}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "holder-state", Client: newIntegrationRPCClient(t, "eth", state), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	startExactCollector(t, db, pool, "1")
	drain := func(number int, expected string) {
		t.Helper()
		for {
			if _, err := pub.Step(ctx); err != nil {
				t.Fatal(err)
			}
			var status string
			if err := db.QueryRow(ctx, `SELECT COALESCE((SELECT state FROM erc20_holder_snapshots WHERE block_number=$1 ORDER BY id DESC LIMIT 1),'')`, number).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status == expected {
				return
			}
			if status == "failed" || status == "published" {
				t.Fatalf("block %d got %s want %s", number, status, expected)
			}
			time.Sleep(time.Millisecond)
		}
	}
	drain(1, "published")
	page, err := reader.TokenHolders(ctx, request)
	if err != nil || len(page.Items) != 1 || page.Items[0].Balance != "7" || page.NextCursor == "" || page.Summary.HolderCount != "2" || page.Summary.ObservedBlockNumber != "1" {
		t.Fatalf("initial page %+v %v", page, err)
	}
	for _, mutation := range []string{
		`UPDATE erc20_holder_balances SET balance=8 WHERE release_id=$1`,
		`DELETE FROM erc20_holder_balances WHERE release_id=$1`,
		`INSERT INTO erc20_holder_balances (release_id,holder_address,balance) VALUES ($1,decode(repeat('ef',20),'hex'),1)`,
		`UPDATE erc20_holder_snapshots SET holder_count=7 WHERE id=$1`,
	} {
		_, err := db.Exec(ctx, mutation, page.Summary.ReleaseID)
		var constraint *pgconn.PgError
		if !errors.As(err, &constraint) || constraint.Code != "23000" {
			t.Fatalf("published mutation %q: %v", mutation, err)
		}
	}
	latest := func() catalog.TokenHolderSummary {
		t.Helper()
		summary, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0)
		if err != nil {
			t.Fatal(err)
		}
		return summary
	}
	if got := latest(); got != page.Summary {
		t.Fatalf("first list and count use different releases: %+v and %+v", page.Summary, got)
	}
	// New finality does not steal the version selected by an earlier page.
	request.Cursor = page.NextCursor
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_rules`, 1)
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	reindex, err := maintenance.NewReindexExecutor("1", repository, queue)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func(target chainbundle.Bundle) maintenance.Request {
		t.Helper()
		request := maintenance.Request{ChainID: "1", Operation: maintenance.OperationReindex, Stage: "holder", ToBlock: target.Block.NumberU64(), AllowFinalized: true, Reason: "allocation audit"}
		err := db.QueryRow(ctx, `INSERT INTO repair_requests(chain_id,operation,stage,from_block,to_block,allow_finalized,reason,status,started_at)
			VALUES(1,'reindex','holder',0,$1,true,'allocation audit','running',now()) RETURNING id`, request.ToBlock).Scan(&request.ID)
		if err != nil {
			t.Fatal(err)
		}
		return request
	}
	replay := refresh(two)
	if err := reindex.Reindex(ctx, replay); err == nil {
		t.Fatal("accepted unconfirmed input range")
	}
	finalize(two)
	for _, r := range []maintenance.Request{refresh(two), replay} {
		if err := reindex.Reindex(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pub.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if latest() != page.Summary {
		t.Fatal("unpublished page displaced the prior release")
	}
	drain(2, "published")
	current := latest()
	if current.HolderCount != "1" || current.ObservedBlockNumber != "2" {
		t.Fatalf("zero balance %+v", current)
	}
	members, err := reader.TokenHolders(ctx, catalog.TokenHolderRequest{ChainID: "1", TokenAddress: token.Hex(), Limit: 2})
	if err != nil || members.Summary != current || len(members.Items) != 1 || members.Items[0].HolderAddress != b.Hex() || members.Items[0].Balance != "10" {
		t.Fatalf("current members %+v err=%v", members, err)
	}
	selected, err := reader.TokenHolderCount(ctx, "1", token.Hex(), page.Summary.ReleaseID)
	if err != nil || selected != page.Summary {
		t.Fatalf("pinned count %+v %v", selected, err)
	}
	pinned := request
	pinned.Cursor = ""
	pinned.ReleaseID = selected.ReleaseID
	first, err := reader.TokenHolders(ctx, pinned)
	if err != nil || first.Summary != selected || first.NextCursor != request.Cursor {
		t.Fatalf("pinned list %+v %v", first, err)
	}
	pinned.Cursor, pinned.ReleaseID = request.Cursor, current.ReleaseID
	if _, err := reader.TokenHolders(ctx, pinned); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("mixed releases %v", err)
	}
	old, err := reader.TokenHolders(ctx, request)
	if err != nil || len(old.Items) != 1 || old.Items[0].Balance != "3" || old.NextCursor != "" || old.Summary != page.Summary {
		t.Fatalf("retained cursor %+v %v", old, err)
	}
	if err := reindex.Reindex(ctx, replay); err != nil {
		t.Fatal(err)
	}
	if worked, err := pub.Step(ctx); err != nil || worked {
		t.Fatalf("duplicate refresh %t %v", worked, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM repair_requests WHERE holder_refresh_at IS NOT NULL`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups WHERE consumer LIKE 'holder/%'`, 0)
	finalize(three)
	if worked, err := pub.Step(ctx); err != nil || worked {
		t.Fatalf("did not coalesce transfers %t %v", worked, err)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET updated_at=now()-interval '6 minutes' WHERE id=$1`, current.ReleaseID)
	drain(3, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE last_error='holder_supply_mismatch' AND base_release_id IS NOT NULL`, 1)
	if latest() != current {
		t.Fatal("failed supply displaced a valid release")
	}
	repair := func(block chainbundle.Bundle) {
		t.Helper()
		if err := repository.RefreshCanonical(ctx, "1", block, store.RefreshOptions{AllowFinalized: true}); err != nil {
			t.Fatal(err)
		}
	}
	repair(two)
	if latest() != page.Summary {
		t.Fatal("unaffected release was withdrawn")
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), current.ReleaseID); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("withdrawn count %v", err)
	}
	repair(one)
	if _, err := reader.TokenHolders(ctx, request); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("withdrew cursor %v", err)
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("missing history %v", err)
	}
	pub.Rules[0].RuntimeCodeHash = testHash(9)
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pub.Step(ctx); err != nil {
		t.Fatal(err)
	}
	drain(3, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE last_error='holder_code_mismatch'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='holder'`, 0)
}

func TestReviewedHolderRecovery(t *testing.T) {
	t.Run("same endpoint", func(t *testing.T) { runHolderRecovery(t, false, false) })
	t.Run("replacement endpoint", func(t *testing.T) { runHolderRecovery(t, true, false) })
	t.Run("supply conflict", func(t *testing.T) { runHolderRecovery(t, false, true) })
}

func runHolderRecovery(t *testing.T, replace, conflict bool) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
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
	token := testAddress(180020)
	code := hexutil.Bytes{0x60, 0x02}
	members := make(map[common.Address]*big.Int)
	topic := crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))
	// The last log on a second page is the only disclosure of member 201.
	logs := make([]*types.Log, 513)
	for i := range logs {
		a := testAddress(uint64(1 + i%200))
		if i == 512 {
			a = testAddress(201)
		}
		members[a] = big.NewInt(1)
		logs[i] = &types.Log{Address: token, Topics: []common.Hash{topic, {}, common.BytesToHash(a[:])}, Data: make([]byte, 32)}
	}
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &token, Logs: logs}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	ref := mustBlockRef(t, block)
	if err := repo.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
		t.Fatal(err)
	}
	rule := config.HolderRule{ChainID: 1, Token: token, RuntimeCodeHash: crypto.Keccak256Hash(code), Review: "first"}
	pub := enrich.HolderPublisher{DB: db, ChainID: 1, Rules: []config.HolderRule{rule}, PollInterval: time.Microsecond, LeaseDuration: time.Minute}
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	step := func() {
		t.Helper()
		if worked, err := pub.Step(ctx); err != nil || !worked {
			t.Fatalf("step worked=%t error=%v", worked, err)
		}
	}
	step()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_balances`, 200)
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	step()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_balances`, 201)
	q := dbgen.New(db)
	chain := dbaccess.NumericFromUint64(1)
	old, err := q.HolderClaim(ctx, 60000, chain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.HolderClaim(ctx, 60000, chain); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("concurrent claim %v", err)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET due_at=now()-interval '1 second' WHERE id=$1`, old.ID)
	step()
	if _, err := q.HolderStateInputGroup(ctx, old.ID, old.ClaimToken); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale input %v", err)
	}
	if _, err := q.HolderPublish(ctx, old.ID, old.ClaimToken); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale publish %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 202)
	// An updated review cancels in-flight acquisition, even for unchanged code.
	pub.Rules[0].Review = "second"
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='withdrawn'`, 1)
	step()
	step()
	step()
	state := &holderIntegrationState{token: token, code: code, supply: big.NewInt(201), byHash: map[common.Hash]map[common.Address]*big.Int{block.Block.Hash(): members}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "holder-restart", Client: newIntegrationRPCClient(t, "eth", state), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	stop := startExactCollector(t, db, pool, "1")
	waitExactInputs(t, db, 202)
	step()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='balances' AND holder_count=200`, 1)
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("partial page published %v", err)
	}
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	checkReads := func(balances uint64) {
		t.Helper()
		got := state.balanceReads.Swap(0)
		t.Logf("archive RPC reads: code=%d supply=%d balance=%d", state.codeReads.Swap(0), state.supplyReads.Swap(0), got)
		if got != balances {
			t.Fatalf("balanceOf calls = %d, want %d", got, balances)
		}
	}
	checkReads(200)
	if replace {
		stop()
		replacement, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "holder-new", Client: newIntegrationRPCClient(t, "eth", state), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
		if err != nil {
			t.Fatal(err)
		}
		startExactCollector(t, db, replacement, "1")
	}
	// An archive outage leaves a complete discovery pass and 200 proven
	// balances. A retry at this exact attachment needs only the last member.
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET state='failed',last_error='holder_state_unavailable',
	updated_at=now()-interval '6 minutes' WHERE state='balances'`)
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET updated_at=now()-interval '8 days' WHERE state='failed'`)
	cleanup := func(want int64) {
		t.Helper()
		n, err := q.HolderCleanupFailed(ctx, chain)
		if err != nil || n != want {
			t.Fatalf("removed %d failed members, want %d: %v", n, want, err)
		}
	}
	cleanup(0)
	step()
	cleanup(0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots s JOIN erc20_holder_snapshots p ON p.id=s.base_release_id
	 WHERE s.state='balances' AND s.reused_count=200 AND s.endpoint=p.endpoint AND s.scan_number=s.block_number+1`, 1)
	if conflict {
		stop()
		state.supply = big.NewInt(202)
		stop = startExactCollector(t, db, pool, "1")
	}
	step()
	waitExactInputs(t, db, 3)
	step()
	checkReads(1)
	if conflict {
		assertRowCount(t, ctx, db, "SELECT count(*) FROM erc20_holder_snapshots WHERE state='failed' AND last_error='holder_supply_conflict' AND reused_count=200", 1)
		assertRowCount(t, ctx, db, "SELECT count(*) FROM erc20_holder_snapshots WHERE state='published'", 0)
		stop()
		state.supply = big.NewInt(201)
		startExactCollector(t, db, pool, "1")
		execFixture(t, ctx, db, "UPDATE erc20_holder_snapshots SET updated_at=now()-interval '6 minutes' WHERE last_error='holder_supply_conflict'")
	}
	if replace {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE last_error='holder_endpoint_changed' AND state='failed' AND reused_count=200`, 1)
	}
	if replace || conflict {
		step()
		step()
		waitExactInputs(t, db, 202)
		step()
		step()
		waitExactInputs(t, db, 3)
		step()
		checkReads(201)
		var selected string
		if err := db.QueryRow(ctx, "SELECT endpoint FROM erc20_holder_snapshots WHERE state='published' AND reused_count=0 AND holder_count=201").Scan(&selected); err != nil || selected != map[bool]string{true: "holder-new", false: "holder-restart"}[replace] {
			t.Fatal(selected, err)
		}
	}
	t.Logf("201 balances plus code and supply across two pages, local RPC and PostgreSQL: %s", time.Since(started))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups WHERE consumer LIKE 'holder/%'`, 0)
	current, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0)
	if err != nil || current.HolderCount != "201" || current.TotalSupply != "201" {
		t.Fatalf("resume %+v %v", current, err)
	}
	cleanup(201)
	cleanup(0)
	if replace || conflict {
		return
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='failed' AND holder_count=200`, 1)
	// A correction to the common source block fences the entire release.
	// Reacquire the two pages at the same block hash under the new revision.
	started = time.Now()
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{AllowFinalized: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), current.ReleaseID); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("corrected release remained readable: %v", err)
	}
	invalidated := time.Since(started)
	step()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='scan' AND base_release_id IS NULL AND reused_count=0`, 1)
	step()
	step()
	waitExactInputs(t, db, 202)
	step()
	step()
	waitExactInputs(t, db, 3)
	step()
	next, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0)
	if err != nil || next.ReleaseID == current.ReleaseID || next.HolderCount != "201" || next.TotalSupply != "201" {
		t.Fatalf("corrected release %+v %v", next, err)
	}
	var retained int
	var bytes int64
	if err := db.QueryRow(ctx, `SELECT count(*),sum(pg_column_size(b)) FROM erc20_holder_balances b WHERE release_id=$1`, current.ReleaseID).Scan(&retained, &bytes); err != nil {
		t.Fatal(err)
	}
	checkReads(201)
	t.Logf("same-hash correction invalidated in %s, rebuilt in %s total, retained %d rows (%d tuple bytes)", invalidated, time.Since(started), retained, bytes)
	pub.Rules = nil
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("revoked %v", err)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET updated_at=now()-interval '8 days' WHERE state='withdrawn'`)
	for {
		n, err := q.HolderCleanupFailed(ctx, chain)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_balances b JOIN erc20_holder_snapshots s ON s.id=b.release_id WHERE s.published_at IS NULL`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_balances b JOIN erc20_holder_snapshots s ON s.id=b.release_id WHERE s.published_at IS NOT NULL`, 402)
}

type holderIntegrationState struct {
	codeReads, balanceReads, supplyReads atomic.Uint64
	token                                common.Address
	code                                 hexutil.Bytes
	supply                               *big.Int
	byHash                               map[common.Hash]map[common.Address]*big.Int
}

func (state *holderIntegrationState) GetCode(_ context.Context, token common.Address, selector rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	if token != state.token || !selector.RequireCanonical || selector.BlockHash == nil || state.byHash[*selector.BlockHash] == nil {
		return nil, errors.New("unbound runtime code")
	}
	state.codeReads.Add(1)
	return state.code, nil
}

func (state *holderIntegrationState) Call(
	_ context.Context,
	request map[string]any,
	selector rpc.BlockNumberOrHash,
) (hexutil.Bytes, error) {

	if selector.BlockHash == nil || !selector.RequireCanonical {
		return nil, errors.New("holder fixture requires canonical block hash")
	}
	target, ok := request["to"].(string)
	if !ok || common.HexToAddress(target) != state.token {
		return nil, errors.New("holder fixture token mismatch")
	}
	dataText, ok := request["data"].(string)
	if !ok {
		return nil, errors.New("holder fixture calldata is not hexadecimal")
	}
	data, err := hexutil.Decode(dataText)
	if err != nil {
		return nil, err
	}
	value := state.supply
	if len(data) == 36 && fmt.Sprintf("%x", data[:4]) == "70a08231" {
		state.balanceReads.Add(1)
		value = state.byHash[*selector.BlockHash][common.BytesToAddress(data[16:])]
	} else if len(data) != 4 || fmt.Sprintf("%x", data) != "18160ddd" {
		return nil, errors.New("holder fixture selector is unsupported")
	} else {
		state.supplyReads.Add(1)
	}
	if value == nil {
		return nil, errors.New("holder fixture balance is missing")
	}
	result := make([]byte, 32)
	value.FillBytes(result)
	return result, nil
}

func TestReviewedHolderCoverageAndEmptySupply(t *testing.T) {
	for _, amount := range []int64{0, 9} {
		t.Run(strconv.FormatInt(amount, 10), func(t *testing.T) { runHolderWithoutTransfers(t, amount) })
	}
}
func runHolderWithoutTransfers(t *testing.T, amount int64) {
	count := "0"
	var initial []common.Address
	if amount > 0 {
		count = "1"
		initial = []common.Address{testAddress(755)}
	}
	supply := strconv.FormatInt(amount, 10)
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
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
	token, invalid := testAddress(98), testAddress(99)
	code := hexutil.Bytes{0x60, 0x01}
	malformed := &types.Log{Address: invalid, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)")), {}, {}}, Data: []byte{0x01}}
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &invalid, Logs: []*types.Log{malformed}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	ref := mustBlockRef(t, block)
	if err := repo.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
		t.Fatal(err)
	}
	pub := enrich.HolderPublisher{DB: db, ChainID: 1, PollInterval: time.Millisecond, LeaseDuration: time.Minute}
	for _, a := range []common.Address{invalid, token} {
		pub.Rules = append(pub.Rules, config.HolderRule{ChainID: 1, Token: a, RuntimeCodeHash: crypto.Keccak256Hash(code), Review: "empty", InitialHolders: initial})
	}
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if worked, err := pub.Step(ctx); worked || err != nil {
		t.Fatalf("missing genesis %t %v", worked, err)
	}
	prependHistory(t, ctx, repo, []chainbundle.Bundle{genesis})
	state := &holderIntegrationState{token: token, code: code, supply: big.NewInt(amount), byHash: map[common.Hash]map[common.Address]*big.Int{block.Block.Hash(): {testAddress(755): big.NewInt(amount)}}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "holder-empty", Client: newIntegrationRPCClient(t, "eth", state), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	startExactCollector(t, db, pool, "1")
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if amount > 0 {
		// Hold the transaction after it has written the complete release and
		// retired its input group. Both changes must roll back together.
		pub.LeaseDuration = time.Second
		execFixture(t, ctx, db, `CREATE FUNCTION stall_holder() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN PERFORM pg_sleep_until(OLD.due_at); RETURN NEW; END $$`)
		execFixture(t, ctx, db, `CREATE TRIGGER stall_holder AFTER UPDATE OF state ON erc20_holder_snapshots
			FOR EACH ROW WHEN (NEW.state='published') EXECUTE FUNCTION stall_holder()`)
		for {
			_, err := pub.Step(ctx)
			if err != nil {
				if err.Error() != "holder_claim_lost" {
					t.Fatal(err)
				}
				break
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='published'`, 0)
			time.Sleep(time.Millisecond)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots s JOIN state_input_groups g
			ON g.consumer='holder/' || s.id::text WHERE s.state='balances' AND s.due_at<=clock_timestamp() AND s.published_at IS NULL`, 1)
		if _, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
			t.Fatalf("expired holder publication became visible: %v", err)
		}
		execFixture(t, ctx, db, `DROP TRIGGER stall_holder ON erc20_holder_snapshots`)
		pub.LeaseDuration = time.Minute
	}
	for {
		if _, err := pub.Step(ctx); err != nil {
			t.Fatal(err)
		}
		page, err := reader.TokenHolders(ctx, catalog.TokenHolderRequest{ChainID: "1", TokenAddress: token.Hex(), Limit: 1})
		if errors.Is(err, catalog.ErrUnavailable) {
			time.Sleep(time.Millisecond)
			continue
		}
		if err != nil || page.Summary.HolderCount != count || page.Summary.TotalSupply != supply || len(page.Items) != len(initial) || page.NextCursor != "" {
			t.Fatalf("allocation without transfers %+v %v", page, err)
		}
		asset, err := reader.TokenContract(ctx, "1", token.Hex())
		if err != nil || asset.Standard != "erc20" || asset.TotalSupply == nil || *asset.TotalSupply != supply {
			t.Fatalf("reviewed token without transfer logs %+v %v", asset, err)
		}
		break
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='failed' AND last_error='holder_event_invalid'`, 1)
	if _, err := reader.TokenHolderCount(ctx, "1", invalid.Hex(), 0); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("invalid event %v", err)
	}
	quiet, err := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: block.Block.Hash()})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, quiet)
	ref = mustBlockRef(t, quiet)
	if err := repo.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET updated_at=now()-interval '6 minutes' WHERE state='published'`)
	if worked, err := pub.Step(ctx); err != nil || worked {
		t.Fatalf("rebuilt an unchanged release %t %v", worked, err)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET updated_at=now()-interval '25 hours' WHERE state='published'`)
	if worked, err := pub.Step(ctx); err != nil || !worked {
		t.Fatalf("missed periodic audit %t %v", worked, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM erc20_holder_snapshots WHERE state='balances' AND block_number=2 AND scan_number=2`, 1)
}

// The initial allocation may span several discovery pages. Retiring
// its rule mid-copy must still allow an idle worker to drain the backlog.
func TestHolderSegmentedSeedAndRetiredCleanup(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, err := watchRepository(t, db)
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, genesis)
	watchFinalize(t, db, repo, genesis)
	rule := config.HolderRule{ChainID: 1, Token: testAddress(33), RuntimeCodeHash: crypto.Keccak256Hash([]byte{1}), Review: "seed"}
	for i := 1; i <= 1537; i++ {
		rule.InitialHolders = append(rule.InitialHolders, common.BigToAddress(big.NewInt(int64(i))))
	}
	pub := enrich.HolderPublisher{DB: db, ChainID: 1, Rules: []config.HolderRule{rule}, LeaseDuration: time.Minute, PollInterval: time.Millisecond}
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{512, 1024, 1536, 1537} {
		if worked, err := pub.Step(ctx); err != nil || !worked {
			t.Fatalf("seed %d: %v", n, err)
		}
		assertRowCount(t, ctx, db, "SELECT count(*) FROM erc20_holder_balances", n)
	}
	assertRowCount(t, ctx, db, "SELECT count(*) FROM erc20_holder_snapshots WHERE state='balances'", 1)
	pub.Rules = nil
	if err := pub.Register(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "UPDATE erc20_holder_snapshots SET updated_at=now()-interval '8 days'")
	run, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- pub.Run(run) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for {
		var empty bool
		if err := db.QueryRow(run, "SELECT NOT EXISTS(SELECT FROM erc20_holder_balances)").Scan(&empty); err != nil {
			t.Fatal(err)
		}
		if empty {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestReviewedHolderReadPlans(t *testing.T) {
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
	token := testAddress(123)
	execFixture(t, ctx, db, `INSERT INTO erc20_holder_rules(chain_id,token_address,code_hash,review,initial_holders) VALUES(1,$1,$2,'read plan','{}')`, token.Bytes(), genesis.Block.Hash().Bytes())
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	core, err := query.NewPostgresReader(db, query.Options{ChainID: 1, LatestBlock: func(context.Context) (uint64, error) { return 0, nil }})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(httpapi.Options{Config: config.Default(), Reader: core, Catalog: reader})
	if err != nil {
		t.Fatal(err)
	}
	plan := func(name string, args ...any) string {
		t.Helper()
		rows, err := db.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+testpgx.Statement(name), args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s\n%s", name, strings.Join(lines, "\n"))
		return strings.Join(lines, "\n")
	}
	for _, n := range []int{1, 8191} {
		execFixture(t, ctx, db, `INSERT INTO erc20_holder_snapshots(rule_id,chain_id,block_number,block_hash,attachment,bundle_revision,state,endpoint,holder_count,balance_sum,total_supply)
			SELECT r.id,c.chain_id,c.number,c.block_hash,c.attachment,c.bundle_revision,'published','plan',0,0,0
			FROM erc20_holder_rules r JOIN canonical_blocks c ON c.chain_id=r.chain_id CROSS JOIN generate_series(1,$1::int)`, n)
		if n > 1 {
			execFixture(t, ctx, db, `INSERT INTO erc20_holder_snapshots(rule_id,chain_id,block_number,block_hash,attachment,bundle_revision,state,endpoint)
				SELECT r.id,c.chain_id,c.number,c.block_hash,c.attachment,c.bundle_revision,'balances','plan'
				FROM erc20_holder_rules r JOIN canonical_blocks c ON c.chain_id=r.chain_id`)
			execFixture(t, ctx, db, `INSERT INTO erc20_holder_balances(release_id,holder_address,balance)
				SELECT s.id,decode(lpad(to_hex(i),40,'0'),'hex'),1 FROM erc20_holder_snapshots s CROSS JOIN generate_series(1,20000) i WHERE s.state='balances'`)
			execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET state='published',holder_count=20000,balance_sum=20000,total_supply=20000 WHERE state='balances'`)
		}
		execFixture(t, ctx, db, "ANALYZE erc20_holder_snapshots")
		summary, err := reader.TokenHolderCount(ctx, "1", token.Hex(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			execFixture(t, ctx, db, "ANALYZE erc20_holder_balances")
			for _, after := range []uint64{0, 19000} {
				page := plan("CatalogHolderPage", summary.ReleaseID, testAddress(after).Bytes(), 51)
				if strings.Contains(page, "Seq Scan") || strings.Contains(page, "Sort ") || !strings.Contains(page, "holder_address >") {
					t.Fatalf("page scans the release: %s", page)
				}
			}
		}
		// Exercise the native handler as well as its plan. Timings are
		// diagnostics only. Assertions concern the access path and release.
		want := "0"
		if n > 1 {
			want = "20000"
		}
		path := "/api/v1/tokens/" + token.Hex() + "/holders/count"
		var samples [25]time.Duration
		for i := range samples {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			started := time.Now()
			handler.ServeHTTP(rec, req)
			samples[i] = time.Since(started)
			var response gen.TokenHolderCountResponse
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Data.HolderCount != want || response.Meta.ReleaseId != strconv.FormatInt(summary.ReleaseID, 10) {
				t.Fatalf("count HTTP %d %s", rec.Code, rec.Body)
			}
		}
		slices.Sort(samples[:])
		t.Logf("GET %s with %s members, 25 in-process samples, median %s", path, want, samples[len(samples)/2])
		count := plan("CatalogHolderReadSnapshot", "1", token.Bytes())
		for _, unrelated := range []string{"canonical_blocks", "durable_jobs", "erc20_holder_balances", "core_coverage_ranges"} {
			if strings.Contains(count, unrelated) {
				t.Fatalf("count depends on %s", unrelated)
			}
		}
		if n > 1 && !strings.Contains(count, "erc20_holder_current") {
			t.Fatalf("count scans release history: %s", count)
		}
	}
}
