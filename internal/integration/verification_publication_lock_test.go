//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/ethrpc"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/contractartifact"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/etherscan"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testdbguard"
	"github.com/islishude/etherview/internal/verify"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type observedVerificationDatabase struct {
	dbaccess.Database
	begun    chan int32
	evidence chan struct{}
	resume   chan struct{}
}

func (db *observedVerificationDatabase) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.Database.BeginTx(ctx, options)
	if err == nil {
		db.begun <- int32(tx.Conn().PgConn().PID())
	}
	if err == nil && db.evidence != nil {
		return &pausedEvidenceTx{Tx: tx, evidence: db.evidence, resume: db.resume}, nil
	}
	return tx, err
}

type pausedEvidenceTx struct {
	pgx.Tx
	evidence chan struct{}
	resume   chan struct{}
}

func (tx *pausedEvidenceTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "-- name: VerifyLegacyVerificationCanonicalTarget ") || strings.Contains(sql, "-- name: DerivedVerifyPublicationEvidence ") {
		close(tx.evidence)
		select {
		case <-tx.resume:
		case <-ctx.Done():
		}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// The publisher owns the advisory lock before verification starts. Verification
// must wait without taking a SHARE lock on the publisher's code observation.
func verificationWaitsBeforeEvidence(t *testing.T, ctx context.Context, db *pgxpool.Pool, hash common.Hash, number uint64, complete func(*verify.PostgresRepository) error) {
	t.Helper()
	verificationPublicationLockOrder(t, ctx, db, hash, number, false, complete)
}

func verificationPublicationLockOrder(t *testing.T, ctx context.Context, db *pgxpool.Pool, hash common.Hash, number uint64, reverse bool, complete func(*verify.PostgresRepository) error) {
	t.Helper()
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	result, err := queue.Enqueue(ctx, enrich.EnqueueRequest{ChainID: "1", Stage: enrich.ProxyStage, BlockHash: hash, BlockNumber: number})
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(result.Job.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, publisher)
	if !reverse {
		if err := dbgen.New(publisher).EnrichLegacyLockPublicationJob(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	observed := &observedVerificationDatabase{Database: db, begun: make(chan int32, 8)}
	if reverse {
		observed.evidence = make(chan struct{})
		observed.resume = make(chan struct{})
	}
	repository, err := verify.NewPostgresRepository(observed, verify.RepositoryOptions{MaxRequestBytes: 1 << 20, MaxResultBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- complete(repository) }()
	var pid int32
	select {
	case pid = <-observed.begun:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if reverse {
		select {
		case <-observed.evidence:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		acquired := make(chan error, 1)
		go func() { acquired <- dbgen.New(publisher).EnrichLegacyLockPublicationJob(ctx, id) }()
		if err := testdbguard.WaitBlocked(ctx, db, int32(publisher.Conn().PgConn().PID()), pid); err != nil {
			t.Fatal(err)
		}
		close(observed.resume)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := <-acquired; err != nil {
			t.Fatal(err)
		}
		if _, err := publisher.Exec(ctx, `UPDATE contract_code_observations SET code=code WHERE chain_id=1 AND block_hash=$1`, hash.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := publisher.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := testdbguard.WaitBlocked(ctx, db, pid, int32(publisher.Conn().PgConn().PID())); err != nil {
		t.Fatal(err)
	}
	// Use a bounded write; the old ordering either deadlocks here or times out.
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := publisher.Exec(writeCtx, `UPDATE contract_code_observations SET code=code WHERE chain_id=1 AND block_hash=$1`, hash.Bytes()); err != nil {
		t.Fatalf("publisher blocked by verification evidence: %v", err)
	}
	if err := publisher.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPreparedPublicationReplayPreservesGenerations(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	request := enrich.EnqueueRequest{ChainID: "1", Stage: enrich.ProxyStage, BlockHash: testHash(88001), BlockNumber: 1}
	// Use a canonical fixture so the queue's chain foreign key is present.
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(88000), testHash(0), testHash(89000), "prepared-genesis")
	block := testBundle(1, request.BlockHash, genesis.Block.Hash(), testHash(89001), "prepared-block")
	commitCanonical(t, ctx, core, genesis)
	commitCanonical(t, ctx, core, block)
	first, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, first)
	prepared, err := queue.PreparePublicationTx(ctx, first, request)
	if err != nil {
		t.Fatal(err)
	}
	// A concurrent creator waits for the uncommitted unique identity, then uses
	// that exact job. It cannot create a duplicate or acquire output locks first.
	second, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, second)
	done := make(chan error, 1)
	replay := request
	replay.Replay = enrich.ReplaySource{Kind: "verification-publication", Key: "first"}
	go func() {
		other, err := queue.PreparePublicationTx(ctx, second, request)
		if err == nil {
			err = queue.ReplayPreparedTx(ctx, second, other, replay)
		}
		if err == nil {
			err = second.Commit(ctx)
		}
		done <- err
	}()
	if err := testdbguard.WaitBlocked(ctx, db, int32(second.Conn().PgConn().PID()), int32(first.Conn().PgConn().PID())); err != nil {
		t.Fatal(err)
	}
	if err := queue.ReplayPreparedTx(ctx, first, prepared, replay); err != nil {
		t.Fatal(err)
	}
	if err := queue.ReplayPreparedTx(ctx, first, prepared, replay); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='proxy' AND requested_generation=1`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_job_replay_requests`, 1)
	// A different publication requests precisely one new generation.
	third, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, third)
	prepared, err = queue.PreparePublicationTx(ctx, third, request)
	if err != nil {
		t.Fatal(err)
	}
	replay.Replay.Key = "second"
	if err := queue.ReplayPreparedTx(ctx, third, prepared, replay); err != nil {
		t.Fatal(err)
	}
	if err := queue.ReplayPreparedTx(ctx, third, prepared, replay); err != nil {
		t.Fatal(err)
	}
	if err := third.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='proxy' AND requested_generation=2`, 1)
	lease, found, err := queue.Claim(ctx, "prepared-publication-heartbeat", []enrich.StageID{enrich.ProxyStage}, time.Minute)
	if err != nil || !found {
		t.Fatalf("claim prepared job: found=%t err=%v", found, err)
	}
	// Cancellation while waiting releases the transaction without a new replay.
	holder, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, holder)
	if _, err := queue.PreparePublicationTx(ctx, holder, request); err != nil {
		t.Fatal(err)
	}
	// Holding preparation must not lock the job row needed by heartbeat renewal.
	renewCtx, renewCancel := context.WithTimeout(ctx, time.Second)
	defer renewCancel()
	if err := queue.Renew(renewCtx, lease, time.Minute); err != nil {
		t.Fatalf("preparation blocked heartbeat: %v", err)
	}
	waiter, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_, err := queue.PreparePublicationTx(waitCtx, waiter, request)
		dbaccess.Rollback(waitCtx, waiter)
		done <- err
	}()
	if err := testdbguard.WaitBlocked(ctx, db, int32(waiter.Conn().PgConn().PID()), int32(holder.Conn().PgConn().PID())); err != nil {
		t.Fatal(err)
	}
	stop()
	if err := <-done; err == nil {
		t.Fatal("cancelled lock wait succeeded")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_job_replay_requests`, 2)
	// A failed publication rolls back even a newly prepared job.
	rollback, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request.BlockHash = testHash(88002)
	request.BlockNumber = 2
	if _, err := queue.PreparePublicationTx(ctx, rollback, request); err != nil {
		t.Fatal(err)
	}
	if err := rollback.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='proxy'`, 1)
}

func TestVerificationPublicationRechecksEvidenceAfterWaiting(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(88100), testHash(0), testHash(89100), "publication-stale-genesis")
	block := testBundle(1, testHash(88101), genesis.Block.Hash(), testHash(89101), "publication-stale-block")
	commitCanonical(t, ctx, core, genesis)
	commitCanonical(t, ctx, core, block)
	address := testAddress(881)
	runtime := []byte{0x60, 0x01}
	hash := keccak256(runtime)
	execFixture(t, ctx, db, `INSERT INTO contract_code_observations(chain_id,address,block_number,block_hash,code_hash,code) VALUES(1,$1,1,$2,$3,$4)`, address.Bytes(), block.Block.Hash().Bytes(), hash, runtime)
	generation, compilerDigest, executorDigest := insertVerifierV2Compiler(t, ctx, db)
	repository, err := verify.NewPostgresRepository(db, verify.RepositoryOptions{MaxRequestBytes: 1 << 20, MaxResultBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = repository.SubmitV2(ctx, verifierV2AddressSubmission(address.Bytes(), hash, block.Block.Hash().Bytes(), runtime))
	if err != nil {
		t.Fatal(err)
	}
	lease, found, err := repository.Claim(ctx, "stale-publication", time.Minute)
	if err != nil || !found {
		t.Fatalf("claim: found=%t err=%v", found, err)
	}
	if err := repository.BindCompiler(ctx, lease, solcJSProvenance(generation, compilerDigest, executorDigest)); err != nil {
		t.Fatal(err)
	}
	outcome := verifierV2SuccessOutcome(t, "full")
	assertExpiredVerificationRollback(t, db, lease, func() error { return repository.Fail(ctx, lease, verify.ErrorCompileFailed) })
	assertExpiredVerificationRollback(t, db, lease, func() error { return repository.CompleteV2(ctx, lease, "verification_success", outcome) })
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	request := enrich.EnqueueRequest{ChainID: "1", Stage: enrich.ProxyStage, BlockHash: block.Block.Hash(), BlockNumber: 1}
	publisher, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dbaccess.Rollback(ctx, publisher)
	if _, err := queue.PreparePublicationTx(ctx, publisher, request); err != nil {
		t.Fatal(err)
	}
	observed := &observedVerificationDatabase{Database: db, begun: make(chan int32, 1)}
	waitingRepository, err := verify.NewPostgresRepository(observed, verify.RepositoryOptions{MaxRequestBytes: 1 << 20, MaxResultBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- waitingRepository.CompleteV2(ctx, lease, "verification_success", outcome) }()
	var pid int32
	select {
	case pid = <-observed.begun:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := testdbguard.WaitBlocked(ctx, db, pid, int32(publisher.Conn().PgConn().PID())); err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.Exec(ctx, `DELETE FROM canonical_blocks WHERE chain_id=1 AND block_hash=$1`, block.Block.Hash().Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, verify.ErrTargetNotCanonical) {
		t.Fatalf("stale evidence: %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM verification_results`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM verified_contracts`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM proxy_replay_targets`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_job_replay_requests`, 0)
	// A missing observation at a different known block creates a new proxy job
	// during preparation, but failed evidence validation must roll it back.
	_, _, err = repository.SubmitV2(ctx, verifierV2AddressSubmission(address.Bytes(), hash, genesis.Block.Hash().Bytes(), runtime))
	if err != nil {
		t.Fatal(err)
	}
	secondLease, found, err := repository.Claim(ctx, "stale-new-publication", time.Minute)
	if err != nil || !found {
		t.Fatalf("claim second: found=%t err=%v", found, err)
	}
	if err := repository.BindCompiler(ctx, secondLease, solcJSProvenance(generation, compilerDigest, executorDigest)); err != nil {
		t.Fatal(err)
	}
	if err := repository.CompleteV2(ctx, secondLease, "verification_success", outcome); !errors.Is(err, verify.ErrTargetNotCanonical) {
		t.Fatalf("stale new-job evidence: %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='proxy' AND payload->>'block_hash'=$1`, 0, genesis.Block.Hash().Hex())
}

func TestVerificationTraceRetryAfterOperatorReplayIsBounded(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	block := testBundle(0, testHash(88600), testHash(0), testHash(88601), "operator-retry")
	commitCanonical(t, ctx, core, block)
	hint := block.Block.Transactions()[0].Hash()
	targets := verify.TargetResolver{DB: db, ChainID: 1, TraceEnabled: true}
	request := func() {
		t.Helper()
		if _, err := targets.ResolveVerificationTarget(ctx, testAddress(886).Hex(), &hint); !errors.Is(err, verify.ErrTargetUnavailable) {
			t.Fatalf("unexpected target: %v", err)
		}
	}
	request()
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	result, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.TraceStage, ChainID: "1", BlockHash: block.Block.Hash(),
		Replay: enrich.ReplaySource{Kind: "operator", Key: "prior-repair"},
	})
	if err != nil || !result.Replayed {
		t.Fatalf("operator replay: %+v %v", result, err)
	}
	execFixture(t, ctx, db, `UPDATE block_inputs SET generation=2,error_code='trace_input_unavailable',evidence='{}' WHERE kind='trace@4'`)
	request()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE kind='trace@4' AND generation=3 AND error_code=''`, 1)
	execFixture(t, ctx, db, `UPDATE block_inputs SET error_code='trace_input_unavailable',evidence='{}' WHERE kind='trace@4'`)
	request()
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE kind='trace@4' AND generation=3 AND error_code='trace_input_unavailable'`, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='trace' AND requested_generation=3`, 1)
}

func TestVerificationPinsCreationAndCodeAcrossIndependentRepairs(t *testing.T) {
	for _, change := range []string{"code", "trace", "trace before dispatch", "creation", "reattachment", "redeployment"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			db := newMigratedPostgres(t)
			core, err := store.NewPostgresRepository(db)
			if err != nil {
				t.Fatal(err)
			}
			creation := testBundle(0, testHash(88500), testHash(0), testHash(89500), "factory-create")
			codeBlock := testBundle(1, testHash(88501), creation.Block.Hash(), testHash(89501), "later-observation")
			commitCanonical(t, ctx, core, creation)
			commitCanonical(t, ctx, core, codeBlock)
			address := testAddress(885)
			runtime := []byte{0x60, 0x02}
			codeHash := keccak256(runtime)
			raw := nestedImmutableCloneCreationTrace(t, creation.Block.Transactions()[0], []immutableCloneTraceCreation{{kind: "CREATE2", address: address, runtime: runtime}})
			targets := verify.TargetResolver{DB: db, ChainID: 1, MaxInputBytes: 1 << 20, TraceEnabled: true}
			creationTx := creation.Block.Transactions()[0].Hash()
			if change == "trace" || change == "trace before dispatch" {
				queue, err := enrich.NewPostgresJobQueue(db)
				if err != nil {
					t.Fatal(err)
				}
				dispatcher, err := enrich.NewOutboxDispatcher(db, queue, enrich.OutboxDispatcherOptions{Stages: []enrich.StageID{enrich.ProxyStage, enrich.TraceStage}})
				if err != nil {
					t.Fatal(err)
				}
				dispatch := func() {
					t.Helper()
					if out, err := dispatcher.DispatchOne(ctx); err != nil || out.State != enrich.OutboxPublished {
						t.Fatalf("dispatch: %+v err=%v", out, err)
					}
				}
				if change == "trace" {
					dispatch()
				}
				for range 2 {
					if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx); !errors.Is(err, verify.ErrTargetUnavailable) {
						t.Fatalf("missing trace %v", err)
					}
				}
				assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE kind='trace@4' AND block_number=0`, 1)
				if change == "trace before dispatch" {
					assertRowCount(t, ctx, db, "SELECT count(*) FROM durable_jobs WHERE stage='proxy'", 0)
					dispatch()
				}
				// Advance the delayed queue without injecting an extra job or generation.
				execFixture(t, ctx, db, "UPDATE durable_jobs SET available_at=now() WHERE available_at>now()")
				execFixture(t, ctx, db, `UPDATE block_inputs SET error_code='trace_input_unavailable', evidence='{}' WHERE kind='trace@4'`)
				runTracePublication(t, ctx, db, 0, nil)
				for range 2 {
					if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx); !errors.Is(err, verify.ErrTargetUnavailable) {
						t.Fatal(err)
					}
				}
				assertRowCount(t, ctx, db, `SELECT count(*) FROM block_inputs WHERE kind='trace@4' AND generation=2 AND error_code='' AND evidence IS NULL`, 1)
				collector := enrich.TraceInputCollector{DB: db, Pool: traceFixturePool(t, creation, raw), ChainID: "1", Trace: true, Timeout: time.Second}
				if ok, err := collector.CollectOne(ctx); err != nil || !ok {
					t.Fatalf("collect requested trace %v: %v", ok, err)
				}
				execFixture(t, ctx, db, "UPDATE durable_jobs SET available_at=now() WHERE available_at>now()")
				runTracePublication(t, ctx, db, 0, nil)
				if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx); !errors.Is(err, verify.ErrTargetUnavailable) {
					t.Fatalf("trace alone replaced pinned code: %v", err)
				}
				states := map[string]map[string]proxyContractState{creation.Block.Hash().Hex(): {address.Hex(): {code: runtime}}}
				pool, err := ethrpc.NewPool([]ethrpc.Endpoint{proxyStateEndpoint(t, "factory", states, nil, &sync.Mutex{}, map[string][]string{})}, ethrpc.PoolOptions{})
				if err != nil {
					t.Fatal(err)
				}
				processor, err := enrich.NewPostgresProxyProcessor(db, pool, enrich.ProxyLimits{})
				if err != nil {
					t.Fatal(err)
				}
				worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "factory-observer", LeaseDuration: time.Minute})
				if err != nil {
					t.Fatal(err)
				}
				execFixture(t, ctx, db, "UPDATE durable_jobs SET available_at=now() WHERE available_at>now()")
				if ok, err := worker.ProcessOne(ctx); !ok || err != nil {
					t.Fatalf("ordinary proxy work: %v %v", ok, err)
				}
			} else {
				publishTraceFixture(t, ctx, db, creation, raw, enrich.ReplaySource{})
				execFixture(t, ctx, db, `INSERT INTO contract_code_observations(chain_id,address,block_number,block_hash,code_hash,code)
                VALUES(1,$1,1,$2,$3,$4)`, address.Bytes(), codeBlock.Block.Hash().Bytes(), codeHash, runtime)
			}
			resolve := func() verify.SubmissionV2 {
				t.Helper()
				target, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx)
				if err != nil {
					t.Fatal(err)
				}
				request := verifierV2AddressSubmission(address.Bytes(), codeHash, common.HexToHash(target.AtBlockHash).Bytes(), runtime)
				request.Target = &target
				request.Bytecodes[0].Creation = target.CreationBytecode
				return request
			}
			generation, compilerDigest, executorDigest := insertVerifierV2Compiler(t, ctx, db)
			repo, err := verify.NewPostgresRepository(db, verify.RepositoryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			claim := func() verify.VerificationLease {
				t.Helper()
				if _, created, err := repo.SubmitV2(ctx, resolve()); err != nil || !created {
					t.Fatalf("fresh target: created=%t err=%v", created, err)
				}
				lease, found, err := repo.Claim(ctx, "compile", time.Minute)
				if err != nil || !found {
					t.Fatalf("claim: found=%t err=%v", found, err)
				}
				if err := repo.BindCompiler(ctx, lease, solcJSProvenance(generation, compilerDigest, executorDigest)); err != nil {
					t.Fatal(err)
				}
				return lease
			}
			old := claim()
			outcome := verifierV2SuccessOutcome(t, "full")
			switch change {
			case "redeployment":
				if err := repo.CompleteV2(ctx, old, "verification_success", outcome); err != nil {
					t.Fatal(err)
				}
				check := func(resolution contractartifact.Resolution, from uint64) {
					t.Helper()
					got, found, err := repo.VerifiedContract(ctx, 1, address.Hex())
					if err != nil || !found || got.Resolution != string(resolution) || got.Source.ValidFromBlock != from {
						t.Fatalf("resolution=%q from=%d found=%v err=%v", got.Resolution, got.Source.ValidFromBlock, found, err)
					}
				}
				tools, err := etherscan.NewPostgresBackend(db, etherscan.PostgresOptions{ChainID: 1})
				if err != nil {
					t.Fatal(err)
				}
				reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
				if err != nil {
					t.Fatal(err)
				}
				checkDeployment := func(created, observed common.Hash) {
					t.Helper()
					source, err := reader.ContractArtifact(ctx, address, true)
					deployment := source.Deployment
					if err != nil || deployment.Target.BlockHash != observed.Hex() ||
						deployment.CreationBlockHash == nil || *deployment.CreationBlockHash != created.Hex() ||
						deployment.TransactionIndex == nil || *deployment.TransactionIndex != "0" ||
						deployment.TracePath == nil || *deployment.TracePath != "0" {
						t.Fatalf("source deployment=%+v err=%v", deployment, err)
					}
				}
				check(contractartifact.ResolutionExactAddress, 1)
				checkDeployment(creation.Block.Hash(), codeBlock.Block.Hash())
				redeployed := testBundle(2, testHash(88503), codeBlock.Block.Hash(), testHash(89503), "new-deployment")
				commitCanonical(t, ctx, core, redeployed)
				trace := nestedImmutableCloneCreationTrace(t, redeployed.Block.Transactions()[0], []immutableCloneTraceCreation{{kind: "CREATE2", address: address, runtime: runtime}})
				publishTraceFixture(t, ctx, db, redeployed, trace, enrich.ReplaySource{})
				check(contractartifact.ResolutionCodeHash, 1)
				assertUnverifiedPreflights(t, ctx, tools, address.Hex())
				if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), nil); !errors.Is(err, verify.ErrTargetUnavailable) {
					t.Fatalf("new creation must wait for a new runtime observation: %v", err)
				}
				execFixture(t, ctx, db, `INSERT INTO contract_code_observations(chain_id,address,block_number,block_hash,code_hash,code) VALUES(1,$1,2,$2,$3,$4)`, address.Bytes(), redeployed.Block.Hash().Bytes(), codeHash, runtime)
				check(contractartifact.ResolutionCodeHash, 1)
				assertUnverifiedPreflights(t, ctx, tools, address.Hex())
				if _, err := reader.ContractArtifact(ctx, address, true); !errors.Is(err, publicquery.ErrNotFound) {
					t.Fatalf("same code at new deployment must not inherit source: %v", err)
				}
				if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx); !errors.Is(err, verify.ErrTargetUnavailable) {
					t.Fatalf("old creation transaction selected after same-code redeployment: %v", err)
				}
				creationTx = redeployed.Block.Transactions()[0].Hash()
				if err := repo.CompleteV2(ctx, claim(), "verification_success", outcome); err != nil {
					t.Fatal(err)
				}
				check(contractartifact.ResolutionExactAddress, 2)
				checkDeployment(redeployed.Block.Hash(), redeployed.Block.Hash())
				resolver, err := contractartifact.NewResolver(db)
				if err != nil {
					t.Fatal(err)
				}
				history, found, err := resolver.ResolveAtBlock(ctx, "1", address[:], 1, codeBlock.Block.Hash().Bytes())
				if err != nil || !found || history.Resolution != contractartifact.ResolutionExactAddress || history.Source.VerificationJobID != old.Job.ID {
					t.Fatalf("previous deployment: resolution=%q found=%v err=%v", history.Resolution, found, err)
				}
				if err := core.RefreshCanonical(ctx, "1", redeployed, store.RefreshOptions{}); err != nil {
					t.Fatal(err)
				}
				publishTraceFixture(t, ctx, db, redeployed, trace, enrich.ReplaySource{Kind: "repair", Key: "redeployed"})
				current, found, err := repo.VerifiedContract(ctx, 1, address.Hex())
				if err != nil || !found || current.Resolution != string(contractartifact.ResolutionCodeHash) {
					t.Fatalf("repair revived exact verification: resolution=%q found=%v err=%v", current.Resolution, found, err)
				}
				return
			case "reattachment":
				replacement := testBundle(1, testHash(88502), creation.Block.Hash(), testHash(89502), "alternate-code")
				applyDerivedReorg(t, ctx, core, creation, []chainbundle.Bundle{codeBlock}, []chainbundle.Bundle{replacement}, "detach verification block")
				applyDerivedReorg(t, ctx, core, creation, []chainbundle.Bundle{replacement}, []chainbundle.Bundle{codeBlock}, "restore verification block")
			case "code":
				if err := core.RefreshCanonical(ctx, "1", codeBlock, store.RefreshOptions{}); err != nil {
					t.Fatal(err)
				}
			case "creation":
				if err := core.RefreshCanonical(ctx, "1", creation, store.RefreshOptions{}); err != nil {
					t.Fatal(err)
				}
				publishTraceFixture(t, ctx, db, creation, raw, enrich.ReplaySource{Kind: "repair", Key: "creation"})
			case "trace", "trace before dispatch":
				outcome = bytes.Replace(outcome, []byte(`"abi":[]`), []byte(`"abi":[{"type":"constructor","inputs":[]}]`), 1)

				queue, err := enrich.NewPostgresJobQueue(db)
				if err != nil {
					t.Fatal(err)
				}
				replay := enrich.ReplaySource{Kind: "repair", Key: "trace"}
				if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.TraceStage, ChainID: "1", BlockHash: creation.Block.Hash(), BlockNumber: 0, Replay: replay}); err != nil {
					t.Fatal(err)
				}
				if _, err := targets.ResolveVerificationTarget(ctx, address.Hex(), &creationTx); !errors.Is(err, verify.ErrTargetUnavailable) {
					t.Errorf("withheld trace selected: %v", err)
				}
				publishTraceFixture(t, ctx, db, creation, raw, replay)
			}
			if err := repo.CompleteV2(ctx, old, "verification_success", outcome); !errors.Is(err, verify.ErrTargetNotCanonical) {
				t.Fatalf("completion against retired %s evidence: %v", change, err)
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM verified_contracts`, 0)
			if err := repo.CompleteV2(ctx, claim(), "verification_success", outcome); err != nil {
				t.Fatal(err)
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM verified_contracts`, 1)
			if change == "trace" || change == "trace before dispatch" {
				reader, err := catalog.NewPostgres(db, catalog.Options{})
				if err != nil {
					t.Fatal(err)
				}
				trace, err := reader.TransactionTrace(ctx, "1", creationTx.Hex())
				if err != nil || len(trace.Frames) != 2 {
					t.Fatalf("constructor trace: %v %v", trace, err)
				}
				d := trace.Frames[1].Decoding
				if d == nil || d.Kind != "constructor" || d.Status != "decoded" || d.ABISource == nil {
					t.Fatalf("on-demand creation decoding: %+v", d)
				}
				assertRowCount(t, ctx, db, `SELECT count(*) FROM abi_decodings`, 0)
			}
		})
	}
}

func assertExpiredVerificationRollback(t *testing.T, db *pgxpool.Pool, lease verify.VerificationLease, complete func() error) {
	t.Helper()
	ctx := t.Context()
	execFixture(t, ctx, db, `CREATE OR REPLACE FUNCTION stall_verification() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN PERFORM pg_sleep_until(OLD.lease_expires_at); RETURN NEW; END $$`)
	execFixture(t, ctx, db, `CREATE CONSTRAINT TRIGGER stall_verification AFTER UPDATE OF status ON verification_jobs
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status IN ('succeeded','failed')) EXECUTE FUNCTION stall_verification()`)
	execFixture(t, ctx, db, `UPDATE verification_jobs SET lease_expires_at=clock_timestamp()+interval '500 milliseconds' WHERE id=$1`, lease.Job.ID)
	if err := complete(); !errors.Is(err, verify.ErrLeaseLost) {
		t.Fatalf("expired publisher %v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM verification_results WHERE job_id=$1`, 0, lease.Job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM verification_jobs WHERE id=$1 AND status='running'`, 1, lease.Job.ID)
	execFixture(t, ctx, db, `DROP TRIGGER stall_verification ON verification_jobs`)
	execFixture(t, ctx, db, `UPDATE verification_jobs SET lease_expires_at=clock_timestamp()+interval '1 minute' WHERE id=$1`, lease.Job.ID)
}
