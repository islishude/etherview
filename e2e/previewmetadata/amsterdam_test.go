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
     WHERE o.chain_id=48815 AND o.block_hash=$1 AND o.address=$2 AND o.canonical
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

	for _, path := range []string{"/transactions/" + hash.Hex() + "/native-transfers", "/addresses/" + destination.Hex() + "/native-transfers"} {
		waitFor(h.t, ctx, "Amsterdam indexed native transfer", func() (bool, string, error) {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.apiURL+"/api/v1"+path, nil)
			if err != nil {
				return false, "", err
			}
			response, err := h.http.Do(request)
			if err != nil {
				return false, "", err
			}
			defer response.Body.Close() //nolint:errcheck
			if response.StatusCode == http.StatusServiceUnavailable || response.StatusCode == http.StatusNotFound {
				return false, fmt.Sprintf("status %d", response.StatusCode), nil
			}
			if response.StatusCode != http.StatusOK {
				return false, "", fmt.Errorf("native API status %d", response.StatusCode)
			}
			var payload gen.NativeTransferListResponse
			if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
				return false, "", err
			}
			if !payload.Applicable || len(payload.Data) != 1 {
				return false, "native transfer pending", nil
			}
			item := payload.Data[0]
			if item.Amount != "9007199254740993" || item.TransactionHash != strings.ToLower(hash.Hex()) || item.BlockHash != strings.ToLower(receipt.BlockHash.Hex()) || !strings.EqualFold(item.From, h.developer.Hex()) || !strings.EqualFold(item.To, destination.Hex()) {
				return false, "", fmt.Errorf("unexpected native transfer %+v", item)
			}
			return true, "", nil
		})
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
	if _, err := h.project.Run(ctx, "exec", "-T", "api", "/etherview", "repair", "--config=/etc/etherview/config.yaml", "--from", height, "--to", height, "--stage", "core", "--allow-finalized", "--reason", reason); err != nil {
		h.t.Fatal(err)
	}
	waitFor(h.t, ctx, "sync-owned repair and trace", func() (bool, string, error) {
		var status string
		var trace bool
		err := h.db.QueryRow(ctx, `SELECT status,EXISTS(SELECT 1 FROM block_inputs WHERE chain_id=48815 AND block_hash=$2 AND kind='trace@4' AND evidence IS NOT NULL)
			FROM repair_requests WHERE reason=$1`, reason, receipt.BlockHash.Bytes()).Scan(&status, &trace)
		if status == "failed" {
			return false, status, fmt.Errorf("core repair failed at %s", height)
		}
		return status == "done" && trace, status, err
	})

	// Core repair removes derived facts without scheduling enrichment.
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
	if response.StatusCode != http.StatusServiceUnavailable || err != nil || gap.Error.Code != "capability_unavailable" ||
		gap.Error.Details == nil || (*gap.Error.Details)["code"] != "balance_coverage_incomplete" {
		h.t.Fatalf("history across repair gap returned HTTP %d %+v, %v", response.StatusCode, gap.Error, err)
	}
	if _, err := h.project.Run(ctx, "exec", "-T", "api", "/etherview", "reindex", "--config=/etc/etherview/config.yaml", "--stage", "native_balance", "--only-missing", "--from", height, "--to", height, "--allow-finalized", "--reason", "Preview balance recovery "+receipt.BlockHash.Hex()); err != nil {
		h.t.Fatal(err)
	}
	waitFor(h.t, ctx, "effective balance after Core repair", func() (bool, string, error) {
		var effective bool
		err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM effective_native_balances WHERE chain_id=48815 AND block_hash=$1 AND details->>'source'='bal')`, receipt.BlockHash.Bytes()).Scan(&effective)
		return effective, "waiting for fresh BAL", err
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
