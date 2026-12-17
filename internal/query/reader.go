// Package query adapts the PostgreSQL core schema to stable public API models.
package query

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/adraffy/go-ens-normalize/ensip15"
	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/consensus"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/erc4337"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

var ErrInvalidCursor = publicquery.ErrInvalidCursor

type LatestBlockFunc func(context.Context) (uint64, error)

type RuntimeStatus struct {
	Latest              uint64
	Indexed             uint64
	HighestCovered      uint64
	LatestKnown         bool
	IndexedKnown        bool
	HighestCoveredKnown bool
	BackfillComplete    bool
	Ready               bool
}

type RuntimeStatusFunc func(context.Context) (RuntimeStatus, bool, error)

type Options struct {
	SyncCapabilities      func(gen.Completeness) gen.Completeness
	Consensus             config.ConsensusConfig
	BlobArchive           consensus.Archive
	ChainID               uint64
	StartBlock            uint64
	LatestBlock           LatestBlockFunc
	RuntimeStatus         RuntimeStatusFunc
	OptionalStages        gen.Completeness
	NamePolicy            common.Hash
	UserOperationRegistry *erc4337.Registry
}

type PostgresReader struct {
	syncCapabilities    func(gen.Completeness) gen.Completeness
	consensus           config.ConsensusConfig
	blobArchive         consensus.Archive
	db                  dbaccess.Database
	chainID             string
	chainNumeric        pgtype.Numeric
	startBlock          uint64
	latestBlock         LatestBlockFunc
	runtimeStatus       RuntimeStatusFunc
	completeness        gen.Completeness
	namePolicy          common.Hash
	userOperationDigest []byte
	userOperationStart  uint64
	userOperations      bool
}

var _ publicquery.Reader = (*PostgresReader)(nil)

func NewPostgresReader(db dbaccess.Database, options Options) (*PostgresReader, error) {
	if db == nil {
		return nil, errors.New("query database is nil")
	}
	if options.ChainID == 0 {
		return nil, errors.New("query chain ID must be greater than zero")
	}
	completeness := options.OptionalStages
	var err error
	if completeness.Trace, err = normalizeOptionalStage(completeness.Trace); err != nil {
		return nil, fmt.Errorf("trace completeness: %w", err)
	}
	if completeness.Metadata, err = normalizeOptionalStage(completeness.Metadata); err != nil {
		return nil, fmt.Errorf("metadata completeness: %w", err)
	}
	if completeness.State, err = normalizeOptionalStage(completeness.State); err != nil {
		return nil, fmt.Errorf("state completeness: %w", err)
	}
	if completeness.UserOperations, err = normalizeOptionalStage(completeness.UserOperations); err != nil {
		return nil, fmt.Errorf("UserOperation completeness: %w", err)
	}
	completeness.Core = gen.StageStateComplete
	reader := &PostgresReader{
		consensus: options.Consensus, blobArchive: options.BlobArchive,
		db:            db,
		chainID:       strconv.FormatUint(options.ChainID, 10),
		chainNumeric:  dbaccess.NumericFromUint64(options.ChainID),
		startBlock:    options.StartBlock,
		latestBlock:   options.LatestBlock,
		runtimeStatus: options.RuntimeStatus,
		completeness:  completeness, syncCapabilities: options.SyncCapabilities,
		namePolicy: options.NamePolicy,
	}
	if options.UserOperationRegistry != nil && len(options.UserOperationRegistry.Entries()) > 0 {
		digest := options.UserOperationRegistry.Digest()
		reader.userOperationDigest = append([]byte(nil), digest[:]...)
		reader.userOperationStart = options.UserOperationRegistry.StartBlock(options.StartBlock)
		reader.userOperations = true
	} else {
		reader.completeness.UserOperations = gen.StageStateUnavailable
	}
	return reader, nil
}

func (r *PostgresReader) Status(ctx context.Context) (publicquery.StatusSnapshot, error) {
	return r.status(ctx, r.db, r.runtimeStatus, r.latestBlock)
}

func (r *PostgresReader) status(
	ctx context.Context,
	queryer searchQueryer,
	runtimeStatus RuntimeStatusFunc,
	latestBlock LatestBlockFunc,
) (publicquery.StatusSnapshot, error) {
	snapshot := publicquery.StatusSnapshot{
		Consensus:     r.consensusOverview(ctx, queryer),
		CoverageStart: r.startBlock,
		CoverageEnd:   r.startBlock,
		Completeness:  r.currentCompleteness(),
	}
	row, err := dbgen.New(queryer).QueryStatusState(ctx, r.chainNumeric)
	if err != nil {
		return publicquery.StatusSnapshot{}, fmt.Errorf("query index status: %w", err)
	}
	snapshot.NativeBalance = gen.NativeBalanceCoverage{
		GenesisComplete: row.GenesisComplete, CoverageComplete: row.CoverageComplete,
		IndexedThrough: optionalQuantity(row.IndexedThrough), HighestIndexedBlock: optionalQuantity(row.HighestIndexedBlock),
		FirstGap: optionalQuantity(row.FirstGap), GapRanges: row.GapRanges,
	}
	configured := row.ConfiguredStart.Valid
	if configured {
		persistedStart, err := storedHeight(row.ConfiguredStart)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("decode configured index start: %w", err)
		}
		if persistedStart != r.startBlock {
			return publicquery.StatusSnapshot{}, fmt.Errorf("configured index start mismatch: persisted=%d requested=%d", persistedStart, r.startBlock)
		}
		snapshot.CoverageStart = persistedStart
	}
	if row.ContiguousRangeEnd.Valid != row.CheckpointNumber.Valid {
		return publicquery.StatusSnapshot{}, errors.New("core coverage and checkpoint presence differ")
	}
	if row.ContiguousRangeEnd.Valid {
		if len(row.ContiguousBlockHash) != 32 || len(row.CheckpointHash) != 32 || !bytes.Equal(row.ContiguousBlockHash, row.CheckpointHash) {
			return publicquery.StatusSnapshot{}, errors.New("core coverage and checkpoint identities differ")
		}
		indexed, err := storedHeight(row.ContiguousRangeEnd)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("decode contiguous coverage end: %w", err)
		}
		checkpoint, err := storedHeight(row.CheckpointNumber)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("decode core checkpoint: %w", err)
		}
		if indexed != checkpoint {
			return publicquery.StatusSnapshot{}, errors.New("core coverage and checkpoint heights differ")
		}
		snapshot.IndexedBlock = indexed
	}
	if row.HighestRangeEnd.Valid {
		if !configured || len(row.HighestBlockHash) != 32 {
			return publicquery.StatusSnapshot{}, errors.New("highest coverage identity is internally inconsistent")
		}
		highest, err := storedHeight(row.HighestRangeEnd)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("decode highest covered block: %w", err)
		}
		if row.ContiguousRangeEnd.Valid && snapshot.IndexedBlock > highest {
			return publicquery.StatusSnapshot{}, errors.New("contiguous coverage exceeds highest covered block")
		}
		snapshot.HighestCoveredBlock = highest
		snapshot.HighestCoveredKnown = true
		snapshot.CoverageEnd = highest
	} else if row.ContiguousRangeEnd.Valid {
		return publicquery.StatusSnapshot{}, errors.New("contiguous coverage exists without highest coverage")
	}
	safeHeight, err := dbaccess.NumericText(row.SafeNumber)
	if err != nil {
		return publicquery.StatusSnapshot{}, fmt.Errorf("decode safe height: %w", err)
	}
	finalizedHeight, err := dbaccess.NumericText(row.FinalizedNumber)
	if err != nil {
		return publicquery.StatusSnapshot{}, fmt.Errorf("decode finalized height: %w", err)
	}
	snapshot.SafeBlock, snapshot.FinalizedBlock, err = finalityNumbers(safeHeight, finalizedHeight)
	if err != nil {
		return publicquery.StatusSnapshot{}, err
	}
	if !snapshot.HighestCoveredKnown && (snapshot.SafeBlock != nil || snapshot.FinalizedBlock != nil) {
		return publicquery.StatusSnapshot{}, errors.New("finality markers exist without canonical blocks")
	}
	if snapshot.HighestCoveredKnown {
		if snapshot.SafeBlock != nil && *snapshot.SafeBlock > snapshot.HighestCoveredBlock {
			return publicquery.StatusSnapshot{}, errors.New("safe height exceeds canonical coverage")
		}
		if snapshot.FinalizedBlock != nil && *snapshot.FinalizedBlock > snapshot.HighestCoveredBlock {
			return publicquery.StatusSnapshot{}, errors.New("finalized height exceeds canonical coverage")
		}
	}
	if snapshot.Completeness.Trace == gen.StageStatePending {
		snapshot.Completeness.Trace, err = currentStageCompleteness(row.ContiguousRangeEnd.Valid, row.TraceState)
		if err != nil {
			return publicquery.StatusSnapshot{}, err
		}
	}
	// A durable result survives disabling new work or losing an endpoint.
	if row.StateDiffState != nil || snapshot.Completeness.StateDiff != nil && *snapshot.Completeness.StateDiff == gen.StageStatePending {
		state, err := currentStageCompleteness(row.ContiguousRangeEnd.Valid, row.StateDiffState)
		if err != nil {
			return publicquery.StatusSnapshot{}, err
		}
		snapshot.Completeness.StateDiff = &state
	}
	if snapshot.Completeness.UserOperations == gen.StageStatePending && r.userOperations {
		coverage, err := dbgen.New(queryer).ERC4337CurrentSnapshot(ctx, dbaccess.NumericFromUint64(r.userOperationStart), r.chainNumeric, r.userOperationDigest)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// No continuous configured-digest range is published yet.
		case err != nil:
			return publicquery.StatusSnapshot{}, fmt.Errorf("read UserOperation status coverage: %w", err)
		default:
			covered, parseErr := parseDecimalUint64(coverage.SnapshotNumber)
			if parseErr != nil || len(coverage.SnapshotHash) != common.HashLength {
				return publicquery.StatusSnapshot{}, errors.New("stored UserOperation status coverage is invalid")
			}
			if row.ContiguousRangeEnd.Valid && covered >= snapshot.IndexedBlock {
				snapshot.Completeness.UserOperations = gen.StageStateComplete
			}
		}
	}

	indexedKnown := row.ContiguousRangeEnd.Valid
	latestKnown := false
	runtimeConsistent := true
	if runtimeStatus != nil {
		runtime, exists, err := runtimeStatus(ctx)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("read durable sync runtime status: %w", err)
		}
		if exists && runtime.LatestKnown {
			snapshot.LatestBlock = runtime.Latest
			latestKnown = true
		}
		runtimeConsistent = exists && runtime.LatestKnown &&
			runtime.IndexedKnown == indexedKnown &&
			(!indexedKnown || runtime.Indexed == snapshot.IndexedBlock) &&
			runtime.HighestCoveredKnown == snapshot.HighestCoveredKnown &&
			(!snapshot.HighestCoveredKnown || runtime.HighestCovered == snapshot.HighestCoveredBlock)
		if !runtime.Ready || !runtime.BackfillComplete {
			runtimeConsistent = false
		}
	} else if latestBlock != nil {
		latest, err := latestBlock(ctx)
		if err != nil {
			return publicquery.StatusSnapshot{}, fmt.Errorf("read upstream latest block: %w", err)
		}
		snapshot.LatestBlock = latest
		latestKnown = true
	}
	snapshot.BackfillComplete = configured && latestKnown && snapshot.LatestBlock >= snapshot.CoverageStart &&
		indexedKnown && snapshot.IndexedBlock >= snapshot.LatestBlock
	snapshot.CoreReady = snapshot.BackfillComplete && runtimeConsistent
	if !snapshot.CoreReady {
		snapshot.Completeness.Core = gen.StageStatePending
	}
	return snapshot, nil
}

func (r *PostgresReader) Blocks(ctx context.Context, encodedCursor string, limit int) ([]gen.Block, string, error) {
	if limit <= 0 || limit > 100 {
		return nil, "", fmt.Errorf("block limit %d is outside 1..100", limit)
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", fmt.Errorf("begin stable block query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)

	var snapshot blockCursor
	if encodedCursor == "" {
		snapshot, err = r.currentBlockCursor(ctx, tx)
		if err != nil {
			return nil, "", err
		}
	} else {
		if err := publicquery.DecodeCursor(encodedCursor, &snapshot); err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
		}
		if err := r.validateBlockCursor(ctx, tx, snapshot); err != nil {
			return nil, "", err
		}
	}

	chain := r.chainNumeric
	queries := dbgen.New(r.db).WithTx(tx)
	var rows []dbgen.QueryListBlocksFirstRow
	if encodedCursor == "" {
		rows, err = queries.QueryListBlocksFirst(ctx, chain, dbaccess.NumericFromUint64(snapshot.SnapshotNumber), int32(limit+1))
	} else {
		var page []dbgen.QueryListBlocksRow
		page, err = queries.QueryListBlocks(ctx, chain, dbaccess.NumericFromUint64(snapshot.BeforeNumber), int32(limit+1))
		rows = make([]dbgen.QueryListBlocksFirstRow, len(page))
		for index, row := range page {
			rows[index] = dbgen.QueryListBlocksFirstRow(row)
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("query canonical block page: %w", err)
	}
	records := make([]blockRecord, 0, len(rows))
	for _, row := range rows {
		record, err := r.decodeBlock(row, true)
		if err != nil {
			return nil, "", err
		}
		records = append(records, record)
	}

	models := make([]gen.Block, len(records))
	for i := range records {
		models[i] = records[i].Model
	}
	if err := r.consensusSlots(ctx, tx, models); err != nil {
		return nil, "", err
	}
	for i := range records {
		records[i].Model = models[i]
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", err
	}

	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	items := make([]gen.Block, len(records))
	for index := range records {
		items[index] = records[index].Model
	}
	if !hasMore || len(records) == 0 {
		return items, "", nil
	}
	last := records[len(records)-1]
	next, err := publicquery.EncodeCursor(blockCursor{
		ChainID:        r.chainID,
		SnapshotNumber: snapshot.SnapshotNumber,
		SnapshotHash:   snapshot.SnapshotHash,
		BeforeNumber:   last.Number,
		BeforeHash:     last.Hash.String(),
	})
	if err != nil {
		return nil, "", fmt.Errorf("encode block cursor: %w", err)
	}
	return items, next, nil
}

func (r *PostgresReader) Block(ctx context.Context, identifier string) (gen.Block, error) {
	chain := r.chainNumeric
	queries := dbgen.New(r.db)
	var stored dbgen.QueryListBlocksFirstRow
	forceCanonical := true
	if hash, isHash, err := parseHashIdentifier(identifier); err != nil {
		return gen.Block{}, err
	} else if isHash {
		row, err := queries.QueryBlockByHash(ctx, chain, hash.Bytes())
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.Block{}, publicquery.ErrNotFound
		}
		if err != nil {
			return gen.Block{}, fmt.Errorf("query block by hash: %w", err)
		}
		stored = dbgen.QueryListBlocksFirstRow(row)
		forceCanonical = false
	} else {
		height, err := parseBlockNumber(identifier)
		if err != nil {
			return gen.Block{}, err
		}
		row, err := queries.QueryBlockByNumber(ctx, chain, dbaccess.NumericFromUint64(height))
		if errors.Is(err, pgx.ErrNoRows) {
			return gen.Block{}, publicquery.ErrNotFound
		}
		if err != nil {
			return gen.Block{}, fmt.Errorf("query block by number: %w", err)
		}
		stored = dbgen.QueryListBlocksFirstRow(row)
	}
	record, err := r.decodeBlock(stored, forceCanonical)
	if err != nil {
		return gen.Block{}, err
	}
	models := []gen.Block{record.Model}
	if err := r.consensusSlots(ctx, r.db, models); err != nil {
		return gen.Block{}, err
	}
	return models[0], nil
}

func (r *PostgresReader) Transaction(ctx context.Context, value string) (gen.Transaction, error) {
	hash, err := ethrpc.ParseHash(value)
	if err != nil {
		return gen.Transaction{}, fmt.Errorf("invalid transaction hash: %w", err)
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return gen.Transaction{}, fmt.Errorf("begin stable transaction query: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return gen.Transaction{}, err
	}
	chain := r.chainNumeric
	row, err := dbgen.New(r.db).WithTx(tx).QueryTransactionByHash(ctx, chain, hash.Bytes())
	if errors.Is(err, pgx.ErrNoRows) {
		return gen.Transaction{}, publicquery.ErrNotFound
	}
	if err != nil {
		return gen.Transaction{}, fmt.Errorf("query transaction: %w", err)
	}
	record, err := r.decodeTransaction(dbgen.ListBlockTransactionsRow(row), snapshot.SnapshotNumber)
	if err != nil {
		return gen.Transaction{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return gen.Transaction{}, fmt.Errorf("commit stable transaction query: %w", err)
	}
	return record.Model, nil
}

// Address state cannot be derived correctly from value transfers alone. Until
// a fixed-block state adapter or indexed state table is wired, returning an
// empty balance/nonce would be a correctness bug.
func (r *PostgresReader) Address(_ context.Context, value string) (gen.AddressSummary, error) {
	if _, err := ethrpc.ParseAddress(value); err != nil {
		return gen.AddressSummary{}, fmt.Errorf("invalid address: %w", err)
	}
	return gen.AddressSummary{}, fmt.Errorf("%w: address balance, nonce, and code state are not indexed", publicquery.ErrUnavailable)
}

func (r *PostgresReader) Search(ctx context.Context, value, encodedCursor string, limit int) ([]gen.SearchResult, string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, "", errors.New("search query is empty")
	}
	if limit <= 0 || limit > 100 {
		return nil, "", fmt.Errorf("search limit %d is outside 1..100", limit)
	}
	searchValue := value
	if externalNameQuery(value) {
		normalized, err := ensip15.Shared().Normalize(value)
		if err != nil {
			return nil, "", publicquery.ErrInvalidInput
		}
		searchValue = normalized
	}
	return r.search(ctx, value, searchValue, encodedCursor, limit)
}

type userOperationSearchSnapshot struct {
	available bool
	end       uint64
	hash      string
}

func (r *PostgresReader) search(
	ctx context.Context,
	value, searchValue, encodedCursor string,
	limit int,
) ([]gen.SearchResult, string, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", fmt.Errorf("begin stable search: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return nil, "", err
	}
	catalog, err := dbgen.New(tx).GetCurrentSearchGeneration(ctx, r.chainNumeric)
	if err != nil {
		return nil, "", fmt.Errorf("read search catalog generation: %w", err)
	}
	generation, minGeneration := catalog.Generation, catalog.MinGeneration
	if minGeneration < 0 || minGeneration > generation {
		return nil, "", errors.New("search catalog generation is invalid")
	}
	userOperations := userOperationSearchSnapshot{}
	if encodedCursor == "" {
		userOperations, err = r.currentSearchUserOperationSnapshot(ctx, tx)
		if err != nil {
			return nil, "", err
		}
	}
	var nameFence, namePolicy string
	var namesValidUntil int64
	if r.namePolicy != (common.Hash{}) {
		namePolicy = r.namePolicy.Hex()
		fence, e := dbgen.New(tx).ReadENSDirectoryFence(ctx, r.chainNumeric, r.namePolicy.Bytes())
		if e != nil {
			return nil, "", e
		}
		head, e := dbaccess.NumericText(fence.Head)
		if e != nil {
			return nil, "", e
		}
		nameFence = strconv.FormatInt(fence.Version, 10) + "/" + head.String
		if fence.ValidUntil.Valid {
			namesValidUntil = fence.ValidUntil.Time.UnixNano()
		}
	}
	var boundary *searchCursor
	if encodedCursor != "" {
		var decoded searchCursor
		if err := publicquery.DecodeCursor(encodedCursor, &decoded); err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
		}
		if decoded.NamePolicy != namePolicy || decoded.NameFence != nameFence || (decoded.NamesValidUntil > 0 && time.Now().UnixNano() >= decoded.NamesValidUntil) {
			return nil, "", fmt.Errorf("%w: name snapshot changed", ErrInvalidCursor)
		}
		namesValidUntil = decoded.NamesValidUntil
		if err := r.validateSearchCursor(ctx, tx, decoded, value); err != nil {
			return nil, "", err
		}
		snapshot.SnapshotNumber, snapshot.SnapshotHash = decoded.SnapshotNumber, decoded.SnapshotHash
		generation = decoded.Generation
		userOperations = userOperationSearchSnapshot{
			available: decoded.UserOperationSnapshot,
			end:       decoded.UserOperationSnapshotEnd,
			hash:      decoded.UserOperationSnapshotHash,
		}
		boundary = &decoded
	}
	var results []gen.SearchResult
	hash, isHash, parseErr := parseHashIdentifier(value)
	if parseErr != nil {
		return nil, "", parseErr
	} else if isHash {
		results, err = r.searchHash(ctx, tx, hash, generation, limit+1, userOperations)
	} else if _, addressErr := ethrpc.ParseAddress(value); addressErr == nil {
		results, err = r.searchText(
			ctx, tx, searchValue, snapshot.SnapshotNumber, generation, boundary, limit+2,
		)
	} else if height, blockParseErr := parseBlockNumber(value); blockParseErr == nil {
		results, err = r.searchBlockNumber(ctx, tx, height, generation)
	} else {
		results, err = r.searchText(
			ctx, tx, searchValue, snapshot.SnapshotNumber, generation, boundary, limit+2,
		)
	}
	if err != nil {
		return nil, "", err
	}
	if address, parseErr := ethrpc.ParseAddress(value); parseErr == nil {
		checksummed := address.Hex()
		extra := gen.SearchResult{Kind: gen.SearchResultKindAddress, Key: checksummed, Label: checksummed, Rank: 50}
		catalogHasAddress := false
		for _, result := range results {
			if strings.EqualFold(result.Key, checksummed) {
				catalogHasAddress = true
				break
			}
		}
		if !catalogHasAddress && (boundary == nil || afterSearchBoundary(extra, *boundary)) {
			results = mergeSearchResults(results, extra, limit+2)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", fmt.Errorf("commit stable search: %w", err)
	}
	if boundary != nil {
		filtered := results[:0]
		for _, result := range results {
			if afterSearchBoundary(result, *boundary) {
				filtered = append(filtered, result)
			}
		}
		results = filtered
	}
	hasMore := len(results) > limit
	if hasMore {
		results = results[:limit]
	}
	if !hasMore || len(results) == 0 {
		return results, "", nil
	}
	last := results[len(results)-1]
	next, err := publicquery.EncodeCursor(searchCursor{
		ChainID: r.chainID, SnapshotNumber: snapshot.SnapshotNumber, SnapshotHash: snapshot.SnapshotHash,
		Generation: generation, Query: strings.ToLower(value),
		UserOperationDigest: func() string {
			if r.userOperations {
				return hex.EncodeToString(r.userOperationDigest)
			}
			return ""
		}(),
		UserOperationSnapshot:     userOperations.available,
		UserOperationSnapshotEnd:  userOperations.end,
		UserOperationSnapshotHash: userOperations.hash,
		NamePolicy:                namePolicy, NameFence: nameFence, NamesValidUntil: namesValidUntil,
		AfterRank: last.Rank, AfterKind: string(last.Kind), AfterKey: canonicalSearchBoundaryKey(last.Key),
	})
	if err != nil {
		return nil, "", fmt.Errorf("encode search cursor: %w", err)
	}
	return results, next, nil
}

func (r *PostgresReader) currentSearchUserOperationSnapshot(
	ctx context.Context,
	tx pgx.Tx,
) (userOperationSearchSnapshot, error) {
	if !r.userOperations {
		return userOperationSearchSnapshot{}, nil
	}
	snapshot, err := r.currentUserOperationSnapshot(ctx, tx)
	if errors.Is(err, publicquery.ErrNotReady) {
		return userOperationSearchSnapshot{}, nil
	}
	if err != nil {
		return userOperationSearchSnapshot{}, err
	}
	return userOperationSearchSnapshot{
		available: true,
		end:       snapshot.SnapshotNumber,
		hash:      snapshot.SnapshotHash,
	}, nil
}

func externalNameQuery(value string) bool {
	value = strings.TrimSpace(value)
	return len(value) >= 3 && len(value) <= 255 && strings.Contains(value, ".") &&
		!strings.ContainsAny(value, "\x00\r\n\t /\\")
}

func normalizeOptionalStage(state gen.StageState) (gen.StageState, error) {
	if state == "" {
		return gen.StageStateUnavailable, nil
	}
	if !state.Valid() {
		return "", fmt.Errorf("optional stage state %q is invalid", state)
	}
	return state, nil
}

func currentStageCompleteness(indexed bool, state *string) (gen.StageState, error) {
	if !indexed || state == nil {
		return gen.StageStatePending, nil
	}
	result := gen.StageState(*state)
	switch result {
	case gen.StageStateComplete, gen.StageStateUnavailable, gen.StageStateFailed:
		return result, nil
	default:
		return "", fmt.Errorf("published stage state %q is invalid", *state)
	}
}

func storedHeight(value pgtype.Numeric) (uint64, error) {
	text, err := dbaccess.NumericText(value)
	if err != nil {
		return 0, err
	}
	return parseDecimalUint64(text.String)
}

func parseDecimalUint64(value string) (uint64, error) {
	number, err := decimal.ParseUint64(value)
	if err == strconv.ErrSyntax {
		return 0, fmt.Errorf("invalid canonical decimal quantity %q", value)
	}
	return number, err
}

func parseBlockNumber(value string) (uint64, error) {
	if strings.HasPrefix(value, "0x") {
		if len(value) == 2 {
			return 0, errors.New("hex block number has no digits")
		}
		return strconv.ParseUint(value[2:], 16, 64)
	}
	return strconv.ParseUint(value, 10, 64)
}

func parseHashIdentifier(value string) (common.Hash, bool, error) {
	if len(value) != 66 {
		return common.Hash{}, false, nil
	}
	hash, err := ethrpc.ParseHash(value)
	if err != nil {
		return common.Hash{}, false, fmt.Errorf("invalid hash identifier: %w", err)
	}
	return hash, true, nil
}

func decodeHashBytes(value []byte) (common.Hash, error) {
	if len(value) != common.HashLength {
		return common.Hash{}, fmt.Errorf("database hash has %d bytes, expected 32", len(value))
	}
	return common.BytesToHash(value), nil
}

func (r *PostgresReader) currentCompleteness() gen.Completeness {
	if r.syncCapabilities != nil {
		return r.syncCapabilities(r.completeness)
	}
	return r.completeness
}
