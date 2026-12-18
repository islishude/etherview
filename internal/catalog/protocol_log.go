package catalog

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/nativetransfer"
	"github.com/jackc/pgx/v5"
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

// Log indices are block-wide. A receipt can contain other emitters between
// system logs, and the address page reads them in reverse order.
func (p *logProjector) verifyProtocolLog(ctx context.Context, tx pgx.Tx, identity TransactionResourceIdentity, log *types.Log) error {
	if p.receiptIdentity != identity {
		rows, err := dbgen.New(tx).CatalogProtocolReceiptLogs(ctx, dbgen.CatalogProtocolReceiptLogsParams{
			ChainID: logNumeric(identity.ChainID), BlockNumber: dbaccess.NumericFromUint64(log.BlockNumber),
			BlockHash: log.BlockHash[:], TxHash: log.TxHash[:], TxIndex: int64(log.TxIndex), Emitter: log.Address[:],
		})
		if err != nil {
			return fmt.Errorf("read protocol receipt logs: %w", err)
		}
		p.receiptLogs = make(map[uint64][]byte, len(rows))
		for _, row := range rows {
			index, err := hexutil.DecodeUint64(row.LogIndex)
			if err != nil || p.receiptLogs[index] != nil {
				return ErrCorruptData
			}
			p.receiptLogs[index] = row.Raw
		}
		p.receiptIdentity = identity
	}
	index := uint64(log.Index)
	original, err := chainbundle.DecodeLog(p.receiptLogs[index], log.TxHash, log.BlockHash, log.BlockNumber, uint64(log.TxIndex), index)
	if err != nil || original.Address != log.Address || !slices.Equal(original.Topics, log.Topics) || !bytes.Equal(original.Data, log.Data) {
		return ErrCorruptData
	}
	return nil
}
