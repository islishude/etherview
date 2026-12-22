package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/islishude/etherview/internal/abicontract"
	"github.com/islishude/etherview/internal/browsing"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type AddressLogRequest struct {
	ChainID, Address, Cursor, EventSignature, EventID, Name string
	FromBlock, ToBlock                                      string
	Topics                                                  [4]string
	Limit                                                   int
}
type AddressLog struct {
	Log                                                       TransactionLog
	BlockNumber, BlockHash, TransactionHash, TransactionIndex string
	BlockTimestamp                                            time.Time
}
type AddressLogPage struct {
	Items      []AddressLog
	NextCursor string
	Snapshot   Snapshot
}
type AddressLogEvent struct {
	Name, Signature, EventID string
	abicontract.EventDefinition
}
type AddressLogEventPage struct {
	Items      []AddressLogEvent
	NextCursor string
	Snapshot   Snapshot
}

const addressLogCursorVersion = 4

type addressLogCursor struct {
	Version      int    `json:"v"`
	Kind         string `json:"k"`
	Chain        string `json:"c"`
	Address      string `json:"a"`
	Filter       string `json:"f"`
	Number       string `json:"n"`
	Hash         string `json:"h"`
	Revision     string `json:"r"`
	From         string `json:"from"`
	BeforeNumber string `json:"b"`
	BeforeTx     int64  `json:"t"`
	BeforeLog    int64  `json:"l"`
	AfterID      int64  `json:"i,omitempty"`
}

func (r AddressLogRequest) validate(directory bool) error {
	if validateChainID(r.ChainID) != nil || r.Limit < 0 || r.Limit > 100 || len(r.EventSignature) > 4096 || len(r.Name) > 128 {
		return ErrInvalidInput
	}
	if (r.FromBlock != "" && !decimal.ValidUint256(r.FromBlock)) || (r.ToBlock != "" && !decimal.ValidUint256(r.ToBlock)) || (r.FromBlock != "" && r.ToBlock != "" && compareUnsignedDecimal(r.FromBlock, r.ToBlock) > 0) {
		return ErrInvalidInput
	}
	if r.EventID != "" {
		if _, err := decodeFixedHex(r.EventID, 32); err != nil {
			return ErrInvalidInput
		}
	}
	if r.EventSignature != "" && r.EventID != "" {
		return ErrInvalidInput
	}
	if directory && r.EventSignature != "" {
		return ErrInvalidInput
	}
	if !directory && r.Name != "" {
		return ErrInvalidInput
	}
	for _, topic := range r.Topics {
		if topic == "" {
			continue
		}
		if directory {
			return ErrInvalidInput
		}
		if _, err := decodeFixedHex(topic, 32); err != nil {
			return ErrInvalidInput
		}
	}

	return nil
}

func logNumeric(value string) pgtype.Numeric { var n pgtype.Numeric; _ = n.Scan(value); return n }

func (catalog *Postgres) addressLogSnapshot(ctx context.Context, tx pgx.Tx, request AddressLogRequest, directory bool) (Snapshot, addressLogCursor, error) {
	_, address, err := checksumInputAddress(request.Address)
	if err != nil {
		return Snapshot{}, addressLogCursor{}, err
	}
	kind := "logs"
	if directory {
		kind = "events"
	}
	digest := sha256.Sum256([]byte(request.EventSignature + "\x00" + strings.ToLower(request.EventID) + "\x00" + strings.ToLower(strings.Join(request.Topics[:], "\x00")) + "\x00" + strings.ToLower(request.Name) + "\x00" + request.FromBlock + "\x00" + request.ToBlock))
	filter := hex.EncodeToString(digest[:])
	var cursor addressLogCursor
	var snapshot Snapshot
	if request.Cursor == "" {
		cursor = addressLogCursor{Version: addressLogCursorVersion, Kind: kind, Chain: request.ChainID, Address: address,
			Filter: filter, BeforeTx: math.MaxInt64, BeforeLog: math.MaxInt64}
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
		if err != nil {
			return snapshot, cursor, err
		}
		// A suffix change above a historical filter does not affect its rows.
		if request.ToBlock != "" && compareUnsignedDecimal(request.ToBlock, snapshot.BlockNumber) < 0 {
			anchor, lookupErr := dbgen.New(tx).GetCanonicalBlock(ctx, logNumeric(request.ChainID), logNumeric(request.ToBlock))
			if lookupErr == nil {
				snapshot.BlockNumber = anchor.Number
				snapshot.BlockHash, err = lowerHex(anchor.BlockHash)
				if err != nil {
					return snapshot, cursor, err
				}
			} else if !errors.Is(lookupErr, pgx.ErrNoRows) {
				return snapshot, cursor, lookupErr
			}
		}
		cursor.Number, cursor.Hash, cursor.BeforeNumber = snapshot.BlockNumber, snapshot.BlockHash, snapshot.BlockNumber
	} else {
		if decodeCursor(request.Cursor, &cursor) != nil || cursor.Version != addressLogCursorVersion || !decimal.ValidUint256(cursor.From) || cursor.Kind != kind || cursor.Chain != request.ChainID || cursor.Address != address || cursor.Filter != filter || !decimal.ValidUint256(cursor.BeforeNumber) || cursor.BeforeTx < 0 || cursor.BeforeLog < 0 || cursor.AfterID < 0 {
			return snapshot, cursor, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: request.ChainID, BlockNumber: cursor.Number, BlockHash: cursor.Hash}
		if err = validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return snapshot, cursor, err
		}
		if compareUnsignedDecimal(cursor.BeforeNumber, snapshot.BlockNumber) > 0 {
			return snapshot, cursor, ErrInvalidCursor
		}
	}
	stage := stagecontract.ID{Name: string(StageCore), Version: uint32(StageCore.Version())}
	if directory || request.EventSignature != "" || request.EventID != "" {
		stage = stagecontract.ABI
	}
	from, to := request.bounds(snapshot.BlockNumber)
	status, err := browsing.ReadPositions(ctx, tx, snapshot.ChainID, snapshot.BlockNumber, snapshot.BlockHash, stage,
		browsing.Window{RequestedFrom: from, FrozenFrom: cursor.From, To: to})
	if err != nil {
		return snapshot, cursor, err
	}
	if request.Cursor != "" && (cursor.Number != to || cursor.From != status.FromBlock || cursor.Revision != status.Revision || compareUnsignedDecimal(cursor.BeforeNumber, cursor.From) < 0) {
		return snapshot, cursor, ErrInvalidCursor
	}
	cursor.From, cursor.Revision = status.FromBlock, status.Revision
	snapshot.Revision, snapshot.Browsing = status.Revision, status
	return snapshot, cursor, nil
}

func (r AddressLogRequest) bounds(snapshot string) (string, string) {
	from, to := r.FromBlock, snapshot
	if from == "" {
		from = "0"
	}
	if r.ToBlock != "" && compareUnsignedDecimal(r.ToBlock, to) < 0 {
		to = r.ToBlock
	}
	return from, to
}

func (catalog *Postgres) AddressLogs(ctx context.Context, request AddressLogRequest) (AddressLogPage, error) {
	page := AddressLogPage{Items: []AddressLog{}}
	if err := request.validate(false); err != nil {
		return page, err
	}
	address, _, err := checksumInputAddress(request.Address)
	if err != nil {
		return page, err
	}
	limit := request.Limit
	if limit == 0 {
		limit = 25
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return page, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, cursor, err := catalog.addressLogSnapshot(ctx, tx, request, false)
	if err != nil {
		return page, err
	}
	page.Snapshot = snapshot
	q := dbgen.New(tx)
	if request.EventID != "" {
		definition, err := q.AddressLogEventDefinition(ctx, logHex(request.EventID), logNumeric(request.ChainID), address)
		if errors.Is(err, pgx.ErrNoRows) {
			return page, ErrInvalidInput
		}
		if err != nil {
			return page, err
		}
		var shape abicontract.EventDefinition
		if json.Unmarshal(definition, &shape) != nil {
			return page, ErrCorruptData
		}
		allowed := [4]bool{}
		for _, field := range shape.IndexedFields {
			if field.TopicIndex < 0 || field.TopicIndex > 3 {
				return page, ErrCorruptData
			}
			allowed[field.TopicIndex] = true
		}
		for i, topic := range request.Topics {
			if topic != "" && !allowed[i] {
				return page, ErrInvalidInput
			}
		}
	}
	from, to := snapshot.Browsing.FromBlock, snapshot.Browsing.ToBlock
	selection := dbgen.AddressLogsAllParams{ChainID: logNumeric(request.ChainID), Address: address, SnapshotNumber: logNumeric(to), FromBlock: logNumeric(from), BeforeNumber: logNumeric(cursor.BeforeNumber), BeforeTx: cursor.BeforeTx, BeforeLog: cursor.BeforeLog, PageLimit: int32(limit + 1)}
	rows, err := addressLogRows(ctx, q, selection, request)
	if err != nil {
		return page, fmt.Errorf("read address logs: %w", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	projector := logProjector{
		remaining: int64(catalog.options.MaxTraceDataBytes),
		abiBudget: &logReadBudget{bytes: catalog.options.MaxTraceDataBytes, candidates: 256},
	}
	// The filtered identity page is ordered by block, transaction and log.
	for len(rows) > 0 {
		row := rows[0]
		indices := []int64{row.LogIndex}
		for _, next := range rows[1:] {
			if next.BlockNumber != row.BlockNumber || next.TxIndex != row.TxIndex {
				break
			}
			indices = append(indices, next.LogIndex)
		}
		identity := TransactionResourceIdentity{ChainID: request.ChainID, BlockNumber: row.BlockNumber, BlockHash: "0x" + hex.EncodeToString(row.BlockHash), TransactionHash: "0x" + hex.EncodeToString(row.TxHash), TransactionIndex: strconv.FormatInt(row.TxIndex, 10)}
		items, err := projector.read(ctx, tx, identity, indices)
		if err != nil {
			return page, err
		}
		seconds, err := strconv.ParseInt(row.BlockTimestamp, 10, 64)
		if err != nil || seconds < 0 {
			return page, ErrCorruptData
		}
		for i, item := range items {
			page.Items = append(page.Items, AddressLog{Log: item, BlockNumber: identity.BlockNumber, BlockHash: identity.BlockHash, TransactionHash: identity.TransactionHash, TransactionIndex: identity.TransactionIndex, BlockTimestamp: time.Unix(seconds, 0).UTC()})
			cursor.BeforeNumber, cursor.BeforeTx, cursor.BeforeLog = row.BlockNumber, row.TxIndex, indices[i]
		}
		if len(items) < len(indices) {
			if len(page.Items) == 0 {
				return page, StageUnavailableError{Stage: StageCore, State: StageUnavailable}
			}
			more = true
			break
		}
		rows = rows[len(indices):]
	}
	if more {
		page.NextCursor, err = encodeCursor(cursor)
		if err != nil {
			return page, err
		}
	}
	return page, commitRead(ctx, tx)
}

func (catalog *Postgres) AddressLogEvents(ctx context.Context, request AddressLogRequest) (AddressLogEventPage, error) {
	page := AddressLogEventPage{Items: []AddressLogEvent{}}
	if err := request.validate(true); err != nil {
		return page, err
	}
	address, _, err := checksumInputAddress(request.Address)
	if err != nil {
		return page, err
	}
	limit := request.Limit
	if limit == 0 {
		limit = 25
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return page, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, cursor, err := catalog.addressLogSnapshot(ctx, tx, request, true)
	if err != nil {
		return page, err
	}
	page.Snapshot = snapshot
	from, to := snapshot.Browsing.FromBlock, snapshot.Browsing.ToBlock
	prefix := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(strings.ToLower(request.Name)) + "%"
	rows, err := dbgen.New(tx).AddressLogEvents(ctx, dbgen.AddressLogEventsParams{ChainID: logNumeric(request.ChainID), Address: address, SnapshotNumber: logNumeric(to), FromBlock: logNumeric(from), EventID: logHex(request.EventID), NamePrefix: prefix, AfterID: cursor.AfterID, PageLimit: int32(limit + 1)})
	if err != nil {
		return page, fmt.Errorf("read address event directory: %w", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	totalBytes := 0
	for _, row := range rows {
		totalBytes += len(row.Definition) + len(row.Signature)
		if totalBytes > catalog.options.MaxTraceDataBytes {
			if len(page.Items) == 0 {
				return page, StageUnavailableError{Stage: StageABI, State: StageUnavailable}
			}
			more = true
			break
		}
		var definition abicontract.EventDefinition
		if json.Unmarshal(row.Definition, &definition) != nil {
			return page, ErrCorruptData
		}
		page.Items = append(page.Items, AddressLogEvent{Name: row.Name, Signature: row.Signature, EventID: "0x" + hex.EncodeToString(row.Digest), EventDefinition: definition})
		cursor.AfterID = row.SignatureID
	}
	if more {
		page.NextCursor, err = encodeCursor(cursor)
		if err != nil {
			return page, err
		}
	}
	return page, commitRead(ctx, tx)
}

func addressLogRows(ctx context.Context, q *dbgen.Queries, p dbgen.AddressLogsAllParams, r AddressLogRequest) ([]dbgen.AddressLogsAllRow, error) {
	if r.EventSignature != "" || r.EventID != "" {
		rows, err := q.AddressLogsSignature(ctx, dbgen.AddressLogsSignatureParams{ChainID: p.ChainID, Address: p.Address, SnapshotNumber: p.SnapshotNumber, FromBlock: p.FromBlock, BeforeNumber: p.BeforeNumber, BeforeTx: p.BeforeTx, BeforeLog: p.BeforeLog, PageLimit: p.PageLimit, Signature: r.EventSignature, EventID: logHex(r.EventID), Topic0: logHex(r.Topics[0]), Topic1: logHex(r.Topics[1]), Topic2: logHex(r.Topics[2]), Topic3: logHex(r.Topics[3])})
		result := make([]dbgen.AddressLogsAllRow, len(rows))
		for i, row := range rows {
			result[i] = dbgen.AddressLogsAllRow(row)
		}
		return result, err
	}
	position := -1
	for i, topic := range r.Topics {
		if topic != "" {
			position = i
		}
	}
	if position == -1 {
		return q.AddressLogsAll(ctx, p)
	}
	topic := logHex(r.Topics[position])
	params := dbgen.AddressLogsTopic0Params{ChainID: p.ChainID, Address: p.Address, SnapshotNumber: p.SnapshotNumber, FromBlock: p.FromBlock, BeforeNumber: p.BeforeNumber, BeforeTx: p.BeforeTx, BeforeLog: p.BeforeLog, PageLimit: p.PageLimit, Topic: topic, Topic0: logHex(r.Topics[0]), Topic1: logHex(r.Topics[1]), Topic2: logHex(r.Topics[2]), Topic3: logHex(r.Topics[3])}
	switch position {
	case 0:
		rows, err := q.AddressLogsTopic0(ctx, dbgen.AddressLogsTopic0Params(params))
		result := make([]dbgen.AddressLogsAllRow, len(rows))
		for i, row := range rows {
			result[i] = dbgen.AddressLogsAllRow(row)
		}
		return result, err
	case 1:
		rows, err := q.AddressLogsTopic1(ctx, dbgen.AddressLogsTopic1Params(params))
		result := make([]dbgen.AddressLogsAllRow, len(rows))
		for i, row := range rows {
			result[i] = dbgen.AddressLogsAllRow(row)
		}
		return result, err
	case 2:
		rows, err := q.AddressLogsTopic2(ctx, dbgen.AddressLogsTopic2Params(params))
		result := make([]dbgen.AddressLogsAllRow, len(rows))
		for i, row := range rows {
			result[i] = dbgen.AddressLogsAllRow(row)
		}
		return result, err
	case 3:
		rows, err := q.AddressLogsTopic3(ctx, dbgen.AddressLogsTopic3Params(params))
		result := make([]dbgen.AddressLogsAllRow, len(rows))
		for i, row := range rows {
			result[i] = dbgen.AddressLogsAllRow(row)
		}
		return result, err
	}
	return nil, ErrInvalidInput
}

// Inputs have already passed fixed-width validation before query conversion.
func logHex(value string) []byte {
	if value == "" {
		return nil
	}
	decoded, _ := decodeFixedHex(value, 32)
	return decoded
}
