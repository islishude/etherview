package catalog

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	testpgx "github.com/islishude/etherview/internal/testpgx"
	pgx "github.com/jackc/pgx/v5"
	pgconn "github.com/jackc/pgx/v5/pgconn"
)

type catalogQueryStep struct {
	contains string
	rows     pgx.Rows
	check    func([]any) error
}

type catalogSQLBackend struct {
	mu      sync.Mutex
	steps   []catalogQueryStep
	begins  []pgx.TxOptions
	queries []string
}

type catalogSQLConn struct {
	pgx.Tx
	backend *catalogSQLBackend
	done    bool
}

func (connection *catalogSQLConn) BeginTx(_ context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	connection.backend.mu.Lock()
	defer connection.backend.mu.Unlock()
	connection.backend.begins = append(connection.backend.begins, options)
	return &catalogSQLConn{backend: connection.backend}, nil
}
func (connection *catalogSQLConn) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return testpgx.Row(connection.Query(ctx, query, args...))
}
func (connection *catalogSQLConn) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected exec")
}
func (connection *catalogSQLConn) Commit(context.Context) error {
	if connection.done {
		return pgx.ErrTxClosed
	}
	connection.done = true
	return nil
}
func (connection *catalogSQLConn) Rollback(context.Context) error {
	if connection.done {
		return pgx.ErrTxClosed
	}
	connection.done = true
	return nil
}
func (connection *catalogSQLConn) Query(_ context.Context, query string, arguments ...any) (pgx.Rows, error) {
	connection.backend.mu.Lock()
	defer connection.backend.mu.Unlock()
	connection.backend.queries = append(connection.backend.queries, query)
	if len(connection.backend.steps) == 0 {
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
	step := connection.backend.steps[0]
	connection.backend.steps = connection.backend.steps[1:]
	if !strings.Contains(query, step.contains) {
		return nil, fmt.Errorf("query %q does not contain %q", query, step.contains)
	}
	if step.check != nil {
		if err := step.check(arguments); err != nil {
			return nil, err
		}
	}
	return step.rows, nil
}
func catalogRows(columnCount int, values ...[]any) pgx.Rows {
	columns := make([]string, columnCount)
	for index := range columns {
		columns[index] = fmt.Sprintf("column_%d", index)
	}
	return &testpgx.Rows{ColumnNames: columns, ValuesList: values}
}

func openCatalog(t *testing.T, steps ...catalogQueryStep) (*Postgres, *catalogSQLBackend) {
	return openCatalogWithOptions(t, Options{}, steps...)
}

func openCatalogWithOptions(t *testing.T, options Options, steps ...catalogQueryStep) (*Postgres, *catalogSQLBackend) {
	t.Helper()
	backend := &catalogSQLBackend{steps: steps}
	database := &catalogSQLConn{backend: backend}
	options.DefaultPageSize = 2
	options.MaxPageSize = 10
	options.MaxChartPoints = 10
	options.MaxTraceFrames = 10
	options.MaxTextBytes = 1024
	catalog, err := NewPostgres(database, options)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, backend
}

type fakeNFTState struct {
	owner        NFTOwnerObservation
	balances     []NFTBalanceObservation
	ownerCalls   int
	balanceCalls int
	snapshot     Snapshot
	candidates   []NFTBalanceCandidate
}

type fakeERC20State struct {
	observations []ERC20BalanceObservation
	calls        int
	snapshot     Snapshot
	owner        string
	candidates   []ERC20BalanceCandidate
}

func (state *fakeERC20State) ERC20Balances(
	_ context.Context,
	snapshot Snapshot,
	owner string,
	candidates []ERC20BalanceCandidate,
) ([]ERC20BalanceObservation, error) {
	state.calls++
	state.snapshot = snapshot
	state.owner = owner
	state.candidates = append([]ERC20BalanceCandidate(nil), candidates...)
	return append([]ERC20BalanceObservation(nil), state.observations...), nil
}

func (state *fakeNFTState) Owner(_ context.Context, snapshot Snapshot, _, _ string) (NFTOwnerObservation, error) {
	state.ownerCalls++
	state.snapshot = snapshot
	return state.owner, nil
}

func (state *fakeNFTState) Balances(
	_ context.Context,
	snapshot Snapshot,
	_ string,
	candidates []NFTBalanceCandidate,
) ([]NFTBalanceObservation, error) {
	state.balanceCalls++
	state.snapshot = snapshot
	state.candidates = append([]NFTBalanceCandidate(nil), candidates...)
	return append([]NFTBalanceObservation(nil), state.balances...), nil
}

func assertCatalogConsumed(t *testing.T, backend *catalogSQLBackend) {
	t.Helper()
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.steps) != 0 {
		t.Fatalf("%d SQL expectations were not consumed", len(backend.steps))
	}
	for _, options := range backend.begins {
		if options.AccessMode != pgx.ReadOnly || options.IsoLevel != pgx.RepeatableRead {
			t.Fatalf("catalog transaction options=%+v", options)
		}
	}
}

func bytesOf(value byte, length int) []byte {
	return []byte(strings.Repeat(string([]byte{value}), length))
}

func snapshotStep(number string, hash []byte) catalogQueryStep {
	return catalogQueryStep{contains: "ORDER BY canonical.number DESC", rows: catalogRows(2, []any{number, hash})}
}

func traceStageStep(state string) catalogQueryStep {
	return catalogQueryStep{contains: "FROM published_block_stage_results", rows: catalogRows(3, []any{state, int64(42), int64(3)})}
}

func tokenRow(address []byte, standard, blockNumber string) []any {
	return []any{
		"1", address, bytesOf(0x44, 32), standard, "high", "Token", "TKN", int64(18),
		"115792089237316195423570985008687907853269984665640564039457584007913129639935",
		"complete", blockNumber, bytesOf(0x33, 32), time.Unix(1_700_000_000, 0).UTC(),
	}
}

func TestChecksumAddressAndCursorRejectsUnknownFields(t *testing.T) {
	address, _, err := checksumInputAddress("0x52908400098527886e0f7030069857d2e4169ee7")
	if err != nil {
		t.Fatal(err)
	}
	checksummed, err := checksumAddressBytes(address)
	if err != nil || checksummed != "0x52908400098527886E0F7030069857D2E4169EE7" {
		t.Fatalf("checksummed=%q err=%v", checksummed, err)
	}
	raw := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"unknown":true}`))
	var cursor tokenListCursor
	if err := decodeCursor(raw, &cursor); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("cursor error=%v", err)
	}
}

func TestTokenContractsUseCanonicalSnapshotAndOpaqueCursor(t *testing.T) {
	addresses := [][]byte{bytesOf(0x11, 20), bytesOf(0x22, 20), bytesOf(0x33, 20)}
	catalog, backend := openCatalog(t,
		snapshotStep("100", bytesOf(0xaa, 32)),
		browsingStep("complete"),
		catalogQueryStep{
			contains: "WITH current_tokens AS",
			rows:     catalogRows(13, tokenRow(addresses[0], "erc20", "98"), tokenRow(addresses[1], "erc721", "99"), tokenRow(addresses[2], "erc1155", "100")),
			check: func(arguments []any) error {
				if len(arguments) != 6 || arguments[0] != false || arguments[3] != int32(3) {
					return fmt.Errorf("unexpected token list arguments: %v", arguments)
				}
				return nil
			},
		},
	)
	page, err := catalog.TokenContracts(context.Background(), TokenListRequest{ChainID: "1", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" || page.Snapshot.BlockNumber != "100" {
		t.Fatalf("page=%+v", page)
	}
	if page.Items[0].Address != "0x1111111111111111111111111111111111111111" || page.Items[0].TotalSupply == nil ||
		*page.Items[0].TotalSupply != "115792089237316195423570985008687907853269984665640564039457584007913129639935" {
		t.Fatalf("token=%+v", page.Items[0])
	}
	backend.mu.Lock()
	query := backend.queries[len(backend.queries)-1]
	backend.mu.Unlock()
	if !strings.Contains(query, "JOIN canonical_blocks") || !strings.Contains(query, "observed_block_number <= $6") {
		t.Fatalf("token list is not canonical/snapshot bound: %s", query)
	}
	assertCatalogConsumed(t, backend)

	var decoded tokenListCursor
	if err := decodeCursor(page.NextCursor, &decoded); err != nil || decoded.AfterAddress != "0x"+strings.Repeat("22", 20) || decoded.BeforeObservedBlockNumber != "99" || decoded.Version != tokenListCursorVersion {
		t.Fatalf("cursor=%+v err=%v", decoded, err)
	}
}

func TestTokenContractDistinguishesMissingStageFromNotFound(t *testing.T) {
	address := "0x" + strings.Repeat("11", 20)
	t.Run("missing stage", func(t *testing.T) {
		catalog, backend := openCatalog(t,
			snapshotStep("10", bytesOf(0xaa, 32)),
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13)}, catalogQueryStep{contains: "CatalogReviewedToken", rows: catalogRows(5)}, browsingStep("pending"),
		)
		_, err := catalog.TokenContract(context.Background(), "1", address)
		var stageError StageUnavailableError
		if !errors.Is(err, ErrUnavailable) || !errors.As(err, &stageError) || stageError.Stage != StageToken || stageError.State != StageMissing {
			t.Fatalf("error=%#v", err)
		}
		assertCatalogConsumed(t, backend)
	})
	t.Run("completed stage", func(t *testing.T) {
		catalog, backend := openCatalog(t,
			snapshotStep("10", bytesOf(0xaa, 32)),
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13)}, catalogQueryStep{contains: "CatalogReviewedToken", rows: catalogRows(5)}, browsingStep("complete"),
		)
		_, err := catalog.TokenContract(context.Background(), "1", address)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error=%v", err)
		}
		assertCatalogConsumed(t, backend)
	})
}

func tokenEventRow(blockNumber, logIndex, subIndex string, tokenAddress []byte) []any {
	return []any{
		"1", blockNumber, bytesOf(byte(blockNumber[0]), 32), logIndex, subIndex,
		bytesOf(0xbb, 32), tokenAddress, "erc721", "transfer", nil,
		bytesOf(0x11, 20), bytesOf(0x22, 20), "99", "1", "high", nil,
	}
}

func TestTokenEventsAreCanonicalAndCursorBecomesStaleAfterReorg(t *testing.T) {
	token := bytesOf(0xcc, 20)
	catalog, backend := openCatalog(t,
		snapshotStep("100", bytesOf(0xaa, 32)), browsingStep("complete"),
		catalogQueryStep{
			contains: "FROM token_events AS e",
			rows: catalogRows(16,
				tokenEventRow("100", "7", "1", token),
				tokenEventRow("99", "6", "0", token),
				tokenEventRow("98", "5", "0", token),
			),
			check: func(arguments []any) error {
				if arguments[0] != "0" || arguments[4] != false || arguments[5] != "0" || arguments[6] != "0" {
					return fmt.Errorf("first page has unsafe cursor defaults: %v", arguments)
				}
				return nil
			},
		},
	)
	page, err := catalog.TokenEvents(context.Background(), TokenEventRequest{
		ChainID: "1", TokenAddress: "0x" + strings.Repeat("cc", 20), Limit: 2,
	})
	if err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	if page.Items[0].BlockNumber != "100" || page.Items[0].TokenID == nil || *page.Items[0].TokenID != "99" {
		t.Fatalf("event=%+v", page.Items[0])
	}
	backend.mu.Lock()
	query := backend.queries[len(backend.queries)-1]
	backend.mu.Unlock()
	if !strings.Contains(query, "cb.block_hash = e.block_hash") || !strings.Contains(query, "JOIN canonical_blocks") {
		t.Fatalf("event query lacks canonical guards: %s", query)
	}
	assertCatalogConsumed(t, backend)

	reorged, reorgBackend := openCatalog(t,
		catalogQueryStep{contains: "SELECT EXISTS", rows: catalogRows(1, []any{false})},
	)
	_, err = reorged.TokenEvents(context.Background(), TokenEventRequest{
		ChainID: "1", TokenAddress: "0x" + strings.Repeat("cc", 20), Cursor: page.NextCursor, Limit: 2,
	})
	if !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("reorg cursor error=%v", err)
	}
	assertCatalogConsumed(t, reorgBackend)
}

func TestTokenEventsExposeExactBlockERC20Decimals(t *testing.T) {
	token := bytesOf(0xcc, 20)
	row := tokenEventRow("100", "7", "0", token)
	row[7], row[12], row[15] = "erc20", nil, "6"
	catalog, backend := openCatalog(t,
		snapshotStep("100", bytesOf(0xaa, 32)), browsingStep("complete"),
		catalogQueryStep{contains: "LEFT JOIN LATERAL", rows: catalogRows(16, row)},
	)
	page, err := catalog.TokenEvents(context.Background(), TokenEventRequest{
		ChainID: "1", TokenAddress: "0x" + strings.Repeat("cc", 20), Limit: 10,
	})
	if err != nil || len(page.Items) != 1 || page.Items[0].Decimals == nil || *page.Items[0].Decimals != 6 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	backend.mu.Lock()
	query := backend.queries[len(backend.queries)-1]
	backend.mu.Unlock()
	for _, fragment := range []string{
		"contract.observed_block_number <= e.block_number",
		"observation.block_hash = contract.observed_block_hash",
		"contract.standard = 'erc20' AND contract.metadata_state = 'complete'",
		"metadata ON e.standard = 'erc20'",
	} {
		if !strings.Contains(query, fragment) {
			t.Fatalf("token event query lacks %q: %s", fragment, query)
		}
	}
	assertCatalogConsumed(t, backend)
}

func TestNFTOwnerAndBalancesRequireExactCanonicalReconciliation(t *testing.T) {
	token := bytesOf(0xcc, 20)
	t.Run("owner", func(t *testing.T) {
		state := &fakeNFTState{owner: NFTOwnerObservation{
			Exists: true, Owner: "0x" + strings.Repeat("12", 20), Confidence: NFTStateConfidenceRPCExact,
		}}
		catalog, backend := openCatalogWithOptions(t, Options{NFTState: state},
			catalogQueryStep{contains: "CatalogCompletedSnapshot", rows: catalogRows(2, []any{"100", bytesOf(0xaa, 32)})}, browsingStep("complete"),
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(token, "erc721", "90"))},
			browsingStep("complete"),
		)
		ownership, err := catalog.NFTOwner(context.Background(), "1", "0x"+strings.Repeat("cc", 20), "99")
		if err != nil || ownership.Balance != "1" || ownership.Owner == "" ||
			ownership.Confidence != NFTStateConfidenceRPCExact || state.ownerCalls != 1 || state.snapshot.BlockHash != "0x"+strings.Repeat("aa", 32) {
			t.Fatalf("ownership=%+v err=%v", ownership, err)
		}
		for _, query := range backend.queries {
			if strings.Contains(query, "token_balance_deltas") {
				t.Fatalf("ERC-721 owner was reconstructed from event deltas: %s", query)
			}
		}
		assertCatalogConsumed(t, backend)
	})
	t.Run("event candidates are replaced by exact balances", func(t *testing.T) {
		state := &fakeNFTState{balances: []NFTBalanceObservation{
			{Balance: "0", Confidence: NFTStateConfidenceRPCExact},
			{Balance: "340282366920938463463374607431768211455", Confidence: NFTStateConfidenceRPCExact},
		}}
		catalog, backend := openCatalogWithOptions(t, Options{NFTState: state},
			snapshotStep("100", bytesOf(0xaa, 32)), browsingStep("complete"),
			catalogQueryStep{
				contains: "SELECT d.token_address",
				rows: catalogRows(2,
					[]any{token, "99"},
					[]any{bytesOf(0xdd, 20), "5"},
				),
			},
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(token, "erc721", "90"))},
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(bytesOf(0xdd, 20), "erc1155", "95"))},
			browsingStep("complete"),
		)
		page, err := catalog.NFTBalances(context.Background(), NFTBalanceRequest{
			ChainID: "1", Owner: "0x" + strings.Repeat("12", 20), Limit: 2,
		})
		if err != nil || len(page.Items) != 1 || page.Items[0].Balance != "340282366920938463463374607431768211455" ||
			page.Items[0].Confidence != NFTStateConfidenceRPCExact || state.balanceCalls != 1 || len(state.candidates) != 2 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		backend.mu.Lock()
		candidateQuery := backend.queries[2]
		backend.mu.Unlock()
		if !strings.Contains(candidateQuery, "cb.block_hash = d.block_hash") || strings.Contains(candidateQuery, "HAVING SUM(d.delta)") {
			t.Fatalf("candidate query lacks canonical guards: %s", candidateQuery)
		}
		assertCatalogConsumed(t, backend)
	})
	t.Run("candidate deltas without reconciler are unavailable", func(t *testing.T) {
		catalog, backend := openCatalog(t,
			snapshotStep("100", bytesOf(0xaa, 32)), browsingStep("complete"),
			catalogQueryStep{contains: "SELECT d.token_address", rows: catalogRows(2, []any{token, "99"})},
			catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(token, "erc721", "90"))},
		)
		_, err := catalog.NFTBalances(context.Background(), NFTBalanceRequest{
			ChainID: "1", Owner: "0x" + strings.Repeat("12", 20), Limit: 2,
		})
		var stageError StageUnavailableError
		if !errors.As(err, &stageError) || stageError.Stage != StageToken || stageError.State != StageUnavailable {
			t.Fatalf("error=%#v", err)
		}
		assertCatalogConsumed(t, backend)
	})
}

func TestERC20BalancesDiscoverCandidatesAndReturnOnlyExactPositiveState(t *testing.T) {
	token := bytesOf(0xcc, 20)
	zeroToken := bytesOf(0xdd, 20)
	unknown := bytesOf(0xee, 20)
	state := &fakeERC20State{observations: []ERC20BalanceObservation{
		{Balance: "115792089237316195423570985008687907853269984665640564039457584007913129639935", Confidence: NFTStateConfidenceRPCExact},
		{Balance: "0", Confidence: NFTStateConfidenceRPCExact},
		{Confidence: BalanceUnverified},
	}}
	catalog, backend := openCatalogWithOptions(t, Options{ERC20State: state},
		snapshotStep("100", bytesOf(0xaa, 32)),
		browsingStep("complete"),
		catalogQueryStep{
			contains: "FROM token_balance_deltas AS d",
			rows: catalogRows(1,
				[]any{token},
				[]any{zeroToken},
				[]any{unknown},
			),
		},
		catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(token, "erc20", "90"))},
		catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(zeroToken, "erc20", "95"))},
		catalogQueryStep{contains: "FROM token_contracts", rows: catalogRows(13, tokenRow(unknown, "erc20", "96"))},
		browsingStep("complete"),
	)
	page, err := catalog.ERC20Balances(context.Background(), ERC20BalanceRequest{
		ChainID: "1", Owner: "0x" + strings.Repeat("12", 20), Limit: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 ||
		page.Items[0].Balance != state.observations[0].Balance ||
		page.Items[0].Decimals == nil || *page.Items[0].Decimals != 18 ||
		page.Items[0].Symbol == nil || *page.Items[0].Symbol != "TKN" ||
		page.Items[0].Confidence != NFTStateConfidenceRPCExact ||
		state.calls != 1 || len(state.candidates) != 3 || len(page.Unverified) != 1 || page.Unverified[0].TokenAddress != state.candidates[2].TokenAddress ||
		state.snapshot.BlockHash != "0x"+strings.Repeat("aa", 32) {
		t.Fatalf("page=%+v state=%+v", page, state)
	}
	backend.mu.Lock()
	candidateQuery := backend.queries[2]
	backend.mu.Unlock()
	for _, guard := range []string{
		"JOIN canonical_blocks", "d.token_id IS NULL", "cb.block_hash = d.block_hash",
	} {
		if !strings.Contains(candidateQuery, guard) {
			t.Fatalf("candidate query lacks %q: %s", guard, candidateQuery)
		}
	}
	assertCatalogConsumed(t, backend)
}

func statRow(block string) []any {
	return []any{
		"1", block, bytesOf(byte(block[0]), 32), "9007199254740993", "30000000", "60000000",
		"1000000000", "131072", "393216", "1000000001", "30000000000000000", "131072000131072",
		"1700000000", "12", "750599937895082.75", "8", "5", "3",
		time.Unix(1_700_000_000, 0).UTC(), true,
	}
}

func TestBlockStatsRequireCompleteCanonicalRange(t *testing.T) {
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "CatalogStatsReadSnapshot", rows: catalogRows(2, []any{"101", bytesOf(0xaa, 32)})},
		catalogQueryStep{contains: "FROM block_statistics AS stats", rows: catalogRows(20, statRow("100"), statRow("101"))},
	)
	stats, err := catalog.BlockStats(context.Background(), BlockStatsRequest{ChainID: "1", FromBlock: "100", ToBlock: "102"})
	if err != nil || len(stats) != 2 || stats[0].TransactionCount != "9007199254740993" ||
		stats[0].BaseFeePerGas == nil || stats[0].TransactionsPerSecond == nil || stats[0].NFTTransferCount == nil || *stats[0].NFTTransferCount != "3" {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
	assertCatalogConsumed(t, backend)

	missing, missingBackend := openCatalog(t,
		catalogQueryStep{contains: "CatalogStatsReadSnapshot", rows: catalogRows(2)},
	)
	_, err = missing.BlockStats(context.Background(), BlockStatsRequest{ChainID: "1", FromBlock: "100", ToBlock: "102"})
	var stageError StageUnavailableError
	if !errors.As(err, &stageError) || stageError.Stage != StageStats || stageError.State != StageMissing {
		t.Fatalf("missing stats error=%#v", err)
	}
	assertCatalogConsumed(t, missingBackend)
}

func traceRow(path string, parent any, depth int64, callType string) []any {
	executionAddress, executionCodeHash, resolution := any(bytesOf(0x22, 20)), any(bytesOf(0x33, 32)), "direct"
	if callType == "CREATE" || callType == "CREATE2" {
		executionAddress, executionCodeHash, resolution = nil, nil, "not_applicable"
	}
	return []any{
		path, parent, depth, callType, bytesOf(0x11, 20), bytesOf(0x22, 20), nil,
		"1", "1", "1", []byte{0x12, 0x34}, []byte{}, nil, false, false,
		executionAddress, executionCodeHash, resolution,
	}
}

func emptyTraceABISteps() []catalogQueryStep {
	return []catalogQueryStep{
		{contains: "CatalogTransactionTraceDecodings", rows: catalogRows(15)},
		{contains: "WITH target_code AS", rows: catalogRows(8)},
	}
}

func TestTransactionTraceSortsAndValidatesNormalizedTree(t *testing.T) {
	txHash, blockHash := bytesOf(0xbb, 32), bytesOf(0xaa, 32)
	steps := []catalogQueryStep{
		{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", blockHash, "9007199254740993"})},
		traceStageStep("complete"),
		{contains: "FROM canonical_normalized_traces", rows: catalogRows(18,
			traceRow("", nil, 0, "CALL"),
			traceRow("10", "", 1, "CREATE2"),
			traceRow("2", "", 1, "DELEGATECALL"),
		)},
	}
	steps = append(steps, emptyTraceABISteps()...)
	// Each of the three frames contributes two bytes at the aggregate limit.
	catalog, backend := openCatalogWithOptions(t, Options{MaxTraceDataBytes: 6}, steps...)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || len(trace.Frames) != 3 || trace.Frames[1].Path[0] != 2 || trace.Frames[2].Path[0] != 10 {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	if trace.TransactionIndex != "9007199254740993" || trace.Frames[0].Value == nil || trace.Frames[0].Gas == nil || trace.Frames[0].GasUsed == nil ||
		*trace.Frames[0].Value != "1" || trace.Frames[0].Input == nil || *trace.Frames[0].Input != "0x1234" || trace.Frames[0].Output == nil || *trace.Frames[0].Output != "0x" {
		t.Fatalf("root frame=%+v", trace.Frames[0])
	}
	if trace.TransactionHash != "0x"+strings.Repeat("bb", 32) || !bytes.Equal(txHash, bytesOf(0xbb, 32)) {
		t.Fatalf("transaction hash=%s", trace.TransactionHash)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceRejectsAggregateByteOverflow(t *testing.T) {
	steps := append(traceIdentitySteps(1), catalogQueryStep{
		contains: "FROM canonical_normalized_traces",
		rows:     catalogRows(18, traceRow("", nil, 0, "CALL"), traceRow("0", "", 1, "CALL")),
	})
	reader, backend := openCatalogWithOptions(t, Options{MaxTraceDataBytes: 3}, steps...)
	if _, err := reader.TransactionTrace(t.Context(), "1", "0x"+strings.Repeat("bb", 32)); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("two two-byte frames with three-byte limit: %v", err)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceStageStateIsNotAnEmptyTrace(t *testing.T) {
	for _, state := range []StageState{StageMissing, StageUnavailable, StageFailed} {
		t.Run(string(state), func(t *testing.T) {
			stage := catalogQueryStep{contains: "FROM published_block_stage_results", rows: catalogRows(1)}
			if state != StageMissing {
				stage = traceStageStep(string(state))
			}
			catalog, backend := openCatalog(t,
				catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", bytesOf(0xaa, 32), "0"})},
				stage,
			)
			_, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
			var stageError StageUnavailableError
			if !errors.Is(err, ErrUnavailable) || !errors.As(err, &stageError) || stageError.Stage != StageTrace || stageError.State != state {
				t.Fatalf("error=%#v", err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}

func TestTransactionTraceCompletedEmptyTreeIsCorrupt(t *testing.T) {
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		catalogQueryStep{contains: "FROM canonical_normalized_traces", rows: catalogRows(18)},
	)
	_, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if !errors.Is(err, ErrCorruptData) {
		t.Fatalf("err=%v", err)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceRootOnlyIsACompleteEmptyInternalCallTree(t *testing.T) {
	steps := []catalogQueryStep{
		{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, traceRow("", nil, 0, "CALL"))},
	}
	steps = append(steps, emptyTraceABISteps()...)
	catalog, backend := openCatalog(t, steps...)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || trace.State != StageComplete || len(trace.Frames) != 1 || trace.Frames[0].Depth != 0 {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceEmptyExecutionIsNotApplicable(t *testing.T) {
	row := traceRow("", nil, 0, "CALL")
	row[10] = []byte{}
	row[15], row[16], row[17] = nil, nil, "empty"
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		catalogQueryStep{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, row)},
	)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || len(trace.Frames) != 1 || trace.Frames[0].Decoding == nil {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	frame := trace.Frames[0]
	if frame.Execution == nil || frame.Execution.Resolution != "empty" ||
		frame.Decoding.Status != "not_applicable" || frame.Decoding.OutputStatus != "not_applicable" ||
		frame.Decoding.Warning != "call execution code is empty" || len(frame.Decoding.Candidates) != 0 {
		t.Fatalf("empty execution frame=%+v", frame)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceUsesVerifiedAddressSelectorWhenDirectExecutionIsUnavailable(t *testing.T) {
	row := traceRow("", nil, 0, "CALL")
	input := []byte{0x85, 0x7e, 0xa7, 0xa6}
	panicOutput := append([]byte{0x4e, 0x48, 0x7b, 0x71}, make([]byte, 32)...)
	panicOutput[len(panicOutput)-1] = 0x12
	row[10], row[11], row[12] = input, panicOutput, "division or modulo by zero"
	row[13], row[14], row[15], row[16], row[17] = true, true, nil, nil, "unavailable"
	codeHash := bytesOf(0x44, 32)
	abiEntry := []byte(`{"type":"function","name":"triggerDivisionByZero","inputs":[],"outputs":[]}`)
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3,
			[]any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		catalogQueryStep{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, row)},
		catalogQueryStep{contains: "FROM published_block_stage_results", check: func(arguments []any) error {
			if len(arguments) != 5 || arguments[3] != "state_diff" {
				return fmt.Errorf("state-diff publication arguments=%v", arguments)
			}
			return nil
		}, rows: catalogRows(2, []any{"complete", int64(8)})},
		catalogQueryStep{contains: "FROM verified_function_selector_sets AS indexed", rows: catalogRows(3,
			[]any{codeHash, "triggerDivisionByZero()", abiEntry})},
	)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || len(trace.Frames) != 1 || trace.Frames[0].Decoding == nil {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	frame, decoded := trace.Frames[0], trace.Frames[0].Decoding
	if frame.Execution == nil || frame.Execution.Resolution != "unavailable" || frame.Execution.Address != "" ||
		decoded.Status != "decoded" || decoded.FunctionName != "triggerDivisionByZero" ||
		decoded.Signature != "triggerDivisionByZero()" || decoded.OutputStatus != "not_applicable" ||
		decoded.Confidence != "verified" || len(decoded.Inputs) != 0 || len(decoded.Outputs) != 0 ||
		decoded.ABISource == nil || decoded.ABISource.Kind != "exact_address" ||
		decoded.ABISource.Address != "0x2222222222222222222222222222222222222222" ||
		decoded.ABISource.CodeHash != "0x"+strings.Repeat("44", 32) ||
		!strings.Contains(decoded.Warning, "exact verified address range") {
		t.Fatalf("verified selector trace frame=%+v", frame)
	}
	if decoded.Revert == nil || decoded.Revert.Status != "decoded" ||
		decoded.Revert.ErrorName != "Panic" || decoded.Revert.Signature != "Panic(uint256)" ||
		len(decoded.Revert.Arguments) != 1 || fmt.Sprint(decoded.Revert.Arguments[0].Value) != "18" ||
		decoded.Revert.ABISource == nil || decoded.Revert.ABISource.Kind != "builtin" {
		t.Fatalf("verified selector trace revert=%+v", decoded.Revert)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceVerifiedAddressSelectorDecodesStaticCallOutput(t *testing.T) {
	row := traceRow("", nil, 0, "STATICCALL")
	input := []byte{0x3f, 0xa4, 0xf2, 0x45}
	output := make([]byte, 32)
	output[len(output)-1] = 42
	row[10], row[11], row[15], row[16], row[17] = input, output, nil, nil, "unavailable"
	codeHash := bytesOf(0x55, 32)
	abiEntry := []byte(`{"type":"function","name":"value","inputs":[],"outputs":[{"name":"","type":"uint256"}]}`)
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3,
			[]any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		catalogQueryStep{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, row)},
		catalogQueryStep{contains: "FROM published_block_stage_results", rows: catalogRows(2,
			[]any{"complete", int64(8)})},
		catalogQueryStep{contains: "FROM verified_function_selector_sets AS indexed", rows: catalogRows(3,
			[]any{codeHash, "value()", abiEntry})},
	)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || len(trace.Frames) != 1 || trace.Frames[0].Decoding == nil {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	decoded := trace.Frames[0].Decoding
	if decoded.Status != "decoded" || decoded.Signature != "value()" ||
		decoded.OutputStatus != "decoded" || len(decoded.Outputs) != 1 ||
		fmt.Sprint(decoded.Outputs[0].Value) != "42" || decoded.ABISource == nil ||
		decoded.ABISource.Kind != "exact_address" {
		t.Fatalf("verified selector static call=%+v", decoded)
	}
	assertCatalogConsumed(t, backend)
}

func TestTransactionTraceVerifiedAddressFallbackRequiresDirectCallAndCompleteStateDiff(t *testing.T) {
	for _, test := range []struct {
		name             string
		callType         string
		withStage        bool
		executionAddress []byte
		wantStatus       string
	}{
		{name: "delegatecall", callType: "DELEGATECALL", wantStatus: "unknown"},
		{name: "known unresolved delegate", callType: "CALL", executionAddress: bytesOf(0x33, 20), wantStatus: "unavailable"},
		{name: "missing state diff", callType: "CALL", withStage: true, wantStatus: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := traceRow("", nil, 0, test.callType)
			row[10] = []byte{0x85, 0x7e, 0xa7, 0xa6}
			row[15], row[16], row[17] = test.executionAddress, nil, "unavailable"
			steps := []catalogQueryStep{
				{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3,
					[]any{"100", bytesOf(0xaa, 32), "0"})},
				traceStageStep("complete"),
				{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, row)},
			}
			if len(test.executionAddress) != 0 {
				steps = append(steps, emptyTraceABISteps()...)
			}
			if test.withStage {
				steps = append(steps, catalogQueryStep{
					contains: "FROM published_block_stage_results", rows: catalogRows(2),
				})
			}
			catalog, backend := openCatalog(t, steps...)
			trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
			if err != nil || len(trace.Frames) != 1 || trace.Frames[0].Decoding == nil ||
				trace.Frames[0].Decoding.Status != test.wantStatus {
				t.Fatalf("trace=%+v err=%v", trace, err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}

func TestTransactionTraceDecodesSelectorlessReceiveFromExactHistoricalABI(t *testing.T) {
	row := traceRow("", nil, 0, "CALL")
	row[10] = []byte{}
	target, codeHash := bytesOf(0x22, 20), bytesOf(0x33, 32)
	catalog, backend := openCatalog(t,
		catalogQueryStep{contains: "FROM transaction_inclusions AS inclusion", rows: catalogRows(3, []any{"100", bytesOf(0xaa, 32), "0"})},
		traceStageStep("complete"),
		catalogQueryStep{contains: "FROM canonical_normalized_traces", rows: catalogRows(18, row)},
		catalogQueryStep{contains: "CatalogTransactionTraceDecodings", rows: catalogRows(15)},
		catalogQueryStep{contains: "WITH target_code AS", rows: catalogRows(10, []any{
			codeHash, []byte(`[{"type":"receive","stateMutability":"payable"}]`),
			"verified", "exact_address", target, codeHash, make([]byte, 32), "0", nil, false,
		})},
	)
	trace, err := catalog.TransactionTrace(context.Background(), "1", "0x"+strings.Repeat("bb", 32))
	if err != nil || len(trace.Frames) != 1 || trace.Frames[0].Decoding == nil {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	decoded := trace.Frames[0].Decoding
	if decoded.Status != "decoded" || decoded.FunctionName != "receive" || decoded.Signature != "receive()" ||
		decoded.OutputStatus != "empty" || decoded.Confidence != "verified" || decoded.ABISource == nil ||
		decoded.ABISource.Address != "0x2222222222222222222222222222222222222222" ||
		decoded.ABISource.CodeHash != "0x"+strings.Repeat("33", 32) {
		t.Fatalf("receive decoding=%+v", decoded)
	}
	assertCatalogConsumed(t, backend)
}

func browsingStep(state string) catalogQueryStep {
	return catalogQueryStep{contains: "BrowsingStatus", rows: catalogRows(3, []any{"0", "1", state})}
}

func TestTokenListRejectsObsoleteAndInvalidOrderingCursors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		number  string
	}{
		{"old version", cursorVersion, "99"},
		{"missing boundary", tokenListCursorVersion, ""},
		{"noncanonical number", tokenListCursorVersion, "099"},
		{"above snapshot", tokenListCursorVersion, "101"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, backend := openCatalog(t)
			cursor, err := encodeCursor(tokenListCursor{Version: tc.version, ChainID: "1", SnapshotNumber: "100", SnapshotHash: "0x" + strings.Repeat("aa", 32), BeforeObservedBlockNumber: tc.number, AfterAddress: "0x" + strings.Repeat("11", 20)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reader.TokenContracts(context.Background(), TokenListRequest{ChainID: "1", Cursor: cursor, Limit: 2}); !errors.Is(err, ErrInvalidCursor) {
				t.Fatalf("error=%v", err)
			}
			assertCatalogConsumed(t, backend)
		})
	}
}
