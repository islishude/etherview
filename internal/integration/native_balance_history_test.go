//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
)

// Reorganize the chain immediately after the database has resolved a selector.
// The proof query must still observe the identity returned by that SELECT.
type historyReorg struct{ afterSelector func() }

func (*historyReorg) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (h *historyReorg) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if h.afterSelector != nil && data.CommandTag.Select() {
		reorg := h.afterSelector
		h.afterSelector = nil
		reorg()
	}
}

func TestHistoricalNativeBalanceOfflineProofs(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	changed := common.HexToAddress("0x1111")
	unseen := common.HexToAddress("0x2222")
	rpcOnly := common.HexToAddress("0x3333")
	blocks := make([]chainbundle.Bundle, 5)
	for i := range blocks {
		opts := integrationBundleOptions{Number: uint64(i)}
		if i > 0 {
			opts.ParentHash = blocks[i-1].Block.Hash()
		}
		switch i {
		case 1:
			opts.Transactions = []integrationTransactionOptions{{To: &changed}}
		case 3:
			body, err := rlp.EncodeToBytes([]any{[]any{changed.Bytes(), []any{}, []any{}, []any{[]any{uint64(0), uint64(0)}}, []any{}, []any{}}})
			if err != nil {
				t.Fatal(err)
			}
			opts.Amsterdam = true
			opts.BALHash = new(crypto.Keccak256Hash(body))
		}
		block, err := newIntegrationBundle(opts)
		if err != nil {
			t.Fatal(err)
		}
		blocks[i] = block
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", blocks[:1]); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	hash := func(index int) common.Hash { return blocks[index].Block.Hash() }

	// This connection has SELECT-only privileges. No RPC pool, demand writer,
	// or pre-warmed address cache is available to the API.
	reorg := new(historyReorg)
	cfg := db.Config().ConnConfig.Copy()
	cfg.RuntimeParams["role"] = "pg_read_all_data"
	cfg.Tracer = reorg
	readonly := testpgx.Pool(t, cfg, 1)
	defer readonly.Close()
	reader, err := query.NewPostgresReader(readonly, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	metrics := observability.NewRegistry("integration", "all")
	source, err := observability.NewPostgresMetricSource(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	collector, err := observability.NewDurableCollector(source, metrics, observability.DurableCollectorOptions{Interval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	collectorCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- collector.Run(collectorCtx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("metric collector stopped: %v", err)
		}
	})
	handler, err := httpapi.New(httpapi.Options{
		ObserveBalanceHistory: metrics.ObserveNativeBalanceHistory,
		Config:                config.Default(), Reader: reader, BalanceHistory: state.BalanceHistory{DB: readonly, ChainID: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	get := func(address common.Address, selector string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/addresses/"+address.Hex()+"/balance?"+selector, nil))
		return rec
	}
	known := func(address common.Address, i int, balance string) {
		t.Helper()
		number := strconv.Itoa(i)
		want := gen.HistoricalBalance{ChainId: "1", Address: address.Hex(), BlockNumber: number, BlockHash: hash(i).Hex(), Balance: balance}
		for _, selector := range []string{"block_number=" + number, "block_hash=" + hash(i).Hex()} {
			rec := get(address, selector)
			var response gen.HistoricalBalanceResponse
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Data != want {
				t.Fatalf("query %s %s expected %+v, got %d %s", address, selector, want, rec.Code, rec.Body)
			}
		}
	}
	missing := func(address common.Address, selector string, status int, code, detail string) {
		t.Helper()
		rec := get(address, selector)
		var response gen.ErrorResponse
		if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Error.Code != code ||
			detail != "" && (response.Error.Details == nil || (*response.Error.Details)["code"] != detail) {
			t.Fatalf("query %s %s expected %d %s/%s, got %d %s", address, selector, status, code, detail, rec.Code, rec.Body)
		}
	}
	coverage := func(complete bool, through, highest, firstGap, gaps string) {
		t.Helper()
		var snapshot publicquery.StatusSnapshot
		acquired, err := repo.WithChainWriter(ctx, "1", time.Minute, func(run context.Context, _ store.Repository) error {
			watchLive(t, db)
			var readErr error
			snapshot, readErr = reader.Status(run)
			return readErr
		})
		if err != nil || !acquired {
			t.Fatalf("status under active writer: acquired=%t err=%v", acquired, err)
		}
		optional := func(v *string) string {
			if v == nil {
				return ""
			}
			return *v
		}
		if !snapshot.CoreReady {
			t.Fatalf("Core became unavailable at head %d with native coverage %+v", snapshot.IndexedBlock, snapshot.NativeBalance)
		}
		c := snapshot.NativeBalance
		if c.GenesisComplete != (through != "") || c.CoverageComplete != complete || optional(c.IndexedThrough) != through || optional(c.HighestIndexedBlock) != highest || optional(c.FirstGap) != firstGap || c.GapRanges != gaps {
			data, _ := json.Marshal(c)
			t.Fatalf("coverage %s, want complete=%t through=%q highest=%q first=%q gaps=%q", data, complete, through, highest, firstGap, gaps)
		}
	}
	missing(unseen, "block_number=5", 503, "not_ready", "")
	watchLive(t, db)
	missing(unseen, "block_number=5", 404, "not_found", "")
	missing(unseen, "block_number=0", 503, "capability_unavailable", "balance_baseline_missing")
	coverage(false, "", "", "", "0")
	execFixture(t, ctx, db, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, hash(0).Bytes())
	importGenesis := func(root common.Hash) {
		t.Helper()
		execFixture(t, ctx, db, `INSERT INTO genesis_state_imports (chain_id,block_hash,state_root,state,document_sha256,account_count,imported_at)
			VALUES(1,$1,$2,'complete',$3,1,now())`, hash(0).Bytes(), root.Bytes(), make([]byte, 32))
		execFixture(t, ctx, db, `INSERT INTO genesis_account_observations (chain_id,address,block_hash,balance,nonce,code_hash,code,storage_root)
			VALUES(1,$1,$2,42,0,$3,'',$3)`, changed.Bytes(), hash(0).Bytes(), make([]byte, 32))
	}
	// Neither allocation nor absence can be trusted on a mismatched root.
	importGenesis(testHash(789))
	for _, address := range []common.Address{changed, unseen} {
		missing(address, "block_number=0", 503, "capability_unavailable", "balance_baseline_missing")
	}
	coverage(false, "", "", "", "0")
	execFixture(t, ctx, db, `DELETE FROM genesis_account_observations WHERE chain_id=1`)
	execFixture(t, ctx, db, `DELETE FROM genesis_state_imports WHERE chain_id=1`)
	importGenesis(blocks[0].Block.Root())
	execFixture(t, ctx, db, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, hash(1).Bytes())
	missing(unseen, "block_number=0", 503, "capability_unavailable", "balance_baseline_missing")
	execFixture(t, ctx, db, `UPDATE chains SET genesis_hash=$1 WHERE chain_id=1`, hash(0).Bytes())
	known(changed, 0, "42")
	known(unseen, 0, "0")
	coverage(true, "0", "", "", "0")

	if _, err := repo.CommitCanonicalSegment(ctx, "1", blocks[1:]); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	coverage(false, "0", "", "1", "1")
	missing(unseen, "block_number=1", 503, "capability_unavailable", "balance_coverage_incomplete")

	// Exercise the real State Diff and native publication workers, including
	// a projected BAL from Sync and two authenticated-empty ordinary blocks.
	diff := json.RawMessage(fmt.Sprintf(`{"pre":{"%s":{"balance":"0x2a"}},"post":{"%s":{"balance":"0x2b"}}}`, changed, changed))
	publishABIStateDiffService(t, ctx, db, mustBlockRef(t, blocks[1]), &abiStateDiffService{db: db, raw: diff})
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	queue.BalanceCommitted = metrics.ObserveNativeBalanceCommit
	processor, err := enrich.NewPostgresNativeBalanceProcessor(db, true)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := enrich.NewWorker(queue, []enrich.Processor{processor}, enrich.WorkerOptions{ID: "history-test", LeaseDuration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{1, 3, 4, 2} {
		word, err := enrich.ParseWord(hash(i).Hex())
		if err != nil {
			t.Fatal(err)
		}
		enqueued, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.NativeBalanceStage, ChainID: "1", BlockHash: word, BlockNumber: uint64(i)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			execFixture(t, ctx, db, `INSERT INTO bal_acquisitions (chain_id,block_number,block_hash,generation,code,observations)
				VALUES(1,3,$1,1,'ready',$2)`, hash(3).Bytes(), append(changed.Bytes(), make([]byte, 32)...))
		}
		if i == 2 {
			coverage(false, "1", "4", "2", "1")
			missing(unseen, "block_number=4", 503, "not_ready", "")
			known(changed, 3, "0")
			known(changed, 4, "0")
		}
		processOne(t, ctx, worker)
		assertJobStatus(t, ctx, db, enqueued.Job.ID, "succeeded")
		if i == 3 {
			coverage(false, "1", "3", "2", "2")
			waitForMetrics(t, metrics, func(snapshot string) bool {
				return scalarMetricValue(snapshot, "etherview_native_balance_coverage_gaps") == 2 &&
					scalarMetricValue(snapshot, "etherview_native_balance_indexed_through") == 1
			})
		}
		if i == 4 {
			// A disabled State Diff worker can leave upstream jobs queued.
			// Only a live balance job can promise an answer for this gap.
			other, err := enrich.ParseWord(hash(2).Hex())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StateDiffStage, ChainID: "1", BlockHash: other, BlockNumber: 2}); err != nil {
				t.Fatal(err)
			}
			missing(changed, "block_number=2", 503, "capability_unavailable", "balance_coverage_incomplete")
			missing(unseen, "block_number=4", 503, "capability_unavailable", "balance_coverage_incomplete")
			const maximum = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
			cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
			if err := cache.Save(ctx, state.CanonicalRef{Number: 2, Hash: hash(2)}, map[common.Address]string{rpcOnly: maximum}); err != nil {
				t.Fatal(err)
			}
			known(rpcOnly, 2, maximum)
			known(rpcOnly, 4, maximum)
			coverage(false, "1", "4", "2", "1")
		}
	}
	coverage(true, "4", "4", "", "0")
	waitForMetrics(t, metrics, func(snapshot string) bool {
		return scalarMetricValue(snapshot, "etherview_native_balance_coverage_gaps") == 0 &&
			scalarMetricValue(snapshot, "etherview_native_balance_indexed_through") == 4
	})
	var sources string
	if err := db.QueryRow(ctx, `SELECT string_agg(details->>'source',',' ORDER BY block_number) FROM effective_native_balances WHERE chain_id=1`).Scan(&sources); err != nil || sources != "state_diff,protocol_only,bal,protocol_only" {
		t.Fatalf("sources %s, %v", sources, err)
	}
	const counts = `SELECT (SELECT count(*) FROM native_balance_observations),
		(SELECT count(*) FROM balance_acquisitions),(SELECT count(*) FROM bal_acquisitions),
		(SELECT count(*) FROM account_inputs),(SELECT count(*) FROM stage_state_inputs)`
	stateCounts := func() [5]int {
		var n [5]int
		if err := db.QueryRow(ctx, counts).Scan(&n[0], &n[1], &n[2], &n[3], &n[4]); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := stateCounts()
	const queryMetric = `etherview_native_balance_history_queries_total{result="known"}`
	beforeQueries := scalarMetric(t, metrics.Gather(), queryMetric)
	for i, balance := range []string{"42", "43", "43", "0", "0"} {
		known(changed, i, balance)
		known(unseen, i, "0")
	}
	if delta := scalarMetric(t, metrics.Gather(), queryMetric) - beforeQueries; delta != 20 {
		t.Fatalf("known historical queries: %.0f, want 5 blocks × 2 addresses × 2 selectors", delta)
	}
	if after := stateCounts(); after != before {
		t.Fatalf("history changed observations or inputs: %v -> %v", before, after)
	}

	// A quarantine invalidates the disputed RPC proof even at the exact block.
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	if err := cache.Save(ctx, state.CanonicalRef{Number: 3, Hash: hash(3)}, map[common.Address]string{changed: "0", rpcOnly: "7"}); err != nil {
		t.Fatal(err)
	}
	refresh := enqueueBalanceStage(t, queue, "1", blocks[3], enrich.NativeBalanceStage, "conflicting-balance")
	processOne(t, ctx, worker)
	execFixture(t, ctx, db, `UPDATE bal_acquisitions SET code='ready', observations=$1 WHERE block_number=3`,
		append(changed.Bytes(), common.LeftPadBytes([]byte{1}, 32)...))
	execFixture(t, ctx, db, `UPDATE durable_jobs SET available_at=now() WHERE id=$1`, refresh.ID)
	processOne(t, ctx, worker)
	assertJobStatus(t, ctx, db, refresh.ID, "failed")
	missing(changed, "block_number=3", 503, "capability_unavailable", "balance_integrity_conflict")
	known(rpcOnly, 4, "7")
	coverage(false, "2", "4", "3", "1")
	observed := waitForMetrics(t, metrics, func(snapshot string) bool {
		return scalarMetricValue(snapshot, "etherview_native_balance_coverage_gaps") == 1 &&
			scalarMetricValue(snapshot, "etherview_native_balance_indexed_through") == 2
	})
	for name, kind := range map[string]string{
		"indexed_through": "gauge", "coverage_gaps": "gauge",
		"publications_total": "counter", "refresh_total": "counter",
		"integrity_conflicts_total": "counter", "history_queries_total": "counter",
	} {
		if !strings.Contains(observed, "# TYPE etherview_native_balance_"+name+" "+kind+"\n") {
			t.Errorf("missing metric %s with type %s", name, kind)
		}
	}
	for metric, want := range map[string]float64{
		`publications_total{source="bal"}`: 1, `publications_total{source="state_diff"}`: 1,
		`publications_total{source="protocol_only"}`: 2, `integrity_conflicts_total`: 1,
		`refresh_total{result="integrity_conflict"}`: 1, `history_queries_total{result="balance_integrity_conflict"}`: 1,
	} {
		if got := scalarMetric(t, observed, "etherview_native_balance_"+metric); got != want {
			t.Errorf("%s=%v, want %v", metric, got, want)
		}
	}

	// A late contradiction at Genesis suppresses both the imported
	// allocation and a default zero. The later indexed balance is usable.
	absent := testAddress(202)
	if err := cache.Save(ctx, state.CanonicalRef{Hash: hash(0)}, map[common.Address]string{
		changed: "99", absent: "88",
	}); !errors.Is(err, state.ErrNativeBalanceIntegrity) {
		t.Fatalf("late Genesis contradiction: %v", err)
	}
	missing(changed, "block_hash="+hash(0).Hex(), 503, "capability_unavailable", "balance_integrity_conflict")
	missing(absent, "block_number=2", 503, "capability_unavailable", "balance_integrity_conflict")
	known(changed, 2, "43")
	known(unseen, 2, "0")
	coverage(false, "", "4", "3", "1")
	waitForMetrics(t, metrics, func(snapshot string) bool {
		return !strings.Contains(snapshot, "\netherview_native_balance_indexed_through ")
	})

	replacement, err := newIntegrationBundle(integrationBundleOptions{Number: 4, ParentHash: hash(3), ExtraData: []byte("new branch")})
	if err != nil {
		t.Fatal(err)
	}
	reorg.afterSelector = func() {
		applyDerivedReorg(t, ctx, repo, blocks[3], blocks[4:], []chainbundle.Bundle{replacement}, "historical query snapshot")
	}
	rec := get(rpcOnly, "block_number=4")
	var response gen.HistoricalBalanceResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Data.BlockHash != hash(4).Hex() || response.Data.Balance != "7" {
		t.Fatalf("in-flight read mixed branches: %d %s", rec.Code, rec.Body)
	}
	watchLive(t, db)
	missing(rpcOnly, "block_hash="+hash(4).Hex(), 404, "not_found", "")
}

// Put a cold address on each side of the initial partition boundary. The
// second lookup must carry the first observation over an ordinary range, with
// no block-by-block scan. Keep PostgreSQL's default planner settings.
func TestHistoricalNativeBalancePartitionPlan(t *testing.T) {
	ctx := t.Context()
	db := newMigratedPostgres(t)
	execFixture(t, ctx, db, `
		INSERT INTO chains(chain_id) VALUES(1);
		INSERT INTO blocks(chain_id,number,hash,parent_hash,timestamp,raw)
		  SELECT 1,n,sha256(n::text::bytea),sha256((n-1)::text::bytea),123456,'{}'
		  FROM (VALUES(999999),(1000001)) t(n);
		INSERT INTO canonical_blocks(chain_id,number,block_hash)
		  SELECT chain_id,number,hash FROM blocks;
		INSERT INTO native_balance_observations(chain_id,block_number,block_hash,address,balance,rpc_exact)
		  SELECT 1,number,hash,substr(sha256(a::text::bytea),1,20),a,true
		  FROM blocks CROSS JOIN generate_series(1,10000) a
		  WHERE number=999999 OR a<>120;
		INSERT INTO browsing_coverage(chain_id,stage,stage_version,configuration_digest,covered)
		  VALUES(1,'native_balance',2,'','{[1000000,1000002)}');
		ANALYZE native_balance_observations;
		ANALYZE native_balance_observations_p_0_1000000;
		ANALYZE native_balance_observations_default;
		ANALYZE canonical_blocks;`)
	address := sha256.Sum256([]byte("120"))
	for _, height := range []string{"999999", "1000001"} {
		hash := sha256.Sum256([]byte(height))
		args := []any{height, "1", hash[:], [][]byte{address[:20]}}
		statement := testpgx.Statement("NativeBalanceRead")
		var observed []byte
		var baseline, balance string
		var disputed bool
		if err := db.QueryRow(ctx, statement, args...).Scan(&observed, &baseline, &balance, &disputed); err != nil || disputed || baseline != "999999" || balance != "120" {
			t.Fatalf("height=%s baseline=%s balance=%s error=%v", height, baseline, balance, err)
		}
		rows, err := db.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+statement, args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			if strings.Contains(line, "Seq Scan on native_balance_observations") || strings.Contains(line, " on browsing_blocks ") {
				t.Fatalf("unbounded balance lookup at %s:\n%s", height, strings.Join(lines, "\n"))
			}
			if strings.Contains(line, " on native_balance_observations") || strings.Contains(line, " on browsing_coverage ") || strings.Contains(line, "Execution Time:") {
				t.Logf("height=%s %s", height, strings.TrimSpace(line))
			}
		}
	}
}
