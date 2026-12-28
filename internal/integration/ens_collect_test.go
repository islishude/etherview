//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chaininput"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enssync"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ensCollectorFixture struct {
	db                *pgxpool.Pool
	core              *store.PostgresRepository
	manifest          enssync.Manifest
	genesis, original chainbundle.Bundle
	collector         *ensFixtureCollector
	owner             common.Address
}

func ensCollectorLog(t *testing.T, profile, name string, address common.Address, values ...any) *types.Log {
	t.Helper()
	raw, e := os.ReadFile("../enssync/abi/" + profile + ".json")
	if e != nil {
		t.Fatal(e)
	}
	contract, e := abi.JSON(strings.NewReader(string(raw)))
	if e != nil {
		t.Fatal(e)
	}
	event := contract.Events[name]
	log := &types.Log{Address: address, Topics: []common.Hash{event.ID}}
	plain := []any{}
	for i, arg := range event.Inputs {
		if arg.Indexed {
			b, e := (event.Inputs[i : i+1]).Pack(values[i])
			if e != nil {
				t.Fatal(e)
			}
			log.Topics = append(log.Topics, common.BytesToHash(b))
		} else {
			plain = append(plain, values[i])
		}
	}
	log.Data, e = event.Inputs.NonIndexed().Pack(plain...)
	if e != nil {
		t.Fatal(e)
	}
	return log
}
func newENSCollectorFixture(t *testing.T) *ensCollectorFixture {
	t.Helper()
	ctx := t.Context()
	db := newMigratedPostgres(t)
	core, e := store.NewPostgresRepository(db)
	if e != nil {
		t.Fatal(e)
	}
	if e = core.ConfigureIndex(ctx, "1", 0); e != nil {
		t.Fatal(e)
	}
	genesis := testBundle(0, testHash(150001), common.Hash{}, testHash(150002), "ens-collector-genesis")
	controller, resolver, owner := testAddress(150010), testAddress(150011), testAddress(150012)
	label := crypto.Keccak256Hash([]byte("alice"))
	parent := crypto.Keccak256Hash(make([]byte, 32), crypto.Keccak256([]byte("test")))
	node := crypto.Keccak256Hash(parent[:], label[:])
	logs := []*types.Log{
		ensCollectorLog(t, "controller_v3", "NameRegistered", controller, "alice", label, owner, big.NewInt(1), big.NewInt(0), big.NewInt(1900000000)),
		ensCollectorLog(t, "resolver", "AddrChanged", resolver, node, owner),
		ensCollectorLog(t, "resolver", "VersionChanged", resolver, node, uint64(2)),
		ensCollectorLog(t, "resolver", "AddrChanged", resolver, node, common.Address{}),
		ensCollectorLog(t, "controller_v3", "NameRenewed", controller, "alice", label, big.NewInt(1), big.NewInt(2000000000)),
	}
	original, e := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), ExtraData: []byte("ens-collect"), Transactions: []integrationTransactionOptions{{Type: types.DynamicFeeTxType, To: &controller, Logs: logs}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = core.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, original}); e != nil {
		t.Fatal(e)
	}
	if e = store.BindChainIdentity(ctx, db, "1", genesis.Block.Hash()); e != nil {
		t.Fatal(e)
	}
	// These are importer-owned authenticated evidence rows; the importer itself
	// has independent state-root verification tests. No registration is invented.
	execFixture(t, ctx, db, `INSERT INTO genesis_state_imports(chain_id,block_hash,state_root,document_sha256,state,account_count,imported_at) VALUES(1,$1,$2,$3,'complete',2,now())`, genesis.Block.Hash().Bytes(), genesis.Block.Root().Bytes(), testHash(150020).Bytes())
	code := []byte{0x60, 0, 0x00}
	codeHash := crypto.Keccak256Hash(code)
	for _, a := range []common.Address{controller, resolver} {
		execFixture(t, ctx, db, `INSERT INTO genesis_account_observations(chain_id,address,block_hash,balance,nonce,code_hash,code,storage_root) VALUES(1,$1,$2,0,0,$3,$4,$5)`, a.Bytes(), genesis.Block.Hash().Bytes(), codeHash.Bytes(), code, types.EmptyRootHash.Bytes())
	}
	m := enssync.Manifest{TargetChainID: "1", SourceChainID: "1", Genesis: genesis.Block.Hash(), Policy: testHash(150021), StartHash: genesis.Block.Hash(), ParentName: "test", CoinType: "60", Deployments: []enssync.Deployment{{Address: controller, Profile: "controller_v3", Hash: genesis.Block.Hash(), CodeHash: codeHash}, {Address: resolver, Profile: "resolver", Hash: genesis.Block.Hash(), CodeHash: codeHash}}}
	repo, e := enssync.NewRepository(db)
	if e != nil {
		t.Fatal(e)
	}
	collector, e := newENSFixtureCollector(t, db, repo, m, nil, enssync.CollectorOptions{MaxBlocks: 1})
	if e != nil {
		t.Fatal(e)
	}
	return &ensCollectorFixture{db, core, m, genesis, original, collector, owner}
}
func TestENSKnownAddressCursorExcludesZeroBeforeLimit(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	execFixture(t, ctx, f.db, `INSERT INTO genesis_account_observations(chain_id,address,block_hash,balance,nonce,code_hash,code,storage_root)
 SELECT 1,decode(lpad(to_hex(i),40,'0'),'hex'),$1,0,0,$2,''::bytea,$3 FROM generate_series(0,100) i ON CONFLICT DO NOTHING`, f.genesis.Block.Hash().Bytes(), types.EmptyCodeHash.Bytes(), types.EmptyRootHash.Bytes())
	if _, err := f.collector.Collector.Step(ctx, true); !errors.Is(err, chaininput.ErrPending) {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_candidates WHERE direction='primary'`, 100)
	if _, err := f.collector.Step(ctx, true); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_candidates WHERE direction='primary' AND lookup_key='0x0000000000000000000000000000000000000064'`, 1)
}
func TestENSCollectorAutonomousDiscoveryRestartAndRewind(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	first, e := f.collector.Step(ctx, true)
	if e != nil || first.Scanned != 1 {
		t.Fatalf("first %+v %v", first, e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_genesis_baselines WHERE document_digest=$1 AND genesis_hash=$2`, 2, testHash(150020).Bytes(), f.genesis.Block.Hash().Bytes())
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 0)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_candidates WHERE direction='primary'`, 5)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM address_activities`, 0)
	second, e := f.collector.Step(ctx, true)
	if e != nil || second.Scanned != 1 {
		t.Fatalf("second %+v %v", second, e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_candidates WHERE direction='forward' AND lookup_key='alice.test'`, 1)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_publications`, 0)
	q := dbgen.New(f.db)
	var latest []byte
	if e = f.db.QueryRow(ctx, `SELECT payload FROM ens_sync_projections WHERE kind='registration' ORDER BY revision DESC LIMIT 1`).Scan(&latest); e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(latest, []byte(`"expires": "2000000000"`)) || !bytes.Contains(latest, []byte(strings.ToLower(f.owner.Hex()))) {
		t.Fatalf("renewal lost owner: %s", latest)
	}
	if e = f.db.QueryRow(ctx, `SELECT payload FROM ens_sync_projections WHERE kind='resolver_record' AND key LIKE '%/addr/60' ORDER BY revision DESC LIMIT 1`).Scan(&latest); e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(latest, []byte(`"version": "2"`)) || !bytes.Contains(latest, []byte(`"deleted": true`)) {
		t.Fatalf("ordered version/deletion: %s", latest)
	}
	repo, _ := enssync.NewRepository(f.db)
	restarted, e := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{MaxBlocks: 1})
	if e != nil {
		t.Fatal(e)
	}
	before, e := q.GetENSSyncProgress(ctx, first.SourceID)
	if e != nil {
		t.Fatal(e)
	}
	for range 3 {
		r, e := restarted.Step(ctx, true)
		if e != nil || r.Scanned != 0 {
			t.Fatalf("replay %+v %v", r, e)
		}
	}
	after, _ := q.GetENSSyncProgress(ctx, first.SourceID)
	if before.ProjectionRevision != after.ProjectionRevision {
		t.Fatal("restart duplicated projections")
	}
	replacement := testBundle(1, testHash(150030), f.genesis.Block.Hash(), testHash(150031), "ens-replacement")
	if e = f.core.ApplyReorg(ctx, "1", store.Reorg{Ancestor: mustBlockRef(t, f.genesis), Detached: []store.BlockRef{mustBlockRef(t, f.original)}, Attached: []chainbundle.Bundle{replacement}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, replacement)), Reason: "disabled ENS collector"}); e != nil {
		t.Fatal(e)
	}
	if r, e := restarted.Step(ctx, false); e != nil || r.SourceID != 0 {
		t.Fatalf("disabled %+v %v", r, e)
	}
	r, e := restarted.Step(ctx, true)
	if e != nil || !r.Rewound {
		t.Fatalf("rewind %+v %v", r, e)
	}
	r, e = restarted.Step(ctx, true)
	if e != nil || r.Scanned != 1 {
		t.Fatalf("recover %+v %v", r, e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_projections p JOIN ens_sync_blocks b ON b.source_id=p.source_id AND b.hash=p.block_hash WHERE b.canonical AND p.kind<>'lifecycle'`, 0)
	recovered, _ := q.GetENSSyncProgress(ctx, first.SourceID)
	for range 3 {
		r, e := restarted.Step(ctx, true)
		if e != nil || r.Rewound || r.Scanned != 0 {
			t.Fatalf("orphan sibling caused repeated rewind: %+v %v", r, e)
		}
	}
	stable, _ := q.GetENSSyncProgress(ctx, first.SourceID)
	if stable.Revision != recovered.Revision {
		t.Fatal("recovered cursor generation kept changing")
	}
	if e = f.core.ApplyReorg(ctx, "1", store.Reorg{Ancestor: mustBlockRef(t, f.genesis), Detached: []store.BlockRef{mustBlockRef(t, replacement)}, Attached: []chainbundle.Bundle{f.original}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, f.original)), Reason: "reattach exact former hash"}); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if _, e = restarted.Step(ctx, true); e != nil {
			t.Fatal(e)
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	final, _ := q.GetENSSyncProgress(ctx, first.SourceID)
	if final.Revision <= before.Revision || !bytes.Equal(final.ScannedHash, f.original.Block.Hash().Bytes()) {
		t.Fatal("reattachment failed")
	}
}
func TestENSCollectorRejectsMismatchedCoreIdentity(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	repo, err := enssync.NewRepository(f.db)
	if err != nil {
		t.Fatal(err)
	}
	m := f.manifest
	m.Genesis = testHash(150080)
	m.StartHash = m.Genesis
	c, err := enssync.NewCollector(repo, m, enssync.CollectorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Step(ctx, true); !errors.Is(err, enssync.ErrCoverageGap) {
		t.Fatalf("wrong genesis: %v", err)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM stage_state_inputs`, 0)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_deployments`, 0)
}

func TestENSCollectorMissingHistoryAndDeployment(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	execFixture(t, ctx, f.db, `DELETE FROM core_coverage_ranges WHERE chain_id=1`)
	if _, e := f.collector.Step(ctx, true); !errors.Is(e, enssync.ErrCoverageGap) {
		t.Fatalf("missing history: %v", e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 0)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE failure_code='coverage_gap' AND scanned_hash IS NULL`, 1)
	execFixture(t, ctx, f.db, `INSERT INTO core_coverage_ranges(chain_id,range_start,range_end) VALUES(1,0,1)`)
	changed := f.manifest
	changed.Policy = testHash(150099)
	changed.Deployments = append([]enssync.Deployment(nil), changed.Deployments...)
	changed.Deployments[0].CodeHash = testHash(150098)
	repo, _ := enssync.NewRepository(f.db)
	collector, e := newENSFixtureCollector(t, f.db, repo, changed, nil, enssync.CollectorOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = collector.Step(ctx, true); !errors.Is(e, enssync.ErrUnsupportedDeployment) {
		t.Fatal(e)
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE state='unsupported'`, 1)
}

// Commit on the independent Core pool at a specific collection boundary.
type beforeENSQuery struct {
	name string
	run  func()
}

func (hook *beforeENSQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if hook.run != nil && strings.HasPrefix(data.SQL, "-- name: "+hook.name+" ") {
		hook.run()
		hook.run = nil
	}
	return ctx
}

func (*beforeENSQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestENSCollectorRecoversFromConcurrentCoreChange(t *testing.T) {
	for _, tc := range []struct {
		name, before       string
		scannedTip, repair bool
	}{
		{name: "reorg after target selection", before: "PutENSSyncBlock"},
		{name: "reorg during scan", before: "ListENSSyncCoreLogs"},
		{name: "reorg after cursor check", before: "GetENSSyncCoreTip", scannedTip: true},
		{name: "same hash repair after target selection", before: "PutENSSyncBlock", repair: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newENSCollectorFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			first, err := f.collector.Step(ctx, true)
			if err != nil || first.Scanned != 1 {
				t.Fatalf("genesis: %+v %v", first, err)
			}
			replacement := testBundle(1, testHash(150030), f.genesis.Block.Hash(), testHash(150031), "replacement")
			if tc.repair {
				replacement = f.original
			}
			branch := []chainbundle.Bundle{replacement}
			if tc.scannedTip {
				if _, err := f.collector.Step(ctx, true); err != nil {
					t.Fatal(err)
				}
				branch = append(branch, testBundle(2, testHash(150032), replacement.Block.Hash(), testHash(150033), "successor"))
			}
			tip := mustBlockRef(t, branch[len(branch)-1])
			cfg := f.db.Config().ConnConfig
			cfg.Tracer = &beforeENSQuery{name: tc.before, run: func() {
				if tc.repair {
					if err := f.core.RefreshCanonical(ctx, "1", replacement, store.RefreshOptions{}); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := f.core.ApplyReorg(ctx, "1", store.Reorg{
					Ancestor: mustBlockRef(t, f.genesis), Detached: []store.BlockRef{mustBlockRef(t, f.original)},
					Attached: branch, Checkpoint: store.NewCoreCheckpoint(tip), Reason: "concurrent ENS collection",
				}); err != nil {
					t.Fatal(err)
				}
				if tc.scannedTip {
					// The new target has exact evidence already. Otherwise a
					// pending poll would rewind before testing the stale parent.
					source, err := dbgen.New(f.db).GetENSSyncSource(ctx, first.SourceID)
					if err != nil {
						t.Fatal(err)
					}
					hash := branch[len(branch)-1].Block.Hash()
					input, err := chaininput.Open(ctx, f.db, source.SourceChainID, ensNumber("2"), hash, "ens-deployment-"+common.BytesToHash(source.ManifestDigest).Hex())
					if err != nil {
						t.Fatal(err)
					}
					for _, d := range f.manifest.Deployments {
						var code hexutil.Bytes
						if err := input.CallContext(ctx, &code, "eth_getCode", d.Address, rpc.BlockNumberOrHashWithHash(hash, true)); !errors.Is(err, chaininput.ErrPending) {
							t.Fatal(err)
						}
					}
					if worked, err := collectENSInputs(ctx, f.collector.inputs); err != nil || !worked {
						t.Fatal(worked, err)
					}
				}
			}}
			pool := testpgx.Pool(t, cfg, 1)
			defer pool.Close()
			repo, err := enssync.NewRepository(pool)
			if err != nil {
				t.Fatal(err)
			}
			collector, err := newENSFixtureCollector(t, f.db, repo, f.manifest, nil, enssync.CollectorOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collector.Collector.Step(ctx, true); !errors.Is(err, enssync.ErrFenceLost) {
				t.Errorf("superseded round: %v", err)
			}
			if tc.scannedTip {
				if result, err := collector.Step(ctx, true); err != nil || !result.Rewound {
					t.Fatalf("rewind: %+v %v", result, err)
				}
			}
			if result, err := collector.Step(ctx, true); err != nil || result.Scanned != len(branch) {
				t.Fatalf("replacement scan: %+v %v", result, err)
			}
			progress, err := dbgen.New(f.db).GetENSSyncProgress(ctx, first.SourceID)
			if err != nil || progress.State != "active" || !bytes.Equal(progress.ScannedHash, tip.Hash[:]) {
				t.Fatalf("state=%s scanned=%x err=%v", progress.State, progress.ScannedHash, err)
			}
		})
	}
}

func TestENSCollectorYieldsToCoreBeforeLockingTip(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	lock, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx) //nolint:errcheck
	if _, err := lock.Exec(ctx, `SELECT FROM canonical_blocks WHERE number=0 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := f.collector.Step(wait, true); !errors.Is(err, enssync.ErrFenceLost) {
		t.Fatalf("contended source: %v", err)
	}
	if _, err := lock.Exec(ctx, `SELECT FROM canonical_blocks WHERE number=1 FOR UPDATE NOWAIT`); err != nil {
		t.Fatal(err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if result, err := f.collector.Step(ctx, true); err != nil || result.Scanned != 1 {
		t.Fatal(result, err)
	}
}

func TestENSCollectorConcurrentCursor(t *testing.T) {
	f := newENSCollectorFixture(t)
	lock, err := f.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context()) //nolint:errcheck
	if _, err = lock.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtext('etherview:chain:1'))`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err = f.collector.Step(ctx, true); err != nil {
		t.Fatalf("unrelated Core lock blocked ENS collection: %v", err)
	}
	var wait sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		wait.Go(func() { _, e := f.collector.Step(t.Context(), true); failures <- e })
	}
	wait.Wait()
	close(failures)
	for e := range failures {
		if e != nil && !errors.Is(e, enssync.ErrFenceLost) {
			t.Fatal(e)
		}
	}
	for range 2 {
		if _, e := f.collector.Step(t.Context(), true); e != nil {
			t.Fatal(e)
		}
	}
	assertRowCount(t, t.Context(), f.db, `SELECT count(*) FROM ens_sync_events`, 5)
}

func TestStoredENSDeploymentProbesSubmitBothBlockHashes(t *testing.T) {
	f := newENSCollectorFixture(t)
	repo, err := enssync.NewRepository(f.db)
	if err != nil {
		t.Fatal(err)
	}
	c, err := enssync.NewCollector(repo, f.manifest, enssync.CollectorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.Step(t.Context(), true)
	if !errors.Is(err, chaininput.ErrPending) || result.Scanned != 0 {
		t.Fatalf("step=%+v err=%v", result, err)
	}
	for _, block := range []chainbundle.Bundle{f.genesis, f.original} {
		assertRowCount(t, t.Context(), f.db, `SELECT count(*) FROM stage_state_inputs s JOIN state_input_groups g ON g.id=s.group_id WHERE g.block_hash=$1 AND s.outcome=''`, len(f.manifest.Deployments), block.Block.Hash().Bytes())
	}
}

func TestENSCollectorCoreCorrectionReplaysFromAffectedBlock(t *testing.T) {
	f := newENSCollectorFixture(t)
	ctx := t.Context()
	tip := testBundle(2, testHash(154030), f.original.Block.Hash(), testHash(154031), "ens-tip")
	commitCanonical(t, ctx, f.core, tip)
	for range 3 {
		if result, err := f.collector.Step(ctx, true); err != nil || result.Scanned != 1 {
			t.Fatalf("collect %+v %v", result, err)
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	if err := f.core.RefreshCanonical(ctx, "1", f.original, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	// The unchanged head cannot certify coverage across a repaired parent.
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE scanned_number=0`, 1)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_blocks WHERE canonical AND number=1`, 0)
	for range 2 {
		if result, err := f.collector.Step(ctx, true); err != nil || result.Scanned != 1 {
			t.Fatalf("recover %+v %v", result, err)
		}
	}
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_progress WHERE scanned_number=2`, 1)
	assertRowCount(t, ctx, f.db, `SELECT count(*) FROM ens_sync_events`, 5)
	execFixture(t, ctx, f.db, `UPDATE canonical_blocks SET updated_at=updated_at+interval '1 second' WHERE number=2`)
	if result, err := f.collector.Step(ctx, true); err != nil || result.Rewound || result.Scanned != 0 {
		t.Fatalf("timestamp change rewound %+v %v", result, err)
	}
}
