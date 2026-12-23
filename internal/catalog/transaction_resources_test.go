package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func TestRepeatedLogABIDecodingIsScopedToExecutionIdentity(t *testing.T) {
	address := common.Address{1}
	abi := []byte(`[{"type":"event","name":"Ping","anonymous":false,"inputs":[]}]`)
	var steps []catalogQueryStep
	for _, hash := range []common.Hash{{2}, {3}} {
		steps = append(steps, catalogQueryStep{contains: "WITH target_code AS", rows: catalogRows(10, []any{hash[:], abi, "verified", "exact_address", address[:], hash[:], make([]byte, 32), "0", nil, false})})
	}
	tx := &catalogSQLConn{backend: &catalogSQLBackend{steps: steps}}
	budget := &logReadBudget{bytes: 2 * len(abi), candidates: 2}
	for _, hash := range []common.Hash{{2}, {2}, {3}, {2}} {
		decoded, err := resolveTransactionLogDecodingBudget(t.Context(), tx, "1", 10, bytesOf(1, 32), address, []common.Hash{crypto.Keccak256Hash([]byte("Ping()"))}, nil, dbgen.CatalogTransactionLogsRow{ExecutionCodeHash: hash[:]}, budget)
		if err != nil || decoded.Status != "decoded" || decoded.ABISource == nil || decoded.ABISource.CodeHash != hash.Hex() {
			t.Fatalf("execution %s decoded %+v: %v", hash, decoded, err)
		}
	}
}
func transactionResourceIdentityStep(blockHash []byte) catalogQueryStep {
	return catalogQueryStep{
		contains: "FROM transaction_inclusions AS inclusion",
		rows:     catalogRows(6, []any{"100", blockHash, int64(7), true, int64(10), int64(1)}),
	}
}

func transactionResourceStageStep(state string, generation int64) catalogQueryStep {
	return catalogQueryStep{
		contains: "FROM published_block_stage_results",
		rows:     catalogRows(2, []any{state, generation}),
	}
}

func internalTransactionRow(path string, callType string, created bool, value string) []any {
	to, createdAddress := any(bytesOf(0x22, 20)), any(nil)
	if created {
		to, createdAddress = nil, bytesOf(0x33, 20)
	}
	return []any{
		path, int64(len(strings.Split(path, "."))), callType,
		bytesOf(0x11, 20), to, createdAddress, value,
	}
}

func TestTransactionInternalTransactionsAreFilteredPaginatedAndGenerationBound(t *testing.T) {
	blockHash := bytesOf(0xaa, 32)
	txHash := "0x" + strings.Repeat("bb", 32)
	catalog, backend := openCatalog(t,
		transactionResourceIdentityStep(blockHash),
		transactionResourceStageStep("complete", 3),
		catalogQueryStep{
			contains: "trace.depth > 0",
			rows: catalogRows(7,
				internalTransactionRow("0", "CALL", false, "1"),
				internalTransactionRow("1.0", "CREATE2", true, "2"),
				internalTransactionRow("2", "SELFDESTRUCT", false, "3"),
			),
			check: func(arguments []any) error {
				if len(arguments) != 5 || arguments[4] != int32(3) || arguments[3] != int32(0) {
					return fmt.Errorf("unexpected first-page arguments: %v", arguments)
				}
				return nil
			},
		},
	)
	page, err := catalog.TransactionInternalTransactions(context.Background(), TransactionResourceRequest{
		ChainID: "1", TransactionHash: txHash, Limit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" || page.Identity.State != StageComplete ||
		page.Items[0].Value != "1" || page.Items[1].CreatedAddress == nil {
		t.Fatalf("page=%+v", page)
	}
	backend.mu.Lock()
	query := backend.queries[len(backend.queries)-1]
	backend.mu.Unlock()
	for _, fragment := range []string{
		"trace.value > 0", "trace.reverted = false",
		"ORDER BY string_to_array(trace.trace_path, '.')::bigint[]",
	} {
		if !strings.Contains(query, fragment) {
			t.Fatalf("internal transaction query lacks %q: %s", fragment, query)
		}
	}
	assertCatalogConsumed(t, backend)

	stale, staleBackend := openCatalog(t,
		transactionResourceIdentityStep(blockHash),
		transactionResourceStageStep("complete", 4),
	)
	_, err = stale.TransactionInternalTransactions(context.Background(), TransactionResourceRequest{
		ChainID: "1", TransactionHash: txHash, Cursor: page.NextCursor, Limit: 2,
	})
	if !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("stale cursor error=%v", err)
	}
	assertCatalogConsumed(t, staleBackend)
}

func TestTransactionInternalTransactionsPreserveUnavailableAndEmptyStates(t *testing.T) {
	txHash := "0x" + strings.Repeat("bb", 32)
	for _, test := range []struct {
		name  string
		state string
		query bool
	}{
		{name: "unavailable", state: "unavailable"},
		{name: "failed", state: "failed"},
		{name: "complete empty", state: "complete", query: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := []catalogQueryStep{
				transactionResourceIdentityStep(bytesOf(0xaa, 32)),
				transactionResourceStageStep(test.state, 3),
			}
			if test.query {
				steps = append(steps, catalogQueryStep{contains: "FROM canonical_normalized_traces AS trace", rows: catalogRows(7)})
			}
			catalog, backend := openCatalog(t, steps...)
			page, err := catalog.TransactionInternalTransactions(context.Background(), TransactionResourceRequest{
				ChainID: "1", TransactionHash: txHash, Limit: 10,
			})
			if err != nil || string(page.Identity.State) != test.state || len(page.Items) != 0 || page.Items == nil {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}

func TestTransactionStateChangesPreserveNullableValuesAndBindInclusion(t *testing.T) {
	blockHash := bytesOf(0xaa, 32)
	txHash := bytesOf(0xbb, 32)
	reader, backend := openCatalog(t,
		transactionResourceIdentityStep(blockHash), transactionResourceStageStep("complete", 9),
		catalogQueryStep{contains: "FROM canonical_transaction_state_changes", rows: catalogRows(5,
			[]any{bytesOf(1, 20), "balance", nil, nil, "0"},
			[]any{bytesOf(2, 20), "storage", bytesOf(3, 32), "", nil},
		), check: func(args []any) error {
			if !reflect.DeepEqual(args[1], blockHash) || !reflect.DeepEqual(args[2], txHash) {
				return fmt.Errorf("unexpected inclusion arguments %v", args)
			}
			return nil
		}},
	)
	page, err := reader.TransactionStateChanges(context.Background(), TransactionResourceRequest{
		ChainID: "1", TransactionHash: "0x" + strings.Repeat("BB", 32),
	})
	want := TransactionResourceIdentity{ChainID: "1", BlockNumber: "100", BlockHash: "0x" + strings.Repeat("aa", 32),
		TransactionHash: "0x" + strings.Repeat("bb", 32), TransactionIndex: "7", State: StageComplete}
	if err != nil || page.Identity != want || len(page.Items) != 2 {
		t.Fatalf("page=%+v error=%v", page, err)
	}
	first, second := page.Items[0], page.Items[1]
	if first.StorageKey != nil || first.Before != nil || first.After == nil || *first.After != "0" ||
		second.StorageKey == nil || *second.StorageKey != "0x"+strings.Repeat("03", 32) ||
		second.Before == nil || *second.Before != "" || second.After != nil {
		t.Fatalf("changes=%+v", page.Items)
	}
	if len(backend.begins) != 1 {
		t.Fatalf("opened %d snapshots", len(backend.begins))
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionStateChangesRejectMissingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		steps       []catalogQueryStep
		want        error
		wantMessage string
	}{
		{"gap", []catalogQueryStep{{contains: "CatalogTransactionResourceIdentity", rows: catalogRows(6)}, {contains: "CoreHistoryComplete", rows: catalogRows(1, []any{false})}}, ErrUnavailable, ""},
		{"unknown transaction", []catalogQueryStep{{contains: "CatalogTransactionResourceIdentity", rows: catalogRows(6)}, {contains: "CoreHistoryComplete", rows: catalogRows(1, []any{true})}}, ErrNotFound, ""},
		{"missing generation", []catalogQueryStep{transactionResourceIdentityStep(bytesOf(1, 32)),
			{contains: "CatalogTransactionStageState", rows: catalogRows(2, []any{"complete", nil})}}, nil, "read transaction stage state: invalid stored query value"},
		{"both values null", []catalogQueryStep{transactionResourceIdentityStep(bytesOf(1, 32)), transactionResourceStageStep("complete", 1),
			{contains: "CatalogTransactionStateChanges", rows: catalogRows(5, []any{bytesOf(2, 20), "nonce", nil, nil, nil})}}, ErrCorruptData, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, backend := openCatalog(t, tc.steps...)
			page, err := reader.TransactionStateChanges(context.Background(), TransactionResourceRequest{ChainID: "1", TransactionHash: "0x" + strings.Repeat("bb", 32)})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || (tc.wantMessage != "" && err.Error() != tc.wantMessage) || page.Items != nil {
				t.Fatalf("page=%+v error=%v", page, err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}

func TestTransactionLogsRequireMatchingWireIdentity(t *testing.T) {
	block := common.BytesToHash(bytesOf(0xaa, 32))
	transaction := common.BytesToHash(bytesOf(0xbb, 32))
	for _, tc := range []struct {
		name   string
		change func(*types.Log)
	}{
		{"exact", nil},
		{"block hash", func(l *types.Log) { l.BlockHash = transaction }},
		{"transaction hash", func(l *types.Log) { l.TxHash = block }},
		{"transaction index", func(l *types.Log) { l.TxIndex++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := types.Log{BlockNumber: 100, BlockHash: block, TxHash: transaction, TxIndex: 7, Topics: []common.Hash{}}
			if tc.change != nil {
				tc.change(&log)
			}
			raw, err := json.Marshal(log)
			if err != nil {
				t.Fatal(err)
			}
			row := []any{int64(0), raw, log.Address.Bytes(), "decoded", nil, nil, "high", nil, nil, nil, log.Address.Bytes(), nil, nil, nil, nil, nil, nil, false, nil, int64(len(raw))}
			steps := []catalogQueryStep{transactionResourceIdentityStep(block.Bytes()),
				{contains: "CatalogTransactionLogIndices", rows: catalogRows(1, []any{int64(0)})},
				{contains: "CatalogTransactionLogs", rows: catalogRows(len(row), row)}}
			if tc.change == nil {
				steps = append(steps, catalogQueryStep{contains: "CatalogTransactionLogABICandidates", rows: catalogRows(10)})
			}
			reader, backend := openCatalog(t, steps...)
			page, err := reader.TransactionLogs(context.Background(), TransactionResourceRequest{ChainID: "1", TransactionHash: transaction.Hex()})
			if tc.change != nil {
				if !errors.Is(err, ErrCorruptData) || page.Items != nil {
					t.Fatalf("page=%+v error=%v", page, err)
				}
			} else if err != nil || len(page.Items) != 1 || page.Items[0].Decoding.Attribution.Mode != "address_fallback" || page.Items[0].Decoding.Signature != "" || page.Items[0].Decoding.ABISource != nil {
				t.Fatalf("page=%+v error=%v", page, err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}
