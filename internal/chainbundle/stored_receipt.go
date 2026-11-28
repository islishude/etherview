package chainbundle

import (
	"encoding/json"
	"errors"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/jsonstrict"
)

// DecodeStoredReceipt accepts the one legacy persisted-row omission supported
// by WithStoredReceipts. Without an authenticated block context, legacy and
// access-list gas prices are verified from the transaction, while type 2-4
// EffectiveGasPrice is deliberately cleared instead of exposing an
// unauthenticated receipt field. Standalone reads validate continuity from
// the first stored log. Whole-block reads also validate that starting index.
func DecodeStoredReceipt(
	raw json.RawMessage,
	transaction *types.Transaction,
	blockHash common.Hash,
	blockNumber uint64,
	transactionIndex uint64,
) (*types.Receipt, error) {
	return decodeStandaloneStoredReceipt(raw, transaction, blockHash, blockNumber, transactionIndex, receiptDecodeOptions{legacyStoredShape: true})
}

// DecodeStoredReceiptWithBaseFee authenticates a stored receipt's effective
// gas price from the exact normalized block identity and base-fee projection.
// It is the narrow read-side equivalent of DecodeStoredReceiptWithHeader for
// callers that do not need to transfer or reconstruct a complete header.
func DecodeStoredReceiptWithBaseFee(
	raw json.RawMessage,
	transaction *types.Transaction,
	blockHash common.Hash,
	blockNumber uint64,
	transactionIndex uint64,
	baseFee *big.Int,
) (*types.Receipt, error) {
	return decodeStandaloneStoredReceipt(raw, transaction, blockHash, blockNumber, transactionIndex, receiptDecodeOptions{
		baseFee:                       newBigOrNil(baseFee),
		effectiveGasPriceContextKnown: true,
		legacyStoredShape:             true,
	})
}

func decodeStandaloneStoredReceipt(
	raw json.RawMessage, transaction *types.Transaction, blockHash common.Hash,
	blockNumber, transactionIndex uint64, options receiptDecodeOptions,
) (*types.Receipt, error) {
	if transaction == nil {
		return nil, validation("receipt.transaction", "must not be nil")
	}
	firstLogIndex, err := receiptFirstLogIndex(raw)
	if err != nil {
		return nil, err
	}
	receipt, _, _, err := decodeSingleReceipt(raw, transaction, blockHash, blockNumber, transactionIndex, firstLogIndex, options)
	return receipt, err
}

func receiptFirstLogIndex(raw []byte) (uint64, error) {
	var projection struct {
		Logs []struct {
			Index *hexutil.Uint64 `json:"logIndex"`
		} `json:"logs"`
	}
	if err := jsonstrict.DecodeSingle(raw, &projection); err != nil {
		return 0, err
	}
	if len(projection.Logs) == 0 {
		return 0, nil
	}
	if projection.Logs[0].Index == nil {
		return 0, errors.New("stored receipt first log index is null")
	}
	return uint64(*projection.Logs[0].Index), nil
}
