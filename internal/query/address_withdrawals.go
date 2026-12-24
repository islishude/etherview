package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	pgx "github.com/jackc/pgx/v5"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
)

type addressWithdrawalCursor struct {
	Range             positionRange `json:"range"`
	Version           int           `json:"v"`
	ChainID           string        `json:"chain_id"`
	Address           string        `json:"address"`
	SnapshotNumber    uint64        `json:"snapshot_number"`
	SnapshotHash      string        `json:"snapshot_hash"`
	BeforeIndex       uint64        `json:"before_index"`
	BeforeBlockNumber uint64        `json:"before_block_number"`
	BeforeBlockHash   string        `json:"before_block_hash"`
}

func (r *PostgresReader) AddressWithdrawals(
	ctx context.Context,
	rawAddress string,
	encodedCursor string,
	limit int,
) ([]gen.AddressWithdrawal, publicquery.PageInfo, error) {
	if limit <= 0 || limit > 100 {
		return nil, publicquery.PageInfo{}, fmt.Errorf("address withdrawal limit %d is outside 1..100", limit)
	}
	address, err := ethrpc.ParseAddress(rawAddress)
	if err != nil {
		return nil, publicquery.PageInfo{}, fmt.Errorf("invalid address: %w", err)
	}
	normalizedAddress := strings.ToLower(address.Hex())
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, publicquery.PageInfo{}, fmt.Errorf("begin stable address withdrawal query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)

	var cursor addressWithdrawalCursor
	if encodedCursor == "" {
		snapshot, snapshotErr := r.currentBlockCursor(ctx, tx)
		if snapshotErr != nil {
			return nil, publicquery.PageInfo{}, snapshotErr
		}
		cursor = addressWithdrawalCursor{
			Version: 1, ChainID: r.chainID, Address: normalizedAddress,
			SnapshotNumber: snapshot.SnapshotNumber, SnapshotHash: snapshot.SnapshotHash,
		}
	} else {
		if err := publicquery.DecodeCursor(encodedCursor, &cursor); err != nil ||
			cursor.Version != 1 || cursor.ChainID != r.chainID || cursor.Address != normalizedAddress ||
			cursor.BeforeBlockNumber > cursor.SnapshotNumber {
			return nil, publicquery.PageInfo{}, ErrInvalidCursor
		}
		if err := r.validateAddressWithdrawalCursor(ctx, tx, cursor, address); err != nil {
			return nil, publicquery.PageInfo{}, err
		}
	}

	status, err := r.pinPositionRange(ctx, tx, &cursor.Range, cursor.SnapshotNumber, cursor.SnapshotHash, cursor.BeforeBlockNumber, encodedCursor != "")
	if err != nil {
		return nil, publicquery.PageInfo{}, err
	}

	chain := r.chainNumeric
	queries := dbgen.New(r.db).WithTx(tx)
	var rows []dbgen.ListAddressWithdrawalsFirstRow
	if encodedCursor == "" {
		rows, err = queries.ListAddressWithdrawalsFirst(ctx, dbgen.ListAddressWithdrawalsFirstParams{ChainID: chain, Address: address.Bytes(), MaxBlockNumber: dbaccess.NumericFromUint64(cursor.SnapshotNumber), Limit: int32(limit + 1)})
	} else {
		var page []dbgen.ListAddressWithdrawalsAfterRow
		page, err = queries.ListAddressWithdrawalsAfter(ctx, dbgen.ListAddressWithdrawalsAfterParams{
			ChainID: chain, Address: address.Bytes(),
			MaxBlockNumber: dbaccess.NumericFromUint64(cursor.SnapshotNumber), MaxWithdrawalIndex: dbaccess.NumericFromUint64(cursor.BeforeIndex),
			MinBlockNumber: dbaccess.NumericFromUint64(cursor.Range.From), Limit: int32(limit + 1),
		})
		rows = make([]dbgen.ListAddressWithdrawalsFirstRow, len(page))
		for index, row := range page {
			rows[index] = dbgen.ListAddressWithdrawalsFirstRow(row)
		}
	}
	if err != nil {
		return nil, publicquery.PageInfo{}, fmt.Errorf("query canonical address withdrawal page: %w", err)
	}

	type record struct {
		model       gen.AddressWithdrawal
		index       uint64
		blockNumber uint64
		blockHash   common.Hash
	}
	records := make([]record, 0, limit+1)
	for _, row := range rows {
		indexText, validatorText, amountText := row.WithdrawalWithdrawalIndex, row.WithdrawalValidatorIndex, row.WithdrawalAmount
		blockNumberText, timestampText := row.WithdrawalBlockNumber, row.BlockTimestamp
		storedAddress, blockHashBytes := row.Address, row.BlockHash

		index, err := canonicalUint64(indexText, "withdrawal index")
		if err != nil {
			return nil, publicquery.PageInfo{}, err
		}
		if _, err := canonicalUint64(validatorText, "validator index"); err != nil {
			return nil, publicquery.PageInfo{}, err
		}
		if _, err := canonicalUint64(amountText, "withdrawal amount"); err != nil {
			return nil, publicquery.PageInfo{}, err
		}
		blockNumber, err := canonicalUint64(blockNumberText, "withdrawal block number")
		if err != nil {
			return nil, publicquery.PageInfo{}, err
		}
		timestampSeconds, err := canonicalUint64(timestampText, "withdrawal block timestamp")
		if err != nil {
			return nil, publicquery.PageInfo{}, err
		}
		timestamp, err := quantityTime(timestampSeconds)
		if err != nil {
			return nil, publicquery.PageInfo{}, fmt.Errorf("decode withdrawal block timestamp: %w", err)
		}
		if len(storedAddress) != common.AddressLength || common.BytesToAddress(storedAddress) != address {
			return nil, publicquery.PageInfo{}, errors.New("canonical address withdrawal query returned an invalid address")
		}
		blockHash, err := decodeHashBytes(blockHashBytes)
		if err != nil {
			return nil, publicquery.PageInfo{}, fmt.Errorf("decode withdrawal block hash: %w", err)
		}
		records = append(records, record{
			model: gen.AddressWithdrawal{
				Index: indexText, ValidatorIndex: validatorText, Address: address.Hex(),
				Amount: amountText, BlockNumber: blockNumberText, BlockHash: blockHash.String(),
				BlockTimestamp: timestamp,
			},
			index: index, blockNumber: blockNumber, blockHash: blockHash,
		})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, publicquery.PageInfo{}, fmt.Errorf("commit stable address withdrawal query: %w", err)
	}

	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	items := make([]gen.AddressWithdrawal, len(records))
	for index := range records {
		items[index] = records[index].model
	}
	if !hasMore || len(records) == 0 {
		return items, publicquery.PageInfo{Browsing: status}, nil
	}
	last := records[len(records)-1]
	cursor.BeforeIndex, cursor.BeforeBlockNumber, cursor.BeforeBlockHash = last.index, last.blockNumber, last.blockHash.String()
	next, err := publicquery.EncodeCursor(cursor)
	if err != nil {
		return nil, publicquery.PageInfo{}, fmt.Errorf("encode address withdrawal cursor: %w", err)
	}
	return items, publicquery.PageInfo{Browsing: status, NextCursor: next}, nil
}

func canonicalUint64(value, field string) (uint64, error) {
	parsed, err := decimal.ParseUint64(value)
	if err != nil {
		return 0, fmt.Errorf("stored %s is malformed", field)
	}
	return parsed, nil
}

func (r *PostgresReader) validateAddressWithdrawalCursor(
	ctx context.Context,
	tx pgx.Tx,
	cursor addressWithdrawalCursor,
	address common.Address,
) error {
	snapshotHash, err := ethrpc.ParseHash(cursor.SnapshotHash)
	if err != nil {
		return ErrInvalidCursor
	}
	beforeHash, err := ethrpc.ParseHash(cursor.BeforeBlockHash)
	if err != nil {
		return ErrInvalidCursor
	}
	var valid bool
	if err := func() error {
		queryValue1 := dbaccess.NumericFromUint64(cursor.SnapshotNumber)
		queryValue2 := dbaccess.NumericFromUint64(cursor.BeforeIndex)
		queryValue3 := dbaccess.NumericFromUint64(cursor.BeforeBlockNumber)
		queryRow, err := dbgen.New(tx).ValidateAddressWithdrawalCursor(ctx, dbgen.ValidateAddressWithdrawalCursorParams{ChainID: r.chainNumeric, SnapshotNumber: queryValue1, SnapshotHash: snapshotHash.Bytes(), Address: address.Bytes(), BeforeIndex: queryValue2, BeforeNumber: queryValue3, BeforeHash: beforeHash.Bytes()})
		if err != nil {
			return err
		}
		if queryRow == nil {
			return errors.New("invalid stored query value")
		}
		valid = *queryRow
		return nil
	}(); err != nil {
		return fmt.Errorf("validate address withdrawal cursor: %w", err)
	}
	if !valid {
		return ErrInvalidCursor
	}
	return nil
}
