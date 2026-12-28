//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	ensresolver "github.com/islishude/etherview/internal/ens"
	"github.com/islishude/etherview/internal/enscontract"
	"github.com/islishude/etherview/internal/enssync"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/syncer"
	"github.com/jackc/pgx/v5/pgxpool"
)

const ensWorkerABI = `[{"type":"function","name":"resolve","inputs":[{"name":"name","type":"bytes"},{"name":"data","type":"bytes"}],"outputs":[{"type":"bytes"},{"type":"address"}]},{"type":"function","name":"reverse","inputs":[{"name":"address","type":"bytes"},{"name":"coinType","type":"uint256"}],"outputs":[{"type":"string"},{"type":"address"},{"type":"address"}]}]`

type ensFixtureWorker struct {
	*enssync.Worker
	inputs *syncer.StateInputCollector
}

func newENSFixtureWorker(db *pgxpool.Pool, pool *ethrpc.Pool, repo *enssync.Repository, opts enssync.WorkerOptions) (*ensFixtureWorker, error) {
	w, err := enssync.NewWorker(repo, opts)
	if err != nil {
		return nil, err
	}
	return &ensFixtureWorker{w, &syncer.StateInputCollector{DB: db, ChainID: opts.Manifest.SourceChainID, Pool: pool, Timeout: time.Second}}, nil
}

func (w *ensFixtureWorker) Step(ctx context.Context) (bool, error) {
	for {
		worked, err := w.Worker.Step(ctx)
		if !worked || err != nil {
			return worked, err
		}
		collected, err := collectENSInputs(ctx, w.inputs)
		if err != nil || !collected {
			return true, err
		}
		// Advance the fixture clock only for jobs waiting on Sync.
		if _, err = w.inputs.DB.Exec(ctx, `UPDATE ens_sync_jobs SET retry_at=now() WHERE state='queued' AND failure_code IS NULL AND retry_at>now()`); err != nil {
			return true, err
		}
	}
}

type ensWorkerRPC struct {
	*ensCollectorRPC
	abi               abi.ABI
	address, resolver common.Address
	fail              bool
	noRecord          bool
	stateCalls        int
}

func (s *ensWorkerRPC) Call(request map[string]json.RawMessage, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateCalls++
	if block.BlockHash == nil || *block.BlockHash != s.block.Block.Hash() || !block.RequireCanonical {
		return nil, errors.New("wrong exact block")
	}
	if s.fail {
		return nil, errors.New("private upstream failure must not persist")
	}
	var input hexutil.Bytes
	if json.Unmarshal(request["data"], &input) != nil || len(input) < 4 {
		return nil, errors.New("invalid call")
	}
	if hexutil.Encode(input[:4]) == "0x02571be3" {
		return common.LeftPadBytes(s.address.Bytes(), 32), nil
	}
	if hexutil.Encode(input[:4]) == "0x0178b8bf" {
		return common.LeftPadBytes(s.resolver.Bytes(), 32), nil
	}
	method, e := s.abi.MethodById(input[:4])
	if e != nil {
		return nil, e
	}
	if method.Name == "reverse" {
		if s.noRecord {
			return method.Outputs.Pack("", common.Address{}, common.Address{})
		}
		return method.Outputs.Pack("alice.test", s.resolver, s.resolver)
	}
	if s.noRecord {
		return method.Outputs.Pack(make([]byte, 32), s.resolver)
	}
	return method.Outputs.Pack(common.LeftPadBytes(s.address.Bytes(), 32), s.resolver)
}
func TestENSWorkerAutonomousResolutionAndTerminalBudget(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	f.manifest.Deployments[1].Profile = "universal"
	repo, _ := enssync.NewRepository(f.db)
	collector, e := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{})
	if e != nil {
		t.Fatal(e)
	}
	result, e := collector.Step(ctx, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = repo.RegisterPolicy(ctx, enssync.EffectivePolicy{TargetChainID: "1", CoinType: "60", Digest: f.manifest.Policy, SourceID: result.SourceID}); e != nil {
		t.Fatal(e)
	}
	parsed, e := abi.JSON(strings.NewReader(ensWorkerABI))
	if e != nil {
		t.Fatal(e)
	}
	service := &ensWorkerRPC{ensCollectorRPC: &ensCollectorRPC{block: f.original}, abi: parsed, address: f.owner, resolver: f.manifest.Deployments[1].Address}
	server := rpc.NewServer()
	if e = server.RegisterName("eth", service); e != nil {
		t.Fatal(e)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, e := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "worker-fixture", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if e != nil {
		t.Fatal(e)
	}
	resolver, e := ensresolver.NewResolver(nil, 4)
	if e != nil {
		t.Fatal(e)
	}
	worker, e := newENSFixtureWorker(f.db, pool, repo, enssync.WorkerOptions{SourceID: result.SourceID, Manifest: f.manifest, Registry: f.manifest.Deployments[0].Address, UniversalResolver: service.resolver, Resolver: resolver, FailureDelay: time.Second, MaxAttempts: 2})
	if e != nil {
		t.Fatal(e)
	}
	// Exact state remains publishable while historical processing is behind.
	execFixture(t, ctx, f.db, `UPDATE ens_sync_progress SET scanned_number=NULL,scanned_hash=NULL WHERE source_id=$1`, result.SourceID)
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	for range 10 {
		worked, e := worker.Step(ctx)
		if !worked {
			if e != nil {
				t.Fatal(e)
			}
			break
		}
		if e != nil {
			var typed *ensresolver.ResolutionError
			if !errors.As(e, &typed) || typed.Code != ensresolver.CodeForwardMismatch {
				t.Fatal(e)
			}
		}
	}
	got, e := repo.Lookup(ctx, enscontract.Lookup{SourceID: result.SourceID, TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: enscontract.Forward, Key: "alice.test", CoinType: "60"})
	if e != nil || got.State != enscontract.Resolved || got.Address != f.owner {
		t.Fatalf("forward %+v %v", got, e)
	}
	got, e = repo.Lookup(ctx, enscontract.Lookup{SourceID: result.SourceID, TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: enscontract.Primary, Key: strings.ToLower(f.owner.Hex()), CoinType: "60"})
	if e != nil || got.State != enscontract.Resolved {
		t.Fatalf("primary %+v %v", got, e)
	}
	// A refresh is background work. Failed generations retain attempt/deadline
	// history and cannot be recreated just because the scheduler runs again.
	// A refresh at the original hash would reuse the successful exact call.
	execFixture(t, ctx, f.db, `UPDATE ens_sync_progress SET scanned_number=1,scanned_hash=$2 WHERE source_id=$1`, result.SourceID, f.original.Block.Hash().Bytes())
	refresh := testBundle(2, testHash(160108), f.original.Block.Hash(), testHash(160109), "refresh-target")
	commitCanonical(t, ctx, f.core, refresh)
	// Select the new target while the historical cursor is still at block 1.
	if _, err := collector.Collector.Step(ctx, true); !errors.Is(err, chaininput.ErrPending) {
		t.Fatal(err)
	}
	if worked, err := collectENSInputs(ctx, collector.inputs); err != nil || !worked {
		t.Fatal(worked, err)
	}
	execFixture(t, ctx, f.db, `UPDATE ens_sync_candidates SET refresh_at=now()-interval '1 second' WHERE direction='forward'`)
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM runtime_events WHERE event_type='names' AND payload->>'invalidated'='true'`, 0)
	service.mu.Lock()
	service.block = refresh
	service.fail = true
	service.mu.Unlock()
	// Complete the collector retry budget without spending resolver attempts.
	for range 8 {
		if _, err := worker.Step(ctx); err != nil {
			if _, ok := errors.AsType[*ensresolver.ResolutionError](err); !ok {
				t.Fatal(err)
			}
			break
		}
		execFixture(t, ctx, f.db, `UPDATE stage_state_inputs SET lease_until=now() WHERE outcome='' AND attempts>0`)
		execFixture(t, ctx, f.db, `UPDATE ens_sync_jobs SET retry_at=now() WHERE state='queued' AND failure_code IS NULL`)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.id=j.candidate_id WHERE c.direction='forward' AND j.state='queued' AND j.attempts=1 AND j.target_hash=$1`, 1, refresh.Block.Hash().Bytes())
	advanced := testBundle(3, testHash(160110), refresh.Block.Hash(), testHash(160111), "retry-target-advance")
	if _, e = f.core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{advanced}); e != nil {
		t.Fatal(e)
	}
	// Finish the pending scan first, then select the new head.
	for range 2 {
		if _, e = collector.Step(ctx, true); e != nil {
			t.Fatal(e)
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE target_hash=$1`, 1, advanced.Block.Hash().Bytes())
	service.mu.Lock()
	service.block = advanced
	service.mu.Unlock()
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	for range 8 {
		_, _ = worker.Step(ctx)
		execFixture(t, ctx, f.db, `UPDATE ens_sync_jobs SET retry_at=now()-interval '1 second' WHERE state='queued'`)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.id=j.candidate_id WHERE c.direction='forward' AND j.state='failed' AND j.attempts=2`, 1)
	for range 3 {
		if e = worker.Schedule(ctx, 100); e != nil {
			t.Fatal(e)
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.id=j.candidate_id WHERE c.direction='forward'`, 2)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_jobs WHERE failure_code LIKE '%private%'`, 0)
}

// The late log extends the chain. Preserve the original exact state for
// unrelated jobs while the forward replacement resolves at the new tip.
type ensWorkerChainRPC struct {
	*ensWorkerRPC
	original *ensWorkerRPC
}

func (s *ensWorkerChainRPC) at(hash *common.Hash) *ensWorkerRPC {
	if hash != nil && *hash == s.original.block.Block.Hash() {
		return s.original
	}
	return s.ensWorkerRPC
}

func (s *ensWorkerChainRPC) GetCode(address common.Address, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	return s.at(block.BlockHash).GetCode(address, block)
}

func (s *ensWorkerChainRPC) Call(request map[string]json.RawMessage, block rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	return s.at(block.BlockHash).Call(request, block)
}

func TestENSWorkerLateRelevantLogSchedulesReplacement(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	f.manifest.Deployments[1].Profile = "universal"
	repo, _ := enssync.NewRepository(f.db)
	collector, e := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{})
	if e != nil {
		t.Fatal(e)
	}
	result, e := collector.Step(ctx, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = repo.RegisterPolicy(ctx, enssync.EffectivePolicy{TargetChainID: "1", CoinType: "60", Digest: f.manifest.Policy, SourceID: result.SourceID}); e != nil {
		t.Fatal(e)
	}
	parsed, e := abi.JSON(strings.NewReader(ensWorkerABI))
	if e != nil {
		t.Fatal(e)
	}
	workerRPC := func() *ensWorkerRPC {
		return &ensWorkerRPC{ensCollectorRPC: &ensCollectorRPC{block: f.original}, abi: parsed, address: f.owner, resolver: f.manifest.Deployments[1].Address}
	}
	service := &ensWorkerChainRPC{ensWorkerRPC: workerRPC(), original: workerRPC()}
	server := rpc.NewServer()
	if e = server.RegisterName("eth", service); e != nil {
		t.Fatal(e)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, e := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "worker-fixture", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	if e != nil {
		t.Fatal(e)
	}
	resolver, e := ensresolver.NewResolver(nil, 4)
	if e != nil {
		t.Fatal(e)
	}
	worker, e := newENSFixtureWorker(f.db, pool, repo, enssync.WorkerOptions{SourceID: result.SourceID, Manifest: f.manifest, Registry: f.manifest.Deployments[0].Address, UniversalResolver: service.resolver, Resolver: resolver, FailureDelay: time.Second, MaxAttempts: 2})
	if e != nil {
		t.Fatal(e)
	}

	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	// The core learns of a resolver change after scheduling the old exact target.
	// The worker only learns this resolver's identity when its RPC result returns.
	node, _ := ensresolver.Namehash("alice.test")
	changed, e := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: f.original.Block.Hash(), ExtraData: []byte("late-resolver-log"), Transactions: []integrationTransactionOptions{{Type: types.DynamicFeeTxType, To: &service.resolver, Logs: []*types.Log{ensCollectorLog(t, "resolver", "AddrChanged", service.resolver, node, f.owner)}}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{changed}); e != nil {
		t.Fatal(e)
	}
	for range 20 {
		worked, err := worker.Step(ctx)
		if err != nil && !errors.Is(err, enssync.ErrFenceLost) {
			var typed *ensresolver.ResolutionError
			if !errors.As(err, &typed) || typed.Code != ensresolver.CodeForwardMismatch {
				t.Fatal(err)
			}
		}
		if !worked {
			break
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_observations WHERE outcome='resolved'`, 0)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_jobs j JOIN ens_sync_candidates c ON c.id=j.candidate_id WHERE c.direction='forward' AND NOT ens_sync_job_current(j.id)`, 1)
	if _, e = collector.Step(ctx, true); e != nil {
		t.Fatal(e)
	}
	service.mu.Lock()
	service.block = changed
	service.mu.Unlock()
	var eventFloor int64
	if e = f.db.QueryRow(ctx, `SELECT COALESCE(max(id),0) FROM runtime_events`).Scan(&eventFloor); e != nil {
		t.Fatal(e)
	}
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM runtime_events WHERE id>$1 AND event_type='names' AND payload->>'invalidated'='true'`, 1, eventFloor)
	// Unrelated primary retries still target the original canonical block.
	// Make them due now so the interleaving does not depend on database speed.
	execFixture(t, ctx, f.db, `UPDATE ens_sync_jobs SET retry_at=now()
		WHERE target_hash=$1 AND state='queued' AND failure_code='forward_mismatch'`, f.original.Block.Hash().Bytes())
	for range 20 {
		worked, err := worker.Step(ctx)
		if err != nil {
			var typed *ensresolver.ResolutionError
			if !errors.As(err, &typed) || typed.Code != ensresolver.CodeForwardMismatch {
				t.Fatal(err)
			}
		}
		if !worked {
			break
		}
	}
	got, e := repo.Lookup(ctx, enscontract.Lookup{SourceID: result.SourceID, TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: enscontract.Forward, Key: "alice.test", CoinType: "60"})
	if e != nil || got.State != enscontract.Resolved || got.BlockHash != changed.Block.Hash() {
		t.Fatalf("replacement publication: %+v %v", got, e)
	}
}

func TestENSWorkerStandardRefreshKeepsValidLabelAndAvoidsRPC(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	ur, registry := testAddress(160100), testAddress(160101)
	for _, d := range []struct {
		address common.Address
		profile string
	}{{ur, "universal"}, {registry, "registry"}} {
		execFixture(t, ctx, f.db, `INSERT INTO genesis_account_observations(chain_id,address,block_hash,balance,nonce,code_hash,code,storage_root) SELECT chain_id,$1,block_hash,balance,nonce,code_hash,code,storage_root FROM genesis_account_observations LIMIT 1`, d.address.Bytes())
		f.manifest.Deployments = append(f.manifest.Deployments, enssync.Deployment{Address: d.address, Profile: d.profile, Hash: f.genesis.Block.Hash(), CodeHash: f.manifest.Deployments[0].CodeHash})
	}
	node, _ := ensresolver.Namehash("alice.test")
	block, e := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: f.original.Block.Hash(), ExtraData: []byte("ens-standard"), Transactions: []integrationTransactionOptions{{Type: types.DynamicFeeTxType, To: &ur, Logs: []*types.Log{ensCollectorLog(t, "resolver", "AddrChanged", f.manifest.Deployments[1].Address, node, f.owner)}}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); e != nil {
		t.Fatal(e)
	}
	repo, _ := enssync.NewRepository(f.db)
	collector, e := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{})
	if e != nil {
		t.Fatal(e)
	}
	result, e := collector.Step(ctx, true)
	if e != nil {
		t.Fatal(e)
	}
	if err := repo.RegisterPolicy(ctx, enssync.EffectivePolicy{TargetChainID: "1", CoinType: "60", Digest: f.manifest.Policy, SourceID: result.SourceID}); err != nil {
		t.Fatal(err)
	}
	parsed, _ := abi.JSON(strings.NewReader(ensWorkerABI))
	service := &ensWorkerRPC{ensCollectorRPC: &ensCollectorRPC{block: block}, abi: parsed, address: f.owner, resolver: f.manifest.Deployments[1].Address}
	server := rpc.NewServer()
	if e = server.RegisterName("eth", service); e != nil {
		t.Fatal(e)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	pool, _ := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "standard-fixture", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
	resolver, _ := ensresolver.NewResolver(nil, 4)
	worker, e := newENSFixtureWorker(f.db, pool, repo, enssync.WorkerOptions{SourceID: result.SourceID, Manifest: f.manifest, Registry: registry, UniversalResolver: ur, Resolver: resolver})
	if e != nil {
		t.Fatal(e)
	}
	drain := func() {
		t.Helper()
		for range 20 {
			worked, e := worker.Step(ctx)
			if e != nil {
				var typed *ensresolver.ResolutionError
				if !errors.As(e, &typed) || typed.Code != ensresolver.CodeForwardMismatch {
					t.Fatal(e)
				}
			}
			if !worked {
				break
			}
		}
	}
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	drain()
	lookup := enscontract.Lookup{SourceID: result.SourceID, TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: enscontract.Forward, Key: "alice.test", CoinType: "60"}
	got, e := repo.Lookup(ctx, lookup)
	if e != nil || got.State != enscontract.Resolved {
		t.Fatal(got, e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_observations WHERE evidence='projection'`, 1)
	third := testBundle(3, testHash(168001), block.Block.Hash(), testHash(168002), "ens-third")
	fourth := testBundle(4, testHash(168003), third.Block.Hash(), testHash(168004), "ens-fourth")
	commitCanonical(t, ctx, f.core, third)
	commitCanonical(t, ctx, f.core, fourth)
	if _, err := collector.Step(ctx, true); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, f.db, `UPDATE ens_sync_candidates SET refresh_at=now()-interval '1 second' WHERE direction='forward'`)
	if e = worker.Schedule(ctx, 100); e != nil {
		t.Fatal(e)
	}
	got, e = repo.Lookup(ctx, lookup)
	if e != nil || got.State != enscontract.Resolved {
		t.Fatalf("refresh hid still-valid result: %+v %v", got, e)
	}
	service.mu.Lock()
	before := service.stateCalls
	service.fail = true
	service.mu.Unlock()
	drain()
	service.mu.Lock()
	after := service.stateCalls
	service.mu.Unlock()
	if after != before {
		t.Fatalf("standard refresh called RPC: %d -> %d", before, after)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_observations WHERE evidence='projection'`, 2)
	effective := enscontract.EffectiveLookup{TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: enscontract.Forward, Key: "alice.test", Snapshot: -1}
	if value, err := repo.LookupEffective(ctx, effective); err != nil || value.State != enscontract.Resolved {
		t.Fatalf("before rewind: %+v %v", value, err)
	}
	corrected, err := withIntegrationBlockRawField(third, "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.core.RefreshCanonical(ctx, "1", corrected, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE scanned_number=2`, 1)
	if value, err := repo.LookupEffective(ctx, effective); err != nil || value.State != enscontract.Unavailable {
		t.Fatalf("projected after rewind: %+v %v", value, err)
	}
	if value, err := repo.Lookup(ctx, lookup); err != nil || value.State != enscontract.Unavailable {
		t.Fatalf("direct after rewind: %+v %v", value, err)
	}
	if _, err := collector.Step(ctx, true); err != nil {
		t.Fatal(err)
	}
	if value, err := repo.LookupEffective(ctx, effective); err != nil || value.State != enscontract.Resolved {
		t.Fatalf("after rescan: %+v %v", value, err)
	}
	// A record change invalidates a retained publication before any scheduler or
	// bounded fanout has run. The next job must obtain fresh exact-block evidence.
	changed, e := newIntegrationBundle(integrationBundleOptions{Number: 5, ParentHash: fourth.Block.Hash(), ExtraData: []byte("ens-standard-change"), Transactions: []integrationTransactionOptions{{Type: types.DynamicFeeTxType, To: &ur, Logs: []*types.Log{ensCollectorLog(t, "resolver", "AddrChanged", f.manifest.Deployments[1].Address, node, testAddress(160102))}}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{changed}); e != nil {
		t.Fatal(e)
	}
	got, e = repo.Lookup(ctx, lookup)
	if e != nil || got.State != enscontract.Unavailable || got.Name != "" {
		t.Fatalf("changed dependency retained label before collection: %+v %v", got, e)
	}
}

func TestENSWorkerNegativeRecordsWithdrawBeforeRefresh(t *testing.T) {
	for _, direction := range []enscontract.Direction{enscontract.Forward, enscontract.Primary} {
		t.Run(string(direction), func(t *testing.T) {
			f := newENSCollectorFixture(t)
			ctx := t.Context()
			ur, registry, reverse := testAddress(160200), testAddress(160201), testAddress(160202)
			for _, d := range []struct {
				address common.Address
				profile string
			}{{ur, "universal"}, {registry, "registry"}, {reverse, "default_reverse"}} {
				execFixture(t, ctx, f.db, `INSERT INTO genesis_account_observations(chain_id,address,block_hash,balance,nonce,code_hash,code,storage_root) SELECT chain_id,$1,block_hash,balance,nonce,code_hash,code,storage_root FROM genesis_account_observations LIMIT 1`, d.address.Bytes())
				f.manifest.Deployments = append(f.manifest.Deployments, enssync.Deployment{Address: d.address, Profile: d.profile, Hash: f.genesis.Block.Hash(), CodeHash: f.manifest.Deployments[0].CodeHash})
			}
			// Configured future deployments cannot supply dependency markers yet.
			f.manifest.Deployments = append(f.manifest.Deployments, enssync.Deployment{Address: testAddress(160203), Profile: "default_reverse", Number: 10, Hash: testHash(160204), CodeHash: f.manifest.Deployments[0].CodeHash})
			repo, _ := enssync.NewRepository(f.db)
			collector, e := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{})
			if e != nil {
				t.Fatal(e)
			}
			result, e := collector.Step(ctx, true)
			if e != nil {
				t.Fatal(e)
			}
			parsed, _ := abi.JSON(strings.NewReader(ensWorkerABI))
			service := &ensWorkerRPC{ensCollectorRPC: &ensCollectorRPC{block: f.original}, abi: parsed, address: f.owner, resolver: f.manifest.Deployments[1].Address, noRecord: true}
			server := rpc.NewServer()
			if e = server.RegisterName("eth", service); e != nil {
				t.Fatal(e)
			}
			client := rpc.DialInProc(server)
			t.Cleanup(client.Close)
			pool, e := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "negative-fixture", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeState: true}}}, ethrpc.PoolOptions{})
			if e != nil {
				t.Fatal(e)
			}
			resolver, _ := ensresolver.NewResolver(nil, 4)
			worker, e := newENSFixtureWorker(f.db, pool, repo, enssync.WorkerOptions{SourceID: result.SourceID, Manifest: f.manifest, Registry: registry, UniversalResolver: ur, Resolver: resolver})
			if e != nil {
				t.Fatal(e)
			}
			if e = worker.Schedule(ctx, 100); e != nil {
				t.Fatal(e)
			}
			for range 20 {
				worked, e := worker.Step(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if !worked {
					break
				}
			}
			key := "alice.test"
			if direction == enscontract.Primary {
				key = strings.ToLower(f.owner.Hex())
			}
			lookup := enscontract.Lookup{SourceID: result.SourceID, TargetChainID: "1", PolicyDigest: f.manifest.Policy, Direction: direction, Key: key, CoinType: "60"}
			got, e := repo.Lookup(ctx, lookup)
			if e != nil || got.State != enscontract.NotFound {
				t.Fatalf("negative publication: %+v %v", got, e)
			}
			node, _ := ensresolver.Namehash("alice.test")
			event := ensCollectorLog(t, "resolver", "AddrChanged", service.resolver, node, f.owner)
			if direction == enscontract.Primary {
				event = ensCollectorLog(t, "default_reverse", "NameForAddrChanged", reverse, f.owner, "alice.test")
			}
			changed, e := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: f.original.Block.Hash(), ExtraData: []byte("negative-record-changed"), Transactions: []integrationTransactionOptions{{Type: types.DynamicFeeTxType, To: &ur, Logs: []*types.Log{event}}}})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{changed}); e != nil {
				t.Fatal(e)
			}
			if _, e = collector.Step(ctx, true); e != nil {
				t.Fatal(e)
			}
			// No scheduler or resolver has run since the record changed. In particular,
			// this old negative must no longer remain publicly authoritative.
			got, e = repo.Lookup(ctx, lookup)
			if e != nil || got.State != enscontract.Unavailable {
				t.Fatalf("changed record retained negative publication: %+v %v", got, e)
			}
		})
	}
}
