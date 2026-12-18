package mempool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
)

const (
	cursorVersion      = 1
	maximumCursorBytes = 2048
)

var errSnapshotExpired = errors.New("mempool snapshot expired")

type PostgresOptions struct {
	ChainID uint64
	Enabled bool
	Now     func() time.Time
}

type Postgres struct {
	db           dbaccess.Database
	chainID      uint64
	chainNumeric pgtype.Numeric
	chain        string
	enabled      bool
	now          func() time.Time
}

var _ Store = (*Postgres)(nil)
var _ Reader = (*Postgres)(nil)

func NewPostgres(db dbaccess.Database, options PostgresOptions) (*Postgres, error) {
	if db == nil {
		return nil, errors.New("mempool database is nil")
	}
	if options.ChainID == 0 {
		return nil, errors.New("mempool chain ID must be greater than zero")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Postgres{
		db: db, chainID: options.ChainID, chainNumeric: dbaccess.NumericFromUint64(options.ChainID), chain: strconv.FormatUint(options.ChainID, 10),
		enabled: options.Enabled, now: options.Now,
	}, nil
}

func (repository *Postgres) StoreSnapshot(ctx context.Context, snapshot Snapshot) (SnapshotInfo, error) {
	if err := validateSnapshotForStorage(snapshot); err != nil {
		return SnapshotInfo{}, err
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("begin mempool snapshot transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := lockMempool(ctx, tx, repository.chain); err != nil {
		return SnapshotInfo{}, err
	}
	previousSnapshotID, replacementEvidence, err := repository.replacementPredecessor(ctx, tx, snapshot)
	if err != nil {
		return SnapshotInfo{}, err
	}

	queries := dbgen.New(tx)
	chain := repository.chainNumeric
	observed := pgtype.Timestamptz{Time: snapshot.ObservedAt, Valid: true}
	expires := pgtype.Timestamptz{Time: snapshot.ExpiresAt, Valid: true}
	count := int32(len(snapshot.Transactions))
	snapshotID, err := queries.MempoolWriteStoreSnapshotStatement1(ctx, dbgen.MempoolWriteStoreSnapshotStatement1Params{
		ChainID: chain, EndpointName: snapshot.Endpoint, ObservedAt: observed, ExpiresAt: expires, TransactionCount: count,
	})
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("insert mempool snapshot: %w", err)
	}

	for index, transaction := range snapshot.Transactions {
		values, err := transactionStorageValues(transaction)
		if err != nil {
			return SnapshotInfo{}, fmt.Errorf("mempool transaction %d: %w", index, err)
		}
		params := dbgen.MempoolWriteStoreSnapshotStatement2Params{
			ChainID: chain, TxHash: values.hash, FromAddress: values.from, ToAddress: values.to,
			Input: values.input, Raw: transaction.Raw, FirstSeenAt: observed, LastSeenAt: observed,
			ExpiresAt: expires, LastEndpointName: snapshot.Endpoint,
		}
		for _, field := range []struct {
			value  *string
			target *pgtype.Numeric
		}{
			{&transaction.Nonce, &params.Nonce}, {&transaction.Value, &params.Value}, {&transaction.Gas, &params.Gas},
			{transaction.GasPrice, &params.GasPrice}, {transaction.MaxFeePerGas, &params.MaxFeePerGas},
			{transaction.MaxPriorityFeePerGas, &params.MaxPriorityFeePerGas}, {transaction.Type, &params.TxType},
		} {
			if field.value != nil {
				if err := field.target.Scan(*field.value); err != nil {
					return SnapshotInfo{}, fmt.Errorf("upsert mempool transaction %d: %w", index, err)
				}
			}
		}
		rows, err := queries.MempoolWriteStoreSnapshotStatement2(ctx, params)
		if err != nil {
			return SnapshotInfo{}, fmt.Errorf("upsert mempool transaction %d: %w", index, err)
		}
		if rows != 1 {
			return SnapshotInfo{}, fmt.Errorf("mempool transaction %d conflicts with an existing hash identity", index)
		}
		if err := queries.MempoolWriteStoreSnapshotStatement3(ctx, chain, snapshotID, values.hash); err != nil {
			return SnapshotInfo{}, fmt.Errorf("insert mempool snapshot membership %d: %w", index, err)
		}
	}

	if replacementEvidence {
		if err := queries.MempoolWriteStoreSnapshotStatement4(ctx, chain, snapshotID, previousSnapshotID); err != nil {
			return SnapshotInfo{}, fmt.Errorf("insert mempool replacement observations: %w", err)
		}
		if err := queries.MempoolWriteStoreSnapshotStatement5(ctx, expires, chain, snapshotID); err != nil {
			return SnapshotInfo{}, fmt.Errorf("extend replaced mempool transaction retention: %w", err)
		}
	}

	statusResult, err := queries.MempoolWriteStoreSnapshotStatement6(ctx, dbgen.MempoolWriteStoreSnapshotStatement6Params{
		ChainID: chain, EndpointName: &snapshot.Endpoint, LatestSnapshotID: &snapshotID,
		TransactionCount: &count, LastAttemptAt: observed,
	})
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("update complete mempool status: %w", err)
	}
	if replacementEvidence && statusResult != 1 {
		return SnapshotInfo{}, fmt.Errorf("%w: replacement snapshot did not become current", ErrCorruptData)
	}
	markerResult, markerErr := queries.MempoolWriteStoreSnapshotStatement7(ctx, &snapshotID, chain)
	if markerErr != nil {
		return SnapshotInfo{}, fmt.Errorf("record mempool snapshot write continuity: %w", markerErr)
	}
	if markerResult != 1 {
		return SnapshotInfo{}, fmt.Errorf("%w: mempool snapshot write continuity was not recorded", ErrCorruptData)
	}
	if err := queries.MempoolWriteStoreSnapshotStatement8(ctx, chain, observed, snapshotID); err != nil {
		return SnapshotInfo{}, fmt.Errorf("expire mempool snapshots: %w", err)
	}
	if err := queries.MempoolWriteStoreSnapshotStatement9(ctx, chain, observed); err != nil {
		return SnapshotInfo{}, fmt.Errorf("expire mempool transactions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SnapshotInfo{}, fmt.Errorf("commit mempool snapshot: %w", err)
	}
	return SnapshotInfo{
		ID: snapshotID, Endpoint: snapshot.Endpoint, ObservedAt: snapshot.ObservedAt,
		ExpiresAt: snapshot.ExpiresAt, TransactionCount: len(snapshot.Transactions),
	}, nil
}

func (repository *Postgres) replacementPredecessor(
	ctx context.Context,
	tx pgx.Tx,
	snapshot Snapshot,
) (int64, bool, error) {
	queries := dbgen.New(tx)
	status, err := queries.MempoolReplacementPredecessorStatus(ctx, repository.chainNumeric)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("query replacement predecessor status: %w", err)
	}
	if !finiteTime(status.LastAttemptAt) {
		return 0, false, errors.New("query replacement predecessor status: invalid stored query value")
	}
	id := status.LatestSnapshotID
	if status.State != string(StateComplete) || status.EndpointName == nil || *status.EndpointName != snapshot.Endpoint ||
		id == nil || status.LastSnapshotWriteID == nil || *status.LastSnapshotWriteID != *id ||
		!snapshot.ObservedAt.After(status.LastAttemptAt.Time) {
		return 0, false, nil
	}

	previous, err := queries.MempoolReplacementPredecessorSnapshot(ctx, repository.chainNumeric, *id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("%w: replacement predecessor snapshot is missing", ErrCorruptData)
	}
	if err != nil {
		return 0, false, fmt.Errorf("query replacement predecessor snapshot: %w", err)
	}
	if !finiteTime(previous.ObservedAt) || !finiteTime(previous.ExpiresAt) {
		return 0, false, errors.New("query replacement predecessor snapshot: invalid stored query value")
	}
	if previous.EndpointName != *status.EndpointName || !previous.ObservedAt.Time.Equal(status.LastAttemptAt.Time) {
		return 0, false, fmt.Errorf("%w: replacement predecessor status differs from its snapshot", ErrCorruptData)
	}
	if !previous.ExpiresAt.Time.After(snapshot.ObservedAt) {
		return 0, false, nil
	}
	return *id, true, nil
}

func (repository *Postgres) StoreFailure(ctx context.Context, failure Failure) error {
	if failure.State != StateUnavailable && failure.State != StateFailed {
		return errors.New("mempool failure state must be unavailable or failed")
	}
	if failure.Code == "" || len(failure.Code) > 64 || failure.ObservedAt.IsZero() {
		return errors.New("mempool failure code and observation time are required")
	}
	if len(failure.Endpoint) > 128 {
		return errors.New("mempool failure endpoint is too long")
	}
	failure.Message = boundedMessage(failure.Message)
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return fmt.Errorf("begin mempool failure transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := lockMempool(ctx, tx, repository.chain); err != nil {
		return err
	}
	var endpoint *string
	if failure.Endpoint != "" {
		endpoint = new(failure.Endpoint)
	}
	err = dbgen.New(tx).MempoolWriteStoreFailureStatement1(ctx, dbgen.MempoolWriteStoreFailureStatement1Params{
		ChainID: repository.chainNumeric, State: string(failure.State), EndpointName: endpoint,
		LastAttemptAt: pgtype.Timestamptz{Time: failure.ObservedAt, Valid: true},
		ErrorCode:     &failure.Code, ErrorMessage: &failure.Message,
	})
	if err != nil {
		return fmt.Errorf("update failed mempool status: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit mempool failure status: %w", err)
	}
	return nil
}

func (repository *Postgres) Pending(ctx context.Context, encodedCursor string, limit int) (Page, error) {
	if !repository.enabled {
		return Page{}, CapabilityError{State: StateUnavailable, Code: "feature_disabled"}
	}
	if limit <= 0 || limit > 100 {
		return Page{}, fmt.Errorf("pending transaction limit %d is outside 1..100", limit)
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, fmt.Errorf("begin stable mempool query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	status, err := repository.readStatus(ctx, tx)
	if err != nil {
		return Page{}, err
	}
	if status.state != StateComplete {
		return Page{}, CapabilityError{State: status.state, Code: status.errorCode, LastAttemptAt: status.lastAttemptAt}
	}

	snapshotID := status.snapshotID
	var boundary *pendingCursor
	if encodedCursor != "" {
		cursor, err := decodePendingCursor(encodedCursor)
		if err != nil || cursor.ChainID != repository.chain || cursor.SnapshotID <= 0 {
			return Page{}, ErrInvalidCursor
		}
		if _, err := ethrpc.ParseHash(cursor.BeforeHash); err != nil || cursor.BeforeFirstSeen.IsZero() {
			return Page{}, ErrInvalidCursor
		}
		snapshotID = cursor.SnapshotID
		boundary = &cursor
	}
	snapshot, err := repository.readSnapshot(ctx, tx, snapshotID)
	if err != nil {
		if (errors.Is(err, pgx.ErrNoRows) || errors.Is(err, errSnapshotExpired)) && encodedCursor != "" {
			return Page{}, ErrInvalidCursor
		}
		if errors.Is(err, errSnapshotExpired) {
			return Page{}, CapabilityError{
				State: StateUnavailable, Code: "snapshot_expired", LastAttemptAt: status.lastAttemptAt,
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return Page{}, fmt.Errorf("%w: latest mempool snapshot is missing", ErrCorruptData)
		}
		return Page{}, err
	}
	rows, err := repository.pendingRows(ctx, tx, snapshot, boundary, limit+1)
	if err != nil {
		return Page{}, err
	}
	items := make([]Transaction, 0, len(rows))
	for _, row := range rows {
		transaction, err := repository.decodePending(row, snapshot)
		if err != nil {
			return Page{}, err
		}
		items = append(items, transaction)
	}

	if err := tx.Commit(ctx); err != nil {
		return Page{}, fmt.Errorf("commit stable mempool query: %w", err)
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	page := Page{Items: items, Snapshot: snapshot}
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		page.NextCursor, err = encodePendingCursor(pendingCursor{
			Version: cursorVersion, ChainID: repository.chain, SnapshotID: snapshot.ID,
			BeforeFirstSeen: last.FirstSeenAt, BeforeHash: last.Hash,
		})
		if err != nil {
			return Page{}, err
		}
	}
	return page, nil
}

func (repository *Postgres) Lookup(ctx context.Context, value string) (Detail, error) {
	if !repository.enabled {
		return Detail{}, CapabilityError{State: StateUnavailable, Code: "feature_disabled"}
	}
	hash, err := ethrpc.ParseHash(value)
	if err != nil {
		return Detail{}, errors.New("invalid mempool transaction hash")
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Detail{}, fmt.Errorf("begin mempool detail query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	status, err := repository.readStatus(ctx, tx)
	if err != nil {
		return Detail{}, err
	}

	var currentCapability *CapabilityError
	if status.state == StateComplete {
		snapshot, snapshotErr := repository.readSnapshot(ctx, tx, status.snapshotID)
		switch {
		case snapshotErr == nil:
			transaction, lookupErr := repository.lookupPending(ctx, tx, snapshot, hash.Bytes())
			if lookupErr == nil {
				if err := tx.Commit(ctx); err != nil {
					return Detail{}, fmt.Errorf("commit pending transaction detail query: %w", err)
				}
				return Detail{Kind: DetailPending, Transaction: transaction}, nil
			}
			if !errors.Is(lookupErr, pgx.ErrNoRows) {
				return Detail{}, lookupErr
			}
		case errors.Is(snapshotErr, errSnapshotExpired):
			currentCapability = &CapabilityError{
				State: StateUnavailable, Code: "snapshot_expired", LastAttemptAt: status.lastAttemptAt,
			}
		case errors.Is(snapshotErr, pgx.ErrNoRows):
			return Detail{}, fmt.Errorf("%w: latest mempool snapshot is missing", ErrCorruptData)
		default:
			return Detail{}, snapshotErr
		}
	} else {
		currentCapability = &CapabilityError{
			State: status.state, Code: status.errorCode, LastAttemptAt: status.lastAttemptAt,
		}
	}

	replaced, err := repository.lookupReplaced(ctx, tx, hash.Bytes())
	if err == nil {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return Detail{}, fmt.Errorf("commit replaced transaction detail query: %w", commitErr)
		}
		return replaced, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, err
	}
	if currentCapability != nil {
		return Detail{}, *currentCapability
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit absent mempool transaction detail query: %w", err)
	}
	return Detail{}, ErrNotFound
}

func (repository *Postgres) lookupPending(
	ctx context.Context,
	tx pgx.Tx,
	snapshot SnapshotInfo,
	hash []byte,
) (Transaction, error) {
	chain := repository.chainNumeric
	row, err := dbgen.New(tx).MempoolLookupPending(ctx, dbgen.MempoolLookupPendingParams{ChainID: chain, SnapshotID: snapshot.ID, TxHash: hash, ObservedAt: pgtype.Timestamptz{Time: snapshot.ObservedAt, Valid: true}, ExpiresAt: pgtype.Timestamptz{Time: repository.now().UTC(), Valid: true}})
	if err != nil {
		return Transaction{}, err
	}
	return repository.decodePending(dbgen.MempoolListPendingFirstRow(row), snapshot)
}

func (repository *Postgres) lookupReplaced(ctx context.Context, tx pgx.Tx, hash []byte) (Detail, error) {
	chain := repository.chainNumeric
	row, err := dbgen.New(tx).MempoolLookupReplaced(ctx, pgtype.Timestamptz{Time: repository.now().UTC(), Valid: true}, chain, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, pgx.ErrNoRows
	}
	if err != nil {
		return Detail{}, fmt.Errorf("query replaced mempool transaction: %w", err)
	}
	for _, value := range []pgtype.Timestamptz{row.ExpiresAt, row.ObservedAt, row.ExpiresAt_2} {
		if !value.Valid || value.InfinityModifier != pgtype.Finite {
			return Detail{}, ErrCorruptData
		}
	}
	if row.ExpiresAt.Time.Before(row.ExpiresAt_2.Time) {
		return Detail{}, fmt.Errorf("%w: replaced transaction retention is shorter than its evidence", ErrCorruptData)
	}
	transaction, err := repository.decodePending(dbgen.MempoolListPendingFirstRow{TxHash: row.TxHash, FromAddress: row.FromAddress, ToAddress: row.ToAddress, PendingNonce: row.PendingNonce, PendingValue: row.PendingValue, PendingGas: row.PendingGas, GasPrice: row.GasPrice, MaxFeePerGas: row.MaxFeePerGas, MaxPriorityFeePerGas: row.MaxPriorityFeePerGas, TxType: row.TxType, Input: row.Input, Raw: row.Raw, FirstSeenAt: row.FirstSeenAt, LastSeenAt: row.LastSeenAt, ReplacedHash: row.ReplacedHash, ExpiresAt: row.ExpiresAt_2}, SnapshotInfo{Endpoint: row.EndpointName, ObservedAt: row.LastSeenAt.Time.UTC(), ExpiresAt: row.ExpiresAt_2.Time.UTC()})
	if err != nil {
		return Detail{}, err
	}
	replacement, err := fixedHash(row.ReplacementHash)
	if err != nil {
		return Detail{}, err
	}
	return Detail{Kind: DetailReplaced, Transaction: transaction, ReplacementHash: replacement, ReplacedAt: row.ObservedAt.Time.UTC()}, nil
}

type statusRecord struct {
	state         State
	snapshotID    int64
	errorCode     string
	lastAttemptAt time.Time
}

func (repository *Postgres) readStatus(ctx context.Context, tx pgx.Tx) (statusRecord, error) {
	row, err := dbgen.New(tx).MempoolReadStatus(ctx, repository.chainNumeric)
	if errors.Is(err, pgx.ErrNoRows) {
		return statusRecord{state: StatePending, errorCode: "not_observed"}, nil
	}
	if err != nil {
		return statusRecord{}, fmt.Errorf("query mempool capability status: %w", err)
	}
	if !finiteTime(row.LastAttemptAt) {
		return statusRecord{}, errors.New("query mempool capability status: invalid stored query value")
	}
	status := statusRecord{state: State(row.State), lastAttemptAt: row.LastAttemptAt.Time.UTC()}
	switch status.state {
	case StatePending:
	case StateComplete:
		if row.LatestSnapshotID == nil {
			return statusRecord{}, fmt.Errorf("%w: complete mempool status has no snapshot", ErrCorruptData)
		}
	case StateUnavailable, StateFailed:
		if row.ErrorCode == nil {
			return statusRecord{}, fmt.Errorf("%w: failed mempool status has no error code", ErrCorruptData)
		}
	default:
		return statusRecord{}, fmt.Errorf("%w: invalid mempool state %q", ErrCorruptData, row.State)
	}
	if row.LatestSnapshotID != nil {
		status.snapshotID = *row.LatestSnapshotID
	}
	if row.ErrorCode != nil {
		status.errorCode = *row.ErrorCode
	}
	return status, nil
}

func finiteTime(value pgtype.Timestamptz) bool {
	return value.Valid && value.InfinityModifier == pgtype.Finite
}

func (repository *Postgres) readSnapshot(ctx context.Context, tx pgx.Tx, snapshotID int64) (SnapshotInfo, error) {
	row, err := dbgen.New(tx).MempoolReadSnapshot(ctx, repository.chainNumeric, snapshotID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SnapshotInfo{}, pgx.ErrNoRows
		}
		return SnapshotInfo{}, fmt.Errorf("query mempool snapshot: %w", err)
	}
	if !finiteTime(row.ObservedAt) || !finiteTime(row.ExpiresAt) {
		return SnapshotInfo{}, errors.New("query mempool snapshot: invalid stored query value")
	}
	snapshot := SnapshotInfo{
		ID: row.ID, Endpoint: row.EndpointName, TransactionCount: int(row.TransactionCount),
		ObservedAt: row.ObservedAt.Time.UTC(), ExpiresAt: row.ExpiresAt.Time.UTC(),
	}
	if snapshot.ID <= 0 || snapshot.Endpoint == "" || snapshot.TransactionCount < 0 || !snapshot.ExpiresAt.After(snapshot.ObservedAt) {
		return SnapshotInfo{}, fmt.Errorf("%w: invalid mempool snapshot metadata", ErrCorruptData)
	}
	if !snapshot.ExpiresAt.After(repository.now().UTC()) {
		return SnapshotInfo{}, errSnapshotExpired
	}
	return snapshot, nil
}

func (repository *Postgres) pendingRows(ctx context.Context, tx pgx.Tx, snapshot SnapshotInfo, cursor *pendingCursor, limit int) ([]dbgen.MempoolListPendingFirstRow, error) {
	chain := repository.chainNumeric
	queries := dbgen.New(tx)
	observed := pgtype.Timestamptz{Time: snapshot.ObservedAt, Valid: true}
	now := pgtype.Timestamptz{Time: repository.now().UTC(), Valid: true}
	if cursor == nil {
		return queries.MempoolListPendingFirst(ctx, dbgen.MempoolListPendingFirstParams{ChainID: chain, SnapshotID: snapshot.ID, ObservedAt: observed, ExpiresAt: now, Limit: int32(limit)})
	}
	hash, err := ethrpc.ParseHash(cursor.BeforeHash)
	if err != nil {
		return nil, ErrInvalidCursor
	}
	page, err := queries.MempoolListPendingAfter(ctx, dbgen.MempoolListPendingAfterParams{ChainID: chain, SnapshotID: snapshot.ID, ObservedAt: observed, ExpiresAt: now, CursorFirstSeenAt: pgtype.Timestamptz{Time: cursor.BeforeFirstSeen, Valid: true}, CursorTxHash: hash.Bytes(), Limit: int32(limit)})
	if err != nil {
		return nil, fmt.Errorf("query pending transaction page: %w", err)
	}
	rows := make([]dbgen.MempoolListPendingFirstRow, len(page))
	for index, row := range page {
		rows[index] = dbgen.MempoolListPendingFirstRow(row)
	}
	return rows, nil
}

func (repository *Postgres) decodePending(row dbgen.MempoolListPendingFirstRow, snapshot SnapshotInfo) (Transaction, error) {
	for _, value := range []pgtype.Timestamptz{row.FirstSeenAt, row.LastSeenAt, row.ExpiresAt} {
		if !value.Valid || value.InfinityModifier != pgtype.Finite {
			return Transaction{}, ErrCorruptData
		}
	}
	gasPrice, err := dbaccess.NumericText(row.GasPrice)
	if err != nil {
		return Transaction{}, err
	}
	maxFee, err := dbaccess.NumericText(row.MaxFeePerGas)
	if err != nil {
		return Transaction{}, err
	}
	priorityFee, err := dbaccess.NumericText(row.MaxPriorityFeePerGas)
	if err != nil {
		return Transaction{}, err
	}
	txType, err := dbaccess.NumericText(row.TxType)
	if err != nil {
		return Transaction{}, err
	}
	transaction, err := repository.decodeStoredTransaction(row.TxHash, row.FromAddress, row.ToAddress, row.Input, row.Raw, row.PendingNonce, row.PendingValue, row.PendingGas, gasPrice, maxFee, priorityFee, txType, row.FirstSeenAt.Time.UTC(), row.LastSeenAt.Time.UTC(), row.ExpiresAt.Time.UTC(), snapshot)
	if err != nil {
		return Transaction{}, err
	}
	// Global retention may advance after this immutable membership snapshot.
	transaction.LastSeenAt = snapshot.ObservedAt
	transaction.ExpiresAt = snapshot.ExpiresAt
	if row.ReplacedHash != nil {
		hash, err := fixedHash(row.ReplacedHash)
		if err != nil {
			return Transaction{}, err
		}
		transaction.ReplacesHash = &hash
	}
	return transaction, nil
}

func (repository *Postgres) decodeStoredTransaction(
	hashBytes, fromBytes, toBytes, inputBytes, raw []byte,
	nonce, value, gas string,
	gasPrice, maxFee, priorityFee, txType pgtype.Text,
	firstSeen, lastSeen, expires time.Time,
	snapshot SnapshotInfo,
) (Transaction, error) {
	hash, err := fixedHash(hashBytes)
	if err != nil {
		return Transaction{}, err
	}
	from, err := fixedAddress(fromBytes)
	if err != nil {
		return Transaction{}, err
	}
	var to *string
	if toBytes != nil {
		value, err := fixedAddress(toBytes)
		if err != nil {
			return Transaction{}, err
		}
		to = &value
	}
	for _, quantity := range []string{nonce, value, gas} {
		if !decimal.ValidUint256(quantity) {
			return Transaction{}, fmt.Errorf("%w: invalid pending quantity", ErrCorruptData)
		}
	}
	for _, quantity := range []pgtype.Text{gasPrice, maxFee, priorityFee, txType} {
		if quantity.Valid && !decimal.ValidUint256(quantity.String) {
			return Transaction{}, fmt.Errorf("%w: invalid optional pending quantity", ErrCorruptData)
		}
	}
	if firstSeen.IsZero() || lastSeen.Before(firstSeen) || !expires.After(lastSeen) {
		return Transaction{}, fmt.Errorf("%w: invalid pending observation timestamps", ErrCorruptData)
	}
	input := hexutil.Encode(inputBytes)
	normalized, err := pendingTransaction(raw, repository.chainID, snapshot.Endpoint, firstSeen, snapshot.ExpiresAt)
	if err != nil {
		return Transaction{}, fmt.Errorf("%w: %v", ErrCorruptData, err)
	}
	if !strings.EqualFold(normalized.Hash, hash) || normalized.From != from || !equalOptionalString(normalized.To, to) ||
		normalized.Nonce != nonce || normalized.Value != value || normalized.Gas != gas || normalized.Input != input ||
		!equalOptionalNull(normalized.GasPrice, gasPrice) || !equalOptionalNull(normalized.MaxFeePerGas, maxFee) ||
		!equalOptionalNull(normalized.MaxPriorityFeePerGas, priorityFee) || !equalOptionalNull(normalized.Type, txType) {
		return Transaction{}, fmt.Errorf("%w: raw pending transaction differs from indexed fields", ErrCorruptData)
	}
	normalized.Raw = append(json.RawMessage(nil), raw...)
	normalized.FirstSeenAt = firstSeen
	normalized.LastSeenAt = lastSeen
	normalized.ExpiresAt = expires
	return normalized, nil
}

type transactionValues struct {
	hash  []byte
	from  []byte
	to    []byte
	input []byte
}

func transactionStorageValues(transaction Transaction) (transactionValues, error) {
	hash, err := ethrpc.ParseHash(transaction.Hash)
	if err != nil {
		return transactionValues{}, errors.New("invalid transaction hash")
	}
	hashBytes := hash.Bytes()
	from, err := ethrpc.ParseAddress(transaction.From)
	if err != nil {
		return transactionValues{}, errors.New("invalid transaction sender")
	}
	fromBytes := from.Bytes()
	var toBytes []byte
	if transaction.To != nil {
		to, err := ethrpc.ParseAddress(*transaction.To)
		if err != nil {
			return transactionValues{}, errors.New("invalid transaction recipient")
		}
		toBytes = to.Bytes()
	}
	input, err := ethrpc.ParseData(transaction.Input)
	if err != nil {
		return transactionValues{}, errors.New("invalid transaction input")
	}
	inputBytes := []byte(input)
	return transactionValues{hash: hashBytes, from: fromBytes, to: toBytes, input: inputBytes}, nil
}

func validateSnapshotForStorage(snapshot Snapshot) error {
	if snapshot.Endpoint == "" || len(snapshot.Endpoint) > 128 || snapshot.ObservedAt.IsZero() || !snapshot.ExpiresAt.After(snapshot.ObservedAt) {
		return errors.New("mempool snapshot metadata is invalid")
	}
	if len(snapshot.Transactions) > math.MaxInt32 {
		return errors.New("mempool transaction count exceeds storage limit")
	}
	seen := make(map[string]struct{}, len(snapshot.Transactions))
	seenSlots := make(map[string]struct{}, len(snapshot.Transactions))
	for index, transaction := range snapshot.Transactions {
		values, err := transactionStorageValues(transaction)
		if err != nil {
			return fmt.Errorf("transaction %d: %w", index, err)
		}
		for _, quantity := range []string{transaction.Nonce, transaction.Value, transaction.Gas} {
			if !decimal.ValidUint256(quantity) {
				return fmt.Errorf("transaction %d has an invalid quantity", index)
			}
		}
		for _, quantity := range []*string{transaction.GasPrice, transaction.MaxFeePerGas, transaction.MaxPriorityFeePerGas, transaction.Type} {
			if quantity != nil && !decimal.ValidUint256(*quantity) {
				return fmt.Errorf("transaction %d has an invalid optional quantity", index)
			}
		}
		if !json.Valid(transaction.Raw) {
			return fmt.Errorf("transaction %d raw JSON is invalid", index)
		}
		key := strings.ToLower(transaction.Hash)
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("transaction %d duplicates hash", index)
		}
		seen[key] = struct{}{}
		slot := string(values.from) + "\x00" + transaction.Nonce
		if _, duplicate := seenSlots[slot]; duplicate {
			return fmt.Errorf("transaction %d conflicts with another transaction in sender and nonce slot", index)
		}
		seenSlots[slot] = struct{}{}
	}
	return nil
}

func lockMempool(ctx context.Context, tx pgx.Tx, chain string) error {
	if err := dbgen.New(tx).MempoolWriteLockMempoolStatement1(ctx, new(chain)); err != nil {
		return fmt.Errorf("lock mempool snapshot state: %w", err)
	}
	return nil
}

type pendingCursor struct {
	Version         int       `json:"v"`
	ChainID         string    `json:"chain_id"`
	SnapshotID      int64     `json:"snapshot_id"`
	BeforeFirstSeen time.Time `json:"before_first_seen"`
	BeforeHash      string    `json:"before_hash"`
}

func encodePendingCursor(cursor pendingCursor) (string, error) {
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encode mempool cursor: %w", err)
	}
	if len(encoded) > maximumCursorBytes {
		return "", ErrInvalidCursor
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodePendingCursor(encoded string) (pendingCursor, error) {
	if encoded == "" || len(encoded) > base64.RawURLEncoding.EncodedLen(maximumCursorBytes) {
		return pendingCursor{}, ErrInvalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > maximumCursorBytes {
		return pendingCursor{}, ErrInvalidCursor
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cursor pendingCursor
	if err := decoder.Decode(&cursor); err != nil {
		return pendingCursor{}, ErrInvalidCursor
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return pendingCursor{}, ErrInvalidCursor
	}
	if cursor.Version != cursorVersion {
		return pendingCursor{}, ErrInvalidCursor
	}
	return cursor, nil
}

func fixedHash(value []byte) (string, error) {
	if len(value) != common.HashLength {
		return "", fmt.Errorf("%w: pending hash has %d bytes", ErrCorruptData, len(value))
	}
	return common.BytesToHash(value).Hex(), nil
}

func fixedAddress(value []byte) (string, error) {
	if len(value) != common.AddressLength {
		return "", fmt.Errorf("%w: pending address has %d bytes", ErrCorruptData, len(value))
	}
	return common.BytesToAddress(value).Hex(), nil
}

func equalOptionalString(left, right *string) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func equalOptionalNull(value *string, stored pgtype.Text) bool {
	return value == nil && !stored.Valid || value != nil && stored.Valid && *value == stored.String
}

func (repository *Postgres) WithPoll(ctx context.Context, work func(Store) error) (bool, error) {
	return dbaccess.WithSessionLock(ctx, repository.db, "etherview:mempool-poll:"+repository.chain, func(db dbaccess.Database) error {
		scoped := *repository
		scoped.db = db
		return work(&scoped)
	})
}
