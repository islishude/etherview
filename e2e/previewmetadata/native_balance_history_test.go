//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
)

// Application traffic uses this single HTTP endpoint during the history
// fixture. The independent oracle keeps its direct connection to Reth.
type balanceRPCProxy struct {
	prune    atomic.Bool
	offline  atomic.Bool
	pruned   atomic.Uint64
	denied   atomic.Uint64
	balances atomic.Uint64
	refresh  atomic.Pointer[balanceRefresh]
}

func (h *harness) balanceProxy(ctx context.Context) *balanceRPCProxy {
	h.t.Helper()
	binding, err := h.project.Port(ctx, "execution", 8545)
	if err != nil {
		h.t.Fatal(err)
	}
	upstream, err := url.Parse("http://" + binding)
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
		payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil {
			http.Error(w, "invalid fixture RPC", http.StatusBadRequest)
			return
		}
		if bytes.Contains(payload, []byte(`"eth_getBalance"`)) {
			proxy.balances.Add(1)
		}
		if proxy.offline.Load() {
			proxy.denied.Add(1)
			http.Error(w, "fixture execution outage", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		if proxy.prune.Load() && json.Unmarshal(payload, &req) == nil && (req.Method == ethrpc.BALRawMethod || req.Method == ethrpc.BALJSONMethod) {
			if barrier := proxy.refresh.Load(); barrier != nil && bytes.Contains(payload, []byte(barrier.hash.Hex())) {
				select {
				case barrier.request <- struct{}{}:
				default:
				}
				select {
				case <-barrier.release:
				case <-r.Context().Done():
					return
				}
			}
			proxy.pruned.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
			return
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
	override := filepath.Join(h.artifacts, "balance-history.yaml")
	// Provision a bounded local sweep of both selectors without affecting the
	// checked-in Preview rate limits or any other deployment.
	config := `services:
  sync:
    extra_hosts: ["host.docker.internal:host-gateway"]
  api:
    extra_hosts: ["host.docker.internal:host-gateway"]
    environment:
      ETHERVIEW_ANONYMOUS_RATE: "1000"
      ETHERVIEW_ANONYMOUS_BURST: "2000"
`
	if err := os.WriteFile(override, []byte(config), 0600); err != nil {
		h.t.Fatal(err)
	}
	h.project.Files = append(h.project.Files, override)
	if _, err := h.project.Run(ctx, "up", "-d", "--no-build", "--no-deps", "--wait", "--wait-timeout", "180", "sync", "api"); err != nil {
		h.t.Fatal(err)
	}
	return proxy
}

func (h *harness) assertBalanceHistory(ctx context.Context, layout string, proxy *balanceRPCProxy, recipient common.Address) {
	h.t.Helper()
	prunedBefore := proxy.pruned.Load()
	var tip uint64
	for _, step := range []struct {
		prune  bool
		source string
		amount int64
	}{{true, "state_diff", 7}, {false, "bal", 11}} {
		proxy.prune.Store(step.prune)
		if !step.prune {
			h.disableNewDiff(ctx, layout)
		}
		hash := h.sendTransaction(ctx, &recipient, nil, big.NewInt(step.amount))
		receipt := h.waitReceipt(ctx, "balance source transition", hash)
		if receipt.Status != 1 {
			h.t.Fatal("balance transfer failed")
		}
		tip = uint64(receipt.BlockNumber)
		waitFor(h.t, ctx, "effective "+step.source+" publication", func() (bool, string, error) {
			var source string
			err := h.db.QueryRow(ctx, `SELECT p.details->>'source' FROM effective_native_balances p
				JOIN native_balance_observations o ON o.chain_id=p.chain_id AND o.block_hash=p.block_hash
				 AND o.block_number=p.block_number AND o.indexed_generation=p.job_generation
				WHERE p.chain_id=48815 AND p.block_hash=$1 AND o.address=$2 AND o.canonical`, receipt.BlockHash.Bytes(), recipient.Bytes()).Scan(&source)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, "awaiting effective generation", nil
			}
			if err == nil && source != step.source {
				return false, source, fmt.Errorf("expected %s, got %s", step.source, source)
			}
			return err == nil, source, err
		})
	}
	if proxy.pruned.Load() == prunedBefore {
		h.t.Fatal("controlled BAL pruning was not exercised")
	}
	waitFor(h.t, ctx, "fully covered balance fixture", func() (bool, string, error) {
		var ok bool
		err := h.db.QueryRow(ctx, `SELECT genesis_complete AND indexed_through::numeric >= $1
			FROM native_balance_coverage WHERE chain_id=48815 AND indexed_through<>''`, int64(tip)).Scan(&ok)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, "waiting for verified Genesis", nil
		}
		return ok, strconv.FormatBool(ok), err
	})
	unseen := common.BytesToAddress([]byte("cold-" + layout))
	oracle, err := balanceoracle.Capture(ctx, h.rpc, h.serviceImageID(ctx, "api"), 0, tip, []common.Address{h.developer, recipient, unseen})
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
	refreshReads := h.verifyBalanceRefresh(ctx, proxy, oracle, recipient)
	var sources string
	if err := h.db.QueryRow(ctx, `SELECT string_agg(details->>'source',',' ORDER BY block_number) FROM effective_native_balances
		WHERE chain_id=48815 AND block_number BETWEEN 1 AND $1`, int64(tip)).Scan(&sources); err != nil {
		h.t.Fatal(err)
	}
	if layout == "distributed" {
		if _, err := h.project.Run(ctx, "stop", "sync"); err != nil {
			h.t.Fatal(err)
		}
	}
	// Freeze execution access only after the independently sampled range is
	// durable. Monolith's periodic background head polling remains observable.
	proxy.offline.Store(true)
	defer proxy.offline.Store(false)
	counts := func() [4]int64 {
		var n [4]int64
		if err := h.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM native_balance_observations WHERE block_number<=$1),
			(SELECT count(*) FROM balance_acquisitions WHERE block_number<=$1),
			(SELECT count(*) FROM bal_acquisitions WHERE block_number<=$1),
			(SELECT count(*) FROM account_inputs WHERE block_number<=$1 AND address=ANY($2::bytea[]))`,
			int64(tip), [][]byte{h.developer.Bytes(), recipient.Bytes(), unseen.Bytes()}).Scan(&n[0], &n[1], &n[2], &n[3]); err != nil {
			h.t.Fatal(err)
		}
		return n
	}
	if _, err := h.db.Exec(ctx, balanceoracle.InstallWriteMonitor(48815, 0, tip)); err != nil {
		h.t.Fatal(err)
	}
	before := counts()
	requests, balances := proxy.denied.Load(), proxy.balances.Load()
	results, err := oracle.Compare(func(path string, out any) error { return h.getJSON(ctx, h.apiURL+path, out) })
	after := counts()
	var writes map[string]int64
	if err := h.db.QueryRow(ctx, `SELECT balance_monitor.stop()`).Scan(&writes); err != nil {
		h.t.Fatal(err)
	}
	attempts := proxy.balances.Load() - balances
	blocked := proxy.denied.Load() - requests
	save("offline", map[string]any{
		"refresh_reads": refreshReads, "queries": results, "indexed_through": tip, "sources_by_height": sources,
		"controlled_pruning_responses": proxy.pruned.Load() - prunedBefore,
		"balance_rpc_attempts":         attempts, "denied_requests_including_background": blocked,
		"before": before, "after": after, "committed_writes": writes,
	})
	if err != nil || before != after || len(writes) != 0 || attempts != 0 || layout == "distributed" && blocked != 0 {
		h.t.Fatalf("offline balance proof: %v, counts %v -> %v, writes %v, balance RPC attempts %d, blocked requests %d", err, before, after, writes, attempts, blocked)
	}
}
