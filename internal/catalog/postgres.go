package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/islishude/etherview/internal/browsing"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/stagecontract"
	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/accelerator"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

const DefaultMaxTextBytes = 1 << 20

type Options struct {
	// PositionDB reads publication-sensitive pages, releases and revisions on the writer.
	PositionDB        dbaccess.Database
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
		options.MaxTextBytes = DefaultMaxTextBytes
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
	if options.PositionDB == nil {
		options.PositionDB = db
	}
	if options.DefaultPageSize > options.MaxPageSize || options.MaxPageSize >= int(^uint(0)>>1) {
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
	return beginCatalogRead(ctx, catalog.db)
}

func beginCatalogRead(ctx context.Context, db dbaccess.Database) (pgx.Tx, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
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

func commitRead(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit catalog snapshot: %w", err)
	}
	return nil
}

func readPositionBrowsing(ctx context.Context, tx pgx.Tx, snapshot *Snapshot, stage Stage, boundary string, continuation bool) error {
	var from string
	if continuation {
		var ok bool
		from, _, ok = strings.Cut(snapshot.Revision, ":")
		if !ok || !decimal.ValidUint256(from) || compareUnsignedDecimal(from, boundary) > 0 {
			return ErrInvalidCursor
		}
	}
	window := browsing.Window{FrozenFrom: from, To: snapshot.BlockNumber}
	if stage == StageCore {
		// Beneficiary lookups request the full chain, even when indexing starts later.
		window.RequestedFrom = "0"
	}
	status, err := browsing.ReadPositions(ctx, tx, snapshot.ChainID, snapshot.BlockNumber, snapshot.BlockHash,
		stagecontract.ID{Name: string(stage), Version: uint32(stage.Version())}, window)
	if err != nil {
		return err
	}
	return snapshot.bindBrowsing(status, continuation)
}

func readTokenBrowsing(ctx context.Context, db dbgen.DBTX, snapshot *Snapshot, continuation bool) error {
	status, err := browsing.Read(ctx, db, snapshot.ChainID, snapshot.BlockNumber, snapshot.BlockHash, stagecontract.Token, "", "")
	if err != nil {
		return err
	}
	return snapshot.bindBrowsing(status, continuation)
}

func (snapshot *Snapshot) bindBrowsing(status *browsing.Status, continuation bool) error {
	revision := status.FromBlock + ":" + status.Revision
	if continuation && snapshot.Revision != revision {
		return ErrInvalidCursor
	}
	snapshot.Revision, snapshot.Browsing = revision, status
	return nil
}

// The exact observation is reusable by hash, but the directory that selected
// it can change during the call. One writer statement checks both Core and
// Token revisions through the original upper bound, including reattachments.
func (catalog *Postgres) recheckTokenDirectory(ctx context.Context, snapshot Snapshot, continuation bool) error {
	err := readTokenBrowsing(ctx, catalog.options.PositionDB, &snapshot, true)
	if errors.Is(err, ErrInvalidCursor) && !continuation {
		return tokenStateUnavailable(snapshot)
	}
	return err
}
