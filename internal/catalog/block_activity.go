package catalog

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/stagecontract"
)

type BlockCounts struct {
	Hash, Transactions               string
	TraceState, TokenState           StageState
	Internal, ERC20, ERC721, ERC1155 *string
}

func (b BlockReader) Counts(ctx context.Context, number string) (BlockCounts, error) {
	row, err := dbgen.New(b.DB).BlockActivityCounts(ctx, dbgen.BlockActivityCountsParams{
		ChainID: dbaccess.NumericFromUint64(b.ChainID), Number: number,
		TraceVersion: int32(stagecontract.Trace.Version), TokenVersion: int32(stagecontract.Token.Version),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BlockCounts{}, ErrUnavailable
	}
	if err != nil {
		return BlockCounts{}, fmt.Errorf("read block activity counts: %w", err)
	}
	if row.BlockHash == nil {
		if compareUnsignedDecimal(number, row.Tip) > 0 {
			return BlockCounts{}, ErrNotFound
		}
		return BlockCounts{}, ErrUnavailable
	}
	hash, err := lowerHex(row.BlockHash)
	if err != nil {
		return BlockCounts{}, err
	}
	counts := BlockCounts{Hash: hash, Transactions: row.Transactions, TraceState: StageState(row.TraceState), TokenState: StageState(row.TokenState)}
	if counts.TraceState == StageComplete {
		counts.Internal = &row.InternalCount
	}
	if counts.TokenState == StageComplete {
		counts.ERC20, counts.ERC721, counts.ERC1155 = &row.Erc20Count, &row.Erc721Count, &row.Erc1155Count
	}
	return counts, nil
}

func readBeneficiaryBlocks(ctx context.Context, tx pgx.Tx, params dbgen.BeneficiaryBlocksAscParams, descending bool) ([]TimedBlock, error) {
	q := dbgen.New(tx)
	var rows []dbgen.BeneficiaryBlocksAscRow
	var err error
	if descending {
		var desc []dbgen.BeneficiaryBlocksDescRow
		desc, err = q.BeneficiaryBlocksDesc(ctx, dbgen.BeneficiaryBlocksDescParams(params))
		rows = make([]dbgen.BeneficiaryBlocksAscRow, len(desc))
		for i, row := range desc {
			rows[i] = dbgen.BeneficiaryBlocksAscRow(row)
		}
	} else {
		rows, err = q.BeneficiaryBlocksAsc(ctx, params)
	}
	if err != nil {
		return nil, fmt.Errorf("query beneficiary blocks: %w", err)
	}
	blocks := make([]TimedBlock, len(rows))
	for i, row := range rows {
		_, timeErr := decimal.ParseUint64(row.BlockTimestamp)
		if timeErr != nil || !decimal.ValidUint256(row.BlockNumber) || len(row.BlockHash) != common.HashLength ||
			row.Miner == nil || strings.ToLower(*row.Miner) != params.Miner {
			return nil, ErrCorruptData
		}
		blocks[i] = TimedBlock{Number: row.BlockNumber, Hash: common.BytesToHash(row.BlockHash).Hex(), Timestamp: row.BlockTimestamp}
	}
	return blocks, nil
}

type beneficiaryCursor struct {
	Version                int
	ChainID, Address, Sort string
	Tip, Hash, Revision    string
	Next                   string
}

type BeneficiaryPage struct {
	Blocks   []TimedBlock
	Snapshot Snapshot
	Next     string
}

func (b BlockReader) BeneficiaryBlocks(ctx context.Context, address, order, encoded string, limit int) (BeneficiaryPage, error) {
	tx, err := beginCatalogRead(ctx, b.DB)
	if err != nil {
		return BeneficiaryPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	chain := strconv.FormatUint(b.ChainID, 10)
	var snapshot Snapshot
	var cursor beneficiaryCursor
	if encoded == "" {
		snapshot, err = readCanonicalSnapshot(ctx, tx, chain)
	} else {
		if decodeCursor(encoded, &cursor) != nil || cursor.Version != cursorVersion || cursor.ChainID != chain ||
			cursor.Address != address || cursor.Sort != order || !decimal.ValidUint256(cursor.Next) {
			return BeneficiaryPage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: chain, BlockNumber: cursor.Tip, BlockHash: cursor.Hash, Revision: cursor.Revision}
		err = validateCanonicalSnapshot(ctx, tx, snapshot)
	}
	if err != nil {
		return BeneficiaryPage{}, err
	}
	if err = readPositionBrowsing(ctx, tx, &snapshot, StageCore, cursor.Next, encoded != ""); err != nil {
		return BeneficiaryPage{}, err
	}
	descending := order == "desc"
	params := dbgen.BeneficiaryBlocksAscParams{ChainID: chain, Miner: address, FromBlock: snapshot.Browsing.FromBlock, ToBlock: snapshot.BlockNumber, Limit: int64(limit + 1)}
	// Seek inclusively to the lookahead row. One canonical hash per
	// height makes the height a unique key inside this frozen interval.
	if encoded != "" {
		if compareUnsignedDecimal(cursor.Next, params.ToBlock) > 0 {
			return BeneficiaryPage{}, ErrInvalidCursor
		}
		if descending {
			params.ToBlock = cursor.Next
		} else {
			params.FromBlock = cursor.Next
		}
	}
	blocks, err := readBeneficiaryBlocks(ctx, tx, params, descending)
	if err != nil {
		return BeneficiaryPage{}, err
	}
	if encoded != "" && (len(blocks) == 0 || blocks[0].Number != cursor.Next) {
		return BeneficiaryPage{}, ErrInvalidCursor
	}
	if len(blocks) == 0 {
		if snapshot.Browsing.FromBlock != "0" || snapshot.Browsing.State != "complete" {
			return BeneficiaryPage{}, ErrUnavailable
		}
		return BeneficiaryPage{}, ErrNotFound
	}
	page := BeneficiaryPage{Snapshot: snapshot, Blocks: blocks}
	if len(blocks) > limit {
		page.Blocks = blocks[:limit]
		page.Next, err = encodeCursor(beneficiaryCursor{Version: cursorVersion, ChainID: chain, Address: address, Sort: order,
			Tip: snapshot.BlockNumber, Hash: snapshot.BlockHash, Revision: snapshot.Revision, Next: blocks[limit].Number})
		if err != nil {
			return BeneficiaryPage{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return BeneficiaryPage{}, err
	}
	return page, nil
}
