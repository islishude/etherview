package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

type addressInternalCursor struct {
	Revision         string `json:"r"`
	Version          int    `json:"v"`
	Kind             string `json:"k"`
	ChainID          string `json:"c"`
	Address          string `json:"a"`
	SnapshotNumber   string `json:"n"`
	SnapshotHash     string `json:"s"`
	BlockNumber      string `json:"b"`
	BlockHash        string `json:"h"`
	TransactionHash  string `json:"t"`
	TransactionIndex string `json:"i"`
	TracePath        string `json:"p"`
}

type addressTokenCursor struct {
	Revision         string `json:"revision"`
	Version          int    `json:"v"`
	Kind             string `json:"kind"`
	ChainID          string `json:"chain_id"`
	Address          string `json:"address"`
	SnapshotNumber   string `json:"snapshot_number"`
	SnapshotHash     string `json:"snapshot_hash"`
	BlockNumber      string `json:"block_number"`
	BlockHash        string `json:"block_hash"`
	TransactionHash  string `json:"transaction_hash"`
	TransactionIndex string `json:"transaction_index"`
	LogIndex         string `json:"log_index"`
	SubIndex         string `json:"sub_index"`
}

func (catalog *Postgres) AddressInternalTransactions(
	ctx context.Context,
	request AddressActivityRequest,
) (AddressInternalTransactionPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return AddressInternalTransactionPage{}, err
	}
	address, normalizedAddress, err := checksumInputAddress(request.Address)
	if err != nil {
		return AddressInternalTransactionPage{}, err
	}
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return AddressInternalTransactionPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return AddressInternalTransactionPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	snapshot, boundary, hasBoundary, err := catalog.resolveAddressInternalCursor(
		ctx, tx, request, normalizedAddress,
	)
	if err != nil {
		return AddressInternalTransactionPage{}, err
	}
	if err := readPositionBrowsing(ctx, tx, &snapshot, StageTrace, boundary.BlockNumber, hasBoundary); err != nil {
		return AddressInternalTransactionPage{}, err
	}
	blockHash, txHash, err := addressActivityBoundaryHashes(boundary.BlockHash, boundary.TransactionHash, hasBoundary)
	if err != nil {
		return AddressInternalTransactionPage{}, err
	}
	rows, err := func() ([]dbgen.CatalogAddressInternalTransactionsRow, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(request.ChainID); err != nil {
			return nil, err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return nil, err
		}
		var queryValue2 pgtype.Numeric
		if err := queryValue2.Scan(boundary.BlockNumber); err != nil {
			return nil, err
		}
		queryValue3, err := strconv.ParseInt(boundary.TransactionIndex, 10, 64)
		if err != nil {
			return nil, err
		}
		if limit+1 < -2147483648 || limit+1 > 2147483647 {
			return nil, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).CatalogAddressInternalTransactions(ctx, dbgen.CatalogAddressInternalTransactionsParams{
			ChainID: queryValue0, MinBlockNumber: snapshot.Browsing.FromBlock, MaxBlockNumber: queryValue1,
			FromAddress: address, HasCursor: hasBoundary,
			CursorBlockNumber: queryValue2, CursorTransactionIndex: queryValue3, StringToArray: boundary.TracePath,
			CursorBlockHash: blockHash, CursorTransactionHash: txHash, Limit: int32(limit + 1),
		})
	}()
	if err != nil {
		return AddressInternalTransactionPage{}, fmt.Errorf("list address internal transactions: %w", err)
	}

	items := make([]AddressInternalTransaction, 0, limit+1)
	for _, storedRow := range rows {
		item, scanErr := ScanInternalTransaction(dbgen.CatalogAddressInternalTransactionsRow(storedRow), catalog.options.MaxTextBytes)
		if scanErr != nil {
			return AddressInternalTransactionPage{}, fmt.Errorf("scan address internal transaction: %w", scanErr)
		}
		items = append(items, item)
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next, err = encodeCursor(addressInternalCursor{
			Version: cursorVersion, Kind: "internal", ChainID: request.ChainID,
			Address: normalizedAddress, SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision,
			BlockNumber: last.BlockNumber, BlockHash: last.BlockHash,
			TransactionHash: last.TransactionHash, TransactionIndex: last.TransactionIndex,
			TracePath: tracePathText(last.Path),
		})
		if err != nil {
			return AddressInternalTransactionPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return AddressInternalTransactionPage{}, err
	}
	return AddressInternalTransactionPage{Items: items, NextCursor: next, Snapshot: snapshot}, nil
}

func (catalog *Postgres) resolveAddressInternalCursor(
	ctx context.Context,
	tx pgx.Tx,
	request AddressActivityRequest,
	normalizedAddress string,
) (Snapshot, addressInternalCursor, bool, error) {
	if request.Cursor == "" {
		snapshot, err := readCanonicalSnapshot(ctx, tx, request.ChainID)
		return snapshot, addressInternalCursor{
			BlockNumber: "0", TransactionIndex: "0", TracePath: "0",
		}, false, err
	}
	var cursor addressInternalCursor
	if decodeCursor(request.Cursor, &cursor) != nil || cursor.Version != cursorVersion ||
		cursor.Kind != "internal" || cursor.ChainID != request.ChainID ||
		cursor.Address != normalizedAddress || !decimal.ValidUint256(cursor.BlockNumber) ||
		!decimal.ValidUint256(cursor.TransactionIndex) || len(cursor.TracePath) > catalog.options.MaxTextBytes {
		return Snapshot{}, addressInternalCursor{}, false, ErrInvalidCursor
	}
	if _, err := ParseTracePath(cursor.TracePath); err != nil {
		return Snapshot{}, addressInternalCursor{}, false, ErrInvalidCursor
	}
	snapshot := Snapshot{
		ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber, BlockHash: cursor.SnapshotHash, Revision: cursor.Revision,
	}
	if err := validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
		return Snapshot{}, addressInternalCursor{}, false, err
	}
	if compareUnsignedDecimal(cursor.BlockNumber, snapshot.BlockNumber) > 0 {
		return Snapshot{}, addressInternalCursor{}, false, ErrInvalidCursor
	}
	return snapshot, cursor, true, nil
}

func addressActivityBoundaryHashes(blockHashText, txHashText string, hasBoundary bool) ([]byte, []byte, error) {
	if !hasBoundary {
		return make([]byte, 32), make([]byte, 32), nil
	}
	blockHash, err := decodeFixedHex(blockHashText, 32)
	if err != nil || blockHashText != "0x"+hex.EncodeToString(blockHash) {
		return nil, nil, ErrInvalidCursor
	}
	txHash, err := decodeFixedHex(txHashText, 32)
	if err != nil || txHashText != "0x"+hex.EncodeToString(txHash) {
		return nil, nil, ErrInvalidCursor
	}
	return blockHash, txHash, nil
}

func ScanInternalTransaction(row dbgen.CatalogAddressInternalTransactionsRow, maxTextBytes int) (AddressInternalTransaction, error) {
	item := AddressInternalTransaction{
		BlockNumber: row.TraceBlockNumber, TransactionIndex: row.TraceTransactionIndex,
		CallType: row.CallType, Reverted: row.Reverted,
	}
	value, err := dbaccess.NumericText(row.TraceValue)
	if err != nil {
		return AddressInternalTransaction{}, err
	}
	gas, err := dbaccess.NumericText(row.TraceGas)
	if err != nil {
		return AddressInternalTransaction{}, err
	}
	gasUsed, err := dbaccess.NumericText(row.TraceGasUsed)
	if err != nil {
		return AddressInternalTransaction{}, err
	}
	if !decimal.ValidUint256(item.BlockNumber) || !decimal.ValidUint256(item.TransactionIndex) ||
		row.Depth <= 0 || row.Depth > 128 || item.CallType == "" || len(item.CallType) > 128 {
		return AddressInternalTransaction{}, ErrCorruptData
	}
	seconds, err := strconv.ParseUint(row.BlockTimestamp, 10, 64)
	if err != nil || seconds > math.MaxInt64 {
		return AddressInternalTransaction{}, ErrCorruptData
	}
	item.BlockTimestamp = time.Unix(int64(seconds), 0).UTC()
	if item.BlockHash, err = lowerHex(row.BlockHash); err != nil {
		return AddressInternalTransaction{}, err
	}
	if item.TransactionHash, err = lowerHex(row.TransactionHash); err != nil {
		return AddressInternalTransaction{}, err
	}
	item.Path, err = ParseTracePath(row.TracePath)
	if err != nil || len(item.Path) != int(row.Depth) {
		return AddressInternalTransaction{}, ErrCorruptData
	}
	item.Depth = uint32(row.Depth)
	if item.From, err = optionalChecksumAddress(row.FromAddress); err != nil {
		return AddressInternalTransaction{}, err
	}
	if item.To, err = optionalChecksumAddress(row.ToAddress); err != nil {
		return AddressInternalTransaction{}, err
	}
	if item.CreatedAddress, err = optionalChecksumAddress(row.CreatedAddress); err != nil {
		return AddressInternalTransaction{}, err
	}
	for _, optional := range []struct {
		source      pgtype.Text
		destination **string
	}{
		{value, &item.Value}, {gas, &item.Gas}, {gasUsed, &item.GasUsed},
	} {
		if optional.source.Valid {
			if !decimal.ValidUint256(optional.source.String) {
				return AddressInternalTransaction{}, ErrCorruptData
			}
			copy := optional.source.String
			*optional.destination = &copy
		}
	}
	if row.Input != nil {
		encoded := "0x" + hex.EncodeToString(row.Input)
		item.Input = &encoded
	}
	if row.Error != nil {
		if len(*row.Error) > maxTextBytes {
			return AddressInternalTransaction{}, ErrLimitExceeded
		}
		message := *row.Error
		item.Error = &message
	}
	return item, nil
}

func (catalog *Postgres) AddressERC20Transfers(
	ctx context.Context,
	request AddressActivityRequest,
) (AddressTokenTransferPage, error) {
	return catalog.addressTokenTransfers(ctx, request, "erc20")
}

func (catalog *Postgres) AddressNFTTransfers(
	ctx context.Context,
	request AddressActivityRequest,
) (AddressTokenTransferPage, error) {
	return catalog.addressTokenTransfers(ctx, request, "nft")
}

func (catalog *Postgres) addressTokenTransfers(
	ctx context.Context,
	request AddressActivityRequest,
	kind string,
) (AddressTokenTransferPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return AddressTokenTransferPage{}, err
	}
	address, normalizedAddress, err := checksumInputAddress(request.Address)
	if err != nil {
		return AddressTokenTransferPage{}, err
	}
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return AddressTokenTransferPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return AddressTokenTransferPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, boundary, hasBoundary, err := catalog.resolveAddressTokenCursor(
		ctx, tx, request, normalizedAddress, kind,
	)
	if err != nil {
		return AddressTokenTransferPage{}, err
	}
	if err := readPositionBrowsing(ctx, tx, &snapshot, StageToken, boundary.BlockNumber, hasBoundary); err != nil {
		return AddressTokenTransferPage{}, err
	}
	blockHash, txHash, err := addressActivityBoundaryHashes(boundary.BlockHash, boundary.TransactionHash, hasBoundary)
	if err != nil {
		return AddressTokenTransferPage{}, err
	}
	rows, err := func() ([]dbgen.CatalogAddressTokenTransfersRow, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(request.ChainID); err != nil {
			return nil, err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return nil, err
		}
		var queryValue2 pgtype.Numeric
		if err := queryValue2.Scan(boundary.BlockNumber); err != nil {
			return nil, err
		}
		queryValue3, err := strconv.ParseInt(boundary.TransactionIndex, 10, 64)
		if err != nil {
			return nil, err
		}
		queryValue4, err := strconv.ParseInt(boundary.LogIndex, 10, 64)
		if err != nil {
			return nil, err
		}
		queryValue5, err := strconv.ParseInt(boundary.SubIndex, 10, 32)
		if err != nil {
			return nil, err
		}
		if limit+1 < -2147483648 || limit+1 > 2147483647 {
			return nil, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).CatalogAddressTokenTransfers(ctx, dbgen.CatalogAddressTokenTransfersParams{
			ChainID: queryValue0, MinBlockNumber: snapshot.Browsing.FromBlock, MaxBlockNumber: queryValue1,
			FromAddress: address, TokenFamily: kind, HasCursor: hasBoundary,
			CursorBlockNumber: queryValue2, CursorTransactionIndex: queryValue3, CursorLogIndex: int64(queryValue4), CursorBatchIndex: int32(queryValue5),
			CursorBlockHash: blockHash, CursorTransactionHash: txHash, Limit: int32(limit + 1),
		})
	}()
	if err != nil {
		return AddressTokenTransferPage{}, fmt.Errorf("list address %s transfers: %w", kind, err)
	}

	items := make([]AddressTokenTransfer, 0, limit+1)
	for _, storedRow := range rows {
		item, scanErr := catalog.scanAddressTokenTransfer(dbgen.CatalogAddressTokenTransfersRow(storedRow))
		if scanErr != nil {
			return AddressTokenTransferPage{}, fmt.Errorf("scan address %s transfer: %w", kind, scanErr)
		}
		items = append(items, item)
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next, err = encodeCursor(addressTokenCursor{
			Version: cursorVersion, Kind: kind, ChainID: request.ChainID, Address: normalizedAddress,
			SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision,
			BlockNumber: last.BlockNumber, BlockHash: last.BlockHash,
			TransactionHash: last.TransactionHash, TransactionIndex: last.TransactionIndex,
			LogIndex: last.LogIndex, SubIndex: last.SubIndex,
		})
		if err != nil {
			return AddressTokenTransferPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return AddressTokenTransferPage{}, err
	}
	return AddressTokenTransferPage{Items: items, NextCursor: next, Snapshot: snapshot}, nil
}

func (catalog *Postgres) resolveAddressTokenCursor(
	ctx context.Context,
	tx pgx.Tx,
	request AddressActivityRequest,
	normalizedAddress string,
	kind string,
) (Snapshot, addressTokenCursor, bool, error) {
	if request.Cursor == "" {
		snapshot, err := readCanonicalSnapshot(ctx, tx, request.ChainID)
		return snapshot, addressTokenCursor{
			BlockNumber: "0", TransactionIndex: "0", LogIndex: "0", SubIndex: "0",
		}, false, err
	}
	var cursor addressTokenCursor
	if decodeCursor(request.Cursor, &cursor) != nil || cursor.Version != cursorVersion ||
		cursor.Kind != kind || cursor.ChainID != request.ChainID ||
		cursor.Address != normalizedAddress || !decimal.ValidUint256(cursor.BlockNumber) ||
		!decimal.ValidUint256(cursor.TransactionIndex) || !decimal.ValidUint256(cursor.LogIndex) ||
		!decimal.ValidUint256(cursor.SubIndex) {
		return Snapshot{}, addressTokenCursor{}, false, ErrInvalidCursor
	}
	snapshot := Snapshot{
		ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber, BlockHash: cursor.SnapshotHash, Revision: cursor.Revision,
	}
	if err := validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
		return Snapshot{}, addressTokenCursor{}, false, err
	}
	if compareUnsignedDecimal(cursor.BlockNumber, snapshot.BlockNumber) > 0 {
		return Snapshot{}, addressTokenCursor{}, false, ErrInvalidCursor
	}
	return snapshot, cursor, true, nil
}

func (catalog *Postgres) scanAddressTokenTransfer(row dbgen.CatalogAddressTokenTransfersRow) (AddressTokenTransfer, error) {
	item := AddressTokenTransfer{
		BlockNumber: row.EventBlockNumber, TransactionIndex: row.InclusionTxIndex,
		LogIndex: row.EventLogIndex, SubIndex: row.EventSubIndex,
		Standard: row.Standard, Kind: row.EventKind, Confidence: row.Confidence,
	}
	tokenID, err := dbaccess.NumericText(row.EventTokenID)
	if err != nil {
		return AddressTokenTransfer{}, err
	}
	amount, err := dbaccess.NumericText(row.EventAmount)
	if err != nil {
		return AddressTokenTransfer{}, err
	}
	decimals, err := row.Decimals.Int64Value()
	if err != nil {
		return AddressTokenTransfer{}, err
	}
	for _, value := range []string{
		item.BlockNumber, item.TransactionIndex, item.LogIndex, item.SubIndex,
	} {
		if !decimal.ValidUint256(value) {
			return AddressTokenTransfer{}, ErrCorruptData
		}
	}
	seconds, err := strconv.ParseUint(row.BlockTimestamp, 10, 64)
	if err != nil || seconds > math.MaxInt64 {
		return AddressTokenTransfer{}, ErrCorruptData
	}
	item.BlockTimestamp = time.Unix(int64(seconds), 0).UTC()
	if item.BlockHash, err = lowerHex(row.BlockHash); err != nil {
		return AddressTokenTransfer{}, err
	}
	if item.TransactionHash, err = lowerHex(row.TransactionHash); err != nil {
		return AddressTokenTransfer{}, err
	}
	if item.TokenAddress, err = checksumAddressBytes(row.TokenAddress); err != nil {
		return AddressTokenTransfer{}, err
	}
	if item.From, err = optionalChecksumAddress(row.FromAddress); err != nil {
		return AddressTokenTransfer{}, err
	}
	if item.To, err = optionalChecksumAddress(row.ToAddress); err != nil {
		return AddressTokenTransfer{}, err
	}
	switch item.Standard {
	case "erc20", "erc721", "erc1155":
	default:
		return AddressTokenTransfer{}, ErrCorruptData
	}
	switch item.Kind {
	case "transfer", "mint", "burn":
	default:
		return AddressTokenTransfer{}, ErrCorruptData
	}
	switch item.Confidence {
	case "verified", "high", "inferred", "guess":
	default:
		return AddressTokenTransfer{}, ErrCorruptData
	}
	if tokenID.Valid {
		if !decimal.ValidUint256(tokenID.String) {
			return AddressTokenTransfer{}, ErrCorruptData
		}
		item.TokenID = &tokenID.String
	}
	if amount.Valid {
		if !decimal.ValidUint256(amount.String) {
			return AddressTokenTransfer{}, ErrCorruptData
		}
		item.Amount = &amount.String
	}
	if decimals.Valid {
		if item.Standard != "erc20" || decimals.Int64 < 0 || decimals.Int64 > 255 {
			return AddressTokenTransfer{}, ErrCorruptData
		}
		value := uint8(decimals.Int64)
		item.Decimals = &value
	}
	if item.Standard == "erc20" && (item.Amount == nil || item.TokenID != nil) {
		return AddressTokenTransfer{}, ErrCorruptData
	}
	if item.Standard == "erc721" && item.TokenID == nil {
		return AddressTokenTransfer{}, ErrCorruptData
	}
	if item.Standard == "erc1155" && (item.TokenID == nil || item.Amount == nil) {
		return AddressTokenTransfer{}, ErrCorruptData
	}
	return item, nil
}
