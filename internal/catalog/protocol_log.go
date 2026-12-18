package catalog

import (
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/nativetransfer"
)

// The block header gates interpretation of authenticated receipt logs.
func decodeProtocolLog(log *types.Log, amsterdam bool) (TransactionLogDecoding, bool, error) {
	if !amsterdam {
		return TransactionLogDecoding{}, false, nil
	}
	transfer, recognized, err := nativetransfer.Parse(log)
	if !recognized {
		return TransactionLogDecoding{}, false, nil
	}
	if err != nil {
		return TransactionLogDecoding{}, true, ErrCorruptData
	}
	result := emptyLogDecoding("decoded", "")
	result.Protocol = "eip7708"
	result.Attribution = TransactionLogAttribution{Mode: "protocol", TracePath: []uint32{}}
	result.EventName, result.Signature = "Transfer", "Transfer(address,address,uint256)"
	result.Arguments = []TransactionLogArgument{
		{Name: "from", Type: "address", Indexed: true, Value: transfer.From.Hex()},
		{Name: "to", Type: "address", Indexed: true, Value: transfer.To.Hex()},
		{Name: "value", Type: "uint256", Value: transfer.Amount},
	}
	return result, true, nil
}
