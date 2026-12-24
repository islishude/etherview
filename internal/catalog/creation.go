package catalog

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/islishude/etherview/internal/chainbundle"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
)

// Creation is a witnessed successful deployment. Claiming it is the first,
// or establishing absence, also requires complete Core and Trace history.
type Creation struct {
	BlockNumber, BlockHash, Timestamp, TransactionHash, Creator, Kind, Bytecode string
	TransactionIndex                                                            int64
	Factory, TracePath                                                          *string
}

func ReadCreation(ctx context.Context, q *dbgen.Queries, chain pgtype.Numeric, address common.Address) (Creation, error) {
	row, err := q.ContractCreationEvidence(ctx, chain, address.Bytes())
	if err != nil {
		return Creation{}, err
	}
	number, err := decimal.ParseUint64(row.BlockNumber)
	if err != nil || row.TxIndex < 0 || len(row.BlockHash) != common.HashLength || !decimal.ValidUint256(row.Timestamp) {
		return Creation{}, ErrCorruptData
	}
	hash := common.BytesToHash(row.BlockHash)
	tx, sender, err := chainbundle.DecodeTransaction(row.TransactionRaw, hash, number, uint64(row.TxIndex))
	if err != nil || tx.Hash() != common.BytesToHash(row.TransactionHash) {
		return Creation{}, ErrCorruptData
	}
	item := Creation{
		BlockNumber:      row.BlockNumber,
		BlockHash:        hash.Hex(),
		Timestamp:        row.Timestamp,
		TransactionHash:  tx.Hash().Hex(),
		TransactionIndex: row.TxIndex,
		Creator:          sender.Hex(),
		Kind:             row.SourceKind,
	}
	switch row.SourceKind {
	case "top_level":
		receipt, err := chainbundle.DecodeStoredReceipt(row.ReceiptRaw, tx, hash, number, uint64(row.TxIndex))
		if err != nil || tx.To() != nil || receipt.ContractAddress != address || receipt.Status != types.ReceiptStatusSuccessful {
			return Creation{}, ErrCorruptData
		}
		item.Bytecode = hexutil.Encode(tx.Data())
	case "trace":
		if row.TracePath == nil || row.TraceDepth == nil || row.CallType == nil || len(row.FactoryAddress) != common.AddressLength {
			return Creation{}, ErrCorruptData
		}
		if *row.TraceDepth == 0 && *row.TracePath == "" {
			item.Kind = "top_level"
			item.Bytecode = hexutil.Encode(tx.Data())
			return item, nil
		}
		path, err := ParseTracePath(*row.TracePath)
		if err != nil || len(path) != int(*row.TraceDepth) {
			return Creation{}, ErrCorruptData
		}
		item.Kind = *row.CallType
		item.Factory = new(common.BytesToAddress(row.FactoryAddress).Hex())
		item.TracePath = row.TracePath
		item.Bytecode = hexutil.Encode(row.TraceInput)
	default:
		return Creation{}, ErrCorruptData
	}
	return item, nil
}
