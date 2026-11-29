package etherscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/testpgx"
)

func TestEnrichmentStageAbsenceIsNeverAnEmptySuccess(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, module, action string
		values               url.Values
		stage                string
		want                 error
	}{
		{"trace", "account", "txlistinternal", url.Values{"address": {testSender}}, traceStage, ErrTraceUnavailable},
		{"token", "account", "tokentx", url.Values{"address": {testSender}}, tokenStage, ErrTokenUnavailable},
		{"token info", "token", "tokeninfo", url.Values{"contractaddress": {testContract}}, tokenStage, ErrTokenUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t,
				completeCoreCoverageExpectation("0", "", "12"),
				sqlExpectation{
					contains: "latest.state IS DISTINCT FROM 'complete'",
					columns:  fakeColumns(4),
					rows:     [][]any{{"12", "10", testHashBytes(3), nil}},
					check: func(arguments []any) error {
						if len(arguments) != 4 || arguments[1] != test.stage {
							return fmt.Errorf("stage arguments=%v", arguments)
						}
						return nil
					},
				},
			)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			_, err := backend.Execute(context.Background(), Request{
				Module: test.module, Action: test.action, Values: test.values,
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("error=%v, want %v", err, test.want)
			}
		})
	}
}

func TestInternalTransactionsAreCanonicalPagedAndGolden(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t,
		completeCoreCoverageExpectation("10", "20", "12"),
		completedStageExpectation("trace", "10", "20"),
		sqlExpectation{
			contains: "JOIN canonical_blocks AS canonical ON canonical.chain_id = trace.chain_id AND canonical.number = trace.block_number AND canonical.block_hash = trace.block_hash",
			columns:  fakeColumns(16),
			rows: [][]any{{
				"10", testHashBytes(3), testHashBytes(7), "100", "0.1", int64(2), "CREATE",
				testAddressBytes(testSender), nil, testAddressBytes(testContract),
				"16", "21000", "20000", []byte{0xde, 0xad}, nil, false,
			}},
			check: func(arguments []any) error {
				if len(arguments) != 8 || arguments[0] != "1" ||
					!reflect.DeepEqual(arguments[1], testAddressBytes(testSender)) || arguments[2].([]byte) != nil ||
					arguments[3] != "10" || !testpgx.TextPointerEquals(arguments[4], "20") ||
					arguments[5] != "DESC" || fmt.Sprint(arguments[6]) != "2" || fmt.Sprint(arguments[7]) != "2" {
					return fmt.Errorf("internal transaction arguments=%v", arguments)
				}
				return nil
			},
		},
	)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	result, err := backend.Execute(context.Background(), Request{
		Module: "account", Action: "txlistinternal", Values: url.Values{
			"address": {testSender}, "startblock": {"10"}, "endblock": {"20"},
			"page": {"2"}, "offset": {"2"}, "sort": {"desc"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"blockNumber":"10","timeStamp":"100","hash":"` + testHash(7) + `","from":"0x52908400098527886E0F7030069857D2E4169EE7","to":"","value":"16","contractAddress":"` + testContract + `","input":"0xdead","type":"create","gas":"21000","gasUsed":"20000","traceId":"0_1","isError":"0","errCode":""}]`
	if string(encoded) != want {
		t.Fatalf("internal transaction JSON\n got: %s\nwant: %s", encoded, want)
	}
}

func TestInternalTransactionsSupportHashAndRangeModes(t *testing.T) {
	t.Parallel()
	row := []any{
		"10", testHashBytes(3), testHashBytes(7), "100", "0", int64(1), "CALL",
		testAddressBytes(testSender), testAddressBytes(testRecipient), nil,
		"7", "21000", "20000", []byte{}, nil, false,
	}
	for _, test := range []struct {
		name         string
		values       url.Values
		expectations []sqlExpectation
	}{
		{
			name:   "transaction hash",
			values: url.Values{"txhash": {testHash(7)}},
			expectations: []sqlExpectation{
				{
					contains: "FROM transaction_inclusions AS inclusion JOIN canonical_blocks AS canonical",
					columns:  fakeColumns(1), rows: [][]any{{"10"}},
					check: func(arguments []any) error {
						if len(arguments) != 2 || !testpgx.NumericEquals(arguments[0], "1") || !reflect.DeepEqual(arguments[1], testHashBytes(7)) {
							return fmt.Errorf("transaction block arguments=%v", arguments)
						}
						return nil
					},
				},
				completeCoreCoverageExpectation("10", "10", "12"),
				completedStageExpectation("trace", "10", "10"),
				{
					contains: "-- name: EtherscanInternalTransactions :many",
					columns:  fakeColumns(16), rows: [][]any{row},
					check: func(arguments []any) error {
						if len(arguments) != 8 || arguments[1].([]byte) != nil || !reflect.DeepEqual(arguments[2], testHashBytes(7)) ||
							arguments[3] != "10" || !testpgx.TextPointerEquals(arguments[4], "10") {
							return fmt.Errorf("hash-mode arguments=%v", arguments)
						}
						return nil
					},
				},
			},
		},
		{
			name:   "block range",
			values: url.Values{"startblock": {"10"}, "endblock": {"20"}},
			expectations: []sqlExpectation{
				completeCoreCoverageExpectation("10", "20", "12"),
				completedStageExpectation("trace", "10", "20"),
				{
					contains: "-- name: EtherscanInternalTransactions :many",
					columns:  fakeColumns(16), rows: [][]any{row},
					check: func(arguments []any) error {
						if len(arguments) != 8 || arguments[1].([]byte) != nil || arguments[2].([]byte) != nil ||
							arguments[3] != "10" || !testpgx.TextPointerEquals(arguments[4], "20") {
							return fmt.Errorf("range-mode arguments=%v", arguments)
						}
						return nil
					},
				},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t, test.expectations...)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			result, err := backend.Execute(context.Background(), Request{
				Module: "account", Action: "txlistinternal", Values: test.values,
			})
			if err != nil {
				t.Fatal(err)
			}
			items := result.([]internalTransaction)
			if len(items) != 1 || items[0].Value != "7" {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}

func TestInternalTransactionsRejectAmbiguousOrUnboundedSelectors(t *testing.T) {
	t.Parallel()
	for _, values := range []url.Values{
		{},
		{"endblock": {"10"}},
		{"address": {testSender}, "txhash": {testHash(7)}},
		{"txhash": {testHash(7)}, "startblock": {"10"}, "endblock": {"10"}},
	} {
		db := fakeDatabase(t)
		backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
		_, err := backend.Execute(context.Background(), Request{
			Module: "account", Action: "txlistinternal", Values: values,
		})
		if !errors.Is(err, ErrInvalidParameter) {
			t.Fatalf("values=%v error=%v", values, err)
		}
	}
}

func TestERC20TransfersUseCanonicalRowsAndPreserveUint256(t *testing.T) {
	t.Parallel()
	maximum := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)).String()
	db := fakeDatabase(t,
		completeCoreCoverageExpectation("10", "20", "12"),
		completedStageExpectation("token", "10", "20"),
		sqlExpectation{
			contains: "-- name: EtherscanTokenTransfers :many",
			columns:  fakeColumns(20),
			rows: [][]any{{
				"10", testHashBytes(3), int64(4), int64(0), testTransactionHashBytes(testRecipient), testAddressBytes(testContract),
				"erc20", "transfer", testAddressBytes(testSender), testAddressBytes(testRecipient), nil, maximum,
				testTransactionJSON(7, testRecipient), testReceiptJSON("0x1", ""),
				"100", "0x3b9aca00", int64(1), "Example", "TOK", int64(18),
			}},
			check: func(arguments []any) error {
				if len(arguments) != 9 || arguments[0] != "1" ||
					!reflect.DeepEqual(arguments[1], testAddressBytes(testSender)) || arguments[2] != "erc20" ||
					arguments[3] != "10" || !testpgx.TextPointerEquals(arguments[4], "20") ||
					!reflect.DeepEqual(arguments[5], testAddressBytes(testContract)) ||
					arguments[6] != "DESC" || fmt.Sprint(arguments[7]) != "2" || fmt.Sprint(arguments[8]) != "2" {
					return fmt.Errorf("token transfer arguments=%v", arguments)
				}
				return nil
			},
		},
	)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	result, err := backend.Execute(context.Background(), Request{
		Module: "account", Action: "tokentx", Values: url.Values{
			"address": {testSender}, "contractaddress": {testContract},
			"startblock": {"10"}, "endblock": {"20"}, "page": {"2"}, "offset": {"2"}, "sort": {"desc"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"blockNumber":"10","timeStamp":"100","hash":"` + testTransactionHash(7, testRecipient).Hex() + `","nonce":"15","blockHash":"` + testHash(3) + `","from":"0x52908400098527886E0F7030069857D2E4169EE7","contractAddress":"` + testContract + `","to":"` + testRecipient + `","value":"` + maximum + `","tokenName":"Example","tokenSymbol":"TOK","tokenDecimal":"18","transactionIndex":"1","gas":"21000","gasPrice":"2000000000","gasUsed":"21000","cumulativeGasUsed":"42000","input":"deprecated","methodId":"0xdeadbeef","functionName":"","confirmations":"3"}]`
	if string(encoded) != want {
		t.Fatalf("token transfer JSON\n got: %s\nwant: %s", encoded, want)
	}
}

func TestNFTTransferActionsKeepStandardSpecificQuantities(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		action, standard, tokenID, amount string
		check                             func(t *testing.T, transfer tokenTransfer)
	}{
		{
			action: "tokennfttx", standard: "erc721", tokenID: "42", amount: "1",
			check: func(t *testing.T, transfer tokenTransfer) {
				if transfer.TokenID != "42" || transfer.TokenValue != "" || transfer.Value != "" || transfer.TokenDecimal != "0" {
					t.Fatalf("ERC-721 transfer=%+v", transfer)
				}
			},
		},
		{
			action: "token1155tx", standard: "erc1155", tokenID: "43", amount: "7",
			check: func(t *testing.T, transfer tokenTransfer) {
				if transfer.TokenID != "43" || transfer.TokenValue != "7" || transfer.Value != "" || transfer.TokenDecimal != "" {
					t.Fatalf("ERC-1155 transfer=%+v", transfer)
				}
			},
		},
	} {
		t.Run(test.action, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t,
				completeCoreCoverageExpectation("0", "", "12"),
				completedStageExpectation("token", "0", ""),
				sqlExpectation{
					contains: "event.standard = $3", columns: fakeColumns(20),
					rows: [][]any{{
						"10", testHashBytes(3), int64(4), int64(0), testTransactionHashBytes(testRecipient), testAddressBytes(testContract),
						test.standard, "transfer", testAddressBytes(testSender), testAddressBytes(testRecipient), test.tokenID, test.amount,
						testTransactionJSON(7, testRecipient), testReceiptJSON("0x1", ""),
						"100", "0x3b9aca00", int64(1), "Collectible", "NFT", nil,
					}},
				},
			)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			result, err := backend.Execute(context.Background(), Request{
				Module: "account", Action: test.action, Values: url.Values{"address": {testSender}},
			})
			if err != nil {
				t.Fatal(err)
			}
			transfers, ok := result.([]tokenTransfer)
			if !ok || len(transfers) != 1 {
				t.Fatalf("result=%#v", result)
			}
			test.check(t, transfers[0])
		})
	}
}

func TestTokenInformationSupplyBalanceAndHolders(t *testing.T) {
	t.Parallel()
	contractRow := canonicalTokenRow("erc20", "1000")
	db := fakeDatabase(t,
		completeCoreCoverageExpectation("0", "", "12"),
		completedStageExpectation("token", "0", ""),
		tokenContractExpectation(contractRow),
	)
	provider := &testStateProvider{tokenSupply: "1200", tokenBalance: "900"}
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1, State: provider})
	contractValues := url.Values{"contractaddress": {testContract}}

	info, err := backend.Execute(context.Background(), Request{Module: "token", Action: "tokeninfo", Values: contractValues})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(info)
	if want := `[{"contractAddress":"` + testContract + `","tokenName":"Example","symbol":"TOK","divisor":"18","tokenType":"ERC20","totalSupply":"1200"}]`; string(encoded) != want {
		t.Fatalf("token info=%s want=%s", encoded, want)
	}
	supply, err := backend.Execute(context.Background(), Request{Module: "stats", Action: "tokensupply", Values: contractValues})
	if err != nil || supply != "1200" {
		t.Fatalf("supply=%#v error=%v", supply, err)
	}
	balance, err := backend.Execute(context.Background(), Request{Module: "account", Action: "tokenbalance", Values: url.Values{
		"contractaddress": {testContract}, "address": {testSender}, "tag": {"latest"},
	}})
	if err != nil || balance != "900" {
		t.Fatalf("balance=%#v error=%v", balance, err)
	}
	_, err = backend.Execute(context.Background(), Request{Module: "token", Action: "tokenholderlist", Values: url.Values{
		"contractaddress": {testContract}, "page": {"2"}, "offset": {"2"}, "sort": {"desc"},
	}})
	if !errors.Is(err, ErrInvalidParameter) {
		t.Fatalf("holders error=%v", err)
	}
	if provider.supplyCall != common.HexToAddress(testContract).Hex() ||
		!reflect.DeepEqual(provider.balanceCall, []string{common.HexToAddress(testContract).Hex(), common.HexToAddress(testSender).Hex()}) {
		t.Fatalf("supply call=%q balance call=%v", provider.supplyCall, provider.balanceCall)
	}
}

func TestAuthoritativeTokenHolderListAndCount(t *testing.T) {
	t.Parallel()
	snapshotExpectation := func() sqlExpectation {
		return sqlExpectation{
			contains: "FROM erc20_holder_snapshots AS snapshot",
			columns:  fakeColumns(7), rows: [][]any{{
				"11", testHashBytes(4), "complete", "2", "10", "10", true,
			}},
		}
	}
	listDB := fakeDatabase(t,
		sqlExpectation{contains: "CatalogHolderReadSnapshot", columns: fakeColumns(2), rows: [][]any{{"12", testHashBytes(4)}}},
		sqlExpectation{contains: "CatalogTokenContract", columns: fakeColumns(13), rows: [][]any{append(append([]any{"1"}, canonicalTokenRow("erc20", "10")...), time.Now())}},
		holderDependenciesExpectation(),
		snapshotExpectation(),
		sqlExpectation{
			contains: "FROM erc20_holder_balances AS balance",
			columns:  fakeColumns(2), rows: [][]any{
				{testAddressBytes(testSender), "4"}, {testAddressBytes(testRecipient), "6"},
			},
			check: func(arguments []any) error {
				if len(arguments) != 5 || arguments[0] != int64(0) || arguments[1] != int64(2) {
					return fmt.Errorf("holder page arguments=%v", arguments)
				}
				return nil
			},
		},
	)
	listBackend := testPostgresBackend(t, listDB, PostgresOptions{ChainID: 1})
	result, err := listBackend.Execute(context.Background(), Request{
		Module: "token", Action: "tokenholderlist",
		Values: url.Values{"contractaddress": {testContract}, "offset": {"2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"TokenHolderAddress":"` + common.HexToAddress(testSender).Hex() + `","TokenHolderQuantity":"4"},{"TokenHolderAddress":"` + common.HexToAddress(testRecipient).Hex() + `","TokenHolderQuantity":"6"}]`
	if string(encoded) != want {
		t.Fatalf("holder list=%s want=%s", encoded, want)
	}

	countDB := fakeDatabase(t,
		sqlExpectation{contains: "CatalogHolderReadSnapshot", columns: fakeColumns(2), rows: [][]any{{"12", testHashBytes(4)}}},
		sqlExpectation{contains: "CatalogTokenContract", columns: fakeColumns(13), rows: [][]any{append(append([]any{"1"}, canonicalTokenRow("erc20", "10")...), time.Now())}},
		holderDependenciesExpectation(),
		snapshotExpectation(),
	)
	countBackend := testPostgresBackend(t, countDB, PostgresOptions{ChainID: 1})
	count, err := countBackend.Execute(context.Background(), Request{
		Module: "token", Action: "tokenholdercount",
		Values: url.Values{"contractaddress": {testContract}},
	})
	if err != nil || count != "2" {
		t.Fatalf("holder count=%#v error=%v", count, err)
	}
}

func holderDependenciesExpectation() sqlExpectation {
	return sqlExpectation{
		contains: "count(token_publication.block_number)",
		columns:  fakeColumns(5), rows: [][]any{{"0", "13", "13", "13", "13"}},
	}
}

func TestEnrichmentRowsRejectMalformedOrOverflowValues(t *testing.T) {
	t.Parallel()
	overflow := new(big.Int).Lsh(big.NewInt(1), 256).String()
	for _, test := range []struct {
		name   string
		values url.Values
		row    []any
	}{
		{
			name:   "internal trace path",
			values: url.Values{"address": {testSender}},
			row: []any{
				"10", testHashBytes(3), testHashBytes(7), "100", "01", int64(1), "CALL",
				testAddressBytes(testSender), testAddressBytes(testRecipient), nil,
				"1", "2", "3", []byte{}, nil, false,
			},
		},
		{
			name:   "internal uint256 overflow",
			values: url.Values{"address": {testSender}},
			row: []any{
				"10", testHashBytes(3), testHashBytes(7), "100", "0", int64(1), "CALL",
				testAddressBytes(testSender), testAddressBytes(testRecipient), nil,
				overflow, "2", "3", []byte{}, nil, false,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t,
				completeCoreCoverageExpectation("0", "", "12"),
				completedStageExpectation("trace", "0", ""),
				sqlExpectation{contains: "FROM normalized_traces AS trace", columns: fakeColumns(16), rows: [][]any{test.row}},
			)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			if _, err := backend.Execute(context.Background(), Request{
				Module: "account", Action: "txlistinternal", Values: test.values,
			}); err == nil {
				t.Fatal("malformed enrichment row was accepted")
			}
		})
	}
}

func TestCompletedEnrichmentWithNoRowsReturnsNotFound(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, module, action, stage, query string
		values                             url.Values
		columns                            int
	}{
		{"trace", "account", "txlistinternal", traceStage, "FROM normalized_traces AS trace", url.Values{"address": {testSender}}, 16},
		{"token", "account", "tokentx", tokenStage, "FROM token_events AS event", url.Values{"address": {testSender}}, 19},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t,
				completeCoreCoverageExpectation("0", "", "12"),
				completedStageExpectation(test.stage, "0", ""),
				sqlExpectation{contains: test.query, columns: fakeColumns(test.columns)},
			)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			_, err := backend.Execute(context.Background(), Request{Module: test.module, Action: test.action, Values: test.values})
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func completedStageExpectation(stage, start, end string) sqlExpectation {
	return sqlExpectation{
		contains: "latest.state IS DISTINCT FROM 'complete'",
		columns:  fakeColumns(4), rows: [][]any{{"12", nil, nil, nil}},
		check: func(arguments []any) error {
			if len(arguments) != 4 || !testpgx.NumericEquals(arguments[0], "1") || !testpgx.NumericEquals(arguments[2], start) || arguments[1] != stage {
				return fmt.Errorf("stage arguments=%v", arguments)
			}
			if end == "" && !testpgx.NumericNull(arguments[3]) || end != "" && !testpgx.NumericEquals(arguments[3], end) {
				return fmt.Errorf("stage end argument=%v want=%q", arguments[3], end)
			}
			return nil
		},
	}
}

func canonicalTokenRow(standard, supply string) []any {
	var supplyValue any
	if supply != "" {
		supplyValue = supply
	}
	return []any{
		testAddressBytes(testContract), testHashBytes(8), standard, "verified",
		"Example", "TOK", int64(18), supplyValue, "complete", "10", testHashBytes(3),
	}
}

func tokenContractExpectation(row []any) sqlExpectation {
	return sqlExpectation{
		contains: "JOIN canonical_blocks AS canonical ON canonical.chain_id = token.chain_id AND canonical.number = token.observed_block_number",
		columns:  fakeColumns(11), rows: [][]any{row},
		check: func(arguments []any) error {
			if len(arguments) != 2 || !testpgx.NumericEquals(arguments[0], "1") || !reflect.DeepEqual(arguments[1], testAddressBytes(testContract)) {
				return fmt.Errorf("token contract arguments=%v", arguments)
			}
			return nil
		},
	}
}

func TestStageRangeRejectsInvalidStoredState(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t,
		completeCoreCoverageExpectation("0", "", "12"),
		sqlExpectation{
			contains: "latest.state IS DISTINCT FROM 'complete'", columns: fakeColumns(4),
			rows: [][]any{{"12", "10", testHashBytes(3), "pending"}},
		},
	)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	_, err := backend.Execute(context.Background(), Request{
		Module: "token", Action: "tokeninfo", Values: url.Values{"contractaddress": {testContract}},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid state") || errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("error=%v", err)
	}
}

func TestTokenStateActionsRequireFixedCanonicalProvider(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, action string
		values       url.Values
	}{
		{"supply", "tokensupply", url.Values{"contractaddress": {testContract}}},
		{"balance", "tokenbalance", url.Values{"contractaddress": {testContract}, "address": {testSender}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := fakeDatabase(t)
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			_, err := backend.Execute(context.Background(), Request{Module: "token", Action: test.action, Values: test.values})
			if !errors.Is(err, ErrStateUnavailable) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestTokenInformationNullableMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, standard               string
		decimals                     any
		supply, divisor, errContains string
	}{
		{"missing", "erc20", nil, "", "", ""},
		{"zero", "erc20", int64(0), "", "0", ""},
		{"NFT default", "erc721", nil, "", "0", ""},
		{"invalid decimals", "erc20", int64(256), "", "", "stored token decimals are invalid"},
		{"invalid stored supply", "erc20", nil, "-1", "", "stored token total supply is invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := canonicalTokenRow(tc.standard, tc.supply)
			row[4], row[5], row[6] = nil, nil, tc.decimals
			db := fakeDatabase(t, completeCoreCoverageExpectation("0", "", "12"),
				completedStageExpectation(tokenStage, "0", ""), tokenContractExpectation(row))
			backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
			info, err := backend.tokenInformation(context.Background(), url.Values{"contractaddress": {testContract}})
			if tc.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContains) || info != nil {
					t.Fatalf("info=%+v error=%v", info, err)
				}
				return
			}
			want := tokenInfo{ContractAddress: testContract, TokenType: strings.ToUpper(tc.standard), Divisor: tc.divisor}
			if err != nil || len(info) != 1 || info[0] != want {
				t.Fatalf("info=%+v error=%v want=%+v", info, err, want)
			}
		})
	}
}
