package enrich

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"
)

const debugTraceBlockByHashMethod = "debug_traceBlockByHash"

var (
	errBlockTraceHistoryUnavailable = errors.New("block trace historical state unavailable")
	errBlockTraceTransactionFailed  = errors.New("block trace transaction failed")
)

type blockTraceResultWire struct {
	TxHash *common.Hash    `json:"txHash"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type blockTraceResult struct {
	result json.RawMessage
	err    error
}

// decodeBlockTraceResults binds a block trace response to the exact canonical
// transaction order loaded before the RPC call. Provider-controlled item error
// text is reduced to stable local categories and is never returned or retained.
func decodeBlockTraceResults(raw json.RawMessage, expected []common.Hash) ([]blockTraceResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("block trace response is null")
	}
	var wires []blockTraceResultWire
	if err := jsonv2.Unmarshal(trimmed, &wires, jsonv2.RejectUnknownMembers(true)); err != nil || wires == nil {
		return nil, errors.New("block trace response is malformed")
	}
	if len(wires) != len(expected) {
		return nil, fmt.Errorf(
			"block trace response has %d transactions, expected %d",
			len(wires), len(expected),
		)
	}
	results := make([]blockTraceResult, len(wires))
	for index, wire := range wires {
		if wire.TxHash == nil {
			return nil, fmt.Errorf("block trace transaction %d has no hash", index)
		}
		if *wire.TxHash != expected[index] {
			return nil, fmt.Errorf("block trace transaction %d hash does not match canonical inclusion", index)
		}
		result := bytes.TrimSpace(wire.Result)
		if (wire.Result == nil) == (wire.Error == nil) {
			return nil, fmt.Errorf("block trace transaction %d must contain exactly one of result or error", index)
		}
		if wire.Error != nil {
			var message string
			if json.Unmarshal(wire.Error, &message) != nil || message == "" {
				return nil, fmt.Errorf("block trace transaction %d has an empty error", index)
			}
			results[index].err = classifyBlockTraceItemError(message)
			continue
		}
		if len(result) == 0 || bytes.Equal(result, []byte("null")) {
			return nil, fmt.Errorf("block trace transaction %d has a null result", index)
		}
		results[index].result = result
	}
	return results, nil
}

func classifyBlockTraceItemError(message string) error {
	message = strings.ToLower(message)
	if strings.Contains(message, "pruned") || strings.Contains(message, "historical state") ||
		strings.Contains(message, "missing trie") {
		return errBlockTraceHistoryUnavailable
	}
	return errBlockTraceTransactionFailed
}
