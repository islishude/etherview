package catalog

import (
	"context"
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/jackc/pgx/v5"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/jsonstrict"
)

type AccountClassifier interface {
	AccountKind(context.Context, string) (kind, blockNumber, blockHash string, err error)
}

type Funding struct {
	AccountType, ObservedBlockNumber, ObservedBlockHash string
	Source, Amount, Timestamp, BlockNumber, BlockHash   string
	TransactionHash, TransactionIndex, TracePath        string
}

// FirstFunding proves both the current EOA classification and the entire
// transfer history through that exact observation. A later head is irrelevant.
func (b BlockReader) FirstFunding(ctx context.Context, state AccountClassifier, address common.Address) (Funding, error) {
	kind, number, hash, err := state.AccountKind(ctx, address.Hex())
	if err != nil {
		return Funding{}, ErrUnavailable
	}
	switch kind {
	case "eoa", "delegated_eoa":
	case "contract":
		return Funding{}, ErrNotApplicable
	default:
		return Funding{}, ErrUnavailable
	}
	height, err := decimal.ParseUint64(number)
	if err != nil {
		return Funding{}, ErrUnavailable
	}
	ref, err := ethrpc.ParseHash(hash)
	if err != nil {
		return Funding{}, ErrUnavailable
	}
	// Account classification may wait for Sync. Open the snapshot only
	// afterwards and prove the selected hash is still canonical.
	tx, err := beginCatalogRead(ctx, b.DB)
	if err != nil {
		return Funding{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	q := dbgen.New(tx)
	chain, target := dbaccess.NumericFromUint64(b.ChainID), dbaccess.NumericFromUint64(height)
	canonical, err := q.QueryAddressOriginReference(ctx, chain, target, ref.Bytes())
	if err != nil {
		return Funding{}, err
	}
	if !canonical {
		return Funding{}, ErrUnavailable
	}
	covered, err := q.QueryAddressOriginCoverage(ctx, chain, target)
	if err != nil {
		return Funding{}, err
	}
	if !covered {
		return Funding{}, StageUnavailableError{Stage: StageTrace, State: StageMissing, BlockNumber: number, BlockHash: hash}
	}
	row, err := q.QueryFirstFunding(ctx, chain, target, address.Bytes())
	if errors.Is(err, pgx.ErrNoRows) {
		return Funding{}, ErrNotFound
	}
	if err != nil {
		return Funding{}, err
	}
	if !decimal.ValidUint256(row.Amount) || row.Amount == "0" || !decimal.ValidUint256(row.BlockTimestamp) ||
		len(row.SourceAddress) != common.AddressLength || len(row.TransactionHash) != common.HashLength || len(row.BlockHash) != common.HashLength {
		return Funding{}, ErrCorruptData
	}
	if _, err := ParseTracePath(row.TracePath); err != nil {
		return Funding{}, err
	}
	return Funding{
		AccountType: kind, ObservedBlockNumber: number, ObservedBlockHash: ref.Hex(),
		Source: common.BytesToAddress(row.SourceAddress).Hex(), Amount: row.Amount, Timestamp: row.BlockTimestamp,
		BlockNumber: row.BlockNumber, BlockHash: common.BytesToHash(row.BlockHash).Hex(),
		TransactionHash: common.BytesToHash(row.TransactionHash).Hex(), TransactionIndex: strconv.FormatInt(row.TransactionIndex, 10), TracePath: row.TracePath,
	}, commitRead(ctx, tx)
}

type ReceiptOutcome struct {
	BlockNumber, BlockHash, TransactionIndex string
	Success                                  bool
	FailureReason                            *string
}

// A canonical hit needs only its own receipt. A miss requires the whole
// canonical history. A pre-status state root never counts as execution failure.
func (b BlockReader) Receipt(ctx context.Context, hash common.Hash, explain bool) (ReceiptOutcome, error) {
	tx, err := beginCatalogRead(ctx, b.DB)
	if err != nil {
		return ReceiptOutcome{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	q := dbgen.New(tx)
	chain := dbaccess.NumericFromUint64(b.ChainID)
	row, err := q.CanonicalTransactionReceipt(ctx, chain, hash.Bytes())
	if errors.Is(err, pgx.ErrNoRows) {
		if err := b.requireFullCore(ctx, q); err != nil {
			return ReceiptOutcome{}, err
		}
		return ReceiptOutcome{}, ErrNotFound
	}
	if err != nil {
		return ReceiptOutcome{}, err
	}
	var receipt struct {
		Hash      common.Hash     `json:"transactionHash"`
		BlockHash common.Hash     `json:"blockHash"`
		Block     *hexutil.Uint64 `json:"blockNumber"`
		Index     *hexutil.Uint64 `json:"transactionIndex"`
		Status    *hexutil.Uint64 `json:"status"`
	}
	number, err := decimal.ParseUint64(row.BlockNumber)
	if err != nil || jsonstrict.DecodeSingle(row.Raw, &receipt) != nil ||
		receipt.Hash != hash || len(row.TxHash) != common.HashLength || common.BytesToHash(row.TxHash) != hash ||
		len(row.BlockHash) != common.HashLength || receipt.BlockHash != common.BytesToHash(row.BlockHash) ||
		receipt.Block == nil || uint64(*receipt.Block) != number || receipt.Index == nil || row.TxIndex < 0 || uint64(*receipt.Index) != uint64(row.TxIndex) {
		return ReceiptOutcome{}, ErrCorruptData
	}
	if receipt.Status == nil {
		return ReceiptOutcome{}, ErrNotApplicable
	}
	if uint64(*receipt.Status) > types.ReceiptStatusSuccessful {
		return ReceiptOutcome{}, ErrCorruptData
	}
	out := ReceiptOutcome{BlockNumber: row.BlockNumber, BlockHash: receipt.BlockHash.Hex(), TransactionIndex: strconv.FormatInt(row.TxIndex, 10), Success: uint64(*receipt.Status) == types.ReceiptStatusSuccessful}
	if explain && !out.Success {
		output, err := q.PublishedRevertOutput(ctx, dbgen.PublishedRevertOutputParams{
			ChainID: chain, BlockNumber: dbaccess.NumericFromUint64(number), BlockHash: row.BlockHash,
			TransactionHash: row.TxHash, TransactionIndex: row.TxIndex,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return ReceiptOutcome{}, err
		}
		if reason, err := abi.UnpackRevert(output); err == nil && reason != "" && utf8.ValidString(reason) {
			out.FailureReason = &reason
		}
	}
	return out, commitRead(ctx, tx)
}
