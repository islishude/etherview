package query

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ensread"
	"sort"
	"strings"

	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
)

type blockCursor struct {
	ChainID        string `json:"chain_id"`
	SnapshotNumber uint64 `json:"snapshot_number"`
	SnapshotHash   string `json:"snapshot_hash"`
	BeforeNumber   uint64 `json:"before_number"`
	BeforeHash     string `json:"before_hash"`
}

type searchCursor struct {
	NamePolicy                string `json:"name_policy,omitempty"`
	NameFence                 string `json:"name_fence,omitempty"`
	NamesValidUntil           int64  `json:"names_valid_until,omitempty"`
	ChainID                   string `json:"chain_id"`
	SnapshotNumber            uint64 `json:"snapshot_number"`
	SnapshotHash              string `json:"snapshot_hash"`
	Generation                int64  `json:"generation"`
	Query                     string `json:"query"`
	UserOperationDigest       string `json:"user_operation_digest,omitempty"`
	UserOperationSnapshot     bool   `json:"user_operation_snapshot,omitempty"`
	UserOperationSnapshotEnd  uint64 `json:"user_operation_snapshot_end,omitempty"`
	UserOperationSnapshotHash string `json:"user_operation_snapshot_hash,omitempty"`
	AfterRank                 int    `json:"after_rank"`
	AfterKind                 string `json:"after_kind"`
	AfterKey                  string `json:"after_key"`
}

func (r *PostgresReader) currentBlockCursor(ctx context.Context, tx pgx.Tx) (blockCursor, error) {
	tip, err := dbgen.New(tx).GetCurrentQueryTip(ctx, r.chainNumeric)
	if err != nil {
		if err == pgx.ErrNoRows {
			return blockCursor{}, httpUnavailableNotReady()
		}
		return blockCursor{}, fmt.Errorf("query canonical cursor snapshot: %w", err)
	}
	number, err := parseDecimalUint64(tip.CanonicalNumber)
	if err != nil {
		return blockCursor{}, fmt.Errorf("decode cursor snapshot number: %w", err)
	}
	hash, err := decodeHashBytes(tip.BlockHash)
	if err != nil {
		return blockCursor{}, err
	}
	return blockCursor{
		ChainID: r.chainID, SnapshotNumber: number, SnapshotHash: hash.String(),
		BeforeNumber: number, BeforeHash: hash.String(),
	}, nil
}

func (r *PostgresReader) validateBlockCursor(ctx context.Context, tx pgx.Tx, cursor blockCursor) error {
	if cursor.ChainID != r.chainID || cursor.BeforeNumber > cursor.SnapshotNumber {
		return fmt.Errorf("%w: cursor chain or ordering is invalid", ErrInvalidCursor)
	}
	snapshotHash, err := ethrpc.ParseHash(cursor.SnapshotHash)
	if err != nil {
		return fmt.Errorf("%w: invalid snapshot hash", ErrInvalidCursor)
	}
	beforeHash, err := ethrpc.ParseHash(cursor.BeforeHash)
	if err != nil {
		return fmt.Errorf("%w: invalid boundary hash", ErrInvalidCursor)
	}
	valid, err := dbgen.New(tx).ValidateBlockCursor(ctx, dbgen.ValidateBlockCursorParams{
		ChainID:        r.chainNumeric,
		SnapshotNumber: dbaccess.NumericFromUint64(cursor.SnapshotNumber), SnapshotHash: snapshotHash.Bytes(),
		BoundaryNumber: dbaccess.NumericFromUint64(cursor.BeforeNumber), BoundaryHash: beforeHash.Bytes(),
	})
	if err != nil {
		return fmt.Errorf("validate block cursor: %w", err)
	}
	if valid == nil {
		return errors.New("validate block cursor: invalid stored query value")
	}
	if !*valid {
		return fmt.Errorf("%w: canonical branch changed", ErrInvalidCursor)
	}
	return nil
}

func (r *PostgresReader) searchHash(
	ctx context.Context,
	queryer searchQueryer,
	hash common.Hash,
	generation int64,
	limit int,
	userOperations userOperationSearchSnapshot,
) ([]gen.SearchResult, error) {
	rows, err := dbgen.New(queryer).QuerySearchHash(ctx, dbgen.QuerySearchHashParams{
		ChainID: r.chainNumeric, Hash: hash.Bytes(), ValidFromGeneration: generation, Limit: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("search hash: %w", err)
	}

	results := make([]gen.SearchResult, 0, 2)
	for _, row := range rows {
		if row.Rank > int64(^uint(0)>>1) || row.Rank < -int64(^uint(0)>>1)-1 {
			return nil, errors.New("search rank exceeds API integer range")
		}
		if row.Label == "" || len(row.Label) > 4096 {
			return nil, errors.New("database returned an invalid search label")
		}
		resultKind := gen.SearchResultKind(row.Kind)
		if resultKind != gen.SearchResultKindBlock && resultKind != gen.SearchResultKindTransaction {
			return nil, fmt.Errorf("database returned unsupported core search kind %q", row.Kind)
		}
		parsedKey, err := ethrpc.ParseHash(row.Key)
		if err != nil {
			return nil, fmt.Errorf("database returned invalid search key: %w", err)
		}
		canonical := row.Canonical
		results = append(results, gen.SearchResult{
			Kind: resultKind, Key: strings.ToLower(parsedKey.String()), Label: row.Label,
			Rank: int(row.Rank), Canonical: &canonical,
		})
	}

	if r.userOperations && userOperations.available {
		op, err := dbgen.New(queryer).ERC4337SearchUserOperation(ctx, dbgen.ERC4337SearchUserOperationParams{
			ChainID: r.chainNumeric, ConfigurationDigest: r.userOperationDigest,
			UserOpHash: hash[:], SnapshotNumber: dbaccess.NumericFromUint64(userOperations.end),
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("search UserOperation hash: %w", err)
		}
		if err == nil {
			if len(op.UserOpHash) != common.HashLength || len(op.Sender) != common.AddressLength || common.BytesToHash(op.UserOpHash) != hash {
				return nil, errors.New("UserOperation hash search returned an invalid identity")
			}
			canonical := true
			results = mergeSearchResults(results, gen.SearchResult{
				Kind:  gen.SearchResultKindUserOperation,
				Key:   strings.ToLower(hash.Hex()),
				Label: "UserOperation · " + common.BytesToAddress(op.Sender).Hex(),
				Rank:  95, Canonical: &canonical,
			}, limit)
		}
	}
	return results, nil
}

func (r *PostgresReader) searchBlockNumber(
	ctx context.Context,
	queryer searchQueryer,
	height uint64,
	generation int64,
) ([]gen.SearchResult, error) {
	row, err := dbgen.New(queryer).QuerySearchBlockNumber(ctx, r.chainNumeric, dbaccess.NumericFromUint64(height), generation)
	if err == pgx.ErrNoRows {
		return []gen.SearchResult{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("search block number: %w", err)
	}
	if row.ResultLabel == nil {
		return nil, errors.New("search block number: invalid stored query value")
	}
	label, rank := *row.ResultLabel, row.Rank
	if rank > int64(^uint(0)>>1) || rank < -int64(^uint(0)>>1)-1 {
		return nil, errors.New("search rank exceeds API integer range")
	}
	if label == "" || len(label) > 4096 {
		return nil, errors.New("database returned an invalid search label")
	}
	number, err := parseDecimalUint64(row.CanonicalNumber)
	if err != nil || number != height {
		return nil, errors.New("block number search returned an inconsistent height")
	}
	hash, err := decodeHashBytes(row.BlockHash)
	if err != nil {
		return nil, err
	}
	canonical := true
	return []gen.SearchResult{{
		Kind: gen.SearchResultKindBlock,
		Key:  strings.ToLower(hash.String()), Label: label,
		Rank: int(rank), Canonical: &canonical,
	}}, nil
}

func (r *PostgresReader) searchText(
	ctx context.Context,
	queryer searchQueryer,
	value string,
	snapshotNumber uint64,
	generation int64,
	boundary *searchCursor,
	limit int,
) ([]gen.SearchResult, error) {
	hasBoundary, afterRank, afterKind, afterKey := false, 0, "", ""
	if boundary != nil {
		hasBoundary, afterRank, afterKind, afterKey = true, boundary.AfterRank, boundary.AfterKind,
			canonicalSearchBoundaryKey(boundary.AfterKey)
	}
	rows, err := dbgen.New(queryer).QuerySearchText(ctx, dbgen.QuerySearchTextParams{
		ChainID: r.chainNumeric, SearchTerm: strings.ToLower(value), MaxBlockNumber: dbaccess.NumericFromUint64(snapshotNumber),
		ValidFromGeneration: generation, HasCursor: hasBoundary, MaxRank: int64(afterRank),
		MinKind: afterKind, MinKey: afterKey, Limit: int32(limit), NamePolicy: r.namePolicy.Bytes(),
	})
	if err != nil {
		return nil, fmt.Errorf("search indexed names and labels: %w", err)
	}

	results := make([]gen.SearchResult, 0, limit)
	for _, storedRow := range rows {
		if storedRow.Kind == nil || storedRow.Label == nil {
			return nil, errors.New("scan indexed search result: invalid stored query value")
		}
		canonical := pgtype.Bool{Bool: storedRow.Canonical, Valid: storedRow.CanonicalKnown}
		result, err := normalizeSearchResult(*storedRow.Kind, storedRow.Key, *storedRow.Label, storedRow.Rank, canonical)
		if err != nil {
			return nil, err
		}
		if result.Kind == gen.SearchResultKindName {
			detail, err := ensread.ReadDetail(ctx, dbgen.New(queryer), r.chainID, r.namePolicy, storedRow.Key, storedRow.NameProfilePublicationID, storedRow.NamePublicationID)
			if err != nil {
				return nil, err
			}
			raw, _ := json.Marshal(detail)
			var public gen.NameDetail
			if err = json.Unmarshal(raw, &public); err != nil {
				return nil, err
			}
			result.NameDetails = &public
		}
		results = append(results, result)
	}

	return results, nil
}

type searchQueryer = dbgen.DBTX

func (r *PostgresReader) validateSearchCursor(ctx context.Context, tx pgx.Tx, cursor searchCursor, query string) error {
	expectedUserOperationDigest := ""
	if r.userOperations {
		expectedUserOperationDigest = hex.EncodeToString(r.userOperationDigest)
	}
	if cursor.ChainID != r.chainID || cursor.Query != strings.ToLower(query) || cursor.Generation < 0 ||
		cursor.UserOperationDigest != expectedUserOperationDigest ||
		cursor.AfterKind == "" || cursor.AfterKey == "" {
		return fmt.Errorf("%w: search cursor identity is invalid", ErrInvalidCursor)
	}

	hash, err := ethrpc.ParseHash(cursor.SnapshotHash)
	if err != nil {
		return fmt.Errorf("%w: search cursor hash is invalid", ErrInvalidCursor)
	}
	valid, err := dbgen.New(tx).ValidateSearchCursor(ctx, dbgen.ValidateSearchCursorParams{
		ChainID: r.chainNumeric, Number: dbaccess.NumericFromUint64(cursor.SnapshotNumber),
		BlockHash: hash.Bytes(), MinGeneration: cursor.Generation,
	})
	if err != nil {
		return fmt.Errorf("validate search cursor: %w", err)
	}
	if valid == nil {
		return errors.New("validate search cursor: invalid stored query value")
	}
	if !*valid {
		return fmt.Errorf("%w: canonical branch changed", ErrInvalidCursor)
	}
	if cursor.UserOperationSnapshot {
		if !r.userOperations || cursor.UserOperationSnapshotEnd < r.userOperationStart {
			return fmt.Errorf("%w: UserOperation snapshot identity is invalid", ErrInvalidCursor)
		}
		userOperationHash, err := ethrpc.ParseHash(cursor.UserOperationSnapshotHash)
		if err != nil {
			return fmt.Errorf("%w: UserOperation snapshot hash is invalid", ErrInvalidCursor)
		}
		covered, err := dbgen.New(tx).ERC4337ValidateSnapshot(ctx, dbgen.ERC4337ValidateSnapshotParams{
			IndexStart:     dbaccess.NumericFromUint64(r.userOperationStart),
			SnapshotNumber: dbaccess.NumericFromUint64(cursor.UserOperationSnapshotEnd),
			SnapshotHash:   userOperationHash[:], ChainID: r.chainNumeric, ConfigurationDigest: r.userOperationDigest,
		})
		if err != nil {
			return fmt.Errorf("validate search UserOperation snapshot: %w", err)
		}
		if !covered {
			return fmt.Errorf("%w: UserOperation coverage changed", ErrInvalidCursor)
		}
	} else if cursor.UserOperationSnapshotEnd != 0 || cursor.UserOperationSnapshotHash != "" {
		return fmt.Errorf("%w: unexpected UserOperation snapshot identity", ErrInvalidCursor)
	}
	return nil
}

func afterSearchBoundary(result gen.SearchResult, cursor searchCursor) bool {
	if result.Rank != cursor.AfterRank {
		return result.Rank < cursor.AfterRank
	}
	if string(result.Kind) != cursor.AfterKind {
		return string(result.Kind) > cursor.AfterKind
	}
	return canonicalSearchBoundaryKey(result.Key) > canonicalSearchBoundaryKey(cursor.AfterKey)
}

// Search documents use normalized external identities for deterministic SQL
// ordering, while address keys are rendered in EIP-55 form at the API boundary.
// Cursors must compare the normalized identity or checksum casing can reorder
// two otherwise adjacent address results and make a later page skip one.
func canonicalSearchBoundaryKey(value string) string {
	return strings.ToLower(value)
}

func normalizeSearchResult(
	kind, key, label string,
	rank int64,
	canonical pgtype.Bool,
) (gen.SearchResult, error) {
	if label == "" || len(label) > 4096 {
		return gen.SearchResult{}, errors.New("database returned an invalid search label")
	}
	if rank > int64(^uint(0)>>1) || rank < -int64(^uint(0)>>1)-1 {
		return gen.SearchResult{}, errors.New("search rank exceeds API integer range")
	}
	resultKind := gen.SearchResultKind(kind)
	if !resultKind.Valid() || resultKind == gen.SearchResultKindLabel || resultKind == gen.SearchResultKindNft {
		return gen.SearchResult{}, fmt.Errorf("database returned unsupported indexed search kind %q", kind)
	}
	switch resultKind {
	case gen.SearchResultKindAddress, gen.SearchResultKindContract, gen.SearchResultKindToken:
		address, err := ethrpc.ParseAddress(key)
		if err != nil {
			return gen.SearchResult{}, fmt.Errorf("database returned invalid search address: %w", err)
		}
		key = address.Hex()
	case gen.SearchResultKindBlock:
		if hash, err := ethrpc.ParseHash(key); err == nil {
			key = strings.ToLower(hash.String())
		} else if _, parseErr := decimal.ParseUint64(key); parseErr != nil {
			return gen.SearchResult{}, errors.New("database returned invalid block search key")
		}
	case gen.SearchResultKindTransaction, gen.SearchResultKindUserOperation:
		hash, err := ethrpc.ParseHash(key)
		if err != nil {
			return gen.SearchResult{}, fmt.Errorf("database returned invalid transaction search key: %w", err)
		}
		key = strings.ToLower(hash.String())
	}
	result := gen.SearchResult{Kind: resultKind, Key: key, Label: label, Rank: int(rank)}

	if canonical.Valid {
		value := canonical.Bool
		result.Canonical = &value
	}
	return result, nil
}

func mergeSearchResults(results []gen.SearchResult, extra gen.SearchResult, limit int) []gen.SearchResult {
	for _, result := range results {
		if result.Kind == extra.Kind && strings.EqualFold(result.Key, extra.Key) {
			return results
		}
	}
	results = append(results, extra)
	sort.SliceStable(results, func(left, right int) bool {
		if results[left].Rank != results[right].Rank {
			return results[left].Rank > results[right].Rank
		}
		if results[left].Kind != results[right].Kind {
			return results[left].Kind < results[right].Kind
		}
		return canonicalSearchBoundaryKey(results[left].Key) < canonicalSearchBoundaryKey(results[right].Key)
	})
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

func httpUnavailableNotReady() error {
	// Kept in this file to make the cursor path's empty-database behavior
	// explicit without treating an empty chain as a missing block.
	return fmt.Errorf("%w: canonical index is empty", publicquery.ErrNotReady)
}
