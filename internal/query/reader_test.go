package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"

	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/testpgx"

	"github.com/islishude/etherview/internal/erc4337"
	"github.com/islishude/etherview/internal/httpapi"
)

func TestPublicQueriesDoNotTransferFullBlockRaw(t *testing.T) {
	t.Parallel()
	for name, query := range map[string]string{
		"block by hash":        testpgx.Statement("QueryBlockByHash"),
		"block by number":      testpgx.Statement("QueryBlockByNumber"),
		"block list":           testpgx.Statement("QueryListBlocks"),
		"block list first":     testpgx.Statement("QueryListBlocksFirst"),
		"transaction":          testpgx.Statement("QueryTransactionByHash"),
		"transaction list":     testpgx.Statement("QueryListTransactionsWithMethod"),
		"block transactions":   testpgx.Statement("ListBlockTransactions"),
		"address transactions": testpgx.Statement("QueryListAddressTransactions"),
	} {
		if strings.Contains(query, "block.raw") {
			t.Errorf("%s query transfers block.raw", name)
		}
	}
}

func syncProgress(latest, indexed, highest any, ready bool) queryExpectation {
	return queryExpectation{contains: "FROM current_sync_status", columns: columns(6),
		rows: [][]any{{latest, indexed, highest, false, nil, ready}}}
}

func TestStatusDistinguishesGenesisFromUnknownOrStaleProgress(t *testing.T) {
	t.Parallel()
	failure := errors.New("progress unavailable")
	for _, test := range []struct {
		name     string
		progress queryExpectation
		ready    bool
	}{
		{"genesis", syncProgress("0", "0", "0", true), true},
		{"unknown latest", syncProgress(nil, "0", "0", true), false},
		{"different indexed height", syncProgress("0", "1", "0", true), false},
		{"different coverage", syncProgress("0", "0", "1", true), false},
		{"read failed", queryExpectation{contains: "FROM current_sync_status", err: failure}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := testDatabase(t, queryExpectation{
				contains: "configuration.configured_start AS configured_start", columns: columns(14),
				rows: [][]any{{"0", "0", "0", testHashBytes(1), nil, nil, nil, nil, false, "", "", false, "", "0"}},
			}, test.progress)
			got, err := testReader(t, db, Options{ChainID: 1}).Status(t.Context())
			if !errors.Is(err, test.progress.err) || got.CoreReady != test.ready || got.LatestBlock != 0 {
				t.Fatalf("status = %+v, error = %v", got, err)
			}
		})
	}
}

func TestStatusReportsGapFreeCheckpointAndUpstreamHead(t *testing.T) {
	t.Parallel()
	tipHash := testHashBytes(3)
	db := testDatabase(t,
		queryExpectation{contains: "configuration.configured_start AS configured_start", columns: columns(14), rows: [][]any{{
			"0", "0", "2", tipHash, "1", "0", nil, nil, false, "", "", false, "", "0",
		}}},
		syncProgress("2", "2", "2", true),
	)
	reader := testReader(t, db, Options{ChainID: 1})
	snapshot, err := reader.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.CoreReady || !snapshot.BackfillComplete || snapshot.IndexedBlock != 2 ||
		snapshot.LatestBlock != 2 || !snapshot.HighestCoveredKnown ||
		snapshot.HighestCoveredBlock != 2 || snapshot.CoverageEnd != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.SafeBlock == nil || *snapshot.SafeBlock != 1 || snapshot.FinalizedBlock == nil || *snapshot.FinalizedBlock != 0 {
		t.Fatalf("finality snapshot = %+v", snapshot)
	}
	if snapshot.Completeness.Core != gen.StageStateComplete || snapshot.Completeness.Trace != gen.StageStateUnavailable {
		t.Fatalf("completeness = %+v", snapshot.Completeness)
	}
}

func TestStatusDoesNotClaimReadyOnShorterUpstream(t *testing.T) {
	t.Parallel()
	tipHash := testHashBytes(3)
	db := testDatabase(t,
		queryExpectation{contains: "configuration.configured_start AS configured_start", columns: columns(14), rows: [][]any{{
			"0", "0", "2", tipHash, nil, nil, nil, nil, false, "", "", false, "", "0",
		}}},
		syncProgress("1", "2", "2", false),
	)
	reader := testReader(t, db, Options{ChainID: 1})
	snapshot, err := reader.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CoreReady || snapshot.BackfillComplete || snapshot.IndexedBlock != 2 ||
		snapshot.HighestCoveredBlock != 2 || snapshot.Completeness.Core != gen.StageStatePending {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestStatusUsesDurableSplitRoleHeadAndReadiness(t *testing.T) {
	t.Parallel()
	tipHash := testHashBytes(9)
	db := testDatabase(t,
		queryExpectation{contains: "configuration.configured_start AS configured_start", columns: columns(14), rows: [][]any{{
			"0", "0", "8", tipHash, nil, nil, nil, nil, false, "", "", false, "", "0",
		}}},
		syncProgress("12", "8", "8", false),
	)
	reader := testReader(t, db, Options{ChainID: 1})
	snapshot, err := reader.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.LatestBlock != 12 || snapshot.IndexedBlock != 8 || snapshot.CoreReady || snapshot.Completeness.Core != gen.StageStatePending {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestStatusDoesNotSubstituteCanonicalTipWhenRuntimeStatusIsMissing(t *testing.T) {
	t.Parallel()
	tipHash := testHashBytes(3)
	db := testDatabase(t,
		queryExpectation{contains: "configuration.configured_start AS configured_start", columns: columns(14), rows: [][]any{{
			"0", "0", "2", tipHash, nil, nil, nil, nil, false, "", "", false, "", "0",
		}}},
		queryExpectation{contains: "FROM current_sync_status", columns: columns(6)},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	snapshot, err := reader.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.LatestBlock != 0 || snapshot.IndexedBlock != 2 || snapshot.CoreReady {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestStatusReadyFromRecentWindowDuringBackfill(t *testing.T) {
	t.Parallel()
	tipHash := testHashBytes(10)
	db := testDatabase(t, queryExpectation{
		contains: "configuration.configured_start AS configured_start", columns: columns(14),
		rows: [][]any{{"0", "9", "10", tipHash, nil, nil, nil, nil, false, "", "", false, "", "0"}},
	},
		syncProgress("10", "10", "10", true),
	)
	reader := testReader(t, db, Options{ChainID: 1})
	snapshot, err := reader.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.IndexedBlock != 10 || snapshot.CoverageStart != 9 || snapshot.BackfillComplete || !snapshot.CoreReady ||
		!snapshot.HighestCoveredKnown || snapshot.HighestCoveredBlock != 10 ||
		snapshot.Completeness.Core != gen.StageStateComplete {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestStatusReportsCurrentTracePublication(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		indexed   bool
		stored    any
		want      gen.StageState
		wantError bool
	}{
		{name: "no indexed tip", want: gen.StageStatePending},
		{name: "missing publication", indexed: true, want: gen.StageStatePending},
		{name: "complete", indexed: true, stored: "complete", want: gen.StageStateComplete},
		{name: "unavailable", indexed: true, stored: "unavailable", want: gen.StageStateUnavailable},
		{name: "failed", indexed: true, stored: "failed", want: gen.StageStateFailed},
		{name: "invalid", indexed: true, stored: "pending", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var windowStart, contiguousEnd any
			var contiguousHash any
			if test.indexed {
				windowStart, contiguousEnd = "0", "169"
				contiguousHash = testHashBytes(169)
			}
			queries := []queryExpectation{{
				contains: "trace_result.block_hash = tip.block_hash",
				columns:  columns(14),
				rows: [][]any{{
					"0", windowStart, contiguousEnd, contiguousHash,
					nil, nil, test.stored, "complete", false, "", "", false, "", "0",
				}},
			}}
			if !test.wantError {
				queries = append(queries, syncProgress(contiguousEnd, contiguousEnd, contiguousEnd, test.indexed))
			}
			db := testDatabase(t, queries...)
			reader := testReader(t, db, Options{
				ChainID: 1,
				OptionalStages: gen.Completeness{
					Trace:     gen.StageStatePending,
					StateDiff: new(gen.StageStateUnavailable),
					State:     gen.StageStateComplete,
				},
			})
			snapshot, err := reader.Status(t.Context())
			if test.wantError {
				if err == nil {
					t.Fatal("invalid published trace state was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.indexed && (snapshot.Completeness.StateDiff == nil || *snapshot.Completeness.StateDiff != gen.StageStateComplete) {
				t.Fatal("persisted State Diff was hidden when new work was disabled")
			}
			if snapshot.Completeness.Trace != test.want ||
				snapshot.Completeness.State != gen.StageStateComplete {
				t.Fatalf("completeness = %+v, want trace=%s state=complete", snapshot.Completeness, test.want)
			}
		})
	}
}

func positionRangeExpectation() queryExpectation {
	return queryExpectation{contains: "BrowsingStatus", columns: columns(3), rows: [][]any{{"0", "3", "complete"}}}
}

func TestBlocksUseSnapshotBoundOpaqueCursor(t *testing.T) {
	t.Parallel()
	db := testDatabase(t,
		queryExpectation{contains: "ORDER BY canonical.number DESC", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}}},
		positionRangeExpectation(),
		queryExpectation{
			contains: "canonical.number <= $2::numeric",
			columns:  columns(18),
			rows: [][]any{
				testBlockProjectionRow(2, 3, 2, 2, true, "1", "0"),
				testBlockProjectionRow(1, 2, 1, 1, true, "1", "0"),
				testBlockProjectionRow(0, 1, 0, 0, true, "1", "0"),
			},
		},
		queryExpectation{contains: "SELECT EXISTS", columns: columns(1), rows: [][]any{{true}}},
		positionRangeExpectation(),
		queryExpectation{contains: "canonical.number < $2::numeric", columns: columns(18), rows: [][]any{
			testBlockProjectionRow(0, 1, 0, 0, true, "1", "0"),
		}},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	first, cursor, err := reader.Blocks(context.Background(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || cursor.NextCursor == "" || first[0].Number != "2" || first[1].Number != "1" {
		t.Fatalf("first page = %+v, cursor = %q", first, cursor.NextCursor)
	}
	if first[0].Finality != gen.FinalityLatest || first[1].Finality != gen.FinalitySafe {
		t.Fatalf("first-page finality = %s, %s", first[0].Finality, first[1].Finality)
	}
	if first[0].Miner == nil || *first[0].Miner != "0x52908400098527886E0F7030069857D2E4169EE7" {
		t.Fatalf("checksummed miner = %v", first[0].Miner)
	}
	if first[0].GasLimit == nil || *first[0].GasLimit != "30000000" || first[0].BaseFeePerGas == nil || *first[0].BaseFeePerGas != "1000000000" {
		t.Fatalf("decimal block quantities = %+v", first[0])
	}
	second, next, err := reader.Blocks(context.Background(), cursor.NextCursor, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || next.NextCursor != "" || second[0].Number != "0" || second[0].Finality != gen.FinalityFinalized {
		t.Fatalf("second page = %+v, next = %q", second, next.NextCursor)
	}
}

func TestBlocksRejectCursorAfterReorg(t *testing.T) {
	t.Parallel()
	cursor, err := httpapi.EncodeCursor(blockCursor{
		ChainID: "1", SnapshotNumber: 10, SnapshotHash: testHash(10),
		BeforeNumber: 8, BeforeHash: testHash(8),
	})
	if err != nil {
		t.Fatal(err)
	}
	db := testDatabase(t,
		queryExpectation{contains: "SELECT EXISTS", columns: columns(1), rows: [][]any{{false}}},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	_, _, err = reader.Blocks(context.Background(), cursor, 25)
	if !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("error = %v, want ErrInvalidCursor", err)
	}
}

func TestTransactionsUseSnapshotBoundCompositeCursor(t *testing.T) {
	t.Parallel()
	db := testDatabase(t,
		queryExpectation{contains: "ORDER BY canonical.number DESC", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}}},
		positionRangeExpectation(),
		queryExpectation{
			contains: "inclusion.block_number <= $2::numeric",
			columns:  columns(19),
			rows: [][]any{
				{testTransactionRawAt(2, 3, 102, 1), testReceiptRawAt(2, 3, 102, 1, "0x1"), "2", testHashBytes(3), int64(1), testTransactionHashBytes(102), true, "1", "0", "100", "0x3b9aca00", true, "direct", testAddressBytes(1), testHashBytes(4), "transfer(address,uint256)", "verified", "verified", false},
				// An empty selector index must skip route discovery without trusting a stale proxy signature.
				{testTransactionRawAt(2, 3, 101, 0), testReceiptRawAt(2, 3, 101, 0, "0x1"), "2", testHashBytes(3), int64(0), testTransactionHashBytes(101), true, "1", "0", "100", "0x3b9aca00", true, "direct", testAddressBytes(2), testHashBytes(5), "stale()", "proxy_implementation", "high", false},
				{testTransactionRawAt(1, 2, 100, 0), testReceiptRawAt(1, 2, 100, 0, "0x1"), "1", testHashBytes(2), int64(0), testTransactionHashBytes(100), true, "1", "0", "100", "0x3b9aca00", false, nil, nil, nil, nil, nil, nil, false},
			},
		},
		queryExpectation{contains: "SELECT EXISTS", columns: columns(1), rows: [][]any{{true}}},
		positionRangeExpectation(),
		queryExpectation{
			contains: "inclusion.tx_index < $3",
			columns:  columns(19),
			rows: [][]any{
				{testTransactionRawAt(1, 2, 100, 0), testReceiptRawAt(1, 2, 100, 0, "0x1"), "1", testHashBytes(2), int64(0), testTransactionHashBytes(100), true, "1", "0", "100", "0x3b9aca00", true, "eip7702_delegate", testAddressBytes(2), testHashBytes(5), "setValue(uint256)", "code_hash", "high", false},
			},
		},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	first, cursor, err := reader.Transactions(context.Background(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || cursor.NextCursor == "" || first[0].TransactionIndex == nil || *first[0].TransactionIndex != 1 || first[1].TransactionIndex == nil || *first[1].TransactionIndex != 0 {
		t.Fatalf("first=%+v cursor=%q", first, cursor.NextCursor)
	}
	if first[0].Method == nil || *first[0].Method != "transfer" ||
		first[0].MethodSignature == nil || *first[0].MethodSignature != "transfer(address,uint256)" ||
		first[1].Method == nil || *first[1].Method != "0xdeadbeef" || first[1].MethodSignature != nil {
		t.Fatalf("first transaction methods = %+v", first)
	}
	second, next, err := reader.Transactions(context.Background(), cursor.NextCursor, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || next.NextCursor != "" || second[0].BlockNumber == nil || *second[0].BlockNumber != "1" || second[0].Finality != gen.FinalitySafe {
		t.Fatalf("second=%+v next=%q", second, next.NextCursor)
	}
	if second[0].Method == nil || *second[0].Method != "setValue" ||
		second[0].MethodSignature == nil || *second[0].MethodSignature != "setValue(uint256)" {
		t.Fatalf("second transaction method = %+v", second[0])
	}
}

func TestProjectTransactionMethodUsesExactPriorityAndFallbacks(t *testing.T) {
	t.Parallel()
	to := gen.Address("0xde709f2102306220921060314715629080e2fb77")
	tests := []struct {
		name        string
		transaction gen.Transaction
		resolution  pgtype.Text
		signature   pgtype.Text
		wantMethod  string
		wantFull    string
	}{
		{
			name: "contract creation wins", transaction: gen.Transaction{Input: "0x6000"},
			resolution: pgtype.Text{String: "direct", Valid: true},
			signature:  pgtype.Text{String: "ignored(uint256)", Valid: true},
			wantMethod: "Contract Creation",
		},
		{
			name: "unique direct decode", transaction: gen.Transaction{To: &to, Input: "0xa9059cbb"},
			resolution: pgtype.Text{String: "direct", Valid: true},
			signature:  pgtype.Text{String: "transfer(address,uint256)", Valid: true},
			wantMethod: "transfer", wantFull: "transfer(address,uint256)",
		},
		{
			name: "unique delegated decode", transaction: gen.Transaction{To: &to, Input: "0x55241077"},
			resolution: pgtype.Text{String: "eip7702_delegate", Valid: true},
			signature:  pgtype.Text{String: "setValue(uint256)", Valid: true},
			wantMethod: "setValue", wantFull: "setValue(uint256)",
		},
		{
			name: "native transfer", transaction: gen.Transaction{To: &to, Input: "0x"},
			resolution: pgtype.Text{String: "empty", Valid: true}, wantMethod: "Native Transfer",
		},
		{
			name: "empty calldata contract call", transaction: gen.Transaction{To: &to, Input: "0x"},
			resolution: pgtype.Text{String: "direct", Valid: true}, wantMethod: "0x",
		},
		{
			name: "unknown selector", transaction: gen.Transaction{To: &to, Input: "0xDEADBEEF0102"},
			wantMethod: "0xdeadbeef",
		},
		{
			name: "malformed decoded signature falls back", transaction: gen.Transaction{To: &to, Input: "0xDEADBEEF0102"},
			signature: pgtype.Text{String: "(uint256)", Valid: true}, wantMethod: "0xdeadbeef",
		},
		{
			name: "short calldata", transaction: gen.Transaction{To: &to, Input: "0x1234"},
			wantMethod: "0x1234",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			model := test.transaction
			projectTransactionMethod(&model, test.resolution, test.signature)
			if model.Method == nil || *model.Method != test.wantMethod {
				t.Fatalf("method = %v, want %q", model.Method, test.wantMethod)
			}
			if test.wantFull == "" {
				if model.MethodSignature != nil {
					t.Fatalf("method_signature = %v, want nil", model.MethodSignature)
				}
			} else if model.MethodSignature == nil || *model.MethodSignature != test.wantFull {
				t.Fatalf("method_signature = %v, want %q", model.MethodSignature, test.wantFull)
			}
		})
	}
}

func TestTransactionsRejectCursorAfterCanonicalChange(t *testing.T) {
	t.Parallel()
	cursor, err := httpapi.EncodeCursor(transactionCursor{
		ChainID: "1", SnapshotNumber: 10, SnapshotHash: testHash(10),
		BeforeBlockNumber: 8, BeforeBlockHash: testHash(8), BeforeTxIndex: 1, BeforeTxHash: testHash(80),
	})
	if err != nil {
		t.Fatal(err)
	}
	db := testDatabase(t, queryExpectation{contains: "SELECT EXISTS", columns: columns(1), rows: [][]any{{false}}})
	reader := testReader(t, db, Options{ChainID: 1})
	_, _, err = reader.Transactions(context.Background(), cursor, 25)
	if !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("error=%v, want ErrInvalidCursor", err)
	}
}

func TestBlockTransactionsUseExactBlockIdentityAndStableIndexCursor(t *testing.T) {
	t.Parallel()
	blockHash := testHash(3)
	db := testDatabase(t,
		queryExpectation{contains: "ORDER BY canonical.number DESC", columns: columns(2), rows: [][]any{{"9", testHashBytes(10)}}},
		queryExpectation{contains: "FROM canonical_attachments a", columns: columns(5), rows: [][]any{{"2", testHashBytes(3), int64(2), int64(5), false}}},
		queryExpectation{contains: "inclusion.block_hash = $3", columns: columns(11), rows: [][]any{
			{testTransactionRawAt(2, 3, 7, 0), testReceiptRawAt(2, 3, 7, 0, "0x1"), "2", testHashBytes(3), int64(0), testTransactionHashBytes(7), false, "8", "7", "100", "0x3b9aca00"},
			{testTransactionRawAt(2, 3, 8, 1), testReceiptRawAt(2, 3, 8, 1, "0x1"), "2", testHashBytes(3), int64(1), testTransactionHashBytes(8), false, "8", "7", "100", "0x3b9aca00"},
		}},
		queryExpectation{contains: "ORDER BY canonical.number DESC", columns: columns(2), rows: [][]any{{"9", testHashBytes(10)}}},
		queryExpectation{contains: "FROM canonical_attachments a", columns: columns(5), rows: [][]any{{"2", testHashBytes(3), int64(2), int64(5), false}}},
		queryExpectation{contains: "inclusion.block_hash = $3", columns: columns(11), rows: [][]any{
			{testTransactionRawAt(2, 3, 8, 1), testReceiptRawAt(2, 3, 8, 1, "0x1"), "2", testHashBytes(3), int64(1), testTransactionHashBytes(8), false, "8", "7", "100", "0x3b9aca00"},
		}},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	first, cursor, err := reader.BlockTransactions(context.Background(), blockHash, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || cursor == "" || first[0].TransactionIndex == nil || *first[0].TransactionIndex != 0 || first[0].Canonical {
		t.Fatalf("first=%+v cursor=%q", first, cursor)
	}
	second, next, err := reader.BlockTransactions(context.Background(), blockHash, cursor, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || next != "" || second[0].TransactionIndex == nil || *second[0].TransactionIndex != 1 || second[0].Canonical {
		t.Fatalf("second=%+v next=%q", second, next)
	}
}

func TestBlockHashLookupCanReturnRetainedOrphan(t *testing.T) {
	t.Parallel()
	db := testDatabase(t, queryExpectation{
		contains: "block.hash = $2", columns: columns(18),
		rows: [][]any{testBlockProjectionRow(2, 3, 2, 0, false, "5", "4")},
	})
	reader := testReader(t, db, Options{ChainID: 1})
	block, err := reader.Block(context.Background(), testHash(3))
	if err != nil {
		t.Fatal(err)
	}
	if block.Canonical || block.Finality != gen.FinalityOrphan {
		t.Fatalf("block = %+v", block)
	}
}

func TestBlockRejectsNormalizedTransactionCountMismatch(t *testing.T) {
	t.Parallel()
	row := testBlockProjectionRow(2, 3, 2, 0, true, nil, nil)
	row[11] = int64(1)
	db := testDatabase(t, queryExpectation{
		contains: "canonical.number = $2::numeric", columns: columns(18),
		rows: [][]any{row},
	})
	reader := testReader(t, db, Options{ChainID: 1})
	if _, err := reader.Block(context.Background(), "2"); err == nil || !strings.Contains(err.Error(), "normalized inclusions") {
		t.Fatalf("error = %v", err)
	}
}

func TestTransactionDecodesDecimalQuantitiesChecksumAndReceipt(t *testing.T) {
	t.Parallel()
	db := testDatabase(t, queryExpectation{
		contains: "SELECT canonical.number::text, canonical.block_hash", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}},
	}, queryExpectation{
		contains: "FROM transaction_inclusions AS inclusion", columns: columns(11),
		rows: [][]any{{
			testTransactionRaw(2, 3, 7), testReceiptRaw(2, 3, 7, "0x1"),
			"2", testHashBytes(3), int64(0), testTransactionHashBytes(7), true, "2", "1", "100", "0x3b9aca00",
		}},
	})
	reader := testReader(t, db, Options{ChainID: 1})
	transaction, err := reader.Transaction(context.Background(), testTransactionHash(7).Hex())
	if err != nil {
		t.Fatal(err)
	}
	const maxUint256 = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
	if transaction.Value != maxUint256 || transaction.Nonce != "15" || transaction.Gas != "21000" {
		t.Fatalf("decimal transaction quantities = %+v", transaction)
	}
	if transaction.From != testTransactionSender().Hex() || transaction.To == nil || *transaction.To != "0xde709f2102306220921060314715629080e2fb77" {
		t.Fatalf("transaction addresses = %s -> %v", transaction.From, transaction.To)
	}
	if transaction.ContractAddress != nil {
		t.Fatalf("contract_address = %v, want nil for non-creation transaction", transaction.ContractAddress)
	}
	if transaction.Type == nil || *transaction.Type != "2" || transaction.Status == nil || *transaction.Status != gen.TransactionStatusSuccess {
		t.Fatalf("transaction type/status = %v/%v", transaction.Type, transaction.Status)
	}
	if transaction.Finality != gen.FinalitySafe || !transaction.Canonical {
		t.Fatalf("transaction canonicality = %+v", transaction)
	}

	if transaction.EffectiveGasPrice == nil || *transaction.EffectiveGasPrice != "2000000000" {
		t.Fatalf("effective_gas_price = %v, want %s", transaction.EffectiveGasPrice, "2000000000")
	}
	if transaction.TxFeeWei == nil || *transaction.TxFeeWei != "42000000000000" {
		t.Fatalf("tx_fee_wei = %v, want %s", transaction.TxFeeWei, "42000000000000")
	}
	if transaction.BurnedWei == nil || *transaction.BurnedWei != "21000000000000" {
		t.Fatalf("burned_wei = %v, want %s", transaction.BurnedWei, "21000000000000")
	}
	if transaction.BaseFeePerGas == nil || *transaction.BaseFeePerGas != "1000000000" {
		t.Fatalf("base_fee_per_gas = %v, want %s", transaction.BaseFeePerGas, "1000000000")
	}
	if transaction.BlobBaseFeePerGas != nil {
		t.Fatalf("blob_base_fee_per_gas = %v, want nil", transaction.BlobBaseFeePerGas)
	}
	if transaction.GasUsed == nil || *transaction.GasUsed != "21000" {
		t.Fatalf("gas_used = %v, want %s", transaction.GasUsed, "21000")
	}
	if transaction.BlockTimestamp == nil || transaction.BlockTimestamp.Unix() != 100 {
		t.Fatalf("block_timestamp = %v", transaction.BlockTimestamp)
	}
	if transaction.Confirmations == nil || *transaction.Confirmations != "1" {
		t.Fatalf("confirmations = %v", transaction.Confirmations)
	}
}

func TestTransactionReturnsOnlySuccessfulReceiptContractAddress(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name            string
		status          string
		wantContract    bool
		transactionSeed byte
	}{
		{name: "successful creation", status: "0x1", wantContract: true, transactionSeed: 21},
		{name: "failed creation", status: "0x0", transactionSeed: 22},
		{name: "pre-Byzantium creation attempt", transactionSeed: 23},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			transaction := testContractCreationTransaction(testCase.transactionSeed)
			db := testDatabase(t, queryExpectation{
				contains: "SELECT canonical.number::text, canonical.block_hash", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}},
			}, queryExpectation{
				contains: "FROM transaction_inclusions AS inclusion", columns: columns(11),
				rows: [][]any{{
					testTransactionRawFor(transaction, 2, 3, 0),
					testContractCreationReceiptRaw(2, 3, transaction, 0, testCase.status),
					"2", testHashBytes(3), int64(0), transaction.Hash().Bytes(), true, "2", "1",
					"100", nil,
				}},
			})
			reader := testReader(t, db, Options{ChainID: 1})
			model, err := reader.Transaction(context.Background(), transaction.Hash().Hex())
			if err != nil {
				t.Fatal(err)
			}
			if model.To != nil {
				t.Fatalf("to = %v, want nil for contract creation", model.To)
			}
			if testCase.status == "" && (model.Status == nil || *model.Status != "unknown") {
				t.Fatalf("receipt without status reported %v", model.Status)
			}
			if !testCase.wantContract {
				if model.ContractAddress != nil {
					t.Fatalf("contract_address = %v, want nil", model.ContractAddress)
				}
				return
			}
			expected := crypto.CreateAddress(testTransactionSender(), transaction.Nonce()).Hex()
			if model.ContractAddress == nil || *model.ContractAddress != expected {
				t.Fatalf("contract_address = %v, want %s", model.ContractAddress, expected)
			}
		})
	}
}

func TestTransactionLegacyTransactionRetainsGasPriceAndClearsBurnedWithoutBaseFee(t *testing.T) {
	t.Parallel()
	db := testDatabase(t, queryExpectation{
		contains: "SELECT canonical.number::text, canonical.block_hash", columns: columns(2), rows: [][]any{{"1", testHashBytes(3)}},
	}, queryExpectation{
		contains: "FROM transaction_inclusions AS inclusion", columns: columns(11),
		rows: [][]any{{
			testLegacyTransactionRaw(1, 3, 11), testLegacyReceiptRawAt(1, 3, 11, 0, "0x1"),
			"1", testHashBytes(3), int64(0), testLegacyTransactionHashBytes(11), true, "1", "0", "100", nil,
		}},
	})
	reader := testReader(t, db, Options{ChainID: 1})
	transaction, err := reader.Transaction(context.Background(), testLegacyTransactionHash(11).Hex())
	if err != nil {
		t.Fatal(err)
	}
	if transaction.EffectiveGasPrice == nil || *transaction.EffectiveGasPrice != "1000000000" {
		t.Fatalf("effective_gas_price = %v, want %s", transaction.EffectiveGasPrice, "1000000000")
	}
	if transaction.TxFeeWei == nil || *transaction.TxFeeWei != "21000000000000" {
		t.Fatalf("tx_fee_wei = %v, want %s", transaction.TxFeeWei, "21000000000000")
	}
	if transaction.BurnedWei == nil || *transaction.BurnedWei != "0" {
		t.Fatalf("burned_wei = %v, want %s", transaction.BurnedWei, "0")
	}
	if transaction.BaseFeePerGas != nil || transaction.BlobBaseFeePerGas != nil {
		t.Fatalf("pre-London base fees = %v/%v, want nil/nil", transaction.BaseFeePerGas, transaction.BlobBaseFeePerGas)
	}
}

func TestTransactionDoesNotReturnConfirmationsForOrphan(t *testing.T) {
	t.Parallel()
	db := testDatabase(t, queryExpectation{
		contains: "SELECT canonical.number::text, canonical.block_hash", columns: columns(2), rows: [][]any{{"3", testHashBytes(3)}},
	}, queryExpectation{
		contains: "FROM transaction_inclusions AS inclusion", columns: columns(11),
		rows: [][]any{{
			testTransactionRaw(1, 2, 5), testReceiptRawAt(1, 2, 5, 0, "0x1"),
			"1", testHashBytes(2), int64(0), testTransactionHashBytes(5), false, "1", "0", "100", "0x3b9aca00",
		}},
	})
	reader := testReader(t, db, Options{ChainID: 1})
	transaction, err := reader.Transaction(context.Background(), testTransactionHash(5).Hex())
	if err != nil {
		t.Fatal(err)
	}
	if transaction.Confirmations != nil {
		t.Fatalf("confirmations = %v", transaction.Confirmations)
	}
	if transaction.BaseFeePerGas == nil || *transaction.BaseFeePerGas != "1000000000" {
		t.Fatalf("orphan base_fee_per_gas = %v, want %s", transaction.BaseFeePerGas, "1000000000")
	}
}

func TestAddressIsHonestlyUnavailable(t *testing.T) {
	t.Parallel()
	db := testDatabase(t)
	reader := testReader(t, db, Options{ChainID: 1})
	_, err := reader.Address(context.Background(), "0x52908400098527886e0f7030069857d2e4169ee7")
	if !errors.Is(err, httpapi.ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
}

func TestExactSearchKeepsHashCollisionsAndLowAddresses(t *testing.T) {
	t.Parallel()
	registry, err := erc4337.NewRegistry(config.ERC4337Config{EntryPoints: []config.ERC4337EntryPointConfig{{
		Address: "0x433709009B8330FDa32311DF1C2AFA402eD8D009", Version: "0.9",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	tip := queryExpectation{contains: "GetCurrentQueryTip", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}}}
	db := testDatabase(t, tip,
		queryExpectation{contains: "QuerySearchHash", columns: columns(4), rows: [][]any{
			{"block", "1", "", false}, {"transaction", "", "Bundle transaction", true},
		}},
		queryExpectation{contains: "ERC4337SearchUserOperation", columns: columns(2), rows: [][]any{{testHashBytes(76), testAddressBytes(9)}}},
		tip, queryExpectation{contains: "QuerySearchDirectory", columns: columns(5)},
	)
	reader := testReader(t, db, Options{ChainID: 1, UserOperationRegistry: &registry})
	results, err := reader.Search(t.Context(), testHash(76), 1)
	if err != nil || len(results) != 3 || results[0].Kind != gen.SearchResultKindTransaction ||
		results[0].Source != gen.SearchResultSourceOperatorLabel || results[1].Kind != gen.SearchResultKindBlock ||
		results[1].Canonical == nil || *results[1].Canonical || results[2].Kind != gen.SearchResultKindUserOperation {
		t.Fatalf("ambiguous exact identity = %+v, error = %v", results, err)
	}
	address := "0x00000000000000000000000000000000000026c0"
	results, err = reader.Search(t.Context(), address, 1)
	if err != nil || len(results) != 1 || results[0].Source != gen.SearchResultSourceAddress || !strings.EqualFold(results[0].Key, address) {
		t.Fatalf("low address = %+v, error = %v", results, err)
	}
}

func TestSearchRejectsMalformedPersistedEntityKey(t *testing.T) {
	t.Parallel()
	db := testDatabase(t,
		queryExpectation{contains: "GetCurrentQueryTip", columns: columns(2), rows: [][]any{{"2", testHashBytes(3)}}},
		queryExpectation{contains: "QuerySearchDirectory", columns: columns(5), rows: [][]any{
			{"transaction", "not-a-hash", "bad", "operator_label", int32(80)},
		}},
	)
	reader := testReader(t, db, Options{ChainID: 1})
	if _, err := reader.Search(t.Context(), "bad", 20); err == nil || !strings.Contains(err.Error(), "invalid transaction") {
		t.Fatalf("error=%v", err)
	}
}

func testReader(t *testing.T, db *fakeSQLConn, options Options) *PostgresReader {
	t.Helper()
	reader, err := NewPostgresReader(db, options)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func testHash(value byte) string { return fmt.Sprintf("0x%064x", value) }

func testHashBytes(value byte) []byte {
	result := make([]byte, 32)
	result[len(result)-1] = value
	return result
}

func testAddressBytes(value byte) []byte {
	result := make([]byte, common.AddressLength)
	result[len(result)-1] = value
	return result
}

func testBlockProjectionRow(
	number uint64,
	hash, parent byte,
	transactionCount int64,
	canonical bool,
	safe, finalized any,
) []any {
	return []any{
		strconv.FormatUint(number, 10), testHashBytes(hash), testHashBytes(parent), "100",
		"0x52908400098527886e0f7030069857d2e4169ee7",
		"0x5208", "0x1c9c380", "0x3b9aca00", []byte(nil), []byte(nil),
		transactionCount, transactionCount,
		false, nil, []byte("[]"), canonical, safe, finalized,
	}
}

func testTransactionRaw(blockNumber uint64, blockHash, transactionHash byte) []byte {
	return testTransactionRawAt(blockNumber, blockHash, transactionHash, 0)
}

func testTransactionRawAt(blockNumber uint64, blockHash, transactionHash byte, transactionIndex uint64) []byte {
	transaction := testSignedTransaction(transactionHash)
	return testTransactionRawFor(transaction, blockNumber, blockHash, transactionIndex)
}

func testTransactionRawFor(transaction *types.Transaction, blockNumber uint64, blockHash byte, transactionIndex uint64) []byte {
	encoded, err := transaction.MarshalJSON()
	if err != nil {
		panic(err)
	}
	var value map[string]any
	if err := json.Unmarshal(encoded, &value); err != nil {
		panic(err)
	}
	value["blockHash"] = testHash(blockHash)
	value["blockNumber"] = fmt.Sprintf("0x%x", blockNumber)
	value["transactionIndex"] = fmt.Sprintf("0x%x", transactionIndex)
	value["from"] = testTransactionSender().Hex()
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func testReceiptRaw(blockNumber uint64, blockHash, transactionHash byte, status string) []byte {
	return testReceiptRawAt(blockNumber, blockHash, transactionHash, 0, status)
}

func testReceiptRawAt(blockNumber uint64, blockHash, transactionHash byte, transactionIndex uint64, status string) []byte {
	return testReceiptRawAtHash(blockNumber, blockHash, testTransactionHash(transactionHash).Hex(), "0x2", transactionIndex, status)
}

func testLegacyReceiptRawAt(blockNumber uint64, blockHash, transactionHash byte, transactionIndex uint64, status string) []byte {
	return testReceiptRawAtHash(blockNumber, blockHash, testLegacyTransactionHash(transactionHash).Hex(), "0x0", transactionIndex, status)
}

func testReceiptRawAtHash(blockNumber uint64, blockHash byte, transactionHash string, transactionType string, transactionIndex uint64, status string) []byte {
	value := map[string]any{
		"transactionHash":   transactionHash,
		"transactionIndex":  fmt.Sprintf("0x%x", transactionIndex),
		"blockHash":         testHash(blockHash),
		"blockNumber":       fmt.Sprintf("0x%x", blockNumber),
		"cumulativeGasUsed": "0x5208",
		"gasUsed":           "0x5208",
		"contractAddress":   nil,
		"logs":              []any{},
		"logsBloom":         "0x" + strings.Repeat("00", types.BloomByteLength),
		"status":            status,
		"type":              transactionType,
		"effectiveGasPrice": "0x77359400",
	}
	if transactionType == "0x0" {
		value["effectiveGasPrice"] = "0x3b9aca00"
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func testContractCreationReceiptRaw(
	blockNumber uint64,
	blockHash byte,
	transaction *types.Transaction,
	transactionIndex uint64,
	status string,
) []byte {
	data := testReceiptRawAtHash(
		blockNumber,
		blockHash,
		transaction.Hash().Hex(),
		"0x0",
		transactionIndex,
		status,
	)
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		panic(err)
	}
	if status == "" {
		delete(value, "status")
		value["root"] = testHash(31)
	}
	value["contractAddress"] = crypto.CreateAddress(
		testTransactionSender(),
		transaction.Nonce(),
	).Hex()
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func testSignedTransaction(seed byte) *types.Transaction {
	key, err := crypto.HexToECDSA("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		panic(err)
	}
	to := common.HexToAddress("0xde709f2102306220921060314715629080e2fb77")
	transaction := types.NewTx(&types.DynamicFeeTx{
		ChainID:   big.NewInt(1),
		Nonce:     uint64(seed) + 8,
		GasTipCap: big.NewInt(1_000_000_000),
		GasFeeCap: big.NewInt(2_000_000_000),
		Gas:       21_000,
		To:        &to,
		Value:     new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)),
		Data:      []byte{0xde, 0xad, 0xbe, 0xef},
	})
	signed, err := types.SignTx(transaction, types.LatestSignerForChainID(big.NewInt(1)), key)
	if err != nil {
		panic(err)
	}
	return signed
}

func testContractCreationTransaction(seed byte) *types.Transaction {
	key, err := crypto.HexToECDSA("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		panic(err)
	}
	transaction := types.NewTx(&types.LegacyTx{
		Nonce: uint64(seed) + 8, GasPrice: big.NewInt(1_000_000_000),
		Gas: 60_000, Data: []byte{0x60, 0x00},
	})
	signed, err := types.SignTx(transaction, types.LatestSignerForChainID(big.NewInt(1)), key)
	if err != nil {
		panic(err)
	}
	return signed
}

func testLegacyTransaction(seed byte) *types.Transaction {
	key, err := crypto.HexToECDSA("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		panic(err)
	}
	to := common.HexToAddress("0xde709f2102306220921060314715629080e2fb77")
	transaction := types.NewTx(&types.LegacyTx{
		Nonce:    uint64(seed) + 9,
		GasPrice: big.NewInt(1_000_000_000),
		Gas:      21_000,
		To:       &to,
		Value:    new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)),
		Data:     []byte{0xde, 0xad, 0xbe, 0xef},
	})
	signed, err := types.SignTx(transaction, types.LatestSignerForChainID(big.NewInt(1)), key)
	if err != nil {
		panic(err)
	}
	return signed
}

func testLegacyTransactionRaw(blockNumber uint64, blockHash, transactionHash byte) []byte {
	return testLegacyTransactionRawAt(blockNumber, blockHash, transactionHash, 0)
}

func testLegacyTransactionRawAt(blockNumber uint64, blockHash, transactionHash byte, transactionIndex uint64) []byte {
	transaction := testLegacyTransaction(transactionHash)
	encoded, err := transaction.MarshalJSON()
	if err != nil {
		panic(err)
	}
	var value map[string]any
	if err := json.Unmarshal(encoded, &value); err != nil {
		panic(err)
	}
	value["blockHash"] = testHash(blockHash)
	value["blockNumber"] = fmt.Sprintf("0x%x", blockNumber)
	value["transactionIndex"] = fmt.Sprintf("0x%x", transactionIndex)
	value["from"] = testTransactionSender().Hex()
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func testTransactionHash(seed byte) common.Hash {
	return testSignedTransaction(seed).Hash()
}

func testTransactionHashBytes(seed byte) []byte {
	return testTransactionHash(seed).Bytes()
}

func testLegacyTransactionHash(seed byte) common.Hash {
	return testLegacyTransaction(seed).Hash()
}

func testLegacyTransactionHashBytes(seed byte) []byte {
	return testLegacyTransactionHash(seed).Bytes()
}

func testTransactionSender() common.Address {
	key, err := crypto.HexToECDSA("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		panic(err)
	}
	return crypto.PubkeyToAddress(key.PublicKey)
}
