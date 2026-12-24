package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

type TokenSupplyReader interface {
	TokenSupplyAt(context.Context, Snapshot, string) (string, error)
}

// TokenInformation keeps the classification's original observation while
// reporting supply only at the selected directory tip.
func (c *Postgres) TokenInformation(ctx context.Context, chainID, address string, state TokenSupplyReader) (TokenContract, Snapshot, error) {
	token, _, err := checksumInputAddress(address)
	if err != nil {
		return TokenContract{}, Snapshot{}, err
	}
	tx, err := beginCatalogRead(ctx, c.options.PositionDB)
	if err != nil {
		return TokenContract{}, Snapshot{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, err := readCanonicalSnapshot(ctx, tx, chainID)
	if err != nil {
		return TokenContract{}, Snapshot{}, err
	}
	if err = readTokenBrowsing(ctx, tx, &snapshot, false); err != nil {
		return TokenContract{}, Snapshot{}, err
	}
	if snapshot.Browsing.State != "complete" || snapshot.Browsing.FromBlock != "0" {
		return TokenContract{}, Snapshot{}, tokenStateUnavailable(snapshot)
	}
	item, err := c.tokenContractAtSnapshot(ctx, tx, snapshot, token)
	if err != nil {
		return TokenContract{}, Snapshot{}, err
	}
	if err = commitRead(ctx, tx); err != nil {
		return TokenContract{}, Snapshot{}, err
	}

	if item.Standard != "erc20" {
		item.TotalSupply = nil
		return item, snapshot, nil
	}
	if item.ObservedBlockHash != snapshot.BlockHash {
		item.TotalSupply = nil
	}
	if item.TotalSupply == nil && state != nil {
		supply, readErr := state.TokenSupplyAt(ctx, snapshot, item.Address)
		if err := c.recheckTokenDirectory(ctx, snapshot, false); err != nil {
			return TokenContract{}, Snapshot{}, err
		}
		if readErr == nil && decimal.ValidUint256(supply) {
			item.TotalSupply = &supply
		}
	}
	return item, snapshot, nil
}

func (catalog *Postgres) TokenContract(ctx context.Context, chainID, addressText string) (TokenContract, error) {
	if err := validateChainID(chainID); err != nil {
		return TokenContract{}, err
	}
	address, _, err := checksumInputAddress(addressText)
	if err != nil {
		return TokenContract{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return TokenContract{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, err := readCanonicalSnapshot(ctx, tx, chainID)
	if err != nil {
		return TokenContract{}, err
	}
	contract, err := catalog.tokenContractAtSnapshot(ctx, tx, snapshot, address)
	if errors.Is(err, ErrNotFound) {
		if statusErr := readTokenBrowsing(ctx, tx, &snapshot, false); statusErr != nil {
			return TokenContract{}, statusErr
		}
		if snapshot.Browsing.State != "complete" {
			return TokenContract{}, StageUnavailableError{Stage: StageToken, State: StageMissing, BlockNumber: snapshot.BlockNumber, BlockHash: snapshot.BlockHash}
		}
	}
	if err != nil {
		return TokenContract{}, err
	}
	if err := commitRead(ctx, tx); err != nil {
		return TokenContract{}, err
	}
	return contract, nil
}

func (catalog *Postgres) tokenContractAtSnapshot(ctx context.Context, tx pgx.Tx, snapshot Snapshot, address []byte) (TokenContract, error) {
	var chain, number pgtype.Numeric
	if err := chain.Scan(snapshot.ChainID); err != nil {
		return TokenContract{}, err
	}
	if err := number.Scan(snapshot.BlockNumber); err != nil {
		return TokenContract{}, err
	}
	row, err := dbgen.New(catalog.options.PositionDB).WithTx(tx).CatalogTokenContract(ctx, chain, address, number)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Standard == "unknown" {
		// A reviewed allocation can precede the first Transfer event.
		release, lookupErr := dbgen.New(tx).CatalogReviewedToken(ctx, chain, address, number)
		if lookupErr == nil {
			return TokenContract{ChainID: snapshot.ChainID, Address: "0x" + hex.EncodeToString(address),
				CodeHash: "0x" + hex.EncodeToString(release.CodeHash), Standard: "erc20", Confidence: "high",
				TotalSupply: &release.Supply, MetadataState: "unavailable", ObservedBlockNumber: release.Number,
				ObservedBlockHash: "0x" + hex.EncodeToString(release.BlockHash), UpdatedAt: release.UpdatedAt.Time}, nil
		}
		if !errors.Is(lookupErr, pgx.ErrNoRows) {
			return TokenContract{}, lookupErr
		}
		if err != nil {
			return TokenContract{}, ErrNotFound
		}
	}
	if err != nil {
		return TokenContract{}, fmt.Errorf("query token contract: %w", err)
	}
	return catalog.scanTokenContract(dbgen.CatalogTokenContractsRow(row))
}

func (catalog *Postgres) TokenContracts(ctx context.Context, request TokenListRequest) (TokenPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return TokenPage{}, err
	}
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return TokenPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return TokenPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	var snapshot Snapshot
	afterAddress := make([]byte, 20)
	beforeNumber := "0"
	hasAfter := false
	if request.Cursor == "" {
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
	} else {
		var cursor tokenListCursor
		if decodeErr := decodeCursor(request.Cursor, &cursor); decodeErr != nil || cursor.Version != tokenListCursorVersion || cursor.ChainID != request.ChainID ||
			!decimal.ValidUint256(cursor.BeforeObservedBlockNumber) || !decimal.ValidUint256(cursor.SnapshotNumber) ||
			compareUnsignedDecimal(cursor.BeforeObservedBlockNumber, cursor.SnapshotNumber) > 0 {
			return TokenPage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber, BlockHash: cursor.SnapshotHash, Revision: cursor.Revision}
		afterAddress, err = decodeFixedHex(cursor.AfterAddress, 20)
		if err != nil || cursor.AfterAddress != "0x"+hex.EncodeToString(afterAddress) {
			return TokenPage{}, ErrInvalidCursor
		}
		beforeNumber = cursor.BeforeObservedBlockNumber
		hasAfter = true
		if err = validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return TokenPage{}, err
		}
	}
	if err != nil {
		return TokenPage{}, err
	}
	if err := readTokenBrowsing(ctx, tx, &snapshot, hasAfter); err != nil {
		return TokenPage{}, err
	}
	rows, err := func() ([]dbgen.CatalogTokenContractsRow, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(request.ChainID); err != nil {
			return nil, err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return nil, err
		}
		var beforeObserved pgtype.Numeric
		if err := beforeObserved.Scan(beforeNumber); err != nil {
			return nil, err
		}
		if limit+1 < -2147483648 || limit+1 > 2147483647 {
			return nil, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).CatalogTokenContracts(ctx, dbgen.CatalogTokenContractsParams{ChainID: queryValue0, MaxObservedBlockNumber: queryValue1, HasCursor: hasAfter, Address: afterAddress, BeforeObservedBlockNumber: beforeObserved, Limit: int32(limit + 1)})
	}()
	if err != nil {
		return TokenPage{}, fmt.Errorf("list token contracts: %w", err)
	}

	items := make([]TokenContract, 0, limit+1)
	for _, storedRow := range rows {
		contract, scanErr := catalog.scanTokenContract(dbgen.CatalogTokenContractsRow(storedRow))
		if scanErr != nil {
			return TokenPage{}, fmt.Errorf("scan token contract: %w", scanErr)
		}
		items = append(items, contract)
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		lastAddress, _, decodeErr := checksumInputAddress(items[len(items)-1].Address)
		if decodeErr != nil {
			return TokenPage{}, ErrCorruptData
		}
		next, err = encodeCursor(tokenListCursor{
			Version: tokenListCursorVersion, ChainID: request.ChainID,
			BeforeObservedBlockNumber: items[len(items)-1].ObservedBlockNumber,
			SnapshotNumber:            snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision,
			AfterAddress: "0x" + hex.EncodeToString(lastAddress),
		})
		if err != nil {
			return TokenPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return TokenPage{}, err
	}
	return TokenPage{Items: items, NextCursor: next, Snapshot: snapshot}, nil
}

func (catalog *Postgres) scanTokenContract(row dbgen.CatalogTokenContractsRow) (TokenContract, error) {
	var (
		contract                     TokenContract
		address, codeHash, blockHash []byte
		name, symbol                 pgtype.Text
		decimals                     pgtype.Int8
		totalSupply                  pgtype.Text
	)
	if err := func() error {
		contract.ChainID = row.ChainID
		address = row.Address
		codeHash = row.CodeHash
		contract.Standard = row.Standard
		contract.Confidence = row.Confidence
		var queryValue5 pgtype.Text
		if row.Name != nil {
			queryValue5 = pgtype.Text{String: *row.Name, Valid: true}
		}
		name = queryValue5
		var queryValue7 pgtype.Text
		if row.Symbol != nil {
			queryValue7 = pgtype.Text{String: *row.Symbol, Valid: true}
		}
		symbol = queryValue7
		var queryValue9 pgtype.Int8
		if row.Decimals != nil {
			queryValue9 = pgtype.Int8{Int64: int64(*row.Decimals), Valid: true}
		}
		decimals = queryValue9
		var err error
		totalSupply, err = dbaccess.NumericText(row.TotalSupply)
		if err != nil {
			return err
		}
		contract.MetadataState = row.MetadataState
		contract.ObservedBlockNumber = row.ObservedBlockNumber
		blockHash = row.ObservedBlockHash
		if !row.UpdatedAt.Valid {
			return errors.New("invalid stored query value")
		}
		if row.UpdatedAt.InfinityModifier != pgtype.Finite {
			return errors.New("invalid stored query value")
		}
		contract.UpdatedAt = row.UpdatedAt.Time
		return nil
	}(); err != nil {
		return TokenContract{}, err
	}
	if err := validateChainID(contract.ChainID); err != nil || !decimal.ValidUint256(contract.ObservedBlockNumber) {
		return TokenContract{}, ErrCorruptData
	}
	checksummed, err := checksumAddressBytes(address)
	if err != nil {
		return TokenContract{}, err
	}
	contract.Address = checksummed
	contract.CodeHash, err = lowerHex(codeHash)
	if err != nil {
		return TokenContract{}, err
	}
	contract.ObservedBlockHash, err = lowerHex(blockHash)
	if err != nil {
		return TokenContract{}, err
	}
	switch contract.Standard {
	case "erc20", "erc721", "erc1155", "unknown":
	default:
		return TokenContract{}, ErrCorruptData
	}
	switch contract.Confidence {
	case "verified", "high", "inferred", "guess":
	default:
		return TokenContract{}, ErrCorruptData
	}
	switch contract.MetadataState {
	case "pending", "complete", "unavailable", "failed":
	default:
		return TokenContract{}, ErrCorruptData
	}
	if name.Valid {
		if len(name.String) > catalog.options.MaxTextBytes {
			return TokenContract{}, ErrLimitExceeded
		}
		contract.Name = &name.String
	}
	if symbol.Valid {
		if len(symbol.String) > catalog.options.MaxTextBytes {
			return TokenContract{}, ErrLimitExceeded
		}
		contract.Symbol = &symbol.String
	}
	if decimals.Valid {
		if decimals.Int64 < 0 || decimals.Int64 > 255 {
			return TokenContract{}, ErrCorruptData
		}
		value := uint8(decimals.Int64)
		contract.Decimals = &value
	}
	if totalSupply.Valid {
		if !decimal.ValidUint256(totalSupply.String) {
			return TokenContract{}, ErrCorruptData
		}
		contract.TotalSupply = &totalSupply.String
	}
	return contract, nil
}

func (catalog *Postgres) TokenEvents(ctx context.Context, request TokenEventRequest) (TokenEventPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return TokenEventPage{}, err
	}
	tokenAddress, _, err := checksumInputAddress(request.TokenAddress)
	if err != nil {
		return TokenEventPage{}, err
	}
	normalizedToken := "0x" + hex.EncodeToString(tokenAddress)
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return TokenEventPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return TokenEventPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	var snapshot Snapshot
	hasBoundary := false
	boundaryNumber, boundaryLog, boundarySub := "0", "0", "0"
	boundaryHash := make([]byte, 32)
	if request.Cursor == "" {
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
	} else {
		var cursor tokenEventCursor
		if decodeErr := decodeCursor(request.Cursor, &cursor); decodeErr != nil || cursor.Version != cursorVersion ||
			cursor.ChainID != request.ChainID || cursor.TokenAddress != normalizedToken ||
			!decimal.ValidUint256(cursor.BlockNumber) || !canonicalInt64(cursor.LogIndex) || !canonicalInt32(cursor.SubIndex) {
			return TokenEventPage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber, BlockHash: cursor.SnapshotHash, Revision: cursor.Revision}
		boundaryHash, err = decodeFixedHex(cursor.BlockHash, 32)
		if err != nil || cursor.BlockHash != "0x"+hex.EncodeToString(boundaryHash) {
			return TokenEventPage{}, ErrInvalidCursor
		}
		boundaryNumber, boundaryLog, boundarySub = cursor.BlockNumber, cursor.LogIndex, cursor.SubIndex
		hasBoundary = true
		if err = validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return TokenEventPage{}, err
		}
		if compareUnsignedDecimal(boundaryNumber, snapshot.BlockNumber) > 0 {
			return TokenEventPage{}, ErrInvalidCursor
		}
	}
	if err != nil {
		return TokenEventPage{}, err
	}
	if err := readPositionBrowsing(ctx, tx, &snapshot, StageToken, boundaryNumber, hasBoundary); err != nil {
		return TokenEventPage{}, err
	}
	rows, err := dbgen.New(tx).CatalogTokenEvents(ctx, dbgen.CatalogTokenEventsParams{
		ChainID: request.ChainID, MinBlockNumber: snapshot.Browsing.FromBlock, SnapshotNumber: snapshot.BlockNumber,
		TokenAddress: tokenAddress, HasCursor: hasBoundary,
		BeforeNumber: boundaryNumber, BeforeLogIndex: boundaryLog, BeforeSubIndex: boundarySub, BeforeBlockHash: boundaryHash, PageLimit: int32(limit + 1),
	})
	if err != nil {
		return TokenEventPage{}, fmt.Errorf("list canonical token events: %w", err)
	}
	items := make([]TokenEvent, 0, len(rows))
	for _, row := range rows {
		event, err := scanTokenEvent(dbgen.CatalogTransactionTokenEventsRow(row))
		if err != nil {
			return TokenEventPage{}, fmt.Errorf("decode token event: %w", err)
		}
		items = append(items, event)
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next, err = encodeCursor(tokenEventCursor{Version: cursorVersion, ChainID: request.ChainID, TokenAddress: normalizedToken, SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision, BlockNumber: last.BlockNumber, BlockHash: last.BlockHash, LogIndex: last.LogIndex, SubIndex: last.SubIndex})
		if err != nil {
			return TokenEventPage{}, err
		}
	}

	if err := commitRead(ctx, tx); err != nil {
		return TokenEventPage{}, err
	}
	return TokenEventPage{Items: items, NextCursor: next, Snapshot: snapshot}, nil
}

func scanTokenEvent(row dbgen.CatalogTransactionTokenEventsRow) (TokenEvent, error) {
	event := TokenEvent{ChainID: row.ChainID, BlockNumber: row.BlockNumber, LogIndex: row.LogIndex, SubIndex: row.SubIndex, Standard: row.Standard, Kind: row.EventKind, Confidence: row.Confidence}
	blockHash, txHash, tokenAddress := row.BlockHash, row.TransactionHash, row.TokenAddress
	operator, from, to := row.Operator, row.FromAddress, row.ToAddress
	tokenID, err := dbaccess.NumericText(row.TokenID)
	if err != nil {
		return TokenEvent{}, err
	}
	amount, err := dbaccess.NumericText(row.Amount)
	if err != nil {
		return TokenEvent{}, err
	}
	decimals, err := row.Decimals.Int64Value()
	if err != nil {
		return TokenEvent{}, err
	}
	if err := validateChainID(event.ChainID); err != nil || !decimal.ValidUint256(event.BlockNumber) ||
		!canonicalInt64(event.LogIndex) || !canonicalInt32(event.SubIndex) {
		return TokenEvent{}, ErrCorruptData
	}
	if event.BlockHash, err = lowerHex(blockHash); err != nil {
		return TokenEvent{}, err
	}
	if event.TransactionHash, err = lowerHex(txHash); err != nil {
		return TokenEvent{}, err
	}
	if event.TokenAddress, err = checksumAddressBytes(tokenAddress); err != nil {
		return TokenEvent{}, err
	}
	if event.Operator, err = optionalChecksumAddress(operator); err != nil {
		return TokenEvent{}, err
	}
	if event.From, err = optionalChecksumAddress(from); err != nil {
		return TokenEvent{}, err
	}
	if event.To, err = optionalChecksumAddress(to); err != nil {
		return TokenEvent{}, err
	}
	switch event.Standard {
	case "erc20", "erc721", "erc1155":
	default:
		return TokenEvent{}, ErrCorruptData
	}
	switch event.Kind {
	case "transfer", "approval", "approval_for_all", "mint", "burn":
	default:
		return TokenEvent{}, ErrCorruptData
	}
	switch event.Confidence {
	case "verified", "high", "inferred", "guess":
	default:
		return TokenEvent{}, ErrCorruptData
	}
	if tokenID.Valid {
		if !decimal.ValidUint256(tokenID.String) {
			return TokenEvent{}, ErrCorruptData
		}
		event.TokenID = &tokenID.String
	}
	if amount.Valid {
		if !decimal.ValidUint256(amount.String) {
			return TokenEvent{}, ErrCorruptData
		}
		event.Amount = &amount.String
	}
	if decimals.Valid {
		if event.Standard != "erc20" || decimals.Int64 < 0 || decimals.Int64 > 255 {
			return TokenEvent{}, ErrCorruptData
		}
		value := uint8(decimals.Int64)
		event.Decimals = &value
	}
	return event, nil
}

func tokenStateUnavailable(snapshot Snapshot) error {
	return StageUnavailableError{
		Stage: StageToken, State: StageUnavailable,
		BlockNumber: snapshot.BlockNumber, BlockHash: snapshot.BlockHash,
	}
}
