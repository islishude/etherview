//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/golang-jwt/jwt/v5"
	"github.com/islishude/etherview/e2e/internal/balanceoracle"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Drive two independent Reth instances with the same deterministic payloads.
// The Lighthouse smoke test keeps Preview's ordinary Amsterdam-at-Genesis
// configuration. The controlled EL fork allows reorgs and explicit withdrawals.
func TestPreviewBalanceHistory(t *testing.T) {
	var split balanceoracle.Oracle
	for _, layout := range []string{"distributed", "monolith"} {
		t.Run(layout, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), previewTimeout)
			defer cancel()
			h := newHarness(t)
			// Keep this fixture's Engine JWT outside the retained test diagnostics.
			h.project.Env["PREVIEW_NETWORK_DIR"] = t.TempDir()
			t.Cleanup(h.cleanup)
			chain, proxy := h.balanceChain(ctx, layout)
			oracle := h.assertBalanceHistory(ctx, layout, proxy, chain)
			if layout == "distributed" {
				split = oracle
			} else if split.Image != "" && !reflect.DeepEqual(split, oracle) {
				t.Fatal("the two production layouts used different images, chains or balance samples")
			}
		})
	}
}

const firstBAL = 4

var (
	reversal     = common.HexToAddress("0xfeed01")
	beneficiary  = common.HexToAddress("0xfeed02")
	feeRecipient = common.HexToAddress("0xfeed03")
)

type balanceChain struct {
	*harness
	engine *rpc.Client
}

func (h *harness) balanceChain(ctx context.Context, layout string) (*balanceChain, *balanceRPCProxy) {
	h.t.Helper()
	network := h.project.Env["PREVIEW_NETWORK_DIR"]
	if err := os.MkdirAll(filepath.Join(network, "metadata"), 0700); err != nil {
		h.t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(h.root, "preview", "genesis.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var genesis core.Genesis
	if err := json.Unmarshal(data, &genesis); err != nil {
		h.t.Fatal(err)
	}
	genesis.Config.AmsterdamTime = new(genesis.Timestamp + firstBAL)
	config, err := os.ReadFile(h.project.Env["ETHERVIEW_CONFIG_FILE"])
	if err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(h.artifacts, "balance.config.yaml")
	configured := strings.Replace(string(config), "  amsterdam_time: 0\n", fmt.Sprintf("  amsterdam_time: %d\n", *genesis.Config.AmsterdamTime), 1)
	if err = os.WriteFile(path, []byte(configured), 0644); err != nil {
		h.t.Fatal(err)
	}
	h.project.Env["ETHERVIEW_CONFIG_FILE"] = path
	// Revert on nonempty calldata. A zero-value call sends this contract's
	// entire balance to the caller. A subsequent deposit restores the balance.
	genesis.Alloc[reversal] = types.Account{Nonce: 1, Balance: big.NewInt(17), Code: common.FromHex("0x36156008575f5ffd5b3415600f57005b5f5f5f5f47335af100")}
	data, err = json.Marshal(genesis)
	if err != nil {
		h.t.Fatal(err)
	}
	var secret [32]byte
	_, _ = rand.Read(secret[:])
	// Empty files satisfy the shared bind mounts for disabled services.
	for name, raw := range map[string][]byte{
		"metadata/genesis.json": data,
		"jwt.hex":               []byte(hex.EncodeToString(secret[:])),
		"metadata/defi.json":    {}, "metadata/ens.json": {},
	} {
		if err := os.WriteFile(filepath.Join(network, name), raw, 0600); err != nil {
			h.t.Fatal(err)
		}
	}
	// Sync reads this public bind mount as UID 65532 on Linux. Keep the
	// Engine JWT private to the fixture owner and the execution client.
	if err := os.Chmod(filepath.Join(network, "metadata/genesis.json"), 0644); err != nil {
		h.t.Fatal(err)
	}
	h.project.Env["BALANCE_TRACE_ENABLED"] = "true"
	h.project.Files = append(h.project.Files, "e2e/previewmetadata/balance.compose.yaml")
	if layout == "monolith" {
		h.project.Files = append(h.project.Files, h.monolithConfig())
	}
	if err := h.project.PreviewCompilerCache(ctx, "init"); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.project.Run(ctx, "up", "-d", "--no-build", "--no-deps", "--wait", "postgres", "nats", "execution"); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.project.Run(ctx, "run", "--rm", "--no-deps", "migration"); err != nil {
		h.t.Fatal(err)
	}
	h.db, err = pgxpool.New(ctx, "postgres://etherview:"+previewDatabasePassword+"@"+h.balancePort(ctx, "postgres", 5432)+"/etherview?sslmode=disable")
	if err != nil {
		h.t.Fatal(err)
	}
	var empty bool
	if err := h.db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT FROM canonical_blocks) AND NOT EXISTS (SELECT FROM native_balance_observations)").Scan(&empty); err != nil || !empty {
		h.t.Fatalf("expected a fresh database: empty=%v, %v", empty, err)
	}
	h.http = &http.Client{Timeout: 10 * time.Second}
	h.rpc, err = rpc.DialOptions(ctx, "http://"+h.balancePort(ctx, "execution", 8545), rpc.WithHTTPClient(h.http))
	if err != nil {
		h.t.Fatal(err)
	}
	driver, err := rpc.DialOptions(ctx, "http://"+h.balancePort(ctx, "execution", 8551), rpc.WithHTTPClient(h.http), rpc.WithHTTPAuth(func(headers http.Header) error {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iat": time.Now().Unix()}).SignedString(secret[:])
		if err == nil {
			headers.Set("Authorization", "Bearer "+token)
		}
		return err
	}))
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(driver.Close)
	proxy := h.balanceProxy(ctx)
	h.startBalanceRoles(ctx, layout)
	return &balanceChain{h, driver}, proxy
}

func (h *harness) balancePort(ctx context.Context, service string, port int) string {
	h.t.Helper()
	addr, err := h.project.Port(ctx, service, port)
	if err != nil {
		h.t.Fatal(err)
	}
	return addr
}

func (h *harness) startBalanceRoles(ctx context.Context, layout string) {
	h.t.Helper()
	args := []string{"up", "-d", "--no-build", "--no-deps", "--wait", "--wait-timeout", "180", "api"}
	if layout == "distributed" {
		args = append(args, "sync", "enrich", "trace", "maintenance", "verification", "metadata")
	}
	if _, err := h.project.Run(ctx, args...); err != nil {
		h.t.Fatal(err)
	}
	h.apiURL = "http://" + h.balancePort(ctx, "api", 8080)
}

func (c *balanceChain) choose(ctx context.Context, hash common.Hash, attrs *engine.PayloadAttributes, amsterdam bool) *engine.PayloadID {
	c.t.Helper()
	method := "engine_forkchoiceUpdatedV3"
	if amsterdam {
		method = "engine_forkchoiceUpdatedV4"
	}
	var choice engine.ForkChoiceResponse
	if err := c.engine.CallContext(ctx, &choice, method, engine.ForkchoiceStateV1{HeadBlockHash: hash}, attrs); err != nil || choice.PayloadStatus.Status != "VALID" {
		c.t.Fatalf("%s for %s returned %+v, %v", method, hash, choice.PayloadStatus, err)
	}
	return choice.PayloadID
}

type balanceTx struct {
	hash   common.Hash
	status uint64
}

// Build, validate and make the payload canonical with the real Reth node.
// Engine methods change at the Amsterdam boundary. All fixture payloads are
// blob-free, and the transaction list must match the submitted signed hashes.
func (c *balanceChain) mine(ctx context.Context, parent *types.Header, withdrawals types.Withdrawals, txs ...balanceTx) *types.Header {
	c.t.Helper()
	height := parent.Number.Uint64() + 1
	amsterdam := height >= firstBAL
	getPayload, newPayload := "engine_getPayloadV5", "engine_newPayloadV4"
	if withdrawals == nil {
		withdrawals = types.Withdrawals{}
	}
	attrs := &engine.PayloadAttributes{Timestamp: parent.Time + 1, SuggestedFeeRecipient: feeRecipient, Withdrawals: withdrawals, BeaconRoot: &common.Hash{}}
	if amsterdam {
		attrs.SlotNumber = &height
		attrs.TargetGasLimit = &parent.GasLimit
		getPayload, newPayload = "engine_getPayloadV6", "engine_newPayloadV5"
	}
	id := c.choose(ctx, parent.Hash(), attrs, amsterdam)
	var result struct {
		Payload  json.RawMessage `json:"executionPayload"`
		Requests []hexutil.Bytes `json:"executionRequests"`
	}
	if err := c.engine.CallContext(ctx, &result, getPayload, id); err != nil {
		c.t.Fatal(err)
	}
	var status engine.PayloadStatusV1
	if err := c.engine.CallContext(ctx, &status, newPayload, result.Payload, []common.Hash{}, attrs.BeaconRoot, result.Requests); err != nil || status.Status != "VALID" || status.LatestValidHash == nil {
		c.t.Fatalf("block %d: %s %+v: %v", height, newPayload, status, err)
	}
	c.choose(ctx, *status.LatestValidHash, nil, amsterdam)
	var header types.Header
	c.rpcCall(ctx, &header, "eth_getBlockByNumber", hexutil.EncodeUint64(height), false)
	if header.Hash() != *status.LatestValidHash || header.ParentHash != parent.Hash() || (header.BlockAccessListHash != nil) != amsterdam {
		c.t.Fatalf("unexpected canonical block %d: %s", height, header.Hash())
	}
	for i, tx := range txs {
		receipt := c.waitReceipt(ctx, fmt.Sprintf("block %d tx %d", height, i), tx.hash)
		if receipt.BlockHash != header.Hash() || uint64(receipt.TransactionIndex) != uint64(i) || uint64(receipt.Status) != tx.status || receipt.GasUsed == 0 {
			c.t.Fatalf("unexpected receipt for block %d transaction %d: %+v", height, i, receipt)
		}
	}
	return &header
}
