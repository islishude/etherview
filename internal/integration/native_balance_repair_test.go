//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Interpose on the actual PostgreSQL commit so the competing reader sees
// precisely the state between the lease CAS and visibility of its effects.
type balanceCommitDB struct {
	dbaccess.Database
	commit func(context.Context, pgx.Tx) error
}
type balanceCommitTx struct {
	pgx.Tx
	owner *balanceCommitDB
}

func (d *balanceCommitDB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.Database.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &balanceCommitTx{Tx: tx, owner: d}, nil
}
func (tx *balanceCommitTx) Commit(ctx context.Context) error { return tx.owner.commit(ctx, tx.Tx) }

func TestNativeBalanceAuditedCorrection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db := newMigratedPostgres(t)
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
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Amsterdam: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	q, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	faults := &balanceCommitDB{Database: db}
	faultQueue, err := enrich.NewPostgresJobQueue(faults)
	if err != nil {
		t.Fatal(err)
	}
	processor, err := enrich.NewPostgresNativeBalanceProcessor(faults, false)
	if err != nil {
		t.Fatal(err)
	}
	worker := balanceTestWorker(t, db, q, false)
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
	a, b, c := testAddress(61), testAddress(62), testAddress(63)
	member := func(addr common.Address, n byte) []byte {
		return append(addr.Bytes(), common.LeftPadBytes([]byte{n}, 32)...)
	}
	pair := func(n byte) []byte { return append(member(a, n), member(b, 9)...) }
	start := func(key string) { t.Helper(); enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, key) }
	claim := func() enrich.Lease {
		t.Helper()
		lease, ok, err := q.Claim(ctx, "balance", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim=%t err=%v", ok, err)
		}
		return lease
	}
	ready := func(body []byte) enrich.Lease {
		t.Helper()
		processOne(t, ctx, worker)
		execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready',observations=$1`, body)
		execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE status='queued'`)
		return claim()
	}
	// Check all authoritative identities in one other-connection snapshot.
	visible := func(generation uint64) {
		t.Helper()
		assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances p
    JOIN native_balance_observations o USING(chain_id,block_number,block_hash)
    JOIN browsing_blocks b USING(chain_id,block_number)
    JOIN block_journals j ON j.block_hash=p.block_hash AND j.stage='native_balance@2'
    JOIN durable_stage_publications l ON l.job_id=p.durable_job_id AND l.job_generation=p.job_generation
    WHERE o.indexed_generation=p.job_generation AND p.job_generation=$1 AND j.job_generation=p.job_generation
     AND b.stage='native_balance' AND b.complete`, 2, generation)
	}
	committed := 0
	faultQueue.BalanceCommitted = func(uint64, string, string) { committed++ }
	lostReply := func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return errors.New("connection lost after commit")
	}
	publish := func(lease enrich.Lease) {
		t.Helper()
		if _, err := processor.ProcessLease(ctx, lease, faultQueue); err != nil {
			t.Fatal(err)
		}
	}
	start("first")
	first := ready(pair(43))
	faults.commit = func(ctx context.Context, tx pgx.Tx) error {
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations`, 0)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
		assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_stage_publications WHERE stage='native_balance'`, 0)
		return lostReply(ctx, tx)
	}
	publish(first)
	visible(first.Job.Generation)
	start("refresh")
	next := ready(pair(43))
	faults.commit = func(ctx context.Context, tx pgx.Tx) error { visible(first.Job.Generation); return tx.Commit(ctx) }
	publish(next)
	visible(next.Job.Generation)

	faults.commit = lostReply
	reindex := func(id int64) {
		t.Helper()
		// Reconstruct the executor on each call to model maintenance reclaim.
		executor, err := maintenance.NewReindexExecutor("1", repo, q)
		if err != nil {
			t.Fatal(err)
		}
		if err := executor.Reindex(ctx, maintenance.Request{ID: id, Operation: maintenance.OperationReindex, Stage: "native_balance", ChainID: "1", FromBlock: 1, ToBlock: 1, Reason: "check conflicting evidence"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, body := range [][]byte{member(a, 43), append(pair(43), member(c, 12)...)} {
		start([]string{"missing", "extra"}[i])
		// Reclaim the same range request after its already busy block
		// has developed a conflict. Only a new request can grant repair.
		busyID := int64(100 + i)
		if i == 0 {
			reindex(busyID)
		}
		active := ready(body)
		if i == 1 {
			reindex(busyID)
		}
		publish(active)
		reindex(busyID)
		assertJobStatus(t, ctx, db, active.Job.ID, "failed")
		assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='membership' AND repair_generation IS NULL`, 1)
		reindex(int64(10 + i))
		repair := ready(pair(43))
		publish(repair)
		visible(repair.Job.Generation)
	}
	// A later exact read must also withdraw the index, including for unrelated
	// carry-forward queries. A contradictory or missing repair stays quarantined.
	// Replay can be holding the job row while a late writer owns the
	// canonical row. The job's identity must remain referenceable by FK.
	held, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	jobID, err := strconv.ParseInt(first.Job.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbgen.New(held).EnrichLegacySelectReplayTargetByID(ctx, jobID); err != nil {
		t.Fatal(err)
	}
	if err := cache.Save(ctx, ref, map[common.Address]string{a: "42", c: "15"}); !errors.Is(err, state.ErrNativeBalanceIntegrity) {
		t.Fatalf("late exact conflict: %v", err)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	if got, err := cache.Read(ctx, ref, []common.Address{a, b, c}); err != nil || len(got) != 1 || got[c] != "15" {
		t.Fatalf("quarantine: %v %v", got, err)
	}
	reindex(20)
	bad := ready(pair(43))
	result, err := processor.ProcessLease(ctx, bad, faultQueue)
	if err != nil || result.State != enrich.ResultFailed || result.Error != "balance_repair_incomplete" {
		t.Fatalf("contradictory repair result=%+v err=%v", result, err)
	}
	reindex(20)
	assertJobStatus(t, ctx, db, bad.Job.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_job_replay_requests WHERE source_kind='native-balance-repair' AND source_key='20'`, 1)
	start("automatic")
	processOne(t, ctx, worker)
	execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready',observations=$1`, pair(42))
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE status='queued'`)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE balance=43`, 1)
	reindex(21)
	corrected := ready(pair(42))
	stop := errors.New("stop before commit")
	faults.commit = func(context.Context, pgx.Tx) error { return stop }
	if _, err := processor.ProcessLease(ctx, corrected, faultQueue); !errors.Is(err, stop) {
		t.Fatalf("rollback: %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE balance=43`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 1)
	faults.commit = lostReply
	publish(corrected)
	visible(corrected.Job.Generation)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements WHERE balance=43 AND repair_generation=$1`, 1, corrected.Job.Generation)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE balance=42 AND rpc_exact`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)

	// A same-hash withdrawal can also precede any dispute. A fresh explicit
	// request may replace the withdrawn index-only member, never the exact one.
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
	// A repaired revision must be dispatched before it can publish.
	assertRowCount(t, ctx, db, `SELECT count(*) FROM transactional_outbox WHERE published_at IS NULL`, 1)
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now() WHERE published_at IS NULL`)
	reindex(22)
	rebuilt := ready(append(member(a, 42), member(b, 10)...))
	publish(rebuilt)
	visible(rebuilt.Job.Generation)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements
	     WHERE address=$1 AND balance=9 AND retired_generation=$2 AND repair_generation=$3`,
		1, b.Bytes(), corrected.Job.Generation, rebuilt.Job.Generation)
	if got, err := cache.Read(ctx, ref, []common.Address{a, b}); err != nil || got[a] != "42" || got[b] != "10" {
		t.Fatalf("rebuilt observations: %v %v", got, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND rpc_exact`, 1, a.Bytes())

	// Confirm exhausted and terminal retry outcomes by immutable identity too.
	for _, key := range []string{"retry", "expire"} {
		start(key)
		lease := claim()
		execFixture(t, ctx, db, `UPDATE durable_jobs SET max_attempts=attempts WHERE id=$1`, lease.Job.ID)
		if key == "retry" {
			if err := faultQueue.Retry(ctx, lease, enrich.Retry{Reason: "acquisition_failed"}); err != nil {
				t.Fatal(err)
			}
		} else {
			execFixture(t, ctx, db, `UPDATE durable_jobs SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, lease.Job.ID)
			if _, ok, err := faultQueue.Claim(ctx, "reap", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute); err != nil || ok {
				t.Fatalf("reap: %t, %v", ok, err)
			}
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_stage_publications WHERE job_id=$1 AND job_generation=$2 AND state='failed'`, 1, lease.Job.ID, lease.Job.Generation)
		visible(rebuilt.Job.Generation)
	}
	if committed != 11 {
		t.Fatalf("confirmed terminal events %d", committed)
	}
}

// First Diff publication after a disabled period can race a publisher that
// already looked up the peer. Hold a row lock compatible with KEY SHARE but
// not UPDATE to force both transactions into the former lock inversion.
func TestNativeBalanceFirstDiffPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 1); err != nil {
		t.Fatal(err)
	}
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	q, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	balance, err := enrich.NewPostgresNativeBalanceProcessor(db, false)
	if err != nil {
		t.Fatal(err)
	}
	diff, err := enrich.NewStateDiffRPCProcessor(db, nil, enrich.StateDiffLimits{})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(stage enrich.StageID) enrich.Lease {
		t.Helper()
		enqueueBalanceStage(t, q, "1", block, stage, "initial")
		lease, ok, err := q.Claim(ctx, "first", []enrich.StageID{stage}, time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim %v: %v %v", stage, ok, err)
		}
		return lease
	}
	hold, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `SELECT 1 FROM canonical_blocks WHERE chain_id=1 AND number=1 FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	nativeLease := claim(enrich.NativeBalanceStage)
	go func() { _, err := balance.ProcessLease(ctx, nativeLease, q); done <- err }()
	balancePID := waitForBalanceBlock(t, ctx, db, done, hold.Conn().PgConn().PID())
	diffLease := claim(enrich.StateDiffStage)
	go func() { _, err := diff.ProcessLease(ctx, diffLease, q); done <- err }()
	waitForBalanceBlock(t, ctx, db, done, balancePID)
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'source'='protocol_only'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_balance_state_diffs`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM browsing_coverage WHERE stage='state_diff' AND stage_version=3 AND covered=nummultirange(numrange(1,2,'[)'))`, 1)
}

func waitForBalanceBlock(t *testing.T, ctx context.Context, db *pgxpool.Pool, done <-chan error, pid uint32) uint32 {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting uint32
		if err := db.QueryRow(ctx, `SELECT COALESCE(min(pid),0) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting != 0 {
			return waiting
		}
		select {
		case err := <-done:
			t.Fatalf("publisher finished before lock barrier: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
}

func balanceReplayBlock(t *testing.T, amsterdam bool) (*pgxpool.Pool, *store.PostgresRepository, *enrich.PostgresJobQueue, chainbundle.Bundle) {
	t.Helper()
	ctx := t.Context()
	db := newMigratedPostgres(t)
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
	address := testAddress(75)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Amsterdam: amsterdam, Transactions: []integrationTransactionOptions{{To: &address}, {To: &address}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, block}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	q, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	return db, repo, q, block
}

func TestNativeBalanceCollectorAfterCoreRefresh(t *testing.T) {
	ctx := t.Context()
	db, repo, queue, block := balanceReplayBlock(t, true)
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "initial")
	worker := balanceTestWorker(t, db, queue, false)
	chain := dbaccess.NumericFromUint64(1)
	q := dbgen.New(db)
	claim := func() dbgen.BALDemandClaimRow {
		t.Helper()
		processOne(t, ctx, worker)
		job, err := q.BALDemandClaim(ctx, 60000, chain, false)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	first := claim()
	if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	second := claim()
	if first.Attempts != second.Attempts || first.Generation != second.Generation {
		t.Fatalf("unexpected claim identity change: %d/%d to %d/%d", first.Generation, first.Attempts, second.Generation, second.Attempts)
	}
	finish := dbgen.BALDemandFinishParams{ChainID: chain, BlockNumber: first.BlockNumber, BlockHash: first.BlockHash, ClaimToken: first.ClaimToken, Attempts: first.Attempts, Generation: first.Generation, Code: "invalid"}
	if n, err := q.BALDemandFinish(ctx, finish); err != nil || n != 0 {
		t.Fatalf("collector before Core refresh affected %d rows: %v", n, err)
	}
	finish.ClaimToken = second.ClaimToken
	finish.Code = "ready"
	finish.Observations = []byte{}
	if n, err := q.BALDemandFinish(ctx, finish); err != nil || n != 1 {
		t.Fatalf("current collector affected %d rows: %v", n, err)
	}
}

func publishBalancePair(t *testing.T, db *pgxpool.Pool, block chainbundle.Bundle, secondBefore int) {
	t.Helper()
	address := testAddress(75)
	change := func(from, to int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x%x"}},"post":{"%s":{"balance":"0x%x"}}}`, address, from, address, to))
	}
	txs := block.Block.Transactions()
	publishABIStateDiffService(t, t.Context(), db, mustBlockRef(t, block), &abiStateDiffByTransactionService{db: db, raw: map[common.Hash]json.RawMessage{txs[0].Hash(): change(1, 2), txs[1].Hash(): change(secondBefore, 4)}})
}

func TestNativeBalanceCorrectedDiff(t *testing.T) {
	ctx := t.Context()
	db, _, queue, block := balanceReplayBlock(t, false)
	publishBalancePair(t, db, block, 3)
	job := enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "initial")
	worker := balanceTestWorker(t, db, queue, true)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='native_balance_state_diff_invalid' AND requested_generation=1`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	enqueueBalanceStage(t, queue, "1", block, enrich.StateDiffStage, "correct")
	publishBalancePair(t, db, block, 2)
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances p JOIN native_balance_observations o USING(chain_id,block_number,block_hash)
 WHERE p.job_generation=2 AND p.details->>'state_diff_generation'='2' AND o.balance=4 AND o.address=$1`, 1, testAddress(75).Bytes())
}

// Hold the exact writer's canonical lock while balance repair queues behind it.
// Withdrawal must join the balance fence before touching the serving pointer.
func TestNativeBalanceWithdrawalDuringRepair(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, repo, queue, block := balanceReplayBlock(t, false)
	publishBalancePair(t, db, block, 2)
	enqueueBalanceStage(t, queue, "1", block, enrich.NativeBalanceStage, "initial")
	processOne(t, ctx, balanceTestWorker(t, db, queue, true))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'source'='state_diff'`, 1)
	executor, err := maintenance.NewReindexExecutor("1", repo, queue)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	q := dbgen.New(hold)
	chain := dbaccess.NumericFromUint64(1)
	hash := block.Block.Hash()
	if _, err := q.NativeBalanceLockCanonical(ctx, chain, chain, hash[:]); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() {
		done <- executor.Reindex(ctx, maintenance.Request{ID: 7, ChainID: "1", Operation: maintenance.OperationReindex, Stage: "native_balance", FromBlock: 1, ToBlock: 1, Reason: "check balance"})
	}()
	repairPID := waitForBalanceBlock(t, ctx, db, done, hold.Conn().PgConn().PID())
	go func() {
		_, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StateDiffStage, ChainID: "1", BlockHash: hash, BlockNumber: 1, Replay: enrich.ReplaySource{Kind: "balance-test", Key: "withdraw"}})
		done <- err
	}()
	waitForBalanceBlock(t, ctx, db, done, repairPID)
	if n, err := q.NativeBalanceLateConflict(ctx, dbgen.NativeBalanceLateConflictParams{ChainID: chain, BlockNumber: chain, BlockHash: hash[:], Address: testAddress(75).Bytes(), Amount: "5"}); err != nil || n != 1 {
		t.Fatalf("late conflict: %d %v", n, err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='rpc_exact'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
}
