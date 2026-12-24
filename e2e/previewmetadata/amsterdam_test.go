//go:build previewmetadatae2e

package previewmetadatae2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/state"
	"github.com/jackc/pgx/v5"
)

func (h *harness) assertAmsterdam(ctx context.Context, recipient string) rpcReceipt {
	destination := common.HexToAddress(recipient)
	hash := h.sendTransaction(ctx, &destination, nil, big.NewInt(9007199254740993))
	receipt := h.waitReceipt(ctx, "Amsterdam native transfer", hash)
	if uint64(receipt.Status) != 1 {
		h.t.Fatalf("native transfer failed: %+v", receipt)
	}
	var header *types.Header
	h.rpcCall(ctx, &header, "eth_getBlockByHash", receipt.BlockHash, false)
	if header == nil || header.SlotNumber == nil || header.BlockAccessListHash == nil {
		h.t.Fatal("Preview did not produce an Amsterdam header")
	}
	var blockRaw json.RawMessage
	h.rpcCall(ctx, &blockRaw, "eth_getBlockByHash", receipt.BlockHash, true)
	var body struct {
		Transactions []*types.Transaction `json:"transactions"`
	}
	if err := json.Unmarshal(blockRaw, &body); err != nil {
		h.t.Fatal(err)
	}
	block := types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: body.Transactions})
	var raw json.RawMessage
	h.rpcCall(ctx, &raw, ethrpc.BALRawMethod, receipt.BlockHash)
	if _, err := ethrpc.DecodeBAL(raw, ethrpc.BALRawMethod, block); err != nil {
		h.t.Fatalf("Reth BAL authentication: %v", err)
	}
	h.rpcCall(ctx, &raw, ethrpc.BALJSONMethod, receipt.BlockHash)
	if _, err := ethrpc.DecodeBAL(raw, ethrpc.BALJSONMethod, block); err != nil {
		h.t.Fatalf("Reth JSON BAL authentication: %v", err)
	}
	waitFor(h.t, ctx, "published BAL balance", func() (bool, string, error) {
		var balance string
		err := h.db.QueryRow(ctx, `SELECT o.balance::text FROM native_balance_observations o
     JOIN published_block_stage_results p ON p.chain_id=o.chain_id AND p.block_hash=o.block_hash
       AND p.block_number=o.block_number AND p.job_generation=o.indexed_generation
     WHERE o.chain_id=48815 AND o.block_hash=$1 AND o.address=$2
       AND p.stage='native_balance' AND p.stage_version=2 AND p.details->>'source'='bal' AND p.state='complete' AND p.details->>'outcome'='indexed'`, receipt.BlockHash.Bytes(), destination.Bytes()).Scan(&balance)
		if err == pgx.ErrNoRows {
			return false, "BAL publication pending", nil
		}
		if err != nil {
			return false, "", err
		}
		var exact hexutil.Big
		h.rpcCall(ctx, &exact, "eth_getBalance", destination, rpc.BlockNumberOrHashWithHash(receipt.BlockHash, true))
		if balance != (*big.Int)(&exact).String() {
			return false, "", fmt.Errorf("BAL balance %s differs from exact RPC %s", balance, (*big.Int)(&exact))
		}
		cache := state.PostgresNativeBalances{DB: h.db, ChainID: previewChainID}
		values, err := cache.Read(ctx, state.CanonicalRef{Number: uint64(receipt.BlockNumber), Hash: receipt.BlockHash}, []common.Address{destination})
		return values[destination] == balance, "database balance reader pending", err
	})

	var logs gen.TransactionLogResponse
	if err := h.getJSON(ctx, h.apiURL+"/api/v1/transactions/"+hash.Hex()+"/logs", &logs); err != nil {
		h.t.Fatal(err)
	}
	if logs.Data.TransactionHash != hash.Hex() || logs.Data.BlockHash != receipt.BlockHash.Hex() || len(logs.Data.Items) != 1 {
		h.t.Fatalf("unexpected Amsterdam receipt logs: %+v", logs.Data)
	}
	log := logs.Data.Items[0]
	decoded := log.Decoding
	if !strings.EqualFold(log.Address, params.SystemAddress.Hex()) || decoded.Status != "decoded" ||
		decoded.Protocol == nil || *decoded.Protocol != "eip7708" || decoded.Attribution.Mode != "protocol" ||
		decoded.AbiSource != nil || len(decoded.Arguments) != 3 || decoded.Arguments[0].Value != h.developer.Hex() ||
		decoded.Arguments[1].Value != destination.Hex() || decoded.Arguments[2].Value != "9007199254740993" {
		h.t.Fatalf("unexpected EIP-7708 log: %+v", log)
	}
	// A previously unseen address must retain its real zero result and selected
	// hash. The sync role owns the corresponding acquisition in either layout.
	unseen := common.BytesToAddress(hash.Bytes())
	var summary gen.AddressResponse
	if err := h.getJSON(ctx, h.apiURL+"/api/v1/addresses/"+unseen.Hex(), &summary); err != nil {
		h.t.Fatal(err)
	}
	if summary.Data.Balance != "0" {
		h.t.Fatalf("first address balance = %s", summary.Data.Balance)
	}
	var saved bool
	if err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM account_inputs WHERE chain_id=48815 AND operation='summary@1' AND address=$1 AND block_hash=$2 AND evidence->>'Endpoint' <> '')`, unseen.Bytes(), common.HexToHash(summary.Data.AtBlock).Bytes()).Scan(&saved); err != nil || !saved {
		h.t.Fatalf("first address input missing: saved=%t err=%v", saved, err)
	}
	return receipt
}

func (h *harness) assertPreviewRepair(ctx context.Context, receipt rpcReceipt) {
	height := strconv.FormatUint(uint64(receipt.BlockNumber), 10)
	reason := "Preview acquisition repair " + receipt.BlockHash.Hex()
	// Block only the replacement balance publication. Core withdraws the
	// publication but retains the observations, then queues a fresh generation.
	lock, err := h.db.Begin(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	var previous int64
	if err := lock.QueryRow(ctx, `SELECT indexed_generation FROM native_balance_observations
		WHERE chain_id=48815 AND block_number=$1 AND block_hash=$2
		AND indexed_generation IS NOT NULL LIMIT 1 FOR UPDATE`, uint64(receipt.BlockNumber), receipt.BlockHash.Bytes()).Scan(&previous); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.project.Run(ctx, "exec", "-T", "api", "/etherview", "repair", "--config=/etc/etherview/config.yaml", "--from", height, "--to", height, "--stage", "core", "--allow-finalized", "--reason", reason); err != nil {
		h.t.Fatal(err)
	}
	waitFor(h.t, ctx, "sync-owned repair and pending balance", func() (bool, string, error) {
		var status string
		var pending bool
		err := h.db.QueryRow(ctx, `SELECT status,EXISTS(SELECT FROM durable_jobs WHERE chain_id=48815
			AND stage='native_balance' AND payload->>'block_hash'=$2 AND requested_generation>$3 AND status IN ('queued','leased'))
			FROM repair_requests WHERE reason=$1`, reason, receipt.BlockHash.Hex(), previous).Scan(&status, &pending)
		if status == "failed" {
			return false, status, fmt.Errorf("core repair failed at %s", height)
		}
		return status == "done" && pending, status, err
	})

	// A cold address must not silently carry its Genesis zero across this gap.
	cold := common.BytesToAddress([]byte("gap-" + height))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.apiURL+"/api/v1/addresses/"+cold.Hex()+"/balance?block_number="+height, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	response, err := h.http.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	var gap gen.ErrorResponse
	err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&gap)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || err != nil || gap.Error.Code != "not_ready" {
		h.t.Fatalf("history across repair gap returned HTTP %d %+v, %v", response.StatusCode, gap.Error, err)
	}
	if err := lock.Rollback(ctx); err != nil {
		h.t.Fatal(err)
	}
	waitFor(h.t, ctx, "effective balance after Core repair", func() (bool, string, error) {
		var effective bool
		err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM effective_native_balances WHERE chain_id=48815
			AND block_hash=$1 AND job_generation>$2 AND details->>'source'='bal')
			AND EXISTS(SELECT FROM block_inputs WHERE chain_id=48815 AND block_hash=$1 AND kind='trace@4' AND evidence IS NOT NULL)`,
			receipt.BlockHash.Bytes(), previous).Scan(&effective)
		return effective, "waiting for fresh BAL and trace", err
	})
}

// Switch only this disposable project to the production all-role builder, then
// mine new data to prove it uses the same processor and public contracts.
func (h *harness) assertAmsterdamMonolith(ctx context.Context) {
	if _, err := h.project.Run(ctx, "stop", "sync", "enrich", "trace", "metadata", "maintenance", "verification"); err != nil {
		h.t.Fatal(err)
	}
	h.project.Files = append(h.project.Files, h.monolithConfig())
	if _, err := h.project.Run(ctx, "up", "-d", "--no-build", "--no-deps", "--wait", "--wait-timeout", "180", "api"); err != nil {
		h.t.Fatal(err)
	}
	h.assertPreviewRepair(ctx, h.assertAmsterdam(ctx, "0x1235"))
}

func (h *harness) monolithConfig() string {
	override := filepath.Join(h.artifacts, "amsterdam-monolith.yaml")
	config := `services:
  api:
    command: ["serve", "--roles=all", "--config=/etc/etherview/config.yaml"]
    environment:
      ETHERVIEW_VERIFICATION_UNSAFE_ALLOW_PRIVATE_DOWNLOAD_NETWORKS: "true"
      ETHERVIEW_ROLES: all
      ETHERVIEW_RPC_URLS: ${ETHERVIEW_RPC_URLS:-http://execution:8545,ws://execution:8546}
      ETHERVIEW_CONSENSUS_URL: http://lighthouse:5052
      ETHERVIEW_CONSENSUS_BLOBS_ACCESS_KEY: preview-writer
      ETHERVIEW_CONSENSUS_BLOBS_SECRET_KEY: preview-write-dev-only
      ETHERVIEW_METADATA_UNSAFE_ALLOW_PRIVATE_NETWORKS: "false"
      SSL_CERT_FILE: /run/ipfs-ca/rootCA.pem
    volumes:
      - ${PREVIEW_COMPILER_CACHE_DIR}:/var/lib/etherview/compilers
      - ${PREVIEW_NETWORK_DIR}/metadata/ens.json:/etc/etherview/ens/current.json:ro
      - ${PREVIEW_NETWORK_DIR}/metadata/defi.json:/etc/etherview/defi/current.json:ro
      - ` + filepath.Join(h.root, ".local", "preview-tls", "rootCA.pem") + `:/run/ipfs-ca/rootCA.pem:ro
`
	if err := os.WriteFile(override, []byte(config), 0600); err != nil {
		h.t.Fatal(err)
	}
	return override
}
