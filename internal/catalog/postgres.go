package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"github.com/islishude/etherview/internal/browsing"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/accelerator"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

type Options struct {
	DefaultPageSize   int
	MaxPageSize       int
	MaxChartPoints    int
	MaxTraceFrames    int
	MaxTraceDataBytes int
	MaxTextBytes      int
	NFTState          NFTStateReconciler
	ERC20State        ERC20StateReconciler
	TraceCache        accelerator.BlobStore
	Logger            *slog.Logger
}

func (options *Options) defaults() {
	if options.DefaultPageSize <= 0 {
		options.DefaultPageSize = 50
	}
	if options.MaxPageSize <= 0 {
		options.MaxPageSize = 200
	}
	if options.MaxChartPoints <= 0 {
		options.MaxChartPoints = 5000
	}
	if options.MaxTraceFrames <= 0 {
		options.MaxTraceFrames = 100_000
	}
	if options.MaxTraceDataBytes <= 0 {
		options.MaxTraceDataBytes = 8 << 20
	}
	if options.MaxTextBytes <= 0 {
		options.MaxTextBytes = 1 << 20
	}
}

type Postgres struct {
	db         dbaccess.Database
	options    Options
	nftState   NFTStateReconciler
	erc20State ERC20StateReconciler
	traceCache accelerator.BlobStore
	logger     *slog.Logger
}

func NewPostgres(db dbaccess.Database, options Options) (*Postgres, error) {
	if db == nil {
		return nil, errors.New("catalog requires a PostgreSQL database")
	}
	options.defaults()
	if options.DefaultPageSize > options.MaxPageSize || options.MaxPageSize >= int(^uint(0)>>1) ||
		options.MaxChartPoints <= 0 || options.MaxTraceFrames <= 0 || options.MaxTraceDataBytes <= 0 || options.MaxTextBytes <= 0 {
		return nil, errors.New("catalog limits are invalid")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Postgres{
		db: db, options: options, nftState: options.NFTState, erc20State: options.ERC20State,
		traceCache: options.TraceCache, logger: logger,
	}, nil
}

func (catalog *Postgres) beginRead(ctx context.Context) (pgx.Tx, error) {
	if catalog == nil || catalog.db == nil {
		return nil, errors.New("catalog database is nil")
	}
	tx, err := catalog.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin catalog snapshot: %w", err)
	}
	return tx, nil
}

func validateChainID(chainID string) error {
	if !decimal.ValidUint256(chainID) || chainID == "0" {
		return ErrInvalidInput
	}
	return nil
}

func (catalog *Postgres) pageLimit(requested int) (int, error) {
	if catalog == nil {
		return 0, errors.New("catalog is nil")
	}
	if requested == 0 {
		return catalog.options.DefaultPageSize, nil
	}
	if requested < 0 || requested > catalog.options.MaxPageSize {
		return 0, ErrInvalidInput
	}
	return requested, nil
}

func readCanonicalSnapshot(ctx context.Context, tx pgx.Tx, chainID string) (Snapshot, error) {
	var number string
	var hash []byte
	err := func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(chainID); err != nil {
			return err
		}
		queryRow, err := dbgen.New(tx).CatalogCanonicalSnapshot(ctx, queryValue0)
		if err != nil {
			return err
		}
		number = queryRow.Number
		hash = queryRow.BlockHash
		return nil
	}()
	if errors.Is(err, pgx.ErrNoRows) {
		return Snapshot{}, StageUnavailableError{Stage: StageCore, State: StageMissing}
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("read canonical catalog snapshot: %w", err)
	}
	if !decimal.ValidUint256(number) {
		return Snapshot{}, fmt.Errorf("%w: invalid canonical snapshot height", ErrCorruptData)
	}
	encodedHash, err := lowerHex(hash)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: invalid canonical snapshot hash", ErrCorruptData)
	}
	return Snapshot{ChainID: chainID, BlockNumber: number, BlockHash: encodedHash}, nil
}

func validateCanonicalSnapshot(ctx context.Context, tx pgx.Tx, snapshot Snapshot) error {
	if err := validateChainID(snapshot.ChainID); err != nil || !decimal.ValidUint256(snapshot.BlockNumber) {
		return ErrInvalidCursor
	}
	hash, err := decodeFixedHex(snapshot.BlockHash, 32)
	if err != nil || snapshot.BlockHash != "0x"+hex.EncodeToString(hash) {
		return ErrInvalidCursor
	}
	var exists bool
	if err := func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(snapshot.ChainID); err != nil {
			return err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return err
		}
		queryRow, err := dbgen.New(tx).CatalogValidateCanonicalSnapshot(ctx, queryValue0, queryValue1, hash)
		if err != nil {
			return err
		}
		exists = queryRow
		return nil
	}(); err != nil {
		return fmt.Errorf("validate catalog cursor snapshot: %w", err)
	}
	if !exists {
		return ErrInvalidCursor
	}
	return nil
}

func requireStage(ctx context.Context, tx pgx.Tx, snapshot Snapshot, stage Stage) error {
	hash, err := decodeFixedHex(snapshot.BlockHash, 32)
	if err != nil {
		return ErrCorruptData
	}
	var state string
	err = func() error {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(snapshot.ChainID); err != nil {
			return err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return err
		}
		if stage.Version() < -2147483648 || stage.Version() > 2147483647 {
			return errors.New("invalid stored query value")
		}
		queryRow, err := dbgen.New(tx).CatalogLatestStage(ctx, dbgen.CatalogLatestStageParams{ChainID: queryValue0, BlockNumber: queryValue1, BlockHash: hash, Stage: string(stage), StageVersion: int32(stage.Version())})
		if err != nil {
			return err
		}
		if !queryRow.Valid {
			return errors.New("invalid stored query value")
		}
		state = queryRow.String
		return nil
	}()
	if errors.Is(err, pgx.ErrNoRows) {
		return StageUnavailableError{
			Stage: stage, State: StageMissing, BlockNumber: snapshot.BlockNumber, BlockHash: snapshot.BlockHash,
		}
	}
	if err != nil {
		return fmt.Errorf("read %s catalog stage: %w", stage, err)
	}
	switch StageState(state) {
	case StageComplete:
		return nil
	case StageUnavailable, StageFailed:
		return StageUnavailableError{
			Stage: stage, State: StageState(state), BlockNumber: snapshot.BlockNumber, BlockHash: snapshot.BlockHash,
		}
	default:
		return fmt.Errorf("%w: invalid %s stage state", ErrCorruptData, stage)
	}
}

func commitRead(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit catalog snapshot: %w", err)
	}
	return nil
}

func readBrowsing(ctx context.Context, tx pgx.Tx, snapshot *Snapshot, stage Stage, continuation bool) error {
	status, err := browsing.Read(ctx, tx, snapshot.ChainID, snapshot.BlockNumber, snapshot.BlockHash, stagecontract.ID{Name: string(stage), Version: uint32(stage.Version())}, "", "")
	if err != nil {
		return err
	}
	revision := status.FromBlock + ":" + status.Revision
	if continuation && (snapshot.Revision == "" || snapshot.Revision != revision) {
		return ErrInvalidCursor
	}
	snapshot.Revision, snapshot.Browsing = revision, status
	return nil
}
