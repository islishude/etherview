//go:build runtimee2e

package runtimee2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/islishude/etherview/internal/api/gen"
)

func (h *harness) enableDeveloperReads() {
	h.t.Helper()
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		h.t.Fatal(err)
	}
	pepper := hex.EncodeToString(raw[:])
	h.project.Env["ETHERVIEW_RUNTIME_API_KEY_PEPPER"] = pepper
	h.secrets = append(h.secrets, pepper)
}

func (h *harness) developerReadKey(ctx context.Context) string {
	h.t.Helper()
	if h.developerKey == "" {
		output, err := h.project.Run(ctx, "exec", "-T", h.apiService,
			"/etherview", "admin", "api-key", "create", "--config=/etc/etherview/config.yaml",
			"--name=developer-e2e", "--scope=api:read", "--rate=100", "--burst=200")
		if err != nil {
			h.t.Fatal(err)
		}
		var issued struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(output, &issued); err != nil || issued.Token == "" {
			h.t.Fatalf("decode developer key: %v", err)
		}
		h.secrets = append(h.secrets, issued.Token)
		h.developerKey = issued.Token
	}
	return h.developerKey
}

func (h *harness) captureDeveloperReads(ctx context.Context) (string, string, string) {
	h.t.Helper()
	const root = "/api/v1/developer/"
	var transactions gen.TransactionListResponse
	h.mustGetJSON(ctx, root+"transactions?from="+h.fixture.accounts[0]+"&to="+nativeTransferTarget+"&operator=and&sort=asc", &transactions)
	found := false
	for _, tx := range transactions.Data {
		if strings.EqualFold(tx.Hash, h.fixture.nativeHash) {
			found = true
			break
		}
	}
	if !found || transactions.Meta.Browsing == nil || transactions.Meta.Browsing.State != "complete" {
		h.t.Fatalf("filtered transactions omitted %s or incomplete: %+v", h.fixture.nativeHash, transactions)
	}

	var funding gen.FirstFundingResponse
	h.mustGetJSON(ctx, root+"addresses/"+nativeTransferTarget+"/first-funding", &funding)
	f := funding.Data
	native := h.waitReceipt(ctx, h.fixture.nativeHash)
	if !strings.EqualFold(f.TransactionHash, h.fixture.nativeHash) || !strings.EqualFold(f.SourceAddress, h.fixture.accounts[0]) ||
		f.ValueWei != "11" || f.BlockHash != native.BlockHash || f.TracePath != "" || f.AccountType != "eoa" {
		h.t.Fatalf("first funding=%+v, want transfer %s value 11 at %s", f, h.fixture.nativeHash, native.BlockHash)
	}
	failed := h.waitReceipt(ctx, h.fixture.failedHash)
	var status gen.DeveloperTransactionStatusResponse
	var receipt gen.DeveloperReceiptStatusResponse
	path := root + "transactions/" + h.fixture.failedHash
	h.mustGetJSON(ctx, path+"/status", &status)
	h.mustGetJSON(ctx, path+"/receipt-status", &receipt)
	if failed.Status != "0x0" || status.Data.Status != "failure" || receipt.Data.Status != "0" || status.Data.BlockHash != failed.BlockHash || receipt.Data.BlockHash != failed.BlockHash ||
		status.Data.TransactionHash != h.fixture.failedHash || receipt.Data.TransactionIndex != status.Data.TransactionIndex {
		h.t.Fatalf("failed receipt=%+v status=%+v receipt-status=%+v", failed, status.Data, receipt.Data)
	}

	height := strconv.FormatUint(h.fixture.finalHeight, 10)
	var response gen.BlockCountsResponse
	h.mustGetJSON(ctx, root+"stats/blocks/"+height+"/counts", &response)
	c := response.Data
	var n hexutil.Uint64
	h.rpcCall(ctx, &n, "eth_getBlockTransactionCountByHash", h.fixture.finalHash)
	if c.Number != height || c.Hash != h.fixture.finalHash || n == 0 || c.Transactions != strconv.FormatUint(uint64(n), 10) ||
		c.TraceState != "complete" || c.TokenState != "complete" || c.InternalTransactions == nil || c.Erc20Transfers == nil || c.Erc721Transfers == nil || c.Erc1155Transfers == nil {
		h.t.Fatalf("block counts=%+v want %d transactions at %s", c, n, h.fixture.finalHash)
	}
	return strings.ToLower(h.fixture.nativeHash), f.BlockNumber + ":" + f.ValueWei + ":" + f.TransactionHash, c.Number + ":" + c.Transactions + ":" + *c.InternalTransactions
}
