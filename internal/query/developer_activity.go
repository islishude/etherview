package query

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/browsing"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/stagecontract"
)

// Next is an inclusive seek to a real lookahead position. For sparse logs
// this can be the first candidate not yet tested against the topic predicate.
type activityPosition struct {
	Block string
	Index uint64
	Sub   int32
	Path  string
}

type activityCursor struct {
	Chain, Filter, Hash, Revision string
	End                           uint64
	Next                          activityPosition
}

func (r *PostgresReader) Activity(ctx context.Context, f publicquery.ActivityFilter, encoded string, limit int) (publicquery.ActivityPage, error) {
	var page publicquery.ActivityPage
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return page, err
	}
	defer dbaccess.Rollback(ctx, tx)
	selection, err := r.activitySnapshot(ctx, tx, f, encoded)
	if err != nil {
		return page, err
	}
	page.Browsing = selection.status
	cursor := selection.cursor
	start, end, seek := selection.first, selection.last, selection.seek
	resume := encoded != ""
	q := dbgen.New(tx)
	// Revalidate the seek against the selected resource as well as its range.
	var next activityPosition
	check := func(i int, p activityPosition) error {
		if i == 0 && resume && cursor.Next != p {
			return ErrInvalidCursor
		}
		if i == limit {
			next = p
		}
		return nil
	}
	size := int32(limit + 1)
	sender, recipient := f.From, f.To
	if f.Address != "" {
		sender, recipient = f.Address, f.Address
	}
	either := f.Either || f.Address != ""
	switch f.Kind {
	case publicquery.Transactions:
		params := dbgen.DeveloperTransactionsParams{
			ChainID:    r.chainNumeric,
			FirstBlock: start,
			LastBlock:  end,
			Descending: f.Descending,
			Resume:     resume,
			AtBlock:    seek,
			AtIndex:    int64(cursor.Next.Index),
			Either:     either,
			PageSize:   size,
		}
		if sender != "" {
			params.Sender = &sender
		}
		if recipient != "" {
			params.Recipient = &recipient
		}
		rows, err := q.DeveloperTransactions(ctx, params)
		if err != nil {
			return page, err
		}
		if resume && len(rows) == 0 {
			return page, ErrInvalidCursor
		}
		page.Transactions = make([]gen.Transaction, 0, limit)
		for i, row := range rows {
			if err := check(i, activityPosition{Block: row.BlockNumber, Index: uint64(row.TxIndex)}); err != nil {
				return page, err
			}
			if i == limit {
				break
			}
			record, err := r.decodeTransaction(dbgen.ListBlockTransactionsRow(row), cursor.End)
			if err != nil {
				return page, err
			}
			page.Transactions = append(page.Transactions, record.Model)
		}
	case publicquery.Withdrawals:
		rows, err := q.DeveloperWithdrawals(ctx, dbgen.DeveloperWithdrawalsParams{
			ChainID:    r.chainNumeric,
			FirstBlock: start,
			LastBlock:  end,
			Descending: f.Descending,
			Resume:     resume,
			AtBlock:    seek,
			AtIndex:    dbaccess.NumericFromUint64(cursor.Next.Index),
			Address:    optionalBytes(f.Address),
			PageSize:   size,
		})
		if err != nil {
			return page, err
		}
		if resume && len(rows) == 0 {
			return page, ErrInvalidCursor
		}
		page.Withdrawals = make([]gen.AddressWithdrawal, 0, limit)
		for i, row := range rows {
			index, err := decimal.ParseUint64(row.Position)
			if err != nil {
				return page, err
			}
			if err := check(i, activityPosition{Block: row.Height, Index: index}); err != nil {
				return page, err
			}
			if i == limit {
				break
			}
			timestamp, err := decimal.ParseUint64(row.BlockTime)
			if err != nil {
				return page, err
			}
			stamp, err := quantityTime(timestamp)
			if err != nil {
				return page, err
			}
			page.Withdrawals = append(page.Withdrawals, gen.AddressWithdrawal{
				BlockNumber:    row.Height,
				BlockHash:      common.BytesToHash(row.BlockHash).Hex(),
				BlockTimestamp: stamp,
				Address:        common.BytesToAddress(row.Address).Hex(),
				Amount:         row.Amount,
				Index:          row.Position,
				ValidatorIndex: row.Validator,
			})
		}
	case publicquery.InternalTransactions:
		rows, err := q.DeveloperCalls(ctx, dbgen.DeveloperCallsParams{
			ChainID:      r.chainNumeric,
			FirstBlock:   start,
			LastBlock:    end,
			Descending:   f.Descending,
			Resume:       resume,
			AtBlock:      seek,
			AtIndex:      int64(cursor.Next.Index),
			AtPath:       cursor.Next.Path,
			StageVersion: int32(stagecontract.Trace.Version),
			Sender:       optionalBytes(sender),
			Recipient:    optionalBytes(recipient),
			Either:       either,
			TxHash:       optionalBytes(f.TransactionHash),
			PageSize:     size,
		})
		if err != nil {
			return page, err
		}
		if resume && len(rows) == 0 {
			return page, ErrInvalidCursor
		}
		for i, row := range rows {
			index, err := decimal.ParseUint64(row.TraceTransactionIndex)
			if err != nil {
				return page, err
			}
			if err := check(i, activityPosition{Block: row.TraceBlockNumber, Index: index, Path: row.TracePath}); err != nil {
				return page, err
			}
			if i == limit {
				break
			}
			call, err := catalog.ScanInternalTransaction(dbgen.CatalogAddressInternalTransactionsRow(row), catalog.DefaultMaxTextBytes)
			if err != nil {
				return page, err
			}
			page.Calls = append(page.Calls, call)
		}
	case publicquery.ERC20, publicquery.ERC721, publicquery.ERC1155:
		rows, err := q.DeveloperTransfers(ctx, dbgen.DeveloperTransfersParams{
			ChainID:      r.chainNumeric,
			FirstBlock:   start,
			LastBlock:    end,
			Descending:   f.Descending,
			Resume:       resume,
			AtBlock:      seek,
			AtIndex:      int64(cursor.Next.Index),
			AtSub:        cursor.Next.Sub,
			StageVersion: int32(stagecontract.Token.Version),
			Sender:       optionalBytes(sender),
			Recipient:    optionalBytes(recipient),
			Either:       either,
			Standard:     string(f.Kind),
			Contract:     optionalBytes(f.Contract),
			PageSize:     size,
		})
		if err != nil {
			return page, err
		}
		if resume && len(rows) == 0 {
			return page, ErrInvalidCursor
		}
		page.Transfers = make([]gen.DeveloperTransfer, 0, limit)
		for i, row := range rows {
			index, err := decimal.ParseUint64(row.EventLogIndex)
			if err != nil {
				return page, err
			}
			sub, err := strconv.ParseInt(row.EventSubIndex, 10, 32)
			if err != nil {
				return page, err
			}
			if err := check(i, activityPosition{Block: row.EventBlockNumber, Index: index, Sub: int32(sub)}); err != nil {
				return page, err
			}
			if i == limit {
				break
			}
			item, err := developerTransfer(row)
			if err != nil {
				return page, err
			}
			page.Transfers = append(page.Transfers, item)
		}
	case publicquery.Logs:
		page.Logs, next, err = r.activityLogs(ctx, q, f, dbgen.DeveloperLogPositionsParams{
			ChainID:    r.chainNumeric,
			FirstBlock: start,
			LastBlock:  end,
			Descending: f.Descending,
			Resume:     resume,
			AtBlock:    seek,
			AtIndex:    int64(cursor.Next.Index),
			Address:    optionalBytes(f.Address),
		}, cursor.Next, limit)
		if err != nil {
			return page, err
		}
	default:
		return page, publicquery.ErrInvalidInput
	}
	if next.Block != "" {
		cursor.Next = next
		page.Next, err = publicquery.EncodeCursor(cursor)
		if err != nil {
			return page, err
		}
	}
	return page, tx.Commit(ctx)
}

type activitySelection struct {
	status            *browsing.Status
	cursor            activityCursor
	first, last, seek pgtype.Numeric
}

// Validate the entire interval before narrowing the SQL seek to the
// unconsumed suffix or prefix. Repairs to a previous page also invalidate it.
func (r *PostgresReader) activitySnapshot(ctx context.Context, tx pgx.Tx, f publicquery.ActivityFilter, encoded string) (activitySelection, error) {
	var selection activitySelection
	q := dbgen.New(tx)
	// Keep the cursor small even for four topics and a deep call path.
	raw, err := json.Marshal(f)
	if err != nil {
		return selection, err
	}
	digest := sha256.Sum256(raw)
	filter := hex.EncodeToString(digest[:])
	var cursor activityCursor
	resume := encoded != ""
	if resume {
		if publicquery.DecodeCursor(encoded, &cursor) != nil || cursor.Chain != r.chainID || cursor.Filter != filter || cursor.Next.Sub < 0 ||
			(f.Kind != publicquery.Withdrawals && cursor.Next.Index > math.MaxInt64) {
			return selection, ErrInvalidCursor
		}
		if _, err := catalog.ParseTracePath(cursor.Next.Path); err != nil {
			return selection, ErrInvalidCursor
		}
	}
	tip, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return selection, err
	}
	first, last := f.FromBlock, tip.SnapshotNumber
	if f.ToBlock != nil {
		last = *f.ToBlock
	}
	if f.TransactionHash != "" {
		row, lookupErr := q.CatalogCanonicalTransactionInclusion(ctx, r.chainNumeric, common.HexToHash(f.TransactionHash).Bytes())
		if errors.Is(lookupErr, pgx.ErrNoRows) {
			if resume {
				return selection, ErrInvalidCursor
			}
			status, e := browsing.ReadPositions(ctx, tx, r.chainID, strconv.FormatUint(last, 10), tip.SnapshotHash, stagecontract.ID{Name: "core", Version: 1}, browsing.Window{RequestedFrom: "0", To: strconv.FormatUint(last, 10)})
			if e != nil {
				return selection, e
			}
			if status.State != "complete" {
				return selection, publicquery.ErrUnavailable
			}
			return selection, publicquery.ErrNotFound
		}
		if lookupErr != nil {
			return selection, lookupErr
		}
		first, err = decimal.ParseUint64(row.InclusionBlockNumber)
		if err != nil {
			return selection, err
		}
		last = first
	}
	if resume {
		if (f.ToBlock != nil || f.TransactionHash != "") && last != cursor.End || cursor.End > tip.SnapshotNumber {
			return selection, ErrInvalidCursor
		}
		last = cursor.End
	}
	if last > tip.SnapshotNumber || first > last {
		return selection, publicquery.ErrUnavailable
	}
	if last-first >= f.MaxBlocks() {
		return selection, publicquery.ErrInvalidInput
	}
	anchor, err := q.GetCanonicalBlock(ctx, r.chainNumeric, dbaccess.NumericFromUint64(last))
	if errors.Is(err, pgx.ErrNoRows) {
		if resume {
			return selection, ErrInvalidCursor
		}
		return selection, publicquery.ErrUnavailable
	}
	if err != nil {
		return selection, err
	}
	hash := common.BytesToHash(anchor.BlockHash).Hex()
	stage := stagecontract.ID{Name: "core", Version: 1}
	switch f.Kind {
	case publicquery.InternalTransactions:
		stage = stagecontract.Trace
	case publicquery.ERC20, publicquery.ERC721, publicquery.ERC1155:
		stage = stagecontract.Token
	}
	selection.status, err = browsing.ReadPositions(ctx, tx, r.chainID, anchor.Number, hash, stage, browsing.Window{RequestedFrom: strconv.FormatUint(first, 10), To: anchor.Number})
	if err != nil {
		return selection, err
	}
	var at uint64
	if resume {
		at, err = decimal.ParseUint64(cursor.Next.Block)
		if err != nil || at < first || at > last || cursor.Hash != hash || cursor.Revision != selection.status.Revision || selection.status.State != "complete" {
			return selection, ErrInvalidCursor
		}
	}
	if selection.status.State != "complete" {
		return selection, publicquery.NewCapabilityUnavailableError(stage.Name, "unavailable", "incomplete_range")
	}
	cursor.Chain, cursor.Filter = r.chainID, filter
	cursor.Hash, cursor.End, cursor.Revision = hash, last, selection.status.Revision
	start, end, seek := dbaccess.NumericFromUint64(first), dbaccess.NumericFromUint64(last), dbaccess.NumericFromUint64(at)
	if resume {
		if f.Descending {
			end = seek
		} else {
			start = seek
		}
	}
	selection.cursor = cursor
	selection.first, selection.last, selection.seek = start, end, seek
	return selection, nil
}

func optionalBytes(s string) []byte {
	if s == "" {
		return nil
	}
	return common.FromHex(s)
}

func developerTransfer(row dbgen.DeveloperTransfersRow) (gen.DeveloperTransfer, error) {
	seconds, err := decimal.ParseUint64(row.BlockTimestamp)
	if err != nil {
		return gen.DeveloperTransfer{}, err
	}
	stamp, err := quantityTime(seconds)
	if err != nil {
		return gen.DeveloperTransfer{}, err
	}
	item := gen.AddressTokenTransfer{
		BlockNumber:      row.EventBlockNumber,
		BlockHash:        common.BytesToHash(row.BlockHash).Hex(),
		BlockTimestamp:   stamp,
		TransactionHash:  common.BytesToHash(row.TransactionHash).Hex(),
		TransactionIndex: row.InclusionTxIndex,
		LogIndex:         row.EventLogIndex,
		SubIndex:         row.EventSubIndex,
		Standard:         gen.AddressTokenTransferStandard(row.Standard),
		Kind:             gen.AddressTokenTransferKind(row.EventKind),
		TokenAddress:     common.BytesToAddress(row.TokenAddress).Hex(),
		Confidence:       row.Confidence,
	}
	if row.FromAddress != nil {
		item.From = new(common.BytesToAddress(row.FromAddress).Hex())
	}
	if row.ToAddress != nil {
		item.To = new(common.BytesToAddress(row.ToAddress).Hex())
	}
	for _, field := range []struct {
		out   **string
		value pgtype.Numeric
	}{{&item.Amount, row.EventAmount}, {&item.TokenId, row.EventTokenID}} {
		n, err := dbaccess.NumericText(field.value)
		if err != nil {
			return gen.DeveloperTransfer{}, err
		}
		if n.Valid {
			if !decimal.ValidUint256(n.String) {
				return gen.DeveloperTransfer{}, catalog.ErrCorruptData
			}
			*field.out = &n.String
		}
	}
	return gen.DeveloperTransfer{Transfer: item, ReceiptStatus: gen.DeveloperTransferReceiptStatus(row.ReceiptStatus)}, nil
}

const logScanLimit = 2048

func (r *PostgresReader) activityLogs(ctx context.Context, q *dbgen.Queries, f publicquery.ActivityFilter, params dbgen.DeveloperLogPositionsParams, at activityPosition, limit int) ([]gen.DeveloperLog, activityPosition, error) {
	var next activityPosition
	params.ScanSize = logScanLimit + 1
	if f.Topics[0] != nil && f.Or == [4]bool{} {
		params.RequiredTopic = f.Topics[0].Bytes()
	}
	positions, err := q.DeveloperLogPositions(ctx, params)
	if err != nil {
		return nil, next, err
	}
	if params.Resume && (len(positions) == 0 || at != (activityPosition{Block: positions[0].Height, Index: uint64(positions[0].LogIndex)})) {
		return nil, next, ErrInvalidCursor
	}
	heights := make([]string, 0, limit)
	indices := make([]int64, 0, limit)
	for i, row := range positions {
		if i == logScanLimit {
			next = activityPosition{Block: row.Height, Index: uint64(row.LogIndex)}
			break
		}
		match := true
		for j, value := range [4][]byte{row.Topic0, row.Topic1, row.Topic2, row.Topic3} {
			if f.Topics[j] == nil {
				continue
			}
			equal := bytes.Equal(value, f.Topics[j].Bytes())
			if f.Or[j] {
				match = match || equal
			} else {
				match = match && equal
			}
		}
		if !match {
			continue
		}
		if len(heights) == limit {
			next = activityPosition{Block: row.Height, Index: uint64(row.LogIndex)}
			break
		}
		heights = append(heights, row.Height)
		indices = append(indices, row.LogIndex)
	}
	items := make([]gen.DeveloperLog, 0, len(heights))
	if len(heights) == 0 {
		return items, next, nil
	}
	rows, err := q.DeveloperLogData(ctx, heights, r.chainNumeric, indices)
	if err != nil {
		return nil, next, err
	}
	if len(rows) != len(heights) {
		return nil, next, catalog.ErrCorruptData
	}
	for _, row := range rows {
		n, err := decimal.ParseUint64(row.Height)
		if err != nil {
			return nil, next, err
		}
		log, err := chainbundle.DecodeLog(row.Raw, common.BytesToHash(row.TxHash), common.BytesToHash(row.BlockHash), n, uint64(row.TxIndex), uint64(row.LogIndex))
		if err != nil {
			return nil, next, err
		}
		item := gen.DeveloperLog{
			BlockNumber:      row.Height,
			BlockHash:        log.BlockHash.Hex(),
			Timestamp:        row.BlockTime,
			TransactionHash:  log.TxHash.Hex(),
			TransactionIndex: strconv.FormatInt(row.TxIndex, 10),
			LogIndex:         strconv.FormatInt(row.LogIndex, 10),
			Address:          log.Address.Hex(),
			Topics:           make([]string, len(log.Topics)),
			Data:             hexutil.Encode(log.Data),
		}
		for i, topic := range log.Topics {
			item.Topics[i] = topic.Hex()
		}
		items = append(items, item)
	}
	return items, next, nil
}
