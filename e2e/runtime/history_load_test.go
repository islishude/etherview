//go:build runtimee2e && historyload

package runtimee2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/loadtest"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Keep the source and the request schedule identical across layouts. Only
// answers and durable identities participate in parity, never elapsed times.
func TestProductionHistoryLoad(t *testing.T) {
	const timestamp = 1789948800 // Midnight UTC.
	var baseline historyResult
	for _, mode := range []string{"monolith", "distributed"} {
		if !t.Run(mode, func(t *testing.T) {
			h := newAllocationHarness(t, mode, timestamp)
			h.enableDeveloperReads()
			h.startAllocationNode()
			result := h.exerciseHistory(timestamp)
			if mode == "monolith" {
				baseline = result
			} else if !reflect.DeepEqual(baseline, result) {
				t.Fatal("history parity mismatch")
			}
		}) {
			return
		}
	}
}

type historyResult struct {
	Canonical    []string
	Orphans      []string
	Transactions []string
	Evidence     []string
	Finalized    string
	Daily        map[gen.ChartMetric]gen.Decimal
}

func (h *harness) exerciseHistory(timestamp uint64) historyResult {
	t, ctx := h.t, h.t.Context()
	h.rpcCall(ctx, &h.fixture.accounts, "eth_accounts")
	const initial = 32
	const end = 37
	hashes := []string{h.fixture.genesisHash}
	mine := func(height, count int, value uint64) string {
		for range count {
			h.sendTransaction(ctx, map[string]any{"from": h.fixture.accounts[0], "to": nativeTransferTarget,
				"value": hexutil.EncodeUint64(value), "gas": "0x5208", "gasPrice": "0x3b9aca00"})
		}
		// Spread the backlog across one UTC day. Block 33 starts the next
		// day while the source still withholds part of the preceding one.
		when := timestamp + 86400 + uint64(height) - (initial + 1)
		if height <= initial {
			when = timestamp + uint64(height)*(86400/initial) - 1
		}
		h.mine(ctx, when)
		block := h.latestBlock(ctx)
		var actual hexutil.Uint64
		h.rpcCall(ctx, &actual, "eth_getBlockTransactionCountByHash", block.Hash)
		if int(actual) != count || block.Number != hexutil.EncodeUint64(uint64(height)) {
			t.Fatalf("fixture height %s transactions %d, expected %d at %d", block.Number, actual, count, height)
		}
		return block.Hash
	}
	h.enterPhase("seed Prague history")
	for n := 1; n <= initial; n++ {
		count := 20
		if n%8 == 0 {
			count = 200
		}
		hashes = append(hashes, mine(n, count, 1))
	}
	h.rpcProxy.missingHeight.Store(initial - 1)
	h.startTopology(ctx)
	h.connectDatabase(ctx)
	h.resolveAPI(ctx)
	h.waitReady(ctx)
	h.enterPhase("live progress across history outage")
	waitFor(t, ctx, "missing history request", func() (bool, string, error) { return h.rpcProxy.historyMisses.Load() > 0, "no failed fetch", nil })
	h.enterPhase("writer crash with an unfilled prefix")
	writer := "etherview"
	if h.mode == "distributed" {
		writer = "sync"
	}
	var term int64
	if err := h.db.QueryRow(ctx, "SELECT term FROM chain_writers WHERE chain_id=1").Scan(&term); err != nil {
		t.Fatal(err)
	}
	crash := time.Now()
	h.compose(ctx, "kill", "-s", "SIGKILL", writer)
	hashes = append(hashes, mine(initial+1, 20, 1))
	// Replace only the crashed writer service. Wait for its new binding
	// before resolving the monolith API port. Migration must stay stopped.
	args := []string{"up", "-d", "--no-deps", "--force-recreate", "--wait", "--wait-timeout", "90"}
	if h.mode == "distributed" {
		args = append(args, "--scale", "sync=2")
	}
	h.compose(ctx, append(args, writer)...)
	if writer == h.apiService {
		h.resolveAPI(ctx)
		h.waitReady(ctx)
	}
	waitFor(t, ctx, "uninterrupted recent window", func() (bool, string, error) {
		var blocks gen.BlockListResponse
		err := h.getJSON(ctx, "/api/v1/blocks?limit=20", &blocks)
		return err == nil && len(blocks.Data) == 2 && blocks.Data[0].Hash == hashes[initial+1] && blocks.Data[1].Hash == hashes[initial], fmt.Sprintf("blocks=%d", len(blocks.Data)), err
	})
	var nextTerm int64
	if err := h.db.QueryRow(ctx, `SELECT writer_term FROM chain_changes WHERE kind='append' AND new_high=$1 AND new_low=$2`, initial+1, initial).Scan(&nextTerm); err != nil || nextTerm <= term {
		t.Fatalf("append after crash term %d -> %d: %v", term, nextTerm, err)
	}
	t.Logf("crash to visible next head %s (term %d -> %d)", time.Since(crash), term, nextTerm)
	// This funded account never transacts, and the fixture provides no
	// authenticated Genesis allocation. Even full change coverage cannot
	// establish a zero balance for it.
	untouched := h.fixture.accounts[1]
	target := hashes[initial+1]
	var funded hexutil.Big
	h.rpcCall(ctx, &funded, "eth_getBalance", untouched, rpc.BlockNumberOrHashWithHash(common.HexToHash(target), true))
	if funded.ToInt().Sign() <= 0 {
		t.Fatal("expected a funded, untouched account")
	}
	const fundingPath = "/api/v1/developer/addresses/" + nativeTransferTarget + "/first-funding"
	const creationPath = "/api/v1/developer/contracts/creations?addresses=" + nativeTransferTarget
	checkError := func(path string, status int, code string) map[string]any {
		t.Helper()
		response := h.requireHTTPStatus(ctx, path, status)
		defer func() { _ = response.Body.Close() }()
		var body gen.ErrorResponse
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil || body.Error.Code != code || body.Error.Details == nil {
			t.Fatalf("expected %s for %s: %+v err=%v", code, path, body, err)
		}
		return *body.Error.Details
	}
	checkMissingBaseline := func() {
		t.Helper()
		details := checkError("/api/v1/addresses/"+untouched+"/balance?block_hash="+target, http.StatusServiceUnavailable, "capability_unavailable")
		if details["code"] != "balance_baseline_missing" {
			t.Fatalf("missing balance baseline: %v", details)
		}
	}
	checkMissingBaseline()
	// A transfer to this address is visible, but block 31 is still missing.
	// Neither the first funding nor the absence of a creation is proven.
	checkError(fundingPath, http.StatusServiceUnavailable, "stage_unavailable")
	checkError(creationPath, http.StatusServiceUnavailable, "creation_unavailable")
	// The public explorer may show the connected suffix. A developer
	// request for a specific interval requires proof of the whole interval.
	readPage := func(path string, count int, state gen.BrowsingStatusState, from, to, hash string) gen.Meta {
		t.Helper()
		var page struct {
			Data []json.RawMessage
			Meta gen.Meta
		}
		h.mustGetJSON(ctx, path, &page)
		b := page.Meta.Browsing
		if page.Data == nil || len(page.Data) != count || b == nil || b.State != state ||
			b.FromBlock != from || b.ToBlock != to || b.Snapshot.BlockHash != hash || b.Snapshot.BlockNumber != to {
			t.Fatalf("%s rows=%d browsing=%+v", path, len(page.Data), b)
		}
		if state == "complete" {
			if page.Meta.CoverageStart == nil || *page.Meta.CoverageStart != from || page.Meta.CoverageEnd == nil || *page.Meta.CoverageEnd != to {
				t.Fatalf("%s missing complete range", path)
			}
		} else if page.Meta.CoverageStart != nil || page.Meta.CoverageEnd != nil {
			t.Fatalf("%s advertises complete coverage", path)
		}
		return page.Meta
	}

	// A visible Core tip does not guarantee publication of the derived
	// stages used by calls and transfers. Wait for the suffix only.
	waitFor(t, ctx, "trace and token coverage of 32–33", func() (bool, string, error) {
		var ready int
		err := h.db.QueryRow(ctx, `SELECT count(*) FROM published_block_stage_results
			WHERE chain_id=1 AND block_number BETWEEN 32 AND 33 AND state='complete'
			AND (stage,stage_version) IN (('trace',$1::integer),('token',$2::integer))`,
			stagecontract.Trace.Version, stagecontract.Token.Version).Scan(&ready)
		return ready == 4, fmt.Sprintf("ready publications=%d/4", ready), err
	})
	var partial gen.AddressResponse
	h.mustGetJSON(ctx, "/api/v1/addresses/"+nativeTransferTarget, &partial)
	if origin := partial.Data.Origin; origin == nil || origin.State != "unavailable" || origin.TransactionHash != nil || origin.SourceAddress != nil {
		t.Fatalf("unproven public first funding: %+v", origin)
	}
	developerRanges := func(repaired bool) {
		t.Helper()
		for _, kind := range []string{"transactions", "withdrawals", "internal-transactions", "logs", "erc20-transfers", "erc721-transfers", "erc1155-transfers"} {
			path := "/api/v1/developer/" + kind + "?address=" + untouched + "&to_block=33&from_block="
			if repaired {
				readPage(path+"0", 0, "complete", "0", "33", target)
				continue
			}
			if details := checkError(path+"0", http.StatusServiceUnavailable, "capability_unavailable"); details["code"] != "incomplete_range" {
				t.Fatalf("%s gap: %v", kind, details)
			}
			readPage(path+"32", 0, "complete", "32", "33", target)
		}
	}
	developerRanges(false)
	lists := []struct {
		path string
		rows int
	}{
		{"blocks", 1}, {"transactions", 1},
		{"addresses/" + nativeTransferTarget + "/transactions", 1},
		{"addresses/" + untouched + "/transactions", 0},
		{"addresses/" + untouched + "/withdrawals", 0},
		{"addresses/" + untouched + "/internal-transactions", 0},
		{"addresses/" + untouched + "/erc20-transfers", 0},
		{"addresses/" + untouched + "/nft-transfers", 0},
	}
	// Candidate directories describe the whole requested range. Position
	// lists above expose only the connected suffix.
	directories := []string{"tokens", "addresses/" + untouched + "/erc20-balances", "addresses/" + untouched + "/nfts"}
	for _, path := range directories {
		readPage("/api/v1/"+path+"?limit=1", 0, "partial", "0", "33", target)
	}
	pinned := make(map[string]gen.Meta)
	for _, list := range lists {
		path := "/api/v1/" + list.path + "?limit=1"
		meta := readPage(path, list.rows, "partial", "32", "33", target)
		if list.rows > 0 {
			if meta.NextCursor == nil {
				t.Fatalf("%s missing continuation", path)
			}
			pinned[path] = meta
		}
	}
	h.enterPhase("concurrent catch-up and hot reads")
	var size int64
	var lsn string
	if err := h.db.QueryRow(ctx, `SELECT pg_database_size(current_database()),pg_current_wal_insert_lsn()::text`).Scan(&size, &lsn); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/api/v1/home", "/api/v1/blocks?limit=20", "/api/v1/transactions?limit=20", "/api/v1/addresses/" + nativeTransferTarget + "/transactions?limit=20"}
	loaded := make(chan error, 1)
	var report loadtest.Report
	loadCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var err error
		report, err = loadtest.Run(loadCtx, loadtest.Config{
			BaseURL: h.baseURL, Paths: paths, Rate: 40, Duration: 30 * time.Second, Concurrency: 16,
			RequestTimeout: 5 * time.Second, MaximumP95: time.Second, MinimumThroughputRatio: 0.99,
			Profile: "history-" + h.mode, Revision: "working-tree", Dataset: "prague-hot-transfers",
			Hardware: "production-compose", RPCBehavior: "anvil-history-gap"})
		loaded <- err
	}()
	started := time.Now()
	h.rpcProxy.missingHeight.Store(0)
	for n := initial + 2; n <= end; n++ {
		hashes = append(hashes, mine(n, 20, 1))
	}
	var core, inputs time.Duration
	waitFor(t, ctx, "continuous history and exact execution inputs", func() (bool, string, error) {
		var blocks, evidence int
		err := h.db.QueryRow(ctx, `SELECT count(DISTINCT c.number),count(i.kind)
    FROM canonical_blocks c LEFT JOIN block_inputs i ON i.chain_id=c.chain_id AND i.block_hash=c.block_hash
     AND i.kind IN ('trace@4','state_diff@3') AND i.evidence IS NOT NULL AND i.error_code=''
    WHERE c.chain_id=1`).Scan(&blocks, &evidence)
		if blocks == end+1 && core == 0 {
			core = time.Since(started)
		}
		return blocks == end+1 && evidence == 2*end, fmt.Sprintf("blocks=%d inputs=%d", blocks, evidence), err
	})
	inputs = time.Since(started)
	h.waitCanonical(ctx, end, hashes[end])
	drained := time.Since(started)
	if err := <-loaded; err != nil {
		t.Errorf("load: %v, status counts=%v", err, report.StatusCounts)
	}
	h.writeJSONArtifact("history-load.json", report)
	var growth, wal int64
	if err := h.db.QueryRow(ctx, `SELECT pg_database_size(current_database())-$1::bigint,
    pg_wal_lsn_diff(pg_current_wal_insert_lsn(),$2::pg_lsn)::bigint`, size, lsn).Scan(&growth, &wal); err != nil {
		t.Fatal(err)
	}
	t.Logf("history core=%s net=%.2f blocks/s inputs=%s drained=%s growth=%d wal=%d requests=%d rps=%.2f p95=%.2fms p99=%.2fms lag=%d",
		core, initial/core.Seconds(), inputs, drained, growth, wal, report.Requests, report.ThroughputRPS, report.P95Milliseconds, report.P99Milliseconds, report.CoreLag)
	for _, path := range directories {
		readPage("/api/v1/"+path+"?limit=1", 0, "complete", "0", "37", hashes[end])
	}
	developerRanges(true)
	for _, list := range lists {
		path := "/api/v1/" + list.path + "?limit=1"
		readPage(path, list.rows, "complete", "0", "37", hashes[end])
		if old, ok := pinned[path]; ok {
			next := readPage(path+"&cursor="+*old.NextCursor, 1, "partial", "32", "33", target)
			if *next.Browsing != *old.Browsing {
				t.Fatalf("%s changed snapshot after repair", path)
			}
		}
	}
	daily := h.historyCharts(ctx, timestamp, hashes[initial])
	var funding gen.FirstFundingResponse
	h.mustGetJSON(ctx, fundingPath, &funding)
	first := funding.Data
	if first.BlockHash != hashes[1] || first.TransactionIndex != "0" || first.ValueWei != "1" || first.ObservedBlockHash != hashes[end] {
		t.Fatalf("first funding after gap repair: %+v", first)
	}
	var repaired gen.AddressResponse
	h.mustGetJSON(ctx, "/api/v1/addresses/"+nativeTransferTarget, &repaired)
	if origin := repaired.Data.Origin; origin == nil || origin.State != "found" || origin.TransactionHash == nil || *origin.TransactionHash != first.TransactionHash || origin.SourceAddress == nil || *origin.SourceAddress != first.SourceAddress {
		t.Fatalf("public first funding after backfill: %+v", origin)
	}
	miss := checkError(creationPath, http.StatusNotFound, "not_found")
	batch, ok := miss["batch"].(map[string]any)
	if !ok || batch["history_complete"] != true || batch["genesis_complete"] != false {
		t.Fatalf("creation history must distinguish absent transactions from missing genesis: %v", miss)
	}
	h.enterPhase("same-depth branch costs")
	h.installSwitchProbe(ctx)
	var orphans []string
	for _, count := range []int{1, 200} {
		height := len(hashes)
		var snapshot string
		h.rpcCall(ctx, &snapshot, "evm_snapshot")
		orphan := mine(height, count, 2)
		orphans = append(orphans, orphan)
		h.waitCanonical(ctx, uint64(height), orphan)
		replacement := func() string {
			h.rpcProxy.branchMu.Lock()
			defer h.rpcProxy.branchMu.Unlock()
			var reverted bool
			h.rpcCall(ctx, &reverted, "evm_revert", snapshot)
			if !reverted {
				t.Fatal("revert failed")
			}
			return mine(height, 1, 3)
		}()
		hashes = append(hashes, replacement)
		h.waitCanonical(ctx, uint64(height), replacement)
		var rows, factWrites int64
		var ms float64
		var details string
		if err := h.db.QueryRow(ctx, `WITH changes AS (
			SELECT p.elapsed_ms,w.relation,w.op,count(*) AS n
			FROM history_probe.switches p JOIN history_probe.writes w USING (xid)
			WHERE p.old_tip=decode($1,'hex') AND p.new_tip=decode($2,'hex')
			GROUP BY p.elapsed_ms,w.relation,w.op
		)
		SELECT sum(n),coalesce(sum(n) FILTER (WHERE relation IN (
			'normalized_traces','transaction_state_changes','transaction_execution_code_resolutions',
			'transaction_effective_execution_identities','token_events','token_balance_deltas',
			'native_balance_observations','contract_code_observations',
			'proxy_observations','beacon_implementation_observations','uups_implementation_observations',
			'proxy_detection_evidence','proxy_upgrade_events','proxy_initialization_events',
			'diamond_loupe_snapshots','diamond_cut_events','contract_abis',
			'abi_decodings','trace_log_attributions','eip7702_authorizations',
			'erc4337_user_operations','erc4337_user_operation_events','erc4337_user_operation_participants',
			'consensus_observations','blob_manifests','execution_request_sets',
			'block_statistics','address_activities','derived_verification_attempts',
			'address_event_logs','address_event_blocks','address_event_directory')),0),
			max(elapsed_ms),string_agg(relation||'.'||op||'='||n,',' ORDER BY relation,op)
		FROM changes`, orphan[2:], replacement[2:]).Scan(&rows, &factWrites, &ms, &details); err != nil {
			t.Fatal(err)
		}
		t.Logf("depth=1 detached_transactions=%d writes=%d transaction_ms=%.3f changes=%s", count, rows, ms, details)
		if factWrites != 0 {
			t.Fatalf("branch switch rewrote %d fact or projection rows", factWrites)
		}
	}
	if _, err := h.db.Exec(ctx, "SELECT history_probe.lock_tables(); DROP SCHEMA history_probe CASCADE"); err != nil {
		t.Fatal(err)
	}
	h.enterPhase("offline history and backup restore")
	h.fixture.finalHeight = uint64(len(hashes) - 1)
	h.fixture.orphanHash = orphans[0]
	oracle := h.historyOracle(ctx)
	func() {
		h.compose(ctx, "pause", "runtime-fixture")
		defer h.compose(ctx, "unpause", "runtime-fixture")
		checkMissingBaseline()
		h.assertOfflineHistory(ctx, oracle)
	}()
	result := h.readHistory(ctx, h.db)
	if len(result.Evidence) != 2*(len(hashes)-1) || !reflect.DeepEqual(hashes, result.Canonical) || !reflect.DeepEqual(orphans, result.Orphans) || result.Finalized != hashes[len(hashes)-3] {
		t.Fatalf("unexpected selection tip=%s orphan=%v evidence=%d finalized=%s", hashes[len(hashes)-1], result.Orphans, len(result.Evidence), result.Finalized)
	}
	restored := h.restoreHistory(ctx, timestamp, result)
	h.enterPhase("resume from the restored prefix")
	height := uint64(len(hashes))
	head := mine(int(height), 1, 4)
	h.waitCanonical(ctx, height, head)
	// Record the new finalized anchor outside both databases. The dump
	// contains its block, but predates its finalization.
	var finalized rpcBlock
	h.rpcCall(ctx, &finalized, "eth_getBlockByNumber", "finalized", false)
	if finalized.Number != hexutil.EncodeUint64(height-2) || finalized.Hash != hashes[height-2] {
		t.Fatalf("unexpected finalized reference %+v", finalized)
	}
	h.resumeHistory(ctx, restored, height, common.HexToHash(head), store.BlockRef{
		Number: height - 2, Hash: common.HexToHash(finalized.Hash),
	}, common.HexToHash(orphans[0]))
	result.Daily = daily
	return result
}

// The selected day contains only native transfers. Its finalized successor
// closes the day but its own transactions must stay outside every total.
func (h *harness) historyCharts(ctx context.Context, timestamp uint64, lastHash string) map[gen.ChartMetric]gen.Decimal {
	var overview gen.ChartOverviewResponse
	waitFor(h.t, ctx, "complete daily chart publication", func() (bool, string, error) {
		overview = gen.ChartOverviewResponse{}
		err := h.getJSON(ctx, "/api/v1/stats/charts/overview", &overview)
		data := overview.Data
		return err == nil && !data.Pending && string(data.Snapshot.BlockHash) == lastHash, fmt.Sprintf("snapshot=%s pending=%v", data.Snapshot.BlockNumber, data.Pending), err
	})
	values := make(map[gen.ChartMetric]gen.Decimal)
	var missingPrice bool
	for _, m := range overview.Data.Metrics {
		if m.ToTime.Unix() != int64(timestamp)+86400 || m.PreviousValue != nil || m.ChangePercent != nil {
			h.t.Fatalf("unexpected cutoff or comparison for %s: %+v", m.Metric, m)
		}
		// No Blob receipt supplies a price. The gas and burn totals are
		// known zeros, while an average without samples must stay absent.
		if m.Metric == gen.AverageBlobBaseFee {
			if len(m.Points) != 0 || m.CurrentValue != nil {
				h.t.Fatalf("published a Blob price without samples: %+v", m)
			}
			missingPrice = true
			continue
		}
		if len(m.Points) != 1 || m.CurrentValue == nil {
			h.t.Fatalf("expected only the first complete day for %s: %+v", m.Metric, m)
		}
		point := m.Points[0]
		if point.Partial || point.FromBlock != "0" || point.ToBlock != "32" || point.BucketStart.Unix() != int64(timestamp) ||
			!m.ToTime.Equal(point.BucketEnd) || point.Value != *m.CurrentValue {
			h.t.Fatalf("wrong daily window for %s: %+v", m.Metric, m)
		}
		values[m.Metric] = point.Value
	}
	// 28 ordinary blocks, four large ones, plus Genesis.
	if !missingPrice || len(values) != 17 || values[gen.Transactions] != "1360" || values[gen.GasUsed] != "28560000" || values[gen.Blocks] != "33" ||
		values[gen.Erc20Transfers] != "0" || values[gen.NftTransfers] != "0" || values[gen.BlobGasUsed] != "0" || values[gen.BlobBurnedFees] != "0" {
		h.t.Fatalf("daily charts disagree with transfer history: %v", values)
	}
	return values
}

// Attribute each committed row operation to the transaction that selected
// the replacement. A pooled backend also executes unrelated publications.
func (h *harness) installSwitchProbe(ctx context.Context) {
	_, err := h.db.Exec(ctx, `
 CREATE SCHEMA history_probe;
 CREATE TABLE history_probe.writes(xid xid8, relation text, op text);
 CREATE TABLE history_probe.switches(xid xid8 PRIMARY KEY,old_tip bytea,new_tip bytea,elapsed_ms double precision);
 CREATE FUNCTION history_probe.capture() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  INSERT INTO history_probe.writes VALUES(pg_current_xact_id(),TG_ARGV[0],TG_OP);
  RETURN NULL;
 END $$;
 CREATE FUNCTION history_probe.record_switch() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  INSERT INTO history_probe.switches VALUES(pg_current_xact_id(),NEW.old_tip,NEW.new_tip,
    extract(epoch FROM clock_timestamp()-transaction_timestamp())*1000);
  RETURN NULL;
 END $$;
 -- Parent triggers cover all partitions. DROP TRIGGER requires ACCESS
 -- EXCLUSIVE. Take the full set without waiting, so no lock upgrade
 -- can deadlock with live workers reading tables in another order.
 CREATE VIEW history_probe.roots AS
 SELECT relname FROM pg_class WHERE relnamespace='public'::regnamespace
 AND relkind IN ('r','p') AND NOT relispartition;
 CREATE FUNCTION history_probe.lock_tables() RETURNS void LANGUAGE plpgsql AS $$
 DECLARE names text;
 BEGIN
  SELECT string_agg(quote_ident(relname),',') INTO names FROM history_probe.roots;
  FOR attempt IN 1..500 LOOP
   BEGIN
    EXECUTE 'LOCK TABLE '||names||' IN ACCESS EXCLUSIVE MODE NOWAIT';
    RETURN;
   EXCEPTION WHEN lock_not_available THEN
    IF attempt=500 THEN RAISE; END IF;
   END;
   PERFORM pg_sleep(0.02);
  END LOOP;
 END $$;
 SELECT history_probe.lock_tables();
 DO $$
 DECLARE relation text;
 BEGIN
  FOR relation IN SELECT relname FROM history_probe.roots LOOP
   EXECUTE format('CREATE TRIGGER record_write AFTER INSERT OR UPDATE OR DELETE ON %I
      FOR EACH ROW EXECUTE FUNCTION history_probe.capture(%L)',relation,relation);
  END LOOP;
 END $$;
 CREATE CONSTRAINT TRIGGER measure_switch AFTER INSERT ON chain_changes DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW WHEN (NEW.kind='reorg') EXECUTE FUNCTION history_probe.record_switch();`)
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) readHistory(ctx context.Context, pool *pgxpool.Pool) historyResult {
	var result historyResult
	err := pool.QueryRow(ctx, `SELECT
 ARRAY(SELECT '0x'||encode(block_hash,'hex') FROM canonical_blocks ORDER BY number),
 ARRAY(SELECT '0x'||encode(block_hash,'hex') FROM canonical_attachments WHERE detached_seq IS NOT NULL ORDER BY number),
 ARRAY(SELECT encode(sha256(convert_to(i.evidence::text,'UTF8')),'hex') FROM block_inputs i JOIN canonical_blocks c
 ON c.chain_id=i.chain_id AND c.block_hash=i.block_hash WHERE kind IN ('trace@4','state_diff@3') AND evidence IS NOT NULL ORDER BY i.block_number,kind),
 '0x'||encode(finalized_hash,'hex') FROM chain_finality WHERE chain_id=1`).Scan(&result.Canonical, &result.Orphans, &result.Evidence, &result.Finalized)
	if err != nil {
		h.t.Fatal(err)
	}
	reader, err := query.NewPostgresReader(pool, query.Options{ChainID: 1})
	if err != nil {
		h.t.Fatal(err)
	}
	txs, _, err := reader.Transactions(ctx, "", 20)
	if err != nil || len(txs) != 20 {
		h.t.Fatalf("transaction page %d: %v", len(txs), err)
	}
	for _, tx := range txs {
		result.Transactions = append(result.Transactions, tx.Hash)
	}
	for _, hash := range result.Orphans {
		b, err := reader.Block(ctx, hash)
		if err != nil || b.Canonical || b.Hash != hash {
			h.t.Fatalf("orphan %s: %+v %v", hash, b, err)
		}
	}
	return result
}

func (h *harness) restoreHistory(ctx context.Context, timestamp uint64, want historyResult) *harness {
	// Use a second project with its own PostgreSQL volume and network.
	// The isolated copy only serves reads after the offline rotation.
	target := newAllocationHarness(h.t, "distributed", timestamp)
	target.project.Env["ETHERVIEW_CHAIN_GENESIS_HASH"] = want.Canonical[0]
	target.startDeadlockGuard(ctx)
	target.connectDatabase(ctx)
	pool := target.db
	started := time.Now()
	dump := filepath.Join(h.t.TempDir(), "history.dump")
	h.compose(ctx, "exec", "-T", "postgres", "pg_dump", "-U", "etherview", "-Fc", "-f", "/tmp/history.dump", "etherview")
	h.compose(ctx, "cp", "postgres:/tmp/history.dump", dump)
	target.compose(ctx, "cp", dump, "postgres:/tmp/history.dump")
	target.compose(ctx, "exec", "-T", "postgres", "pg_restore", "-U", "etherview", "--exit-on-error", "-d", "etherview", "/tmp/history.dump")
	if err := store.CheckSchema(ctx, pool); err != nil {
		h.t.Fatal(err)
	}
	identity, err := store.ReadChainIdentity(ctx, pool, "1")
	if err != nil || identity.GenesisHash.Hex() != want.Canonical[0] {
		h.t.Fatalf("restored chain identity %v: %v", identity, err)
	}
	if got := h.readHistory(ctx, pool); !reflect.DeepEqual(got, want) {
		h.t.Fatal("restored history differs")
	}
	tsize, err := h.project.Run(ctx, "exec", "-T", "postgres", "stat", "-c", "%s", "/tmp/history.dump")
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Logf("dump and verified restore=%s archive_bytes=%s", time.Since(started), strings.TrimSpace(string(tsize)))
	return target
}

// Replay one post-backup block into the isolated copy. Only its database
// owns the new writer term. No external delivery worker runs on the copy.
func (h *harness) resumeHistory(ctx context.Context, target *harness, height uint64, hash common.Hash, trusted store.BlockRef, orphan common.Hash) {
	t := h.t
	source, err := store.NewPostgresRepository(h.db)
	if err != nil {
		t.Fatal(err)
	}
	block, ok, err := source.BundleByHash(ctx, "1", hash)
	if err != nil || !ok {
		t.Fatalf("source block %s: %v", hash, err)
	}
	expected, err := store.ReadChainIdentity(ctx, h.db, "1")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/blocks/32/transactions?limit=1"
	page := func(server *harness) (string, string) {
		var first, second gen.TransactionListResponse
		server.mustGetJSON(ctx, path, &first)
		if first.Meta.NextCursor == nil {
			t.Fatal("missing continuation")
		}
		server.mustGetJSON(ctx, path+"&cursor="+*first.Meta.NextCursor, &second)
		if len(second.Data) != 1 {
			t.Fatal("missing second transaction")
		}
		return *first.Meta.NextCursor, second.Data[0].Hash
	}
	cursor, second := page(h)
	var home gen.HomeSnapshotResponse
	h.mustGetJSON(ctx, "/api/v1/home", &home)
	// After exporting the next block, take the original cluster and its
	// clients offline. Recovery must finish with only the copied data.
	h.finishDeadlockGuard()
	h.compose(ctx, "stop", "postgres")
	pool := target.db
	repo, err := store.NewPostgresRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	var term int64
	if err := pool.QueryRow(ctx, "SELECT term FROM chain_writers WHERE chain_id=1").Scan(&term); err != nil {
		t.Fatal(err)
	}
	anchor, err := repo.CanonicalAnchor(ctx, "1", height-1)
	if err != nil {
		t.Fatal(err)
	}
	older, ok, err := repo.CanonicalBlock(ctx, "1", trusted.Number-1)
	if err != nil || !ok {
		t.Fatalf("earlier canonical block: %v", err)
	}
	started := time.Now()
	target.compose(ctx, "run", "--rm", "--no-deps", "migration", "admin", "dataset", "rotate",
		"--config=/etc/etherview/config.yaml", "--expected-id", expected.DatasetID,
		"--finalized-number", fmt.Sprint(trusted.Number), "--finalized-hash", trusted.Hash.Hex())
	fresh, err := store.ReadChainIdentity(ctx, pool, "1")
	if err != nil || fresh.DatasetID == expected.DatasetID || fresh.GenesisHash != expected.GenesisHash {
		t.Fatalf("rotated identity %+v: %v", fresh, err)
	}
	var live bool
	if err := pool.QueryRow(ctx, "SELECT ready OR latest_number IS NOT NULL FROM sync_runtime_status WHERE chain_id=1").Scan(&live); err != nil || live {
		t.Fatalf("restored live observation=%t: %v", live, err)
	}
	acquired, err := repo.WithChainWriter(ctx, "1", 30*time.Second, func(ctx context.Context, writer store.Repository) error {
		_, next := writer.WriterIdentity()
		if next <= term {
			return fmt.Errorf("writer term %d did not advance beyond %d", next, term)
		}
		conflict := store.BlockRef{Number: trusted.Number, Hash: orphan}
		if err := writer.UpdateFinality(ctx, "1", store.Finality{Finalized: &conflict}); !errors.Is(err, store.ErrConflict) {
			return fmt.Errorf("expected rejection of finalized orphan, got %v", err)
		}
		err := writer.UpdateFinality(ctx, "1", store.Finality{Safe: &older, Finalized: &older})
		if !errors.Is(err, store.ErrFinalityRegress) {
			return fmt.Errorf("expected rejection of earlier finality, got %v", err)
		}
		_, err = writer.AppendAfter(ctx, "1", anchor, []chainbundle.Bundle{block})
		return err
	})
	if err != nil || !acquired {
		t.Fatalf("immediate writer takeover: acquired=%t err=%v", acquired, err)
	}
	tip, ok, err := repo.CanonicalTip(ctx, "1")
	if err != nil || !ok || tip.Number != height || tip.Hash != hash {
		t.Fatalf("restored tip %+v: %v", tip, err)
	}
	finality, ok, err := repo.Finality(ctx, "1")
	if err != nil || !ok || finality.Finalized == nil || finality.Finalized.Number != trusted.Number || finality.Finalized.Hash != trusted.Hash {
		t.Fatalf("restored finality %+v: %v", finality, err)
	}
	t.Logf("restored writer advanced to %d with finalized %d after %s", height, trusted.Number, time.Since(started))

	// The API can answer historical reads, but no sync role has observed
	// a live head on this copy.
	target.compose(ctx, "up", "-d", "--no-deps", "--wait", "--wait-timeout", "90", "api")
	target.resolveAPI(ctx)
	unready := target.requireHTTPStatus(ctx, "/health/ready", http.StatusServiceUnavailable)
	_ = unready.Body.Close()
	for _, test := range []struct{ path, lastEvent, code string }{
		{path + "&cursor=" + cursor, "", "invalid_cursor"},
		{"/api/v1/home?min_event_id=" + home.EventId, "", "invalid_event_id"},
		{"/api/v1/events", home.EventId, "invalid_event_cursor"},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.baseURL+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if test.lastEvent != "" {
			req.Header.Set("Last-Event-ID", test.lastEvent)
		}
		resp, err := target.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body gen.ErrorResponse
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || err != nil || body.Error.Code != test.code {
			t.Fatalf("expected %s, got %d %q: %v", test.code, resp.StatusCode, body.Error.Code, err)
		}
	}
	if next, got := page(target); next == cursor || got != second {
		t.Fatal("restored continuation did not preserve the second transaction under a new cursor")
	}
	target.assertHome(ctx, 0, hash.Hex())
}
