package catalog

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/chainbundle"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func transactionMiss(ctx context.Context, tx pgx.Tx, chainID pgtype.Numeric) error {
	complete, err := dbgen.New(tx).CoreHistoryComplete(ctx, chainID)
	if err != nil {
		return err
	}
	if !complete {
		return ErrUnavailable
	}
	return ErrNotFound
}

type transactionAttachment struct {
	Attachment     int64 `json:"attachment"`
	BundleRevision int64 `json:"bundle_revision"`
	Canonical      bool  `json:"canonical"`
}

type transactionResourceCursor struct {
	transactionAttachment
	Version         int    `json:"v"`
	Kind            string `json:"kind"`
	ChainID         string `json:"chain_id"`
	TransactionHash string `json:"transaction_hash"`
	BlockHash       string `json:"block_hash"`
	Generation      int64  `json:"generation"`
	Offset          int    `json:"offset"`
}

type transactionResourceResolution struct {
	transactionAttachment
	identity   TransactionResourceIdentity
	blockHash  []byte
	txHash     []byte
	chainID    pgtype.Numeric
	generation int64
	offset     int
	limit      int
}

func (catalog *Postgres) TransactionTokenEvents(
	ctx context.Context,
	request TransactionResourceRequest,
) (TransactionTokenEventPage, error) {
	page, err := readTransactionResourcePage(ctx, catalog, request,
		"token_transfers", StageToken, "list transaction token events", readTransactionTokenEvents)
	return TransactionTokenEventPage(page), err
}

func readTransactionTokenEvents(
	ctx context.Context, tx pgx.Tx, resolution transactionResourceResolution, limit, offset int32,
) ([]TokenEvent, error) {
	rows, queryErr := dbgen.New(tx).CatalogTransactionTokenEvents(ctx, dbgen.CatalogTransactionTokenEventsParams{
		ChainID: resolution.chainID, BlockHash: resolution.blockHash, TransactionHash: resolution.txHash,
		Limit: limit, Offset: offset,
	})
	if queryErr != nil {
		return nil, fmt.Errorf("list transaction token events: %w", queryErr)
	}

	items := make([]TokenEvent, 0, len(rows))
	for _, storedRow := range rows {
		event, scanErr := scanTokenEvent(storedRow)
		if scanErr != nil {
			return nil, fmt.Errorf("scan transaction token event: %w", scanErr)
		}
		items = append(items, event)
	}
	return items, nil
}

func (catalog *Postgres) TransactionInternalTransactions(
	ctx context.Context,
	request TransactionResourceRequest,
) (TransactionInternalTransactionPage, error) {
	page, err := readTransactionResourcePage(ctx, catalog, request,
		"internal_transactions", StageTrace, "list transaction internal transactions", readInternalTransactions)
	return TransactionInternalTransactionPage(page), err
}

func readInternalTransactions(
	ctx context.Context, tx pgx.Tx, resolution transactionResourceResolution, limit, offset int32,
) ([]TransactionInternalTransaction, error) {
	rows, queryErr := dbgen.New(tx).CatalogTransactionInternalTransactions(ctx, dbgen.CatalogTransactionInternalTransactionsParams{
		ChainID: resolution.chainID, BlockHash: resolution.blockHash, TransactionHash: resolution.txHash,
		Limit: limit, Offset: offset,
	})
	if queryErr != nil {
		return nil, fmt.Errorf("list transaction internal transactions: %w", queryErr)
	}

	items := make([]TransactionInternalTransaction, 0, len(rows))
	for _, storedRow := range rows {
		item, scanErr := scanTransactionInternalTransaction(storedRow)
		if scanErr != nil {
			return nil, fmt.Errorf("scan transaction internal transaction: %w", scanErr)
		}
		items = append(items, item)
	}
	return items, nil
}

func scanTransactionInternalTransaction(
	row dbgen.CatalogTransactionInternalTransactionsRow,
) (TransactionInternalTransaction, error) {
	item := TransactionInternalTransaction{CallType: row.CallType, Value: row.TraceValue}
	if row.Depth <= 0 || row.Depth > 128 || item.CallType == "" || len(item.CallType) > 128 ||
		!decimal.ValidUint256(item.Value) || item.Value == "0" {
		return TransactionInternalTransaction{}, ErrCorruptData
	}
	var err error
	item.Path, err = ParseTracePath(row.TracePath)
	if err != nil || len(item.Path) != int(row.Depth) {
		return TransactionInternalTransaction{}, ErrCorruptData
	}
	item.Depth = uint32(row.Depth)
	fromAddress, err := checksumAddressBytes(row.FromAddress)
	if err != nil {
		return TransactionInternalTransaction{}, err
	}
	item.From = fromAddress
	if item.To, err = optionalChecksumAddress(row.ToAddress); err != nil {
		return TransactionInternalTransaction{}, err
	}
	if item.CreatedAddress, err = optionalChecksumAddress(row.CreatedAddress); err != nil {
		return TransactionInternalTransaction{}, err
	}
	if (item.CallType == "CREATE" || item.CallType == "CREATE2") != (item.CreatedAddress != nil) {
		return TransactionInternalTransaction{}, ErrCorruptData
	}
	if item.CreatedAddress == nil && item.To == nil {
		return TransactionInternalTransaction{}, ErrCorruptData
	}
	return item, nil
}

func (catalog *Postgres) TransactionLogs(
	ctx context.Context,
	request TransactionResourceRequest,
) (TransactionLogPage, error) {
	tx, resolution, err := catalog.beginTransactionResource(ctx, request, "logs", StageCore)
	if err != nil {
		return TransactionLogPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	if resolution.limit >= math.MaxInt32 || resolution.offset > math.MaxInt32 {
		return TransactionLogPage{}, errors.New("list transaction logs: invalid stored query value")
	}
	indices, err := dbgen.New(tx).CatalogTransactionLogIndices(ctx, dbgen.CatalogTransactionLogIndicesParams{
		ChainID: resolution.chainID, BlockNumber: logNumeric(resolution.identity.BlockNumber),
		BlockHash: resolution.blockHash, TxHash: resolution.txHash,
		Limit: int32(resolution.limit + 1), Offset: int32(resolution.offset),
	})
	if err != nil {
		return TransactionLogPage{}, fmt.Errorf("list transaction log indices: %w", err)
	}
	more := len(indices) > resolution.limit
	if more {
		indices = indices[:resolution.limit]
	}
	projector := newLogProjector(catalog.options.MaxTraceDataBytes)
	items, err := projector.read(ctx, tx, resolution.identity, indices)
	if err != nil {
		return TransactionLogPage{}, err
	}
	if len(items) < len(indices) {
		if len(items) == 0 {
			return TransactionLogPage{}, StageUnavailableError{Stage: StageCore, State: StageUnavailable}
		}
		more = true
	}
	page := TransactionLogPage{Identity: resolution.identity, Items: items}
	if more {
		page.NextCursor, err = resolution.nextCursor("logs", resolution.offset+len(items))
		if err != nil {
			return TransactionLogPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return TransactionLogPage{}, err
	}
	return page, nil
}

func (catalog *Postgres) TransactionStateChanges(
	ctx context.Context,
	request TransactionResourceRequest,
) (TransactionStateChangePage, error) {
	page, err := readTransactionResourcePage(ctx, catalog, request,
		"state_changes", StageStateDiff, "list transaction state changes", readTransactionStateChanges)
	return TransactionStateChangePage(page), err
}

func readTransactionStateChanges(
	ctx context.Context, tx pgx.Tx, resolution transactionResourceResolution, limit, offset int32,
) ([]TransactionStateChange, error) {
	rows, queryErr := dbgen.New(tx).CatalogTransactionStateChanges(ctx, dbgen.CatalogTransactionStateChangesParams{
		ChainID: resolution.chainID, BlockHash: resolution.blockHash, TransactionHash: resolution.txHash,
		Limit: limit, Offset: offset,
	})
	if queryErr != nil {
		return nil, fmt.Errorf("list transaction state changes: %w", queryErr)
	}

	items := make([]TransactionStateChange, 0, len(rows))
	for _, row := range rows {
		change := TransactionStateChange{Kind: row.FieldKind, Before: row.BeforeValue, After: row.AfterValue}
		address, err := checksumAddressBytes(row.Address)
		if err != nil {
			return nil, ErrCorruptData
		}
		change.Address = address
		if change.Kind != "balance" && change.Kind != "nonce" &&
			change.Kind != "code" && change.Kind != "storage" {
			return nil, ErrCorruptData
		}
		if change.Kind == "storage" {
			key, keyErr := lowerHex(row.StorageKey)
			if keyErr != nil {
				return nil, ErrCorruptData
			}
			change.StorageKey = &key
		} else if len(row.StorageKey) != 0 {
			return nil, ErrCorruptData
		}
		if change.Before == nil && change.After == nil {
			return nil, ErrCorruptData
		}
		items = append(items, change)
	}
	return items, nil
}

func (catalog *Postgres) beginTransactionResource(
	ctx context.Context,
	request TransactionResourceRequest,
	kind string,
	stage Stage,
) (pgx.Tx, transactionResourceResolution, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return nil, transactionResourceResolution{}, err
	}
	txHash, err := decodeFixedHex(request.TransactionHash, 32)
	if err != nil {
		return nil, transactionResourceResolution{}, ErrInvalidInput
	}
	normalizedHash := "0x" + hex.EncodeToString(txHash)
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return nil, transactionResourceResolution{}, err
	}
	var chainID pgtype.Numeric
	if err := chainID.Scan(request.ChainID); err != nil {
		return nil, transactionResourceResolution{}, fmt.Errorf("resolve transaction resource identity: %w", err)
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return nil, transactionResourceResolution{}, err
	}
	resolution := transactionResourceResolution{chainID: chainID, txHash: txHash, limit: limit}
	inclusion, err := dbgen.New(tx).CatalogTransactionResourceIdentity(ctx, chainID, txHash)
	if errors.Is(err, pgx.ErrNoRows) {
		miss := transactionMiss(ctx, tx, chainID)
		dbaccess.Rollback(ctx, tx) //nolint:errcheck
		return nil, transactionResourceResolution{}, miss
	}
	if err != nil {
		dbaccess.Rollback(ctx, tx) //nolint:errcheck
		return nil, transactionResourceResolution{}, fmt.Errorf("resolve transaction resource identity: %w", err)
	}
	blockHashText, err := lowerHex(inclusion.BlockHash)
	if err != nil || !decimal.ValidUint256(inclusion.InclusionBlockNumber) || inclusion.TxIndex < 0 {
		dbaccess.Rollback(ctx, tx) //nolint:errcheck
		return nil, transactionResourceResolution{}, ErrCorruptData
	}
	resolution.transactionAttachment = transactionAttachment{Attachment: inclusion.Attachment, BundleRevision: inclusion.BundleRevision, Canonical: inclusion.Canonical}
	resolution.blockHash = inclusion.BlockHash
	resolution.identity = TransactionResourceIdentity{
		ChainID: request.ChainID, BlockNumber: inclusion.InclusionBlockNumber, BlockHash: blockHashText,
		TransactionHash: normalizedHash, TransactionIndex: strconv.FormatInt(inclusion.TxIndex, 10),
		State: StageComplete,
	}
	if stage != StageCore {
		resolution.identity.State, resolution.generation, err = transactionStageState(
			ctx, tx, request.ChainID, inclusion.InclusionBlockNumber, inclusion.BlockHash, inclusion.Canonical, stage,
		)
		if err != nil {
			dbaccess.Rollback(ctx, tx) //nolint:errcheck
			return nil, transactionResourceResolution{}, err
		}
	}
	if request.Cursor != "" {
		var cursor transactionResourceCursor
		if decodeCursor(request.Cursor, &cursor) != nil || cursor.Version != cursorVersion ||
			cursor.Kind != kind || cursor.ChainID != request.ChainID ||
			cursor.TransactionHash != normalizedHash || cursor.BlockHash != blockHashText ||
			cursor.transactionAttachment != resolution.transactionAttachment ||
			cursor.Generation != resolution.generation || cursor.Offset <= 0 || cursor.Offset > math.MaxInt32 {
			dbaccess.Rollback(ctx, tx) //nolint:errcheck
			return nil, transactionResourceResolution{}, ErrInvalidCursor
		}
		resolution.offset = cursor.Offset
	}
	return tx, resolution, nil
}

func transactionStageState(
	ctx context.Context,
	tx pgx.Tx,
	chainID, blockNumber string,
	blockHash []byte,
	canonical bool,
	stage Stage,
) (StageState, int64, error) {
	if !canonical {
		return StageMissing, 0, nil
	}
	var chain, number pgtype.Numeric
	if err := chain.Scan(chainID); err != nil {
		return "", 0, fmt.Errorf("read transaction stage state: %w", err)
	}
	if err := number.Scan(blockNumber); err != nil {
		return "", 0, fmt.Errorf("read transaction stage state: %w", err)
	}
	row, err := dbgen.New(tx).CatalogTransactionStageState(ctx, dbgen.CatalogTransactionStageStateParams{
		ChainID: chain, BlockNumber: number, BlockHash: blockHash, Stage: string(stage), StageVersion: int32(stage.Version()),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return StageMissing, 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("read transaction stage state: %w", err)
	}
	if !row.State.Valid || row.JobGeneration == nil {
		return "", 0, errors.New("read transaction stage state: invalid stored query value")
	}
	state := StageState(row.State.String)
	switch state {
	case StageComplete, StageUnavailable, StageFailed:
		return state, *row.JobGeneration, nil
	default:
		return "", 0, ErrCorruptData
	}
}

func readTransactionResourcePage[T any](
	ctx context.Context, catalog *Postgres, request TransactionResourceRequest,
	kind string, stage Stage, queryLabel string,
	readItems func(context.Context, pgx.Tx, transactionResourceResolution, int32, int32) ([]T, error),
) (transactionResourcePage[T], error) {
	tx, resolution, err := catalog.beginTransactionResource(ctx, request, kind, stage)
	if err != nil {
		return transactionResourcePage[T]{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	page := transactionResourcePage[T]{Identity: resolution.identity, Items: []T{}}
	if resolution.identity.State == StageComplete {
		if resolution.limit >= math.MaxInt32 || resolution.offset > math.MaxInt32 {
			return transactionResourcePage[T]{}, fmt.Errorf("%s: invalid stored query value", queryLabel)
		}
		page.Items, err = readItems(ctx, tx, resolution, int32(resolution.limit+1), int32(resolution.offset))
		if err != nil {
			return transactionResourcePage[T]{}, err
		}
		if len(page.Items) > resolution.limit {
			page.Items = page.Items[:resolution.limit]
			page.NextCursor, err = resolution.nextCursor(kind, resolution.offset+resolution.limit)
			if err != nil {
				return transactionResourcePage[T]{}, err
			}
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return transactionResourcePage[T]{}, err
	}
	return page, nil
}

func (resolution transactionResourceResolution) nextCursor(kind string, offset int) (string, error) {
	return encodeCursor(transactionResourceCursor{
		Version: cursorVersion, Kind: kind, ChainID: resolution.identity.ChainID,
		TransactionHash: resolution.identity.TransactionHash, BlockHash: resolution.identity.BlockHash,
		transactionAttachment: resolution.transactionAttachment, Generation: resolution.generation, Offset: offset,
	})
}

// Each read covers one transaction inclusion in the page snapshot.
type logProjector struct {
	remaining int64
	abiBudget *logReadBudget
}

func newLogProjector(limit int) logProjector {
	return logProjector{remaining: int64(limit), abiBudget: &logReadBudget{bytes: limit, candidates: 256}}
}

func (p *logProjector) read(ctx context.Context, tx pgx.Tx, identity TransactionResourceIdentity, indices []int64) ([]TransactionLog, error) {
	if len(indices) == 0 || p.remaining == 0 {
		return []TransactionLog{}, nil
	}
	txHash, err := decodeFixedHex(identity.TransactionHash, 32)
	if err != nil {
		return nil, ErrCorruptData
	}
	blockHash, err := decodeFixedHex(identity.BlockHash, 32)
	if err != nil {
		return nil, ErrCorruptData
	}
	txIndex, err := strconv.ParseUint(identity.TransactionIndex, 10, 63)
	if err != nil {
		return nil, ErrCorruptData
	}
	blockNumber, parseErr := strconv.ParseUint(identity.BlockNumber, 10, 64)
	if parseErr != nil {
		return nil, ErrCorruptData
	}
	rows, err := dbgen.New(tx).CatalogTransactionLogs(ctx, dbgen.CatalogTransactionLogsParams{
		ChainID: logNumeric(identity.ChainID), BlockNumber: dbaccess.NumericFromUint64(blockNumber),
		BlockHash: blockHash, TxHash: txHash, TxIndex: int64(txIndex),
		BlockQuantity: hexutil.EncodeUint64(blockNumber), SystemAddress: params.SystemAddress[:],
		LogIndices: indices, ByteBudget: p.remaining,
	})
	if err != nil {
		return nil, fmt.Errorf("read transaction log details: %w", err)
	}
	items := make([]TransactionLog, 0, len(rows))
	for i, row := range rows {
		if i >= len(indices) || row.LogIndex != indices[i] || row.LogIndex < 0 {
			return nil, ErrCorruptData
		}
		decoded, err := chainbundle.DecodeLog(row.Raw, common.BytesToHash(txHash), common.BytesToHash(blockHash), blockNumber, txIndex, uint64(row.LogIndex))
		if err != nil || !bytes.Equal(row.Emitter, decoded.Address[:]) {
			return nil, ErrCorruptData
		}
		if row.Amsterdam && decoded.Address == params.SystemAddress {
			original, err := chainbundle.DecodeLog(row.ReceiptLog, decoded.TxHash, decoded.BlockHash, blockNumber, txIndex, uint64(row.LogIndex))
			if err != nil || original.Address != decoded.Address || !slices.Equal(original.Topics, decoded.Topics) || !bytes.Equal(original.Data, decoded.Data) {
				return nil, ErrCorruptData
			}
		}
		item, err := p.project(ctx, tx, identity.ChainID, decoded, row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if len(rows) != 0 {
		p.remaining -= rows[len(rows)-1].PageBytes
	}
	return items, nil
}

func (p *logProjector) project(ctx context.Context, tx pgx.Tx, chainID string, decoded *types.Log, row dbgen.CatalogTransactionLogsRow) (TransactionLog, error) {
	topics := make([]string, len(decoded.Topics))
	for index := range decoded.Topics {
		topics[index] = decoded.Topics[index].Hex()
	}
	protocol, recognized, protocolErr := decodeProtocolLog(decoded, row.Amsterdam)
	if protocolErr != nil {
		return TransactionLog{}, protocolErr
	}
	if recognized {
		return TransactionLog{Address: decoded.Address.Hex(), LogIndex: strconv.FormatInt(row.LogIndex, 10), Topics: topics, Data: "0x" + hex.EncodeToString(decoded.Data), Decoding: protocol}, nil
	}
	decodeAddress := decoded.Address
	attribution := TransactionLogAttribution{Mode: "address_fallback", TracePath: []uint32{}}
	if row.TracePath != nil || len(row.ExecutionAddress) != 0 {
		if row.TracePath == nil || len(row.ExecutionAddress) != common.AddressLength {
			return TransactionLog{}, ErrCorruptData
		}
		path, pathErr := ParseTracePath(*row.TracePath)
		if pathErr != nil {
			return TransactionLog{}, ErrCorruptData
		}
		decodeAddress = common.BytesToAddress(row.ExecutionAddress)
		attribution = TransactionLogAttribution{
			Mode: "exact_trace", TracePath: path, ExecutionAddress: decodeAddress.Hex(),
		}
	}
	decoding, decodeErr := resolveTransactionLogDecodingBudget(
		ctx, tx, chainID, decoded.BlockNumber, decoded.BlockHash[:],
		decodeAddress, decoded.Topics, decoded.Data, row, p.abiBudget,
	)
	if decodeErr != nil {
		return TransactionLog{}, fmt.Errorf("decode transaction log ABI: %w", decodeErr)
	}
	decoding.Attribution = attribution
	return TransactionLog{
		Address: decoded.Address.Hex(), LogIndex: strconv.FormatInt(row.LogIndex, 10),
		Topics: topics, Data: "0x" + hex.EncodeToString(decoded.Data), Decoding: decoding,
	}, nil
}
