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
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestNativeBalanceIncomingExact(t *testing.T) {
	const final = 3_000_000_007
	for _, tc := range []struct {
		name     string
		bal      bool
		conflict bool
		missing  uint64
		refresh  bool
	}{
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
			if !tc.bal {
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
			startExactCollector(t, db, pool)
			waitExactInputs(t, db, inputs)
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
				return
			}
			assertJobStatus(t, ctx, db, job.ID, "succeeded")
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_conflicts`, 0)
			assertRowCount(t, ctx, db, `SELECT count(*) FROM native_balance_observations o JOIN effective_native_balances p USING(chain_id,block_number,block_hash)
			 WHERE o.indexed_generation=p.job_generation AND address=$1 AND balance=$2 AND rpc_exact AND acquisition_endpoint='exact'`, 1, a[:], final)
		})
	}
}
