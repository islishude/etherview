package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	testpgx "github.com/islishude/etherview/internal/testpgx"
	pgx "github.com/jackc/pgx/v5"
	pgconn "github.com/jackc/pgx/v5/pgconn"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/nativetransfer"
)

type traceRPCInvocation struct {
	method   string
	hash     string
	withLog  *bool
	tracer   string
	diffMode *bool
}

type traceTestCaller struct {
	mu      sync.Mutex
	calls   []traceRPCInvocation
	handler func(method, hash string) (json.RawMessage, error)
}

type debugTraceRPCService struct {
	caller *traceTestCaller
}

type parityTraceRPCService struct {
	caller *traceTestCaller
}

func (caller *traceTestCaller) CallContext(_ context.Context, result any, method string, params ...any) error {
	if len(params) == 0 {
		return fmt.Errorf("trace RPC %s has no target hash", method)
	}
	var hash string
	switch value := params[0].(type) {
	case string:
		hash = value
	case common.Hash:
		hash = value.String()
	default:
		return fmt.Errorf("trace RPC %s hash is %T", method, params[0])
	}
	var options map[string]any
	if len(params) > 1 {
		options, _ = params[1].(map[string]any)
	}
	raw, err := caller.invoke(method, hash, options)
	if err != nil {
		return err
	}
	pointer, ok := result.(*json.RawMessage)
	if !ok {
		return errors.New("trace result is not RawMessage")
	}
	*pointer = raw
	return nil
}

func (service debugTraceRPCService) TraceBlockByHash(
	_ context.Context,
	hash common.Hash,
	config map[string]any,
) (json.RawMessage, error) {
	return service.caller.invoke(debugTraceBlockByHashMethod, hash.String(), config)
}

func (service parityTraceRPCService) Transaction(
	_ context.Context,
	hash string,
) (json.RawMessage, error) {
	return service.caller.invoke("trace_transaction", hash, nil)
}

func (caller *traceTestCaller) invoke(method, hash string, options map[string]any) (json.RawMessage, error) {
	invocation := traceRPCInvocation{method: method, hash: hash}
	if tracer, ok := options["tracer"].(string); ok {
		invocation.tracer = tracer
	}
	if tracerConfig, ok := options["tracerConfig"].(map[string]any); ok {
		if value, ok := tracerConfig["withLog"].(bool); ok {
			invocation.withLog = &value
		}
		if value, ok := tracerConfig["diffMode"].(bool); ok {
			invocation.diffMode = &value
		}
	}
	caller.mu.Lock()
	caller.calls = append(caller.calls, invocation)
	handler := caller.handler
	caller.mu.Unlock()
	if handler == nil {
		return nil, errors.New("trace test caller has no handler")
	}
	return handler(method, hash)
}

func callTracerRoot(from string) json.RawMessage {
	return json.RawMessage(`{
		"type":"CALL","from":"` + from + `","to":"` + traceAddress2 + `","value":"0x5",
		"gas":"0x100","gasUsed":"0x20","input":"0x1234","output":"0x"
	}`)
}

func blockTraceResponse(
	t *testing.T,
	hashes []common.Hash,
	results []json.RawMessage,
	itemErrors map[int]string,
) json.RawMessage {
	t.Helper()
	if len(hashes) != len(results) {
		t.Fatalf("block trace fixture hashes=%d results=%d", len(hashes), len(results))
	}
	items := make([]map[string]any, len(hashes))
	for index := range hashes {
		items[index] = map[string]any{"txHash": hashes[index]}
		if message, exists := itemErrors[index]; exists {
			items[index]["error"] = message
			continue
		}
		items[index]["result"] = results[index]
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func repeatedBlockTraceResponse(t *testing.T, result json.RawMessage, hashes ...common.Hash) json.RawMessage {
	t.Helper()
	results := make([]json.RawMessage, len(hashes))
	for index := range results {
		results[index] = result
	}
	return blockTraceResponse(t, hashes, results, nil)
}

func traceTransactionRow(index int64, hash common.Hash) []any {
	return []any{index, hash[:], traceAddress1, traceAddress2, "0x5", "0x1234", true}
}

func collectTestTrace(t *testing.T, pool *ethrpc.Pool, job Job, hashes ...common.Hash) (traceInput, error) {
	t.Helper()
	backend := &fakeSQLBackend{query: func(query string, _ []any) (pgx.Rows, error) {
		if !strings.Contains(query, "SELECT tx_hash FROM transaction_inclusions") {
			return nil, fmt.Errorf("unexpected collection query: %s", query)
		}
		rows := &testpgx.Rows{ColumnNames: []string{"tx_hash"}}
		for _, h := range hashes {
			rows.ValuesList = append(rows.ValuesList, []any{h.Bytes()})
		}
		return rows, nil
	}}
	c := TraceInputCollector{DB: openFakeSQLDB(t, backend), Pool: pool, Trace: true}
	row := dbgen.BlockInputClaimRow{BlockNumber: dbaccess.NumericFromUint64(job.BlockNumber), BlockHash: job.BlockHash[:], Kind: TraceStage.String()}
	return c.collectBlock(t.Context(), dbaccess.NumericFromUint64(1), row)
}

func replayTestTrace(t *testing.T, backend *fakeSQLBackend, pool *ethrpc.Pool, job Job, limits TraceLimits, hashes ...common.Hash) (StageResult, error) {
	t.Helper()
	input, err := collectTestTrace(t, pool, job, hashes...)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	query := backend.query
	backend.query = func(sql string, args []any) (pgx.Rows, error) {
		if strings.Contains(sql, "FROM block_inputs") {
			return &testpgx.Rows{ColumnNames: []string{"evidence", "error_code", "generation", "attempts"}, ValuesList: [][]any{{evidence, "", int64(1), int32(1)}}}, nil
		}
		return query(sql, args)
	}
	processor, err := NewTraceProcessor(openFakeSQLDB(t, backend), limits)
	if err != nil {
		t.Fatal(err)
	}
	job.ID, job.Generation = "1", 1
	return processor.Process(t.Context(), job)
}

func TestTraceProcessorUsesOneEndpointAndPersistsNormalizedFrames(t *testing.T) {
	t.Parallel()
	job := Job{ID: "12", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(12), BlockNumber: 12}
	txHash1, txHash2 := uintWord(120), uintWord(121)
	queryCount, insertedFrames := 0, 0
	var replayKeys []string
	stageWritten, journalWritten := false, false
	backend := &fakeSQLBackend{
		query: func(query string, arguments []any) (pgx.Rows, error) {
			queryCount++
			switch {
			case strings.Contains(query, "SELECT EXISTS"):
				return &testpgx.Rows{ColumnNames: []string{"canonical"}, ValuesList: [][]any{{true}}}, nil
			case strings.Contains(query, "FROM transaction_inclusions"):
				return &testpgx.Rows{ColumnNames: []string{"tx_index", "tx_hash", "from", "to", "value", "input", "to_present"}, ValuesList: [][]any{
					traceTransactionRow(0, txHash1), traceTransactionRow(1, txHash2),
				}}, nil
			case strings.Contains(query, "FROM canonical_transaction_execution_code_resolutions"):
				return emptyExecutionResolutionRows(), nil
			case strings.Contains(query, "FROM logs"):
				return &testpgx.Rows{ColumnNames: []string{"log_index", "raw", "amsterdam"}}, nil
			case strings.Contains(query, "FOR KEY SHARE"):
				return &testpgx.Rows{ColumnNames: []string{"one"}, ValuesList: [][]any{{int64(1)}}}, nil
			case strings.Contains(query, "EnrichLegacySelectDependentReplayTargetID"):
				replayKeys = append(replayKeys, arguments[1].(string))
				return emptyReplayTargetRows(), nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", query)
			}
		},
		exec: func(query string, arguments []any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "UPDATE durable_jobs"):
				return testpgx.Affected(0), nil
			case strings.Contains(query, "DELETE FROM trace_log_attributions"):
			case strings.Contains(query, "DELETE FROM normalized_traces"):
			case strings.Contains(query, "INSERT INTO normalized_traces"):
				insertedFrames++
				if arguments[5] != "" || arguments[8] != "CALL" || !testpgx.NumericEquals(arguments[12], "5") {
					t.Errorf("unexpected normalized frame arguments: %+v", arguments)
				}
			case strings.Contains(query, "INSERT INTO block_stage_results"):
				stageWritten = true
			case strings.Contains(query, "INSERT INTO block_journals"):
				journalWritten = true
			default:
				return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
			}
			return testpgx.Affected(1), nil
		},
	}
	first := &traceTestCaller{handler: func(method, hash string) (json.RawMessage, error) {
		if method != debugTraceBlockByHashMethod || hash != job.BlockHash.String() {
			return nil, fmt.Errorf("unexpected RPC method %s", method)
		}
		return repeatedBlockTraceResponse(t, callTracerRoot(traceAddress1), txHash1, txHash2), nil
	}}
	second := &traceTestCaller{handler: first.handler}
	endpoints := []ethrpc.Endpoint{
		traceEndpoint(t, "trace-a", first, ethrpc.AvailabilityAvailable, ethrpc.AvailabilityUnavailable),
		traceEndpoint(t, "trace-b", second, ethrpc.AvailabilityAvailable, ethrpc.AvailabilityUnavailable),
	}
	pool, err := ethrpc.NewPool(endpoints, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := replayTestTrace(t, backend, pool, job, TraceLimits{}, txHash1, txHash2)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != ResultComplete || result.Details["transactions"] != "2" ||
		result.Details["frames"] != "2" || result.Details["source"] != string(TraceCallTracer) ||
		result.Details["creation_targets"] != "0" ||
		result.Details["proxy_requeued"] != "false" ||
		result.Details["abi_requeued"] != "false" {
		t.Fatalf("result=%+v", result)
	}
	if queryCount != 8 || insertedFrames != 2 || !stageWritten || !journalWritten || len(first.calls) != 1 || len(second.calls) != 0 {
		t.Fatalf("queries=%d frames=%d stage=%v journal=%v first=%v second=%v", queryCount, insertedFrames, stageWritten, journalWritten, first.calls, second.calls)
	}
	var wantKeys []string
	for _, stage := range []StageID{ProxyStage, ABIStage} {
		peer := job
		peer.Stage = stage
		key, err := peer.IdempotencyKey()
		if err != nil {
			t.Fatal(err)
		}
		wantKeys = append(wantKeys, key)
	}
	if !reflect.DeepEqual(replayKeys, wantKeys) {
		t.Fatalf("ordinary CALL replay keys = %v, want Proxy then ABI %v", replayKeys, wantKeys)
	}
	if first.calls[0].hash != job.BlockHash.String() || first.calls[0].tracer != "callTracer" {
		t.Fatalf("calls=%+v", first.calls)
	}
}

func TestCallTracerWithLogInvalidParamsDowngradesOncePerBlock(t *testing.T) {
	t.Parallel()
	from, to := common.HexToAddress(traceAddress1), common.HexToAddress(traceAddress2)
	transactions := []traceTransaction{
		{hash: uintWord(880), from: from, to: &to, value: "0x5", input: []byte{0x12, 0x34}},
		{hash: uintWord(881), from: from, to: &to, value: "0x5", input: []byte{0x12, 0x34}},
	}
	calls := 0
	blockHash := uintWord(88)
	caller := &traceTestCaller{handler: func(method, _ string) (json.RawMessage, error) {
		calls++
		if method != debugTraceBlockByHashMethod {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		if calls == 1 {
			return nil, testRPCError{code: -32602, message: "unknown tracerConfig field withLog"}
		}
		return repeatedBlockTraceResponse(t, callTracerRoot(traceAddress1), transactions[0].hash, transactions[1].hash), nil
	}}
	processor := &TraceProcessor{limits: DefaultTraceLimits()}
	if err := processor.fetchCallTracer(context.Background(), caller, blockHash, transactions, newTraceBlockBudget(processor.limits)); err != nil {
		t.Fatal(err)
	}
	if len(caller.calls) != 2 || caller.calls[0].hash != blockHash.String() ||
		caller.calls[1].hash != blockHash.String() || caller.calls[0].withLog == nil || !*caller.calls[0].withLog ||
		caller.calls[1].withLog == nil || *caller.calls[1].withLog {
		t.Fatalf("calls=%+v", caller.calls)
	}
}

func TestCallTracerUsesOneBlockRPCForMultipleTransactions(t *testing.T) {
	t.Parallel()
	from := common.HexToAddress(traceAddress1)
	to := common.HexToAddress(traceAddress2)
	for _, transactionCount := range []int{2, 5} {
		t.Run(strconv.Itoa(transactionCount), func(t *testing.T) {
			t.Parallel()
			transactions := make([]traceTransaction, transactionCount)
			hashes := make([]common.Hash, transactionCount)
			for index := range transactions {
				hashes[index] = uintWord(uint64(890 + index))
				transactions[index] = traceTransaction{
					hash: hashes[index], from: from, to: &to, value: "0x5", input: []byte{0x12, 0x34},
				}
			}
			blockHash := uintWord(uint64(880 + transactionCount))
			caller := &traceTestCaller{handler: func(method, hash string) (json.RawMessage, error) {
				if method != debugTraceBlockByHashMethod || hash != blockHash.String() {
					return nil, fmt.Errorf("unexpected block trace request %s %s", method, hash)
				}
				return repeatedBlockTraceResponse(t, callTracerRoot(traceAddress1), hashes...), nil
			}}
			processor := &TraceProcessor{limits: DefaultTraceLimits()}
			if err := processor.fetchCallTracer(
				t.Context(), caller, blockHash, transactions, newTraceBlockBudget(processor.limits),
			); err != nil {
				t.Fatal(err)
			}
			if len(caller.calls) != 1 {
				t.Fatalf("block trace calls=%+v", caller.calls)
			}
		})
	}
}

func TestTraceLogAttributionUsesExecutionFrameAndRejectsContradictions(t *testing.T) {
	t.Parallel()
	job := Job{ID: "trace-logs", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(77), BlockNumber: 77}
	txHash := uintWord(770)
	emitter, implementation := testAddress(0xa1), testAddress(0xb2)
	topic := uintWord(123)
	stored := types.Log{
		Address: emitter, Topics: []common.Hash{topic}, Data: []byte{1, 2, 3},
		BlockNumber: job.BlockNumber, TxHash: txHash, TxIndex: 0,
		BlockHash: job.BlockHash, Index: 9,
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	storedSecond := stored
	storedSecond.Index = 10
	storedSecond.Topics = []common.Hash{uintWord(124)}
	rawSecond, err := json.Marshal(storedSecond)
	if err != nil {
		t.Fatal(err)
	}
	baseFrame := CallFrame{
		Type: "DELEGATECALL", To: &emitter, CodeAddress: &implementation, TraceAddress: []uint32{2, 1},
		ExecutionAddress: &implementation, ExecutionCodeHash: &topic, ExecutionResolution: "direct",
		Logs: []TraceLog{{Address: emitter, Topics: []common.Hash{topic}, Data: []byte{1, 2, 3}, Index: 9}},
	}
	addressExactFrame := baseFrame
	addressExactFrame.ExecutionCodeHash = nil
	addressExactFrame.ExecutionResolution = "unavailable"
	missingCodeFrame := baseFrame
	missingCodeFrame.ExecutionCodeHash = nil
	for _, test := range []struct {
		name       string
		frame      CallFrame
		expected   int
		attributed bool
		wantError  bool
		fallback   int
	}{
		{name: "exact delegate execution", frame: baseFrame, expected: 1, attributed: true},
		{name: "exact delegate address with unavailable code hash", frame: addressExactFrame, expected: 1, attributed: true},
		{name: "direct execution missing code hash falls back", frame: missingCodeFrame, expected: 1, fallback: 1},
		{name: "missing withLog falls back", frame: CallFrame{Type: "DELEGATECALL", To: &implementation}, expected: 1, fallback: 1},
		{name: "partial response", frame: baseFrame, expected: 2, wantError: true},
		{name: "duplicate index", frame: func() CallFrame {
			frame := baseFrame
			frame.Logs = append(append([]TraceLog(nil), baseFrame.Logs...), baseFrame.Logs[0])
			return frame
		}(), expected: 2, wantError: true},
		{name: "staticcall log", frame: func() CallFrame { frame := baseFrame; frame.Type = "STATICCALL"; return frame }(), expected: 1, wantError: true},
		{name: "no receipt logs", frame: CallFrame{Type: "CALL", To: &implementation}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeSQLBackend{query: func(query string, _ []any) (pgx.Rows, error) {
				if !strings.Contains(query, "FROM logs") {
					return nil, fmt.Errorf("unexpected query: %s", query)
				}
				rows := [][]any{}
				if test.expected >= 1 {
					rows = append(rows, []any{int64(stored.Index), raw, false})
				}
				if test.expected >= 2 {
					rows = append(rows, []any{int64(storedSecond.Index), rawSecond, false})
				}
				return &testpgx.Rows{ColumnNames: []string{"log_index", "raw", "amsterdam"}, ValuesList: rows}, nil
			}}
			db := openFakeSQLDB(t, backend)
			tx, err := db.BeginTx(context.Background(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
			attributions, fallback, err := loadTraceLogAttributions(context.Background(), tx, job, traceTransaction{
				hash: txHash, trace: NormalizedTrace{Frames: []CallFrame{test.frame}},
			})
			if test.wantError {
				var classified stageError
				if !errors.As(err, &classified) || classified.kind != "permanent" {
					t.Fatalf("err=%#v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.attributed {
				if fallback != 0 || len(attributions) != 1 || attributions[0].tracePath != "2.1" ||
					attributions[0].callType != "DELEGATECALL" || attributions[0].executionAddress != implementation {
					t.Fatalf("attributions=%+v fallback=%d", attributions, fallback)
				}
			} else if len(attributions) != 0 || fallback != test.fallback {
				t.Fatalf("fallback attributions=%+v fallback=%d", attributions, fallback)
			}
		})
	}
}

func TestABILogsUseAttributedEIP7702ExecutionAddressWithoutStoredCodeHash(t *testing.T) {
	t.Parallel()
	job := Job{ID: "abi-7702-log", Stage: ABIStage, ChainID: "1", BlockHash: uintWord(78), BlockNumber: 78}
	transactionHash := uintWord(780)
	emitter, delegate := testAddress(0xa1), testAddress(0xb2)
	stored := types.Log{
		Address: emitter, Topics: []common.Hash{uintWord(123)}, Data: []byte{1, 2, 3},
		BlockNumber: job.BlockNumber, TxHash: transactionHash, TxIndex: 0,
		BlockHash: job.BlockHash, Index: 9,
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeSQLBackend{query: func(query string, _ []any) (pgx.Rows, error) {
		if !strings.Contains(query, "FROM logs AS log") {
			return nil, fmt.Errorf("unexpected query: %s", query)
		}
		return &testpgx.Rows{
			ColumnNames: []string{"log_index", "tx_hash", "address", "raw", "execution_address", "execution_code_hash", "amsterdam"},
			ValuesList:  [][]any{{int64(9), transactionHash[:], emitter[:], raw, delegate[:], nil, false}},
		}, nil
	}}
	db := openFakeSQLDB(t, backend)
	tx, err := db.BeginTx(context.Background(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	observations, err := loadABILogs(context.Background(), tx, job)
	if err != nil {
		t.Fatal(err)
	}
	if len(observations) != 1 || observations[0].target != delegate ||
		observations[0].transactionHash != transactionHash || observations[0].objectIndex != "9" {
		t.Fatalf("observations=%+v", observations)
	}
}

func TestSuccessfulCreationTargetsRejectsCallsAndRevertedCreations(t *testing.T) {
	t.Parallel()
	created := common.Address{19: 1}
	tests := []struct {
		name  string
		frame CallFrame
		want  int
	}{
		{name: "ordinary call", frame: CallFrame{Type: "CALL", To: &created}},
		{name: "reverted create", frame: CallFrame{Type: "CREATE", To: &created, Reverted: true}},
		{name: "reverted create2", frame: CallFrame{Type: "CREATE2", To: &created, Reverted: true}},
		{name: "missing created address", frame: CallFrame{Type: "CREATE"}},
		{name: "successful create", frame: CallFrame{Type: "CREATE", To: &created}, want: 1},
		{name: "successful create2", frame: CallFrame{Type: "CREATE2", To: &created}, want: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			transactions := []traceTransaction{{trace: NormalizedTrace{Frames: []CallFrame{test.frame}}}}
			if got := successfulCreationTargets(transactions); got != test.want {
				t.Fatalf("successful creation targets = %d, want %d", got, test.want)
			}
		})
	}
}

func TestTraceProcessorEnforcesWholeBlockBudgets(t *testing.T) {
	t.Parallel()
	job := Job{ID: "block-budget", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(122), BlockNumber: 122}
	txHash1, txHash2 := uintWord(1220), uintWord(1221)
	raw := json.RawMessage(`{
		"type":"CALL","from":"` + traceAddress1 + `","to":"` + traceAddress2 + `","value":"0x5",
		"gas":"0x100","gasUsed":"0x20","input":"0x1234","output":"0x","error":"x"
	}`)
	blockRaw := repeatedBlockTraceResponse(t, raw, txHash1, txHash2)
	for _, test := range []struct {
		name   string
		change func(*TraceLimits)
	}{
		{name: "payload", change: func(limits *TraceLimits) { limits.MaxBlockPayloadBytes = len(blockRaw) - 1 }},
		{name: "frames", change: func(limits *TraceLimits) { limits.MaxBlockFrames = 1 }},
		{name: "data", change: func(limits *TraceLimits) { limits.MaxBlockDataBytes = 3 }},
		{name: "text", change: func(limits *TraceLimits) { limits.MaxBlockTextBytes = 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			backend := traceBlockReadBackend(txHash1, txHash2)
			caller := &traceTestCaller{handler: func(method, _ string) (json.RawMessage, error) {
				if method != debugTraceBlockByHashMethod {
					return nil, fmt.Errorf("unexpected RPC method %s", method)
				}
				return blockRaw, nil
			}}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
				traceEndpoint(t, "trace-budget", caller, ethrpc.AvailabilityAvailable, ethrpc.AvailabilityUnavailable),
			}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			limits := DefaultTraceLimits()
			test.change(&limits)
			_, err = replayTestTrace(t, backend, pool, job, limits, txHash1, txHash2)
			var classified stageError
			if !errors.Is(err, ErrTraceLimit) || !errors.As(err, &classified) || classified.kind != "permanent" {
				t.Fatalf("err=%#v", err)
			}
			if len(caller.calls) != 1 {
				t.Fatalf("calls=%+v", caller.calls)
			}
		})
	}
}

func TestTraceProcessorAppliesBlockBudgetToTraceAPI(t *testing.T) {
	t.Parallel()
	job := Job{ID: "trace-api-budget", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(123), BlockNumber: 123}
	txHash1, txHash2 := uintWord(1230), uintWord(1231)
	backend := traceBlockReadBackend(txHash1, txHash2)
	caller := &traceTestCaller{handler: func(method, hash string) (json.RawMessage, error) {
		if method != "trace_transaction" {
			return nil, fmt.Errorf("unexpected RPC method %s", method)
		}
		transactionHash, transactionIndex := txHash1, uint64(0)
		if hash == txHash2.String() {
			transactionHash, transactionIndex = txHash2, 1
		}
		return traceAPIRoot(t, job, transactionHash, transactionIndex), nil
	}}
	pool, _ := ethrpc.NewPool([]ethrpc.Endpoint{
		traceEndpoint(t, "trace-api-budget", caller, ethrpc.AvailabilityUnavailable, ethrpc.AvailabilityAvailable),
	}, ethrpc.PoolOptions{})
	limits := DefaultTraceLimits()
	limits.MaxBlockFrames = 1
	_, err := replayTestTrace(t, backend, pool, job, limits, txHash1, txHash2)
	if !errors.Is(err, ErrTraceLimit) {
		t.Fatalf("err=%v", err)
	}
}

func TestTraceProcessorDoesNotResetBlockBudgetOnAdapterFallback(t *testing.T) {
	t.Parallel()
	job := Job{ID: "fallback-budget", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(124), BlockNumber: 124}
	txHash1, txHash2 := uintWord(1240), uintWord(1241)
	backend := traceBlockReadBackend(txHash1, txHash2)
	caller := &traceTestCaller{handler: func(method, hash string) (json.RawMessage, error) {
		switch method {
		case debugTraceBlockByHashMethod:
			return blockTraceResponse(t,
				[]common.Hash{txHash1, txHash2},
				[]json.RawMessage{callTracerRoot(traceAddress1), nil},
				map[int]string{1: "historical state pruned"},
			), nil
		case "trace_transaction":
			transactionHash, transactionIndex := txHash1, uint64(0)
			if hash == txHash2.String() {
				transactionHash, transactionIndex = txHash2, 1
			}
			return traceAPIRoot(t, job, transactionHash, transactionIndex), nil
		default:
			return nil, fmt.Errorf("unexpected RPC method %s", method)
		}
	}}
	limits := DefaultTraceLimits()
	// One callTracer frame plus two trace_transaction frames must count as
	// three units. A fallback-local budget would incorrectly accept this job.
	limits.MaxBlockFrames = 2
	processor, _ := NewTraceProcessor(openFakeSQLDB(t, backend), limits)
	transactions, _, err := processor.transactions(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	budget := newTraceBlockBudget(limits)
	err = processor.fetchCallTracer(t.Context(), caller, job.BlockHash, transactions, budget)
	if !traceAdapterFallback(err) {
		t.Fatalf("expected history fallback, got %v", err)
	}
	err = processor.fetchTraceAPI(t.Context(), caller, job, transactions, budget)
	if !errors.Is(err, ErrTraceLimit) {
		t.Fatalf("err=%v calls=%+v", err, caller.calls)
	}
}

func TestTraceProcessorFallsBackToSameEndpointTraceAPI(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "method_not_found", err: testRPCError{code: -32601, message: "method not found"}},
		{name: "pruned", err: testRPCError{code: -32000, message: "historical state pruned"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			job := Job{ID: "fallback", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(14), BlockNumber: 14}
			txHash := uintWord(140)
			backend := successfulTraceBackend(t, txHash)
			caller := &traceTestCaller{handler: func(method, _ string) (json.RawMessage, error) {
				if method == debugTraceBlockByHashMethod {
					return nil, test.err
				}
				if method != "trace_transaction" {
					return nil, fmt.Errorf("unexpected RPC method %s", method)
				}
				identity := TraceIdentity{BlockHash: job.BlockHash, BlockNumber: job.BlockNumber, TransactionHash: txHash, TransactionIndex: 0}
				root := mergeTraceFixture(identity, map[string]any{
					"type": "call", "traceAddress": []uint64{}, "subtraces": 0,
					"action": map[string]any{"callType": "call", "from": traceAddress1, "to": traceAddress2, "value": "0x5", "gas": "0x100", "input": "0x1234"},
					"result": map[string]any{"gasUsed": "0x20", "output": "0x"},
				})
				return marshalTraceFixture(t, []any{root}), nil
			}}
			pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
				traceEndpoint(t, "trace-combined", caller, ethrpc.AvailabilityAvailable, ethrpc.AvailabilityAvailable),
			}, ethrpc.PoolOptions{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := replayTestTrace(t, backend, pool, job, TraceLimits{}, txHash)
			if err != nil {
				t.Fatal(err)
			}
			methods := make([]string, len(caller.calls))
			for index := range caller.calls {
				methods[index] = caller.calls[index].method
			}
			if result.Details["source"] != string(TraceAPI) || !reflect.DeepEqual(methods, []string{debugTraceBlockByHashMethod, "trace_transaction"}) {
				t.Fatalf("result=%+v methods=%v", result, methods)
			}
		})
	}
}

func TestTraceProcessorRejectsEmptyOrMismatchedTrace(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		raw  json.RawMessage
	}{
		{name: "empty_trace_api", raw: json.RawMessage(`[]`)},
		{name: "mismatched_call_root", raw: callTracerRoot(traceAddress3)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			job := Job{ID: "invalid", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(15), BlockNumber: 15}
			txHash := uintWord(150)
			backend := traceReadBackend(txHash)
			caller := &traceTestCaller{handler: func(method, _ string) (json.RawMessage, error) {
				if test.name == "empty_trace_api" && method == debugTraceBlockByHashMethod {
					return nil, testRPCError{code: -32601, message: "method not found"}
				}
				if method == debugTraceBlockByHashMethod {
					return repeatedBlockTraceResponse(t, test.raw, txHash), nil
				}
				return test.raw, nil
			}}
			parity := ethrpc.AvailabilityUnavailable
			if test.name == "empty_trace_api" {
				parity = ethrpc.AvailabilityAvailable
			}
			pool, _ := ethrpc.NewPool([]ethrpc.Endpoint{
				traceEndpoint(t, "trace-invalid", caller, ethrpc.AvailabilityAvailable, parity),
			}, ethrpc.PoolOptions{})
			_, err := replayTestTrace(t, backend, pool, job, TraceLimits{}, txHash)
			var classified stageError
			if !errors.As(err, &classified) || classified.kind != "permanent" {
				t.Fatalf("err=%#v", err)
			}
		})
	}
}

func TestTraceCollectorReportsMissingCapabilityUnavailable(t *testing.T) {
	t.Parallel()
	job := Job{ID: "13", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(13), BlockNumber: 13}
	txHash := uintWord(130)
	caller := &traceTestCaller{handler: func(string, string) (json.RawMessage, error) {
		return nil, errors.New("RPC must not be called")
	}}
	pool, _ := ethrpc.NewPool([]ethrpc.Endpoint{
		traceEndpoint(t, "trace-disabled", caller, ethrpc.AvailabilityUnavailable, ethrpc.AvailabilityUnavailable),
	}, ethrpc.PoolOptions{})
	_, err := collectTestTrace(t, pool, job, txHash)
	var classified stageError
	if !errors.As(err, &classified) || classified.kind != "unavailable" || len(caller.calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, caller.calls)
	}
}

func TestTraceCapabilityClassificationKeepsMissingTransactionRetryable(t *testing.T) {
	t.Parallel()
	err := testRPCError{code: -32000, message: "transaction not found"}
	if traceCapabilityUnavailable(err) || traceAdapterFallback(err) {
		t.Fatal("a temporarily missing transaction was classified as a terminal trace capability gap")
	}
}

func TestTraceRPCProviderErrorIsSanitizedBeforeDurableRetry(t *testing.T) {
	t.Parallel()
	const secret = "trace-provider-secret"
	job := Job{
		ID:          "trace-provider-error",
		Stage:       TraceStage,
		ChainID:     "1",
		BlockHash:   uintWord(16),
		BlockNumber: 16,
		Attempt:     1,
	}
	transactionHash := uintWord(160)
	caller := &traceTestCaller{handler: func(string, string) (json.RawMessage, error) {
		return nil, testRPCError{code: -32000, message: secret}
	}}
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{
		traceEndpoint(
			t,
			"trace-hostile",
			caller,
			ethrpc.AvailabilityAvailable,
			ethrpc.AvailabilityUnavailable,
		),
	}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = collectTestTrace(t, pool, job, transactionHash)
	if err == nil || strings.Contains(err.Error(), secret) || err.Error() != "JSON-RPC error code -32000" {
		t.Fatalf("collector retry error = %v", err)
	}
}

func traceEndpoint(
	t *testing.T,
	name string,
	caller *traceTestCaller,
	debug,
	parity ethrpc.Availability,
) ethrpc.Endpoint {
	t.Helper()
	return ethrpc.Endpoint{
		Name: name,
		Client: inProcessRPCClient(t, map[string]any{
			"debug": debugTraceRPCService{caller: caller},
			"trace": parityTraceRPCService{caller: caller},
		}),
		Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeTrace: true},
		Capabilities: ethrpc.CapabilityReport{Methods: map[string]ethrpc.Availability{
			ethrpc.CapabilityDebugTrace: debug, ethrpc.CapabilityParityTrace: parity,
		}},
	}
}

func traceReadBackend(txHash common.Hash) *fakeSQLBackend {
	return &fakeSQLBackend{query: func(query string, _ []any) (pgx.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT EXISTS"):
			return &testpgx.Rows{ColumnNames: []string{"canonical"}, ValuesList: [][]any{{true}}}, nil
		case strings.Contains(query, "FROM transaction_inclusions"):
			return &testpgx.Rows{ColumnNames: []string{"tx_index", "tx_hash", "from", "to", "value", "input", "to_present"}, ValuesList: [][]any{traceTransactionRow(0, txHash)}}, nil
		case strings.Contains(query, "FROM canonical_transaction_execution_code_resolutions"):
			return emptyExecutionResolutionRows(), nil
		default:
			return nil, fmt.Errorf("unexpected query: %s", query)
		}
	}}
}

func traceBlockReadBackend(transactionHashes ...common.Hash) *fakeSQLBackend {
	return &fakeSQLBackend{query: func(query string, _ []any) (pgx.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT EXISTS"):
			return &testpgx.Rows{ColumnNames: []string{"canonical"}, ValuesList: [][]any{{true}}}, nil
		case strings.Contains(query, "FROM transaction_inclusions"):
			values := make([][]any, len(transactionHashes))
			for index, hash := range transactionHashes {
				values[index] = traceTransactionRow(int64(index), hash)
			}
			return &testpgx.Rows{ColumnNames: []string{"tx_index", "tx_hash", "from", "to", "value", "input", "to_present"}, ValuesList: values}, nil
		case strings.Contains(query, "FROM canonical_transaction_execution_code_resolutions"):
			return emptyExecutionResolutionRows(), nil
		default:
			return nil, fmt.Errorf("unexpected query: %s", query)
		}
	}}
}

func emptyExecutionResolutionRows() pgx.Rows {
	return &testpgx.Rows{ColumnNames: []string{
		"transaction_hash", "context_address", "execution_address",
		"execution_code_hash", "resolution", "evidence_source",
	}}
}

func traceAPIRoot(t *testing.T, job Job, transactionHash common.Hash, transactionIndex uint64) json.RawMessage {
	t.Helper()
	identity := TraceIdentity{
		BlockHash: job.BlockHash, BlockNumber: job.BlockNumber,
		TransactionHash: transactionHash, TransactionIndex: transactionIndex,
	}
	root := mergeTraceFixture(identity, map[string]any{
		"type": "call", "traceAddress": []uint64{}, "subtraces": 0,
		"action": map[string]any{
			"callType": "call", "from": traceAddress1, "to": traceAddress2,
			"value": "0x5", "gas": "0x100", "input": "0x1234",
		},
		"result": map[string]any{"gasUsed": "0x20", "output": "0x"},
	})
	return marshalTraceFixture(t, []any{root})
}

func successfulTraceBackend(t *testing.T, txHash common.Hash) *fakeSQLBackend {
	t.Helper()
	backend := traceReadBackend(txHash)
	backend.query = func(original func(string, []any) (pgx.Rows, error)) func(string, []any) (pgx.Rows, error) {
		return func(query string, arguments []any) (pgx.Rows, error) {
			if strings.Contains(query, "FOR KEY SHARE") {
				return &testpgx.Rows{ColumnNames: []string{"one"}, ValuesList: [][]any{{int64(1)}}}, nil
			}
			if strings.Contains(query, "FROM durable_jobs") {
				return emptyReplayTargetRows(), nil
			}
			if strings.Contains(query, "FROM logs") {
				return &testpgx.Rows{ColumnNames: []string{"log_index", "raw", "amsterdam"}}, nil
			}
			return original(query, arguments)
		}
	}(backend.query)
	backend.exec = func(query string, _ []any) (pgconn.CommandTag, error) {
		switch {
		case strings.Contains(query, "UPDATE durable_jobs"):
			return testpgx.Affected(0), nil
		case strings.Contains(query, "DELETE FROM trace_log_attributions"),
			strings.Contains(query, "DELETE FROM normalized_traces"),
			strings.Contains(query, "INSERT INTO normalized_traces"),
			strings.Contains(query, "INSERT INTO block_stage_results"),
			strings.Contains(query, "INSERT INTO block_journals"):
			return testpgx.Affected(1), nil
		default:
			return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
		}
	}
	return backend
}

func TestAmsterdamProtocolLogsNeverAcquireEVMProvenance(t *testing.T) {
	job := Job{ID: "protocol", Stage: TraceStage, ChainID: "1", BlockHash: uintWord(901), BlockNumber: 1}
	txHash := uintWord(902)
	emitter := testAddress(1)
	protocol := types.Log{Address: params.SystemAddress, Topics: []common.Hash{nativetransfer.Topic, uintWord(1), uintWord(2)}, Data: common.LeftPadBytes([]byte{1}, 32), BlockNumber: 1, BlockHash: job.BlockHash, TxHash: txHash, Index: 1}
	ordinary := protocol
	ordinary.Address = emitter
	ordinary.Index = 0
	ordinary.Topics = []common.Hash{uintWord(5)}
	for _, includeProtocol := range []bool{false, true} {
		t.Run(strconv.FormatBool(includeProtocol), func(t *testing.T) {
			backend := &fakeSQLBackend{query: func(_ string, _ []any) (pgx.Rows, error) {
				var rows [][]any
				for _, log := range []types.Log{ordinary, protocol} {
					raw, err := json.Marshal(log)
					if err != nil {
						return nil, err
					}
					rows = append(rows, []any{int64(log.Index), raw, true})
				}
				return &testpgx.Rows{ColumnNames: []string{"log_index", "raw", "amsterdam"}, ValuesList: rows}, nil
			}}
			db := openFakeSQLDB(t, backend)
			tx, err := db.BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context()) //nolint:errcheck
			codeHash := uintWord(44)
			frame := CallFrame{Type: "CALL", To: &emitter, ExecutionAddress: &emitter, ExecutionCodeHash: &codeHash, ExecutionResolution: "direct", Logs: []TraceLog{{Address: ordinary.Address, Topics: ordinary.Topics, Data: ordinary.Data, Index: 0}}}
			if includeProtocol {
				frame.Logs = append(frame.Logs, TraceLog{Address: protocol.Address, Topics: protocol.Topics, Data: protocol.Data, Index: 1})
			}
			rows, fallback, err := loadTraceLogAttributions(t.Context(), tx, job, traceTransaction{hash: txHash, trace: NormalizedTrace{Frames: []CallFrame{frame}}})
			if err != nil || len(rows) != 1 || fallback != 0 {
				t.Fatalf("attributions=%+v fallback=%d err=%v", rows, fallback, err)
			}
		})
	}
}
