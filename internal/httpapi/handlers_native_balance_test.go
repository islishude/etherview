package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/observability"
	"github.com/islishude/etherview/internal/publicquery"
)

type historyReaderFunc func(context.Context, publicquery.HistoricalBalanceRequest) (gen.HistoricalBalance, error)

func (f historyReaderFunc) HistoricalBalance(ctx context.Context, request publicquery.HistoricalBalanceRequest) (gen.HistoricalBalance, error) {
	return f(ctx, request)
}

func TestHistoricalBalanceSelectorsAndMetrics(t *testing.T) {
	t.Parallel()
	const maxHeight = "18446744073709551615"
	const maximum = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
	address := common.HexToAddress("0xbeef")
	hash := common.HexToHash("0xca11")
	want := gen.HistoricalBalance{ChainId: "1", Address: address.Hex(), BlockHash: hash.Hex(), BlockNumber: maxHeight, Balance: maximum}
	registry := observability.NewRegistry("test", "api")
	reader := historyReaderFunc(func(_ context.Context, request publicquery.HistoricalBalanceRequest) (gen.HistoricalBalance, error) {
		if request.Address != address {
			t.Fatalf("unexpected address %s", request.Address)
		}
		if request.BlockHash != nil {
			if *request.BlockHash != hash {
				t.Fatal("wrong hash")
			}
		} else if request.BlockNumber != ^uint64(0) {
			t.Fatalf("unexpected block number %d", request.BlockNumber)
		}
		return want, nil
	})
	handler, err := New(Options{Config: config.Default(), Reader: fakeReader{}, BalanceHistory: reader, ObserveBalanceHistory: registry.ObserveNativeBalanceHistory})
	if err != nil {
		t.Fatal(err)
	}
	get := func(address, selector string) *httptest.ResponseRecorder {
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/api/v1/addresses/"+address+"/balance"+selector, nil))
		return result
	}
	for _, selector := range []string{"?block_number=" + maxHeight, "?block_hash=" + hash.Hex()} {
		result := get(address.Hex(), selector)
		var response gen.HistoricalBalanceResponse
		if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &response) != nil || response.Data != want {
			t.Fatalf("%s returned %d %s", selector, result.Code, result.Body)
		}
	}
	for _, selector := range []string{"", "?block_number=", "?block_number=01", "?block_number=0x1", "?block_number=-1", "?block_number=18446744073709551616", "?block_number=0&block_number=0", "?block_number=0&block_hash=" + hash.Hex(), "?block_hash=" + hash.Hex() + "&block_hash=" + hash.Hex(), "?block_hash=0x10", "?block_number=0&bad=%ff%", "?block_tag=latest"} {
		result := get(address.Hex(), selector)
		if result.Code != http.StatusUnprocessableEntity || !strings.Contains(result.Body.String(), `"code":"invalid_query"`) {
			t.Fatalf("%s returned %d %s", selector, result.Code, result.Body)
		}
	}
	if result := get("0x1", "?block_number=0"); result.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid address returned %d", result.Code)
	}
	registry.ObserveNativeBalanceHistory("untrusted-input")
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), `etherview_native_balance_history_queries_total{result="known"} 2`) || strings.Contains(scrape.Body.String(), "untrusted-input") {
		t.Fatal("history metrics lost successful queries or exposed unbounded labels")
	}
}
