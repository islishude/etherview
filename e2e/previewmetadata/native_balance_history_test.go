//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
)

// Application traffic uses this single HTTP endpoint during the history
// fixture. The independent oracle keeps its direct connection to Reth.
type balanceRPCProxy struct {
	poll     atomic.Pointer[balanceRefresh]
	requests atomic.Uint64
	prune    atomic.Bool
	offline  atomic.Bool
	pruned   atomic.Uint64

	balances atomic.Uint64
	refresh  atomic.Pointer[balanceRefresh]
}

func (h *harness) balanceProxy(ctx context.Context) *balanceRPCProxy {
	h.t.Helper()
	upstream, err := url.Parse("http://" + h.balancePort(ctx, "execution", 8545))
	if err != nil {
		h.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	proxy := new(balanceRPCProxy)
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		h.t.Fatal(err)
	}
	path := "/" + rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		proxy.requests.Add(1)
		payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil {
			http.Error(w, "invalid fixture RPC", http.StatusBadRequest)
			return
		}
		if bytes.Contains(payload, []byte(`"eth_getBalance"`)) {
			proxy.balances.Add(1)
		}
		if poll := proxy.poll.Load(); poll != nil && bytes.Contains(payload, []byte(`"eth_blockNumber"`)) {
			poll.hold(r.Context())
			http.Error(w, "fixture poll suspended", http.StatusServiceUnavailable)
			return
		}
		if proxy.offline.Load() {
			http.Error(w, "fixture execution outage", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		if json.Unmarshal(payload, &req) == nil && (req.Method == ethrpc.BALRawMethod || req.Method == ethrpc.BALJSONMethod) {
			if barrier := proxy.refresh.Load(); barrier != nil && bytes.Contains(payload, []byte(barrier.hash.Hex())) {
				barrier.hold(r.Context())
			}
			if proxy.prune.Load() {
				proxy.pruned.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
				return
			}
		}
		r.URL.Path = "/"
		r.Host = upstream.Host
		r.Body = io.NopCloser(bytes.NewReader(payload))
		forward.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.t.Errorf("balance fixture proxy: %v", err)
		}
	}()
	h.t.Cleanup(func() { _ = server.Close() })
	h.project.Env["ETHERVIEW_RPC_URLS"] = fmt.Sprintf("http://host.docker.internal:%d%s", listener.Addr().(*net.TCPAddr).Port, path)
	return proxy
}

func (h *harness) waitBalanceSource(ctx context.Context, block *types.Header, address common.Address, source, value string) int64 {
	h.t.Helper()
	var generation int64
	waitFor(h.t, ctx, fmt.Sprintf("block %s %s publication", block.Number, source), func() (bool, string, error) {
		var actual, balance string
		err := h.db.QueryRow(ctx, `
			SELECT p.job_generation,p.details->>'source',o.balance::text
			FROM effective_native_balances p
			JOIN native_balance_observations o ON o.chain_id=p.chain_id AND o.block_hash=p.block_hash
			    AND o.block_number=p.block_number AND o.indexed_generation=p.job_generation
			WHERE p.chain_id=48815 AND p.block_hash=$1 AND o.address=$2 AND o.canonical`,
			block.Hash().Bytes(), address.Bytes()).Scan(&generation, &actual, &balance)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, "awaiting effective generation", nil
		}
		if err == nil && (actual != source || balance != value) {
			return false, actual, fmt.Errorf("got %s balance %s, expected %s %s", actual, balance, source, value)
		}
		return err == nil, actual, err
	})
	return generation
}

func (h *harness) assertBalanceHistory(ctx context.Context, layout string, proxy *balanceRPCProxy, c *balanceChain) balanceoracle.Oracle {
	h.t.Helper()
	var genesis types.Header
	h.rpcCall(ctx, &genesis, "eth_getBlockByNumber", "0x0", false)
	// Transaction 1 drains an allocated contract through its internal call.
	// Transaction 2 restores the original 17 wei. Transaction 3 reverts and
	// still consumes sender gas. Both index sources must retain that contract.
	roundtrip := func(parent *types.Header, source string) *types.Header {
		drain := h.sendTransaction(ctx, &reversal, nil, new(big.Int))
		restore := h.sendTransaction(ctx, &reversal, nil, big.NewInt(17))
		revert := h.sendTransaction(ctx, &reversal, []byte{1}, big.NewInt(1))
		block := c.mine(ctx, parent, nil, balanceTx{drain, 1}, balanceTx{restore, 1}, balanceTx{revert, 0})
		// The two successful receipts alone could also describe a no-op. Check
		// the actual intermediate balance with an independent trace before
		// comparing the final result to the oracle.
		var changes []struct {
			Result struct {
				Post map[common.Address]struct{ Balance *hexutil.Big }
			}
		}
		h.rpcCall(ctx, &changes, "debug_traceBlockByHash", block.Hash(), ethrpc.PrestateOptions(true))
		if len(changes) != 3 {
			h.t.Fatalf("expected three traces at %s, got %d", block.Hash(), len(changes))
		}
		for i, expected := range []int64{0, 17} {
			amount := changes[i].Result.Post[reversal].Balance
			if amount == nil || amount.ToInt().Cmp(big.NewInt(expected)) != 0 {
				h.t.Fatalf("block %s transaction %d intermediate balance %v, want %d", block.Number, i, amount, expected)
			}
		}
		h.waitBalanceSource(ctx, block, reversal, source, "17")
		if source == "bal" {
			h.assertNoBALBody(ctx, block)
			h.assertPreviewRepair(ctx, h.waitReceipt(ctx, "pre-repair BAL", drain))
		}
		return block
	}
	one := roundtrip(&genesis, "state_diff")
	two := c.mine(ctx, one, types.Withdrawals{{Index: 0, Validator: 1, Address: beneficiary, Amount: 2}, {Index: 1, Validator: 2, Address: beneficiary, Amount: 3}})
	h.waitBalanceSource(ctx, two, beneficiary, "protocol_only", "5000000000")
	empty := c.mine(ctx, two, nil)
	four := roundtrip(empty, "bal")
	// Build two competing children, observe withdrawal of the first, then
	// reattach its exact hash. A previous generation cannot resume serving.
	fork := func(amount uint64) *types.Header {
		return c.mine(ctx, four, types.Withdrawals{{Index: 2, Validator: 1, Address: beneficiary, Amount: amount}})
	}
	original := fork(4)
	previous := h.waitBalanceSource(ctx, original, beneficiary, "bal", "9000000000")
	detached := fork(5)
	h.waitBalanceSource(ctx, detached, beneficiary, "bal", "10000000000")
	c.choose(ctx, original.Hash(), nil, true)
	current := h.waitBalanceSource(ctx, original, beneficiary, "bal", "9000000000")
	if current <= previous {
		h.t.Fatalf("reattached block reused generation %d instead of replacing %d", current, previous)
	}
	prunedBefore := proxy.pruned.Load()
	proxy.prune.Store(true)
	pruned := c.mine(ctx, original, nil, balanceTx{h.sendTransaction(ctx, &reversal, nil, new(big.Int)), 1})
	h.waitBalanceSource(ctx, pruned, reversal, "state_diff", "0")
	if proxy.pruned.Load() == prunedBefore {
		h.t.Fatal("controlled BAL pruning was not exercised")
	}
	proxy.prune.Store(false)
	h.project.Env["BALANCE_TRACE_ENABLED"] = "false"
	h.startBalanceRoles(ctx, layout)
	recipient := common.HexToAddress("0x1357")
	restored := c.mine(ctx, pruned, nil, balanceTx{h.sendTransaction(ctx, &recipient, nil, big.NewInt(11)), 1})
	h.waitBalanceSource(ctx, restored, recipient, "bal", "11")
	var traceIdle bool
	if err := h.db.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT FROM block_inputs WHERE block_hash=$1 AND kind IN ('trace@4','state_diff@3','full_prestate@1'))
		AND NOT EXISTS (SELECT FROM durable_jobs WHERE payload->>'block_hash'=$2 AND stage IN ('trace','state_diff'))`,
		restored.Hash().Bytes(), restored.Hash().Hex()).Scan(&traceIdle); err != nil || !traceIdle {
		h.t.Fatalf("restored BAL block caused disabled trace work: %v", err)
	}
	tip := restored.Number.Uint64()
	h.assertNoBALBody(ctx, restored)
	waitFor(h.t, ctx, "fully covered balance fixture", func() (bool, string, error) {
		var ok bool
		err := h.db.QueryRow(ctx, `SELECT genesis_complete AND indexed_through::numeric >= $1
			FROM native_balance_coverage WHERE chain_id=48815 AND indexed_through<>''`, int64(tip)).Scan(&ok)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, "waiting for verified Genesis", nil
		}
		return ok, strconv.FormatBool(ok), err
	})
	unseen := common.BytesToAddress([]byte("cold-balance"))
	oracle, err := balanceoracle.Capture(ctx, h.rpc, h.serviceImageID(ctx, "api"), 0, tip, []common.Address{h.developer, recipient, unseen, reversal, beneficiary, feeRecipient})
	if err != nil {
		h.t.Fatal(err)
	}
	save := func(name string, data any) {
		h.t.Helper()
		encoded, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.artifacts, layout+"-balance-"+name+".json"), encoded, 0600); err != nil {
			h.t.Fatal(err)
		}
	}
	save("oracle", oracle)
	// Reserve both a funded address and a never-used address.
	// Only the independent Reth oracle may query these balances before cutoff.
	refresh := balanceoracle.Oracle{}
	for _, sample := range oracle.Samples {
		if sample.BlockHash == restored.Hash().Hex() && sample.Address != unseen.Hex() && sample.Address != feeRecipient.Hex() {
			refresh.Samples = append(refresh.Samples, sample)
		}
	}
	replacementReads := h.verifyBalanceRefresh(ctx, proxy, refresh, false)
	failedReads := h.verifyBalanceRefresh(ctx, proxy, refresh, true)
	var sources string
	if err := h.db.QueryRow(ctx, `SELECT string_agg(details->>'source',',' ORDER BY block_number) FROM effective_native_balances
		WHERE chain_id=48815 AND block_number BETWEEN 1 AND $1`, int64(tip)).Scan(&sources); err != nil {
		h.t.Fatal(err)
	}
	if sources != "state_diff,protocol_only,protocol_only,bal,bal,state_diff,bal" {
		h.t.Fatalf("unexpected source history %q", sources)
	}
	// Recreate the serving process to prevent the refresh reads warming
	// any process-local state used by the subsequent offline comparisons.
	if _, err := h.project.Run(ctx, "up", "-d", "--no-build", "--no-deps", "--force-recreate", "--wait", "--wait-timeout", "180", "api"); err != nil {
		h.t.Fatal(err)
	}
	h.apiURL = "http://" + h.balancePort(ctx, "api", 8080)
	if layout == "distributed" {
		if _, err := h.project.Run(ctx, "stop", "sync"); err != nil {
			h.t.Fatal(err)
		}
	}
	// Stop new work in split mode. In all-role mode park the background
	// head poll before starting the sweep. Count every subsequent request at
	// the only configured execution endpoint, independent of RPC method.
	if layout == "monolith" {
		poll := &balanceRefresh{request: make(chan struct{}, 1), release: make(chan struct{})}
		proxy.poll.Store(poll)
		defer close(poll.release)
		select {
		case <-poll.request:
		case <-ctx.Done():
			h.t.Fatal(ctx.Err())
		case <-time.After(waitTimeout):
			h.t.Fatal("missing background poll")
		}
	}
	proxy.offline.Store(true)
	defer proxy.offline.Store(false)
	counts := func() [4]int64 {
		var n [4]int64
		if err := h.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM native_balance_observations WHERE block_number<=$1),
			(SELECT count(*) FROM balance_acquisitions WHERE block_number<=$1),
			(SELECT count(*) FROM bal_acquisitions WHERE block_number<=$1),
			(SELECT count(*) FROM account_inputs WHERE block_number<=$1 AND address=ANY($2::bytea[]))`,
			int64(tip), [][]byte{h.developer.Bytes(), recipient.Bytes(), unseen.Bytes(), reversal.Bytes(), beneficiary.Bytes(), feeRecipient.Bytes()}).Scan(&n[0], &n[1], &n[2], &n[3]); err != nil {
			h.t.Fatal(err)
		}
		return n
	}
	if _, err := h.db.Exec(ctx, balanceoracle.InstallWriteMonitor(48815, 0, tip)); err != nil {
		h.t.Fatal(err)
	}
	before := counts()
	requests, balances := proxy.requests.Load(), proxy.balances.Load()
	var responses []gen.HistoricalBalance
	results, err := oracle.Compare(func(path string, out any) error {
		if err := h.getJSON(ctx, h.apiURL+path, out); err != nil {
			return err
		}
		responses = append(responses, out.(*gen.HistoricalBalanceResponse).Data)
		return nil
	})
	save("responses", responses)
	req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, h.apiURL+"/api/v1/addresses/"+beneficiary.Hex()+"/balance?block_hash="+detached.Hash().Hex(), nil)
	if reqErr != nil {
		h.t.Fatal(reqErr)
	}
	response, reqErr := h.http.Do(req)
	if reqErr != nil {
		h.t.Fatal(reqErr)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		h.t.Fatalf("detached hash status %d", response.StatusCode)
	}
	after := counts()
	var writes map[string]int64
	if err := h.db.QueryRow(ctx, `SELECT balance_monitor.stop()`).Scan(&writes); err != nil {
		h.t.Fatal(err)
	}
	attempts := proxy.balances.Load() - balances
	blocked := proxy.requests.Load() - requests
	save("offline", map[string]any{
		"offline_only_addresses": []common.Address{unseen, feeRecipient},
		"refresh_reads":          replacementReads + failedReads,
		"replacement_reads":      replacementReads, "failure_reads": failedReads, "queries": results, "indexed_through": tip, "sources_by_height": sources,
		"controlled_pruning_responses": proxy.pruned.Load() - prunedBefore,
		"balance_rpc_attempts":         attempts, "execution_rpc_attempts": blocked,
		"orphan_status": response.StatusCode, "detached_hash": detached.Hash(),
		"reattached_hash": original.Hash(), "pre_reattachment_generation": previous, "post_reattachment_generation": current,
		"before": before, "after": after, "committed_writes": writes,
	})
	if err != nil || before != after || len(writes) != 0 || attempts != 0 || blocked != 0 {
		h.t.Fatalf("offline balance proof: %v, counts %v -> %v, writes %v, balance RPC attempts %d, blocked requests %d", err, before, after, writes, attempts, blocked)
	}
	return oracle
}

// Scan rows in the disposable database for the authenticated RLP in both
// common binary encodings and for the decoded list's balance field. Comparing
// the whole row includes job arguments, evidence and ledger details.
func (h *harness) assertNoBALBody(ctx context.Context, block *types.Header) {
	h.t.Helper()
	var body hexutil.Bytes
	h.rpcCall(ctx, &body, ethrpc.BALRawMethod, block.Hash())
	if len(body) == 0 || crypto.Keccak256Hash(body) != *block.BlockAccessListHash {
		h.t.Fatal("reference BAL authentication failed")
	}
	var retained bool
	err := h.db.QueryRow(ctx, `
  WITH payloads AS (
   SELECT to_jsonb(b)::text AS raw FROM blocks b
   UNION ALL SELECT to_jsonb(j)::text FROM durable_jobs j
   UNION ALL SELECT to_jsonb(o)::text FROM transactional_outbox o
   UNION ALL SELECT to_jsonb(j)::text FROM block_journals j
   UNION ALL SELECT to_jsonb(r)::text FROM block_stage_results r
   UNION ALL SELECT to_jsonb(p)::text FROM durable_stage_publications p
   UNION ALL SELECT to_jsonb(i)::text FROM block_inputs i
   UNION ALL SELECT to_jsonb(i)::text FROM account_inputs i
   UNION ALL SELECT to_jsonb(i)::text FROM stage_state_inputs i
   UNION ALL SELECT to_jsonb(a)::text FROM balance_acquisitions a
   UNION ALL SELECT to_jsonb(o)::text FROM native_balance_observations o
  )
  SELECT EXISTS(SELECT FROM bal_acquisitions) OR EXISTS(
   SELECT FROM payloads WHERE strpos(lower(raw),encode($1::bytea,'hex'))>0
   OR strpos(raw,$2)>0 OR strpos(raw,'balanceChanges')>0
  )`, []byte(body), base64.StdEncoding.EncodeToString(body)).Scan(&retained)
	if err != nil || retained {
		h.t.Fatalf("retained BAL in production data: %t, %v", retained, err)
	}
}
