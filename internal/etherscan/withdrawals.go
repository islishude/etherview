package etherscan

import (
	"context"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"

	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func (b *PostgresBackend) beaconWithdrawals(ctx context.Context, values url.Values) ([]beaconWithdrawal, error) {
	address, err := optionalAddressBytes(values.Get("address"), "address")
	if err != nil {
		return nil, err
	}
	page, err := parsePagination(values)
	if err != nil {
		return nil, err
	}
	start, end, err := decimalRangePolicy(values, false)
	if err != nil {
		return nil, err
	}
	tx, err := b.beginCanonicalSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer dbaccess.Rollback(ctx, tx)
	if _, err := b.requireCanonicalCoreRange(ctx, tx, start, end); err != nil {
		return nil, err
	}
	var minBlock, maxBlock pgtype.Numeric
	if err := minBlock.Scan(start); err != nil {
		return nil, fmt.Errorf("query beacon withdrawals: %w", err)
	}
	if end != nil {
		if err := maxBlock.Scan(*end); err != nil {
			return nil, fmt.Errorf("query beacon withdrawals: %w", err)
		}
	}
	rows, err := dbgen.New(tx).EtherscanBeaconWithdrawals(ctx, dbgen.EtherscanBeaconWithdrawalsParams{
		ChainID: dbaccess.NumericFromUint64(b.chainID), Address: address,
		MinBlockNumber: minBlock, MaxBlockNumber: maxBlock,
		Limit: int32(page.limit), Offset: int32(page.offset), SortOrder: page.direction,
	})
	if err != nil {
		return nil, fmt.Errorf("query beacon withdrawals: %w", err)
	}

	result := make([]beaconWithdrawal, 0, page.limit)
	for _, row := range rows {
		item := beaconWithdrawal{
			WithdrawalIndex: row.WithdrawalWithdrawalIndex, ValidatorIndex: row.WithdrawalValidatorIndex,
			Amount: row.WithdrawalAmount, BlockNumber: row.WithdrawalBlockNumber, Timestamp: row.BlockTimestamp,
		}
		for name, value := range map[string]string{
			"withdrawal index":  item.WithdrawalIndex,
			"validator index":   item.ValidatorIndex,
			"withdrawal amount": item.Amount,
			"block number":      item.BlockNumber,
			"block timestamp":   item.Timestamp,
		} {
			if _, err := storedUint256(value, name); err != nil {
				return nil, err
			}
		}
		parsed, err := addressFromBytes(row.Address)
		if err != nil {
			return nil, err
		}
		item.Address = parsed.Hex()
		result = append(result, item)
	}

	if len(result) == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit beacon withdrawal snapshot: %w", err)
	}
	return result, nil
}
