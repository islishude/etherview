//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNativeBalanceIncomingExact(t *testing.T) {
	const final = 3_000_000_007
	for _, tc := range []struct {
		name     string
		bal      bool
		conflict bool
		missing  uint64
		refresh  bool
		lostDiff bool
	}{
		{name: "failed_diff_matches", lostDiff: true},
		{name: "failed_diff_disagrees", lostDiff: true, conflict: true},
		{name: "replacement_diff_matches"},
		{name: "replacement_diff_disagrees", conflict: true},
		{name: "prior_index_matches", bal: true},
		{name: "prior_index_disagrees", bal: true, conflict: true},
		{name: "mixed_matches", bal: true, missing: 12},
		{name: "mixed_disagrees", bal: true, missing: 12, conflict: true},
		{name: "mixed_unavailable_first", bal: true, missing: 10, conflict: true},
		{name: "refreshed_bal", bal: true, refresh: true, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newMigratedPostgres(t)
			repo, err := store.NewPostgresRepository(db)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.ConfigureIndex(ctx, "1", 1); err != nil {
				t.Fatal(err)
			}
			a := testAddress(11)
			opts := integrationBundleOptions{Number: 1, Amsterdam: tc.bal, Withdrawals: types.Withdrawals{{Address: a, Amount: 3}}}
			inputs := 1
			b := testAddress(tc.missing)
			if tc.missing != 0 {
				inputs++
				opts.Withdrawals = append(opts.Withdrawals, &types.Withdrawal{Index: 1, Address: b, Amount: 1})
			}
			if !tc.bal {
				opts.Transactions = []integrationTransactionOptions{{To: &a}}
			}
			block, err := newIntegrationBundle(opts)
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
			worker := balanceTestWorker(t, db, q, true)
			resume := func() {
				t.Helper()
				execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance' AND status='queued'`)
				processOne(t, ctx, worker)
			}
			index := func(value int64) {
				t.Helper()
				processOne(t, ctx, worker)
				body := append(a.Bytes(), common.LeftPadBytes(big.NewInt(value).Bytes(), 32)...)
				if tc.missing != 0 {
					other := append(b.Bytes(), common.LeftPadBytes(big.NewInt(1_000_000_000).Bytes(), 32)...)
					if b.Cmp(a) < 0 {
						body = append(other, body...)
					} else {
						body = append(body, other...)
					}
				}
				execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready',observations=$1`, body)
				resume()
			}
			diff := func(value int) {
				t.Helper()
				raw := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x1"}},"post":{"%s":{"balance":"0x%x"}}}`, a, a, value))
				publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: raw})
			}
			if tc.bal && !tc.refresh {
				enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "initial")
				old := int64(final)
				if tc.conflict {
					old++
				}
				index(old)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE NOT rpc_exact AND balance=$1`, 1, old)
			} else if !tc.bal {
				diff(1)
			}
			job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "fallback")
			processOne(t, ctx, worker)
			if tc.bal {
				execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='unavailable'`)
				resume()
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, inputs)
			if tc.missing == 10 {
				execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='exact_unavailable', lease_until=now()+interval '1 minute'
				     WHERE convert_from(request,'utf8')::jsonb->>'Address'='0x'||encode($1::bytea,'hex')`, b[:])
				resume()
				assertJobStatus(t, ctx, db, job.ID, "queued")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome='exact_unavailable'`, 1)
			}
			if tc.refresh {
				if err := repo.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
					t.Fatal(err)
				}
				execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
				resume()
				body := append(a.Bytes(), common.LeftPadBytes(big.NewInt(final+1).Bytes(), 32)...)
				execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready',observations=$1`, body)
				resume()
				assertJobStatus(t, ctx, db, job.ID, "queued")
			}
			if !tc.bal && !tc.lostDiff {
				// The balance generation is waiting for A's block-end read.
				// A new Diff now lets it calculate A's balance independently.
				enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "corrected")
				post := 7
				if tc.conflict {
					post++
				}
				diff(post)
				resume()
				assertJobStatus(t, ctx, db, job.ID, "queued")
			}
			node := &protocolBalanceRPC{values: map[common.Hash]map[common.Address]hexutil.Big{block.Block.Hash(): {a: hexutil.Big(*big.NewInt(final))}}}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			startExactCollector(t, db, pool, "1")
			waitExactInputs(t, db, inputs)
			if tc.lostDiff {
				// A latest read and the outstanding stage request both completed.
				// Losing the Diff must not discard a known contradiction.
				ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
				cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
				amount := final
				if tc.conflict {
					amount++
				}
				if err := cache.Save(ctx, ref, map[common.Address]string{a: fmt.Sprint(amount)}); err != nil {
					t.Fatal(err)
				}
				enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "retry")
				lease, ok, err := q.Claim(ctx, "unavailable", []enrich.StageID{enrich.StateDiffStage}, time.Minute)
				if err != nil || !ok {
					t.Fatalf("claim=%t err=%v", ok, err)
				}
				if err := q.Finish(ctx, lease, enrich.StageResult{State: enrich.ResultUnavailable, Error: "state_diff_unavailable"}); err != nil {
					t.Fatal(err)
				}
				resume()
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups`, 0)
				got, err := cache.Read(ctx, ref, []common.Address{a})
				if err != nil {
					t.Fatal(err)
				}
				if tc.conflict {
					assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='rpc_exact' AND $1::bytea=ANY(disputed_addresses)`, 1, a[:])
					if len(got) != 0 {
						t.Fatalf("served disputed evidence %v", got)
					}
				} else if got[a] != fmt.Sprint(final) {
					t.Fatalf("lost independent baseline %v", got)
				}
				return
			}
			if tc.bal && tc.conflict && tc.missing == 0 && !tc.refresh {
				// A failed terminal transaction must leave both the BAL
				// publication and the ready exact request intact for retry.
				execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
				lease, ok, err := q.Claim(ctx, "rollback", []enrich.StageID{enrich.NativeBalanceStage}, time.Minute)
				if err != nil || !ok {
					t.Fatalf("claim=%t err=%v", ok, err)
				}
				stop := errors.New("stop before quarantine commit")
				faults := &balanceCommitDB{Database: db, commit: func(context.Context, pgx.Tx) error { return stop }}
				faultQueue, err := enrich.NewPostgresJobQueue(faults)
				if err != nil {
					t.Fatal(err)
				}
				processor, err := enrich.NewPostgresNativeBalanceProcessor(faults, true)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := processor.ProcessLease(ctx, lease, faultQueue); !errors.Is(err, stop) {
					t.Fatalf("rollback: %v", err)
				}
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'source'='bal'`, 1)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome='ready'`, 1)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
				faults.commit = func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) }
				if _, err := processor.ProcessLease(ctx, lease, faultQueue); err != nil {
					t.Fatal(err)
				}
			} else {
				resume()
			}
			assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups`, 0)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
			if tc.conflict {
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts
				 WHERE reason='rpc_exact' AND $1::bytea=ANY(disputed_addresses)
				 AND late_exact->encode($1,'hex')->>'balance'=$2
				 AND late_exact->encode($1,'hex')->>'endpoint'='exact'`, 1, a[:], fmt.Sprint(final))
				if !tc.bal || tc.missing != 0 || tc.refresh {
					return
				}
				executor, err := maintenance.NewReindexExecutor("1", repo, q)
				if err != nil {
					t.Fatal(err)
				}
				repair := func(id, value int64) {
					t.Helper()
					if err := executor.Reindex(ctx, maintenance.Request{ID: id, Operation: maintenance.OperationReindex, Stage: "native_balance", ChainID: "1", FromBlock: 1, ToBlock: 1, Reason: "resolve exact proof conflict"}); err != nil {
						t.Fatal(err)
					}
					index(value)
				}
				repair(1, final+1)
				assertJobStatus(t, ctx, db, job.ID, "failed")
				// A subsequent automatic retry cannot inherit the grant.
				enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "ordinary")
				index(final)
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE late_exact->encode($1::bytea,'hex')->>'balance'=$2`, 1, a[:], fmt.Sprint(final))
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements`, 0)
				repair(2, final)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_retirements WHERE balance=$1`, 1, final+1)
			}
			if tc.missing != 0 {
				assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='native_balance_exact_unavailable'`, 1, job.ID)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'source'='bal'`, 1)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations o JOIN effective_native_balances p USING(chain_id,block_number,block_hash)
				 WHERE o.address=$1 AND o.rpc_exact AND o.indexed_generation=p.job_generation AND p.job_generation=1`, 1, a[:])
				return
			}
			assertJobStatus(t, ctx, db, job.ID, "succeeded")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations o JOIN effective_native_balances p USING(chain_id,block_number,block_hash)
			 WHERE o.indexed_generation=p.job_generation AND address=$1 AND balance=$2 AND rpc_exact AND acquisition_endpoint='exact'`, 1, a[:], final)
		})
	}
}

func withdrawalDiffBlock(t *testing.T) (*pgxpool.Pool, *enrich.PostgresJobQueue, chainbundle.Bundle) {
	t.Helper()
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 1); err != nil {
		t.Fatal(err)
	}
	a := testAddress(11)
	block, err := newIntegrationBundle(integrationBundleOptions{
		Number: 1, Transactions: []integrationTransactionOptions{{To: &a}},
		Withdrawals: types.Withdrawals{{Address: a, Amount: 3}},
	})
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
	return db, q, block
}

func TestNativeBalancePartialDiffContradiction(t *testing.T) {
	ctx := t.Context()
	db, q, block := withdrawalDiffBlock(t)
	// B contradicts a stored proof. A lacks a withdrawal answer, while
	// the pre-only child has an independent, unchanged end balance.
	b, child := testAddress(12), testAddress(13)
	raw := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x1"},"%s":{"balance":"0xb26e"}},"post":{"%s":{"balance":"0x7"}}}`, b, child, b))
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: raw})
	ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	if err := cache.Save(ctx, ref, map[common.Address]string{b: "8"}); err != nil {
		t.Fatal(err)
	}
	worker := balanceTestWorker(t, db, q, true)
	job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "partial")
	processOne(t, ctx, worker)
	execFixture(t, ctx, db, `UPDATE state_input_groups SET endpoint='exact';
		UPDATE stage_state_inputs SET outcome='failed', attempts=4`)
	execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='ready',result=decode(lpad('b26e',64,'0'),'hex')
		WHERE convert_from(request,'utf8')::jsonb->>'Address'='0x'||encode($1::bytea,'hex')`, child[:])
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	processOne(t, ctx, worker)
	assertJobStatus(t, ctx, db, job.ID, "failed")
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts
		WHERE reason='rpc_exact' AND disputed_addresses=ARRAY[$1::bytea]`, 1, b[:])
	got, err := cache.Read(ctx, ref, []common.Address{child, b})
	if err != nil || len(got) != 1 || got[child] != "45678" {
		t.Fatalf("independent evidence after quarantine %v, err=%v", got, err)
	}

	// A replacement no longer explains B. Repair must still retain A's
	// successful withdrawal read when it refuses to clear the dispute.
	enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "omit-b")
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: json.RawMessage(`{"pre":{},"post":{}}`)})
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := maintenance.NewReindexExecutor("1", repo, q)
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Reindex(ctx, maintenance.Request{ID: 1, ChainID: "1", Operation: maintenance.OperationReindex, Stage: "native_balance", FromBlock: 1, ToBlock: 1, Reason: "retry incomplete proof"}); err != nil {
		t.Fatal(err)
	}
	processOne(t, ctx, worker)
	execFixture(t, ctx, db, `UPDATE state_input_groups SET endpoint='exact';
		UPDATE stage_state_inputs SET outcome='ready',result=decode(lpad('b2d05e00',64,'0'),'hex');
		UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	processOne(t, ctx, worker)
	a := testAddress(11)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='balance_repair_incomplete'`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE disputed_addresses=ARRAY[$1::bytea]`, 1, b[:])
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND balance=3000000000 AND rpc_exact AND indexed_generation IS NULL`, 1, a[:])
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
}

// Each rejected Diff is terminal until a different generation can restore
// this block. Successful recovery needs no second maintenance request.
func TestNativeBalanceCorrectedWithdrawalDiff(t *testing.T) {
	ctx := t.Context()
	db, q, block := withdrawalDiffBlock(t)
	a := testAddress(11)
	worker := balanceTestWorker(t, db, q, true)
	publishDiff := func(post string) {
		t.Helper()
		raw := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x1"}},"post":{"%s":{"balance":"%s"}}}`, a, a, post))
		publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: raw})
	}
	publishDiff("0x1")
	job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "first")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 1)
	// Time advances past the normal shared cache's retry window before
	// Enrich resumes. A generation-scoped failure must remain consumable.
	execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='exact_unavailable', attempts=4, lease_until=now()-interval '1 second'`)
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed'
		AND last_error='native_balance_exact_unavailable' AND requested_generation=1`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM state_input_groups`, 0)

	enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "overflow")
	publishDiff("0xffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff")
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed'
		AND last_error='native_balance_withdrawal_overflow' AND requested_generation=2`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)

	// This time the correction arrives before the worker consumes the
	// failed request. Its failure belongs to Diff 3, not Diff 4.
	enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "needs-exact")
	publishDiff("0x1")
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 1)
	execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='failed', attempts=4, lease_until=now()-interval '1 second'`)
	enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "corrected")
	publishDiff("0x7")
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_stage_publications WHERE job_id=$1 AND job_generation=3
		AND last_error='native_balance_exact_unavailable' AND details->>'state_diff_generation'='3'`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
	assertJobStatus(t, ctx, db, job.ID, "queued")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances p JOIN native_balance_observations o USING(chain_id,block_number,block_hash)
		WHERE p.job_generation=4 AND p.details->>'state_diff_generation'='4' AND o.balance=3000000007 AND o.address=$1`, 1, a[:])
}

// A reverted SELFDESTRUCT can leave a pre-only account in one tracer's
// output and no balance row in a replacement Diff at the same hash.
func TestNativeBalanceOmittedPreOnly(t *testing.T) {
	for _, final := range []int64{45678, 0} {
		t.Run(fmt.Sprint(final), func(t *testing.T) {
			ctx := t.Context()
			db, q, block := withdrawalDiffBlock(t)
			a, child := testAddress(11), testAddress(12)
			publish := func(extra string) {
				t.Helper()
				raw := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x1"}%s},"post":{"%s":{"balance":"0x7"}}}`, a, extra, a))
				publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: raw})
			}
			publish(fmt.Sprintf(`,"%s":{"balance":"0xb26e"}`, child))
			worker := balanceTestWorker(t, db, q, true)
			job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "initial")
			processOne(t, ctx, worker)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 1)
			enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "replacement")
			publish("")
			node := &protocolBalanceRPC{values: map[common.Hash]map[common.Address]hexutil.Big{
				block.Block.Hash(): {child: hexutil.Big(*big.NewInt(final))},
			}}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "exact", Client: newIntegrationRPCClient(t, "eth", node), Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			startExactCollector(t, db, pool, "1")
			waitExactInputs(t, db, 1)
			processOne(t, ctx, worker)
			if final == 0 {
				assertJobStatus(t, ctx, db, job.ID, "failed")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts WHERE reason='rpc_exact' AND disputed_addresses=ARRAY[$1::bytea]`, 1, child[:])
				return
			}
			assertJobStatus(t, ctx, db, job.ID, "succeeded")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'addresses'='1'`, 1)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND balance=45678 AND rpc_exact AND indexed_generation IS NULL`, 1, child[:])
		})
	}
}

func TestNativeBalanceReplacementProofBudget(t *testing.T) {
	ctx := t.Context()
	db, q, block := withdrawalDiffBlock(t)
	publish := func(start, count uint64) {
		t.Helper()
		pre := make(map[common.Address]map[string]string)
		for i := range count {
			pre[testAddress(start+i)] = map[string]string{"balance": "0x1"}
		}
		raw, err := json.Marshal(map[string]any{"pre": pre, "post": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: raw})
	}
	// The withdrawal plus 255 pre-only accounts use the entire budget.
	publish(1000, 255)
	worker := balanceTestWorker(t, db, q, true)
	job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "initial")
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 256)
	enqueueBalanceStage(t, q, "1", block, enrich.StateDiffStage, "replacement")
	publish(2000, 1)
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs WHERE outcome=''`, 256)
	execFixture(t, ctx, db, `UPDATE state_input_groups SET endpoint='exact';
		UPDATE stage_state_inputs SET outcome='failed', attempts=4;
		UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
	child := testAddress(1000)
	execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='ready',result=decode(lpad('01',64,'0'),'hex')
		WHERE convert_from(request,'utf8')::jsonb->>'Address'='0x'||encode($1::bytea,'hex')`, child[:])
	processOne(t, ctx, worker)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE id=$1 AND status='failed' AND last_error='native_balance_protocol_unsupported' AND result->'details'->>'state_diff_generation'='2'`, 1, job.ID)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, 0)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE address=$1 AND balance=1 AND rpc_exact AND indexed_generation IS NULL`, 1, child[:])
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
}

func TestNativeBalanceWithdrawalFloor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cached bool
		amount int64
	}{
		{"zero", false, 0},
		{"below aggregate", false, 8_999_999_999},
		{"cached below aggregate", true, 8_999_999_999},
		{"exact credit", false, 9_000_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newMigratedPostgres(t)
			repo, _ := store.NewPostgresRepository(db)
			if err := repo.ConfigureIndex(ctx, "1", 1); err != nil {
				t.Fatal(err)
			}
			a, b := testAddress(11), testAddress(12)
			block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, Withdrawals: types.Withdrawals{
				{Address: a, Amount: 4}, {Index: 1, Address: b, Amount: 1}, {Index: 2, Address: a, Amount: 5},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
			ref := state.CanonicalRef{Number: 1, Hash: block.Block.Hash()}
			cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
			expected := 2
			if tc.cached {
				if err := cache.Save(ctx, ref, map[common.Address]string{a: fmt.Sprint(tc.amount)}); err != nil {
					t.Fatal(err)
				}
				expected--
			}
			q, _ := enrich.NewPostgresJobQueue(db)
			worker := balanceTestWorker(t, db, q, false)
			job := enqueueBalanceStage(t, q, "1", block, enrich.NativeBalanceStage, "withdrawals")
			processOne(t, ctx, worker)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM stage_state_inputs`, expected)
			execFixture(t, ctx, db, `UPDATE state_input_groups SET endpoint='exact';
				UPDATE durable_jobs SET available_at=now() WHERE stage='native_balance'`)
			execFixture(t, ctx, db, `UPDATE stage_state_inputs SET outcome='ready',result=decode(lpad(to_hex(CASE WHEN
				convert_from(request,'utf8')::jsonb->>'Address'='0x'||encode($1::bytea,'hex') THEN $2::bigint ELSE 1000000000 END),64,'0'),'hex')`, a[:], tc.amount)
			processOne(t, ctx, worker)
			if tc.amount == 9_000_000_000 {
				assertJobStatus(t, ctx, db, job.ID, "succeeded")
				assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE details->>'addresses'='2'`, 1)
				return
			}
			assertJobStatus(t, ctx, db, job.ID, "failed")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances`, 0)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations WHERE indexed_generation IS NOT NULL`, 0)
			got, err := cache.Read(ctx, ref, []common.Address{a, b})
			if err != nil || len(got) != 1 || got[b] != "1000000000" {
				t.Fatalf("usable withdrawal proofs %v, err=%v", got, err)
			}
		})
	}
}
