//go:build runtimee2e

package runtimee2e

import (
	"context"
	"encoding/json"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/islishude/etherview/internal/api/gen"
)

// Block 2 was replaced before the NFT deployment became canonical. The
// orphan remains discoverable by hash but must not own the height or mint.
func (h *harness) assertExplorer(ctx context.Context, contract gen.AddressSummary) {
	h.t.Helper()
	f := h.fixture
	receipt := h.waitReceipt(ctx, f.nftCreationHash)
	for _, want := range []struct {
		query, key string
		kind       gen.SearchResultKind
		canonical  bool
	}{
		{"2", receipt.BlockHash, "block", true},
		{receipt.BlockHash, receipt.BlockHash, "block", true},
		{f.orphanHash, f.orphanHash, "block", false},
		{f.nftCreationHash, f.nftCreationHash, "transaction", true},
		{f.nftAddress, f.nftAddress, "nft", true},
		{nativeTransferTarget, nativeTransferTarget, "address", true},
	} {
		var results gen.SearchResponse
		h.mustGetJSON(ctx, "/api/v1/search?q="+want.query, &results)
		if !slices.ContainsFunc(results.Data, func(hit gen.SearchResult) bool {
			if hit.Kind != want.kind || !strings.EqualFold(hit.Key, want.key) {
				return false
			}
			if hit.Kind == "block" || hit.Kind == "transaction" {
				return hit.Canonical != nil && *hit.Canonical == want.canonical
			}
			return true
		}) {
			h.t.Fatalf("search %s: %+v", want.query, results.Data)
		}
	}
	var orphan gen.BlockResponse
	h.mustGetJSON(ctx, "/api/v1/blocks/"+f.orphanHash, &orphan)
	if orphan.Data.Canonical || orphan.Data.Number != "2" || orphan.Data.Hash != f.orphanHash {
		h.t.Fatalf("orphan detail: %+v", orphan.Data)
	}
	var included gen.TransactionListResponse
	h.mustGetJSON(ctx, "/api/v1/blocks/2/transactions", &included)
	if !slices.ContainsFunc(included.Data, func(tx gen.Transaction) bool {
		return tx.Hash == f.nftCreationHash && tx.BlockHash != nil && *tx.BlockHash == receipt.BlockHash
	}) {
		h.t.Fatal("block 2 omitted the replacement branch mint")
	}

	var funded gen.AddressResponse
	h.mustGetJSON(ctx, "/api/v1/addresses/"+nativeTransferTarget, &funded)
	for _, want := range []struct {
		account gen.AddressSummary
		kind    gen.AddressOriginKind
		hash    string
	}{{contract, gen.ContractCreation, f.creationHash}, {funded.Data, gen.Funding, f.nativeHash}} {
		origin := want.account.Origin
		if origin == nil || origin.State != "found" || origin.Kind != want.kind || origin.TransactionHash == nil || *origin.TransactionHash != want.hash || origin.SourceAddress == nil || !strings.EqualFold(*origin.SourceAddress, f.accounts[0]) {
			h.t.Fatalf("origin for %s: %+v", want.account.Address, origin)
		}
	}
	response := h.requireHTTPStatus(ctx, "/api/v1/genesis/accounts", http.StatusServiceUnavailable)
	defer func() { _ = response.Body.Close() }()
	var missing gen.ErrorResponse
	if err := json.NewDecoder(response.Body).Decode(&missing); err != nil || missing.Error.Code != "capability_unavailable" || missing.Error.Details == nil || (*missing.Error.Details)["code"] != "genesis_file_not_configured" {
		h.t.Fatalf("unauthenticated allocation: %s details=%v err=%v", missing.Error.Code, missing.Error.Details, err)
	}
	h.assertMint(ctx, receipt.BlockHash)
	h.assertPublicLabels(ctx)
}

func (h *harness) assertMint(ctx context.Context, hash string) {
	h.t.Helper()
	f := h.fixture
	var tokens gen.TokenListResponse
	h.mustGetJSON(ctx, "/api/v1/tokens", &tokens)
	if !slices.ContainsFunc(tokens.Data, func(token gen.TokenContract) bool { return token.Address == f.nftAddress && token.Standard == "erc721" }) {
		h.t.Fatalf("missing NFT in directory: %+v", tokens.Data)
	}
	var tx gen.TransactionTokenTransferResponse
	var timeline gen.TokenEventListResponse
	var received gen.AddressTokenTransferListResponse
	h.mustGetJSON(ctx, "/api/v1/transactions/"+f.nftCreationHash+"/token-transfers", &tx)
	h.mustGetJSON(ctx, "/api/v1/tokens/"+f.nftAddress+"/transfers", &timeline)
	h.mustGetJSON(ctx, "/api/v1/addresses/"+f.accounts[0]+"/nft-transfers", &received)
	if tx.Data.State != "complete" || len(tx.Data.Items) != 1 || len(timeline.Data) != 1 || len(received.Data) != 1 {
		h.t.Fatalf("mint projections: transaction=%+v timeline=%+v address=%+v", tx.Data, timeline.Data, received.Data)
	}
	for _, event := range []gen.TokenEvent{tx.Data.Items[0], timeline.Data[0]} {
		if event.BlockHash != hash || event.TransactionHash != f.nftCreationHash || event.TokenAddress != f.nftAddress || event.Kind != "mint" || event.TokenId == nil || *event.TokenId != "1" || event.To == nil || !strings.EqualFold(*event.To, f.accounts[0]) || event.LogIndex != received.Data[0].LogIndex || event.SubIndex != received.Data[0].SubIndex {
			h.t.Fatalf("unexpected mint: %+v", event)
		}
	}
	if item := received.Data[0]; item.BlockHash != hash || item.TransactionHash != f.nftCreationHash || item.TokenAddress != f.nftAddress || item.Kind != "mint" || item.TokenId == nil || *item.TokenId != "1" {
		h.t.Fatalf("unexpected address transfer: %+v", item)
	}
	// Block 1 includes the unrelated ENS deployments. Starting at the
	// replacement leaves exactly one ERC-721 mint and no fungible transfers.
	end := strconv.FormatUint(f.finalHeight, 10)
	window := "?from_block=2&to_block=" + end
	var blocks gen.BlockStatListResponse
	var summary gen.AggregateStatsResponse
	h.mustGetJSON(ctx, "/api/v1/stats/blocks"+window, &blocks)
	h.mustGetJSON(ctx, "/api/v1/stats/summary"+window, &summary)
	s := summary.Data
	if uint64(len(blocks.Data)) != f.finalHeight-1 || s.FromBlock != "2" || s.ToBlock != end || s.BlockCount != strconv.FormatUint(f.finalHeight-1, 10) || s.Snapshot.BlockHash != f.finalHash || !s.Completeness.Token || s.NftTransferCount == nil || *s.NftTransferCount != "1" || s.TokenTransferCount == nil || *s.TokenTransferCount != "0" {
		details, _ := json.Marshal(s)
		h.t.Fatalf("stats rows=%d summary=%s", len(blocks.Data), details)
	}
	for _, b := range blocks.Data {
		want := "0"
		if b.BlockNumber == "2" {
			if b.BlockHash != hash {
				h.t.Fatal("statistics selected the orphan")
			}
			want = "1"
		}
		if b.NftTransferCount == nil || *b.NftTransferCount != want {
			h.t.Fatalf("block %s NFT count, want %s: %+v", b.BlockNumber, want, b)
		}
	}
}

// Distinct addresses can share a label. Removing one must neither hide the
// other candidate nor retain the removed label on an exact-address lookup.
func (h *harness) assertPublicLabels(ctx context.Context) {
	h.t.Helper()
	edit := func(action, address string, label ...string) {
		h.t.Helper()
		args := []string{"exec", "-T", h.apiService, "/etherview", "admin", "label", action, "address", address}
		args = append(args, label...)
		if _, err := h.project.Run(ctx, append(args, "--config=/etc/etherview/config.yaml")...); err != nil {
			h.t.Fatalf("label %s: %v", action, err)
		}
	}
	first, second := h.fixture.accounts[0], h.fixture.accounts[1]
	const label = "Fixture treasury"
	edit("set", first, label)
	edit("set", second, label)
	var results gen.SearchResponse
	h.mustGetJSON(ctx, "/api/v1/search?q=fixture%20treas", &results)
	if len(results.Data) != 2 {
		h.t.Fatalf("ambiguous prefix: %+v", results.Data)
	}
	for _, address := range []string{first, second} {
		if !slices.ContainsFunc(results.Data, func(item gen.SearchResult) bool {
			return item.Source == "operator_label" && item.Label == label && strings.EqualFold(item.Key, address)
		}) {
			h.t.Fatalf("missing address %s in prefix search", address)
		}
	}
	edit("delete", first)
	h.mustGetJSON(ctx, "/api/v1/search?q=fixture%20treas", &results)
	if len(results.Data) != 1 || !strings.EqualFold(results.Data[0].Key, second) {
		h.t.Fatalf("after label deletion: %+v", results.Data)
	}
	h.mustGetJSON(ctx, "/api/v1/search?q="+first, &results)
	if len(results.Data) == 0 || slices.ContainsFunc(results.Data, func(item gen.SearchResult) bool { return item.Label == label }) {
		h.t.Fatalf("stale exact address label: %+v", results.Data)
	}
}

func (h *harness) assertAddressPages(ctx context.Context) {
	h.t.Helper()
	f := h.fixture
	var receipt struct{ GasUsed, EffectiveGasPrice, BlockHash string }
	h.rpcCall(ctx, &receipt, "eth_getTransactionReceipt", f.selfHash)
	var header struct{ BaseFeePerGas string }
	h.rpcCall(ctx, &header, "eth_getBlockByHash", receipt.BlockHash, false)
	var detail gen.TransactionResponse
	h.mustGetJSON(ctx, "/api/v1/transactions/"+f.selfHash, &detail)
	tx := h.requireIncludedTransaction(detail)
	gas, price, base := mustDecodeUint64(h.t, receipt.GasUsed), mustDecodeUint64(h.t, receipt.EffectiveGasPrice), mustDecodeUint64(h.t, header.BaseFeePerGas)
	for field, want := range map[string]struct {
		got   *string
		value uint64
	}{
		"gas": {tx.GasUsed, gas}, "price": {tx.EffectiveGasPrice, price}, "base": {tx.BaseFeePerGas, base}, "fee": {tx.TxFeeWei, gas * price}, "burn": {tx.BurnedWei, gas * base},
	} {
		if want.got == nil || *want.got != strconv.FormatUint(want.value, 10) {
			h.t.Fatalf("%s differs from receipt and header", field)
		}
	}
	if tx.AccessList == nil || len(*tx.AccessList) != 1 || !strings.EqualFold((*tx.AccessList)[0].Address, nativeTransferTarget) || !slices.Equal((*tx.AccessList)[0].StorageKeys, []string{"0x" + strings.Repeat("0", 62) + "42"}) {
		h.t.Fatal("access list lost")
	}
	seen := map[string]bool{}
	root := "/api/v1/addresses/" + f.accounts[0] + "/transactions?limit=1"
	for path := root; path != "" && len(seen) < 40; {
		var page gen.TransactionListResponse
		h.mustGetJSON(ctx, path, &page)
		if len(page.Data) != 1 {
			h.t.Fatal("missing address row")
		}
		item := page.Data[0]
		if seen[item.Hash] || !strings.EqualFold(item.From, f.accounts[0]) {
			h.t.Fatalf("duplicate or unexpected sender at %s", item.Hash)
		}
		seen[item.Hash] = true
		switch item.Hash {
		case f.selfHash:
			if item.To == nil || *item.To != item.From {
				h.t.Fatal("self direction lost")
			}
		case f.failedHash:
			if item.Status == nil || *item.Status != "failed" || item.To == nil || !strings.EqualFold(*item.To, f.contractAddress) {
				h.t.Fatal("failed call direction lost")
			}
		case f.creationHash:
			if item.To != nil || item.ContractAddress == nil || !strings.EqualFold(*item.ContractAddress, f.contractAddress) {
				h.t.Fatal("creation direction lost")
			}
		}
		path = ""
		if page.Meta.NextCursor != nil {
			path = root + "&cursor=" + url.QueryEscape(*page.Meta.NextCursor)
		}
	}
	if !seen[f.selfHash] || !seen[f.failedHash] || !seen[f.creationHash] {
		h.t.Fatal("missing address activity across cursor")
	}
}

func (h *harness) assertQueued(ctx context.Context) {
	h.t.Helper()
	from := h.fixture.accounts[3]
	nonce := h.pendingNonce(ctx, from)
	var hashes []string
	for _, n := range []uint64{nonce, nonce + 2} {
		hashes = append(hashes, h.sendTransaction(ctx, map[string]any{"from": from, "to": nativeTransferTarget, "nonce": hexutil.EncodeUint64(n), "value": "0xb", "gas": "0x5208", "gasPrice": "0x3b9aca00"}))
	}
	var page gen.PendingTransactionListResponse
	waitFor(h.t, ctx, "pending and queued nonce gap", func() (bool, string, error) {
		var current gen.PendingTransactionListResponse
		err := h.getJSON(ctx, "/api/v1/pending?limit=1", &current)
		page = current
		return err == nil && len(current.Data) == 1 && current.Meta.NextCursor != nil, "two observations", err
	})
	path := "/api/v1/pending?limit=1&cursor=" + url.QueryEscape(*page.Meta.NextCursor)
	var next gen.PendingTransactionListResponse
	h.mustGetJSON(ctx, path, &next)
	if len(next.Data) != 1 || page.Data[0].Endpoint == "" || page.Data[0].Endpoint != next.Data[0].Endpoint {
		h.t.Fatal("mempool snapshot source mismatch")
	}
	for i, hash := range hashes {
		if !slices.ContainsFunc([]gen.PendingTransaction{page.Data[0], next.Data[0]}, func(row gen.PendingTransaction) bool {
			return row.Hash == hash && row.Nonce == strconv.FormatUint(nonce+uint64(i*2), 10) && row.ExpiresAt.After(row.LastSeenAt)
		}) {
			h.t.Fatal("missing queued nonce")
		}
	}
	waitFor(h.t, ctx, "expire original mempool snapshot", func() (bool, string, error) {
		res, err := h.request(ctx, path)
		if err != nil {
			return false, "pending", err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode == 200 {
			return false, "retained", nil
		}
		var failure gen.ErrorResponse
		err = json.NewDecoder(res.Body).Decode(&failure)
		return res.StatusCode == 400 && failure.Error.Code == "invalid_cursor", failure.Error.Code, err
	})
}
