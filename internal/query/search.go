package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/adraffy/go-ens-normalize/ensip15"
	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/apiops"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ensread"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
)

func (r *PostgresReader) Search(ctx context.Context, value string, limit int) ([]gen.SearchResult, error) {
	value = strings.TrimSpace(value)
	if value == "" || limit < 1 || limit > apiops.MaxSearchSuggestions {
		return nil, publicquery.ErrInvalidInput
	}
	if len(value) >= 3 && len(value) <= 255 && strings.Contains(value, ".") && !strings.ContainsAny(value, "\x00\r\n\t /\\") {
		normalized, err := ensip15.Shared().Normalize(value)
		if err != nil {
			return nil, publicquery.ErrInvalidInput
		}
		value = normalized
	}

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin search: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	tip, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return nil, err
	}
	q := dbgen.New(tx)
	var results []gen.SearchResult
	// A low-valued address or hash can also parse as a hexadecimal height.
	if hash, parseErr := ethrpc.ParseHash(value); parseErr == nil {
		results, err = r.searchHash(ctx, q, hash)
		if err == nil && len(results) == 0 && r.userOperationDigest != nil && tip.SnapshotNumber >= r.userOperationStart {
			snapshot, readErr := r.currentUserOperationSnapshot(ctx, tx)
			if readErr != nil {
				return nil, readErr
			}
			if snapshot.SnapshotNumber < tip.SnapshotNumber {
				return nil, publicquery.ErrNotReady
			}
		}
		if err == nil && len(results) == 0 {
			err = r.coreMiss(ctx, q)
		}
	} else if address, parseErr := ethrpc.ParseAddress(value); parseErr == nil {
		results, err = r.searchDirectory(ctx, q, dbgen.QuerySearchDirectoryParams{
			ChainID: r.chainNumeric, Tip: dbaccess.NumericFromUint64(tip.SnapshotNumber),
			Address: address.Bytes(), Term: strings.ToLower(address.Hex()), ResultLimit: apiops.MaxSearchSuggestions,
		})
		if err == nil && len(results) == 0 {
			results = append(results, gen.SearchResult{
				Kind: gen.SearchResultKindAddress, Key: address.Hex(), Label: address.Hex(),
				Source: gen.SearchResultSourceAddress, Rank: 50,
			})
		}
	} else if height, parseErr := parseBlockNumber(value); parseErr == nil {
		row, readErr := q.QuerySearchBlockNumber(ctx, r.chainNumeric, dbaccess.NumericFromUint64(height))
		if errors.Is(readErr, pgx.ErrNoRows) {
			results = []gen.SearchResult{}
			err = r.coreMiss(ctx, q)
		} else if readErr != nil {
			return nil, fmt.Errorf("search block number: %w", readErr)
		} else {
			results = []gen.SearchResult{coreSearchResult(gen.SearchResultKindBlock, common.BytesToHash(row.BlockHash).Hex(), strconv.FormatUint(height, 10), row.Label, true)}
		}
	} else {
		results, err = r.searchDirectory(ctx, q, dbgen.QuerySearchDirectoryParams{
			ChainID: r.chainNumeric, Tip: dbaccess.NumericFromUint64(tip.SnapshotNumber),
			NamePolicy: r.namePolicy.Bytes(), Term: strings.ToLower(value),
			CandidateLimit: apiops.MaxSearchSuggestions, ResultLimit: int32(limit),
		})
	}
	if err != nil && !errors.Is(err, publicquery.ErrNotFound) {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit search: %w", err)
	}
	return results, nil
}

func coreSearchResult(kind gen.SearchResultKind, key, height, label string, canonical bool) gen.SearchResult {
	result := gen.SearchResult{Kind: kind, Key: key, Label: label, Canonical: &canonical, Source: gen.SearchResultSourceCore}
	switch {
	case label != "":
		result.Rank, result.Source = 110, gen.SearchResultSourceOperatorLabel
	case kind == gen.SearchResultKindBlock:
		result.Rank, result.Label = 100, "Block #"+height
	default:
		result.Rank, result.Label = 90, "Transaction "+key
	}
	return result
}

func (r *PostgresReader) searchHash(ctx context.Context, q *dbgen.Queries, hash common.Hash) ([]gen.SearchResult, error) {
	rows, err := q.QuerySearchHash(ctx, r.chainNumeric, hash[:])
	if err != nil {
		return nil, fmt.Errorf("search hash: %w", err)
	}
	results := make([]gen.SearchResult, 0, 3)
	for _, row := range rows {
		results = append(results, coreSearchResult(gen.SearchResultKind(row.Kind), hash.Hex(), row.Height, row.Label, row.Canonical))
	}
	// Positive identity needs only the containing bundle's publication.
	if r.userOperationDigest != nil {
		op, err := q.ERC4337SearchUserOperation(ctx, r.chainNumeric, r.userOperationDigest, hash[:])
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("search UserOperation: %w", err)
		}
		if err == nil {
			canonical := true
			results = append(results, gen.SearchResult{
				Kind: gen.SearchResultKindUserOperation, Key: hash.Hex(), Source: gen.SearchResultSourceUserOperation,
				Label: "UserOperation · " + common.BytesToAddress(op.Sender).Hex(), Rank: 95, Canonical: &canonical,
			})
		}
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Rank == results[j].Rank {
			return results[i].Kind < results[j].Kind
		}
		return results[i].Rank > results[j].Rank
	})
	return results, nil
}

func (r *PostgresReader) searchDirectory(ctx context.Context, q *dbgen.Queries, params dbgen.QuerySearchDirectoryParams) ([]gen.SearchResult, error) {
	rows, err := q.QuerySearchDirectory(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("search directory: %w", err)
	}
	results := make([]gen.SearchResult, 0, len(rows))
	for _, row := range rows {
		item := gen.SearchResult{Kind: gen.SearchResultKind(row.Kind), Key: row.Key, Label: row.Label, Rank: int(row.Rank), Source: gen.SearchResultSource(row.Source)}
		if item.Source == gen.SearchResultSourceEns || item.Source == gen.SearchResultSourceTokenMetadata {
			canonical := true
			item.Canonical = &canonical
		}
		switch item.Kind {
		case gen.SearchResultKindAddress, gen.SearchResultKindContract, gen.SearchResultKindToken, gen.SearchResultKindNft:
			address, err := ethrpc.ParseAddress(row.Key)
			if err != nil {
				return nil, fmt.Errorf("invalid search address: %w", err)
			}
			item.Key = address.Hex()
		case gen.SearchResultKindBlock:
			if _, err := ethrpc.ParseHash(row.Key); err != nil {
				if _, err := decimal.ParseUint64(row.Key); err != nil {
					return nil, errors.New("invalid block search key")
				}
			}
		case gen.SearchResultKindTransaction:
			if _, err := ethrpc.ParseHash(row.Key); err != nil {
				return nil, fmt.Errorf("invalid transaction search key: %w", err)
			}
		case gen.SearchResultKindName:
			detail, err := ensread.ReadKnownDetail(ctx, q, r.chainNumeric, r.namePolicy, row.Key)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(detail)
			if err != nil {
				return nil, err
			}
			if err = json.Unmarshal(raw, &item.NameDetails); err != nil {
				return nil, err
			}
		}
		results = append(results, item)
	}
	return results, nil
}
