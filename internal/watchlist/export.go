package watchlist

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/api/gen"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"

	"github.com/jackc/pgx/v5/pgtype"
)

const MaximumExportBytes = 16 << 20

type Export struct {
	Bytes       []byte
	FinalizedAt time.Time
	BlockNumber string
	BlockHash   string
}

// ExportRangeError describes an unavailable interval without exposing the
// account, filter or database failure.
type ExportRangeError struct {
	From, To                     time.Time
	FinalizedBlock, MissingBlock string
	MissingTime                  time.Time
}

func (*ExportRangeError) Error() string { return "requested activity range is unavailable" }
func (*ExportRangeError) Unwrap() error { return ErrUnavailable }

func (s *Service) Export(ctx context.Context, user, session string, input gen.AddressExportRequest) (Export, error) {
	owner, err := uid(user)
	if err != nil {
		return Export{}, err
	}
	sid, err := uid(session)
	if err != nil {
		return Export{}, err
	}
	address, err := ethrpc.ParseAddress(input.Address)
	if err != nil || !validDirection(string(input.Direction)) || (input.Kind != "all" && input.Kind != "transaction" && input.Kind != "erc20" && input.Kind != "nft") || input.From.Unix() < 0 || !input.To.After(input.From) || input.To.Sub(input.From) > 31*24*time.Hour {
		return Export{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	token := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	err = dbaccess.WithTransaction(ctx, s.db, func(q *dbgen.Queries) error {
		if e := q.ExportLock(ctx); e != nil {
			return e
		}
		if _, e := q.WatchLockOwner(ctx, owner, s.numeric); e != nil {
			return e
		}
		n, e := q.ExportAdmit(ctx, token, owner)
		if e != nil {
			return e
		}
		if n != 1 {
			return ErrRateLimit
		}
		return nil
	})
	if err != nil {
		return Export{}, err
	}
	defer func() {
		cleanup, c := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer c()
		_ = dbgen.New(s.db).ExportRelease(cleanup, token)
	}()
	// Only the admission needs to survive a crashed HTTP request. Keep
	// filters, pins, progress and the file private to this synchronous download.
	q := dbgen.New(s.db)
	bounds := dbgen.ExportCoverageParams{ChainID: s.numeric, UserID: owner, SessionID: sid, Admission: token,
		FromTimestamp: epochNumeric(input.From), ToTimestamp: epochNumeric(input.To), Tokens: input.Kind != "transaction"}
	pin, err := q.ExportCoverage(ctx, bounds)
	if err != nil {
		return Export{}, ErrUnavailable
	}
	first, until := time.Unix(pin.AvailableFrom, 0).UTC(), time.Unix(pin.FinalizedAt+1, 0).UTC()
	if input.From.Before(first) || input.To.After(until) || pin.MissingNumber != "" {
		return Export{}, &ExportRangeError{From: first, To: until, FinalizedBlock: pin.FinalizedNumber, MissingBlock: pin.MissingNumber, MissingTime: time.Unix(pin.MissingTime, 0).UTC()}
	}
	out := Export{BlockNumber: pin.FinalizedNumber, BlockHash: "0x" + hex.EncodeToString(pin.BlockHash), FinalizedAt: until.Add(-time.Second)}
	const maxRows = 10000
	page := dbgen.ExportActivityParams{ChainID: s.numeric, FirstNumber: pin.FirstNumber, LastNumber: pin.LastNumber,
		AfterNumber: pin.FirstNumber, AfterIndex: -1, Kind: string(input.Kind), Direction: string(input.Direction), Address: strings.ToLower(address.Hex())}
	var rows [][]byte
	for pin.FirstNumber.Valid {
		page.PageSize = int32(min(512, maxRows+1-len(rows)))
		batch, err := q.ExportActivity(ctx, page)
		if err != nil {
			return Export{}, err
		}
		if len(rows)+len(batch) > maxRows {
			return Export{}, ErrExportLimit
		}
		for _, row := range batch {
			rows = append(rows, row.Activity)
		}
		if len(batch) < int(page.PageSize) {
			break
		}
		last := batch[len(batch)-1]
		page.AfterNumber, page.AfterIndex, page.AfterKey = last.BlockNumber, last.TxIndex, last.SourceKey
	}
	out.Bytes, err = encodeCSV(ctx, s.chain, out, rows, address.Hex())
	if err != nil {
		return Export{}, err
	}
	bounds.PinnedHash = pin.BlockHash
	current, err := q.ExportCoverage(ctx, bounds)
	if err != nil || current.MissingNumber != "" || current.CoreRevision != pin.CoreRevision || current.TokenRevision != pin.TokenRevision {
		return Export{}, ErrUnavailable
	}
	return out, nil
}
func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
func safeCell(s string) string {
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if strings.HasPrefix(s, "\t") || strings.HasPrefix(s, "\r") || strings.HasPrefix(s, "\n") || (len(trimmed) > 0 && strings.ContainsRune("=+-@", rune(trimmed[0]))) {
		return "'" + s
	}
	return s
}

func epochNumeric(t time.Time) pgtype.Numeric {
	return number(fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond()))
}

// encodeCSV builds a bounded file before the final eligibility check.
func encodeCSV(ctx context.Context, chain string, snapshot Export, rows [][]byte, address string) ([]byte, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	writer.UseCRLF = true
	if e := writer.Write([]string{"chain_id", "snapshot_block_number", "snapshot_block_hash", "block_number", "block_hash", "timestamp_utc", "transaction_hash", "transaction_index", "kind", "direction", "from", "to", "value", "status", "token_address", "event_kind", "log_index", "sub_index", "token_id", "amount", "decimals"}); e != nil {
		return nil, e
	}
	for _, raw := range rows {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		a, e := decodeActivity(raw, address)
		if e != nil {
			return nil, e
		}
		sec, e := strconv.ParseInt(a.Timestamp, 10, 64)
		if e != nil {
			return nil, ErrUnavailable
		}
		fields := []string{chain, snapshot.BlockNumber, snapshot.BlockHash, a.BlockNumber, a.BlockHash, time.Unix(sec, 0).UTC().Format(time.RFC3339), a.TransactionHash, a.TransactionIndex, a.Kind, a.Direction, value(a.From), value(a.To), value(a.Value), value(a.Status), value(a.TokenAddress), value(a.EventKind), value(a.LogIndex), value(a.SubIndex), value(a.TokenId), value(a.Amount), value(a.Decimals)}
		for i, f := range fields {
			fields[i] = safeCell(f)
		}
		if e := writer.Write(fields); e != nil {
			return nil, e
		}
		writer.Flush()
		if e := writer.Error(); e != nil {
			return nil, e
		}
		if buffer.Len() > MaximumExportBytes {
			return nil, ErrExportLimit
		}
	}
	writer.Flush()
	if e := writer.Error(); e != nil {
		return nil, e
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	return buffer.Bytes(), nil
}
