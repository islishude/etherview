package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Bump when the validation or normalized block representation changes.
const bundleRuleVersion = 3

// BindForkSchedule runs before any role starts. Existing prepared ranges
// can only be resumed by a process with the same activation policy.
func (r *PostgresRepository) BindForkSchedule(ctx context.Context, chainID uint64, activation *uint64) error {
	var at pgtype.Numeric
	if activation != nil {
		at = dbaccess.NumericFromUint64(*activation)
	}
	_, err := dbgen.New(r.db).StoreBindForkSchedule(ctx, dbaccess.NumericFromUint64(chainID), at)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: inconsistent chain fork schedule", ErrConflict)
	}
	if err != nil {
		return err
	}
	r.scheduleBound = true
	r.amsterdamTime = activation
	return nil
}

type preparedRange struct {
	refs      []BlockRef
	revisions []int64
}

// PrepareRange validates and durably seals a parent-linked segment. Only
// selection creates canonical positions, history, checkpoints and events.
func (r *PostgresRepository) PrepareRange(ctx context.Context, chainID string, bundles []chainbundle.Bundle) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	_, err = r.prepare(ctx, chainID, bundles)
	return err
}

func (r *PostgresRepository) prepare(ctx context.Context, chainID string, bundles []chainbundle.Bundle) (preparedRange, error) {
	refs, owned, err := validateCanonicalSegment(bundles)
	if err != nil {
		return preparedRange{}, err
	}
	return r.seal(ctx, chainID, refs, owned)
}

// Bound the two retained branches before ownership cloning. Each preparation
// transaction is smaller. Reject oversize blocks before cloning.
const (
	preparationBytes = 16 << 20
	preparationRows  = 16_384
	MaxReorgRawBytes = 128 << 20
	MaxReorgRows     = 100_000
)

func (r *PostgresRepository) prepareReorg(ctx context.Context, chainID string, refs []BlockRef, path []chainbundle.Bundle) (preparedRange, error) {
	result := preparedRange{refs: refs, revisions: make([]int64, 0, len(refs))}
	for start := 0; start < len(refs); {
		var size chainbundle.WorkSize
		end := start
		for end < len(refs) && end-start < 64 {
			next, err := chainbundle.MeasureWork(path[end])
			if err != nil {
				return preparedRange{}, err
			}
			if err := size.Add(next); err != nil {
				return preparedRange{}, err
			}
			if end > start && (size.RawBytes > preparationBytes || size.Rows > preparationRows) {
				break
			}
			end++
		}
		batch, owned, err := validateCanonicalSegment(path[start:end])
		if err != nil {
			return preparedRange{}, err
		}
		if !slices.Equal(batch, refs[start:end]) {
			return preparedRange{}, ErrConflict
		}
		part, err := r.seal(ctx, chainID, batch, owned)
		if err != nil {
			return preparedRange{}, err
		}
		result.revisions = append(result.revisions, part.revisions...)
		start = end
	}
	return result, nil
}

// The unique seal reservation serializes only concurrent preparations of
// the same hash. It has a deferred FK and is invisible until all facts commit.
func (r *PostgresRepository) seal(ctx context.Context, chainID string, refs []BlockRef, owned []chainbundle.Bundle) (preparedRange, error) {
	type input struct {
		Number   string `json:"number"`
		Hash     string `json:"hash"`
		Receipts int    `json:"receipts"`
	}
	rows := make([]input, len(refs))
	for i, ref := range refs {
		if r.scheduleBound {
			if err := chainbundle.ValidateAmsterdam(owned[i].Block.Header(), r.amsterdamTime); err != nil {
				return preparedRange{}, err
			}
		}
		rows[i] = input{decimal(ref.Number), encodeCoreBytes(ref.Hash[:]), len(owned[i].RawReceipts)}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return preparedRange{}, err
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return preparedRange{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	partitions, err := r.ensureBundlePartitionsTx(ctx, tx, refs)
	if err != nil {
		return preparedRange{}, err
	}
	q := dbgen.New(tx)
	inserted, err := q.StoreReserveBundles(ctx, chainID, bundleRuleVersion, payload)
	if err != nil {
		return preparedRange{}, fmt.Errorf("reserve block seals: %w", err)
	}
	fresh := make(map[common.Hash]bool, len(inserted))
	for _, h := range inserted {
		fresh[common.BytesToHash(h)] = true
	}
	pending := make([]chainbundle.Bundle, 0, len(inserted))
	for i, ref := range refs {
		if fresh[ref.Hash] {
			pending = append(pending, owned[i])
			continue
		}
		raw, err := chainbundle.EncodeOwnedStoredBlock(owned[i])
		if err != nil {
			return preparedRange{}, err
		}
		receipts := owned[i].RawReceipts
		if receipts == nil {
			receipts = []json.RawMessage{}
		}
		data, err := json.Marshal(receipts)
		if err != nil {
			return preparedRange{}, err
		}
		old, err := q.StoreCheckBundle(ctx, dbgen.StoreCheckBundleParams{ChainID: chainID, BlockHash: ref.Hash[:], RuleVersion: bundleRuleVersion, Raw: raw, Receipts: data})
		if err != nil {
			return preparedRange{}, err
		}
		if !old.Matches {
			dbaccess.Rollback(ctx, tx)
			err = dbgen.New(r.db).StoreRecordBundleConflict(ctx, dbgen.StoreRecordBundleConflictParams{ChainID: chainID, BlockHash: ref.Hash[:], Revision: old.Revision, Raw: raw, Receipts: data})
			return preparedRange{}, errors.Join(fmt.Errorf("%w: sealed bundle at %d differs", ErrConflict, ref.Number), err)
		}
	}
	if len(pending) > 0 {
		if err := putBundlesTx(ctx, tx, chainID, pending); err != nil {
			return preparedRange{}, err
		}
	}
	first, last := refs[0], refs[len(refs)-1]
	sealed, err := q.StoreSealPreparedRange(ctx, dbgen.StoreSealPreparedRangeParams{
		ChainID: chainID, FirstHeight: decimal(first.Number), LastHeight: decimal(last.Number),
		FirstParent: first.ParentHash[:], LastHash: last.Hash[:], Rows: payload, RuleVersion: bundleRuleVersion,
	})
	if err != nil {
		return preparedRange{}, fmt.Errorf("seal prepared range: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return preparedRange{}, fmt.Errorf("commit prepared range: %w", err)
	}
	r.partitions.add(partitions...)
	return preparedRange{refs, sealed.Revisions}, nil
}

// Load only identity metadata. Missing or superseded revisions invalidate
// the whole proof. The caller has already authenticated the terminal hash.
func loadPrepared(ctx context.Context, q *dbgen.Queries, chainID string, target BlockRange, end common.Hash) (preparedRange, bool, error) {
	rows, err := q.StoreLoadPreparedRange(ctx, dbgen.StoreLoadPreparedRangeParams{
		ChainID: chainID, FirstHeight: decimal(target.Start), LastHash: end[:], RuleVersion: bundleRuleVersion,
	})
	if err != nil {
		return preparedRange{}, false, err
	}
	if len(rows) == 0 || uint64(len(rows)-1) != target.End-target.Start {
		return preparedRange{}, false, nil
	}
	segment := preparedRange{refs: make([]BlockRef, len(rows)), revisions: make([]int64, len(rows))}
	parent := common.BytesToHash(rows[0].FirstParent)
	for i, row := range rows {
		n, err := strconv.ParseUint(row.Height, 10, 64)
		if err != nil || n != target.Start+uint64(i) || common.BytesToHash(row.ParentHash) != parent {
			return preparedRange{}, false, ErrConflict
		}
		ref := BlockRef{Number: n, Hash: common.BytesToHash(row.BlockHash), ParentHash: parent}
		segment.refs[i], segment.revisions[i] = ref, row.Revision
		parent = ref.Hash
	}
	if parent != end || rows[0].Hi != decimal(target.End) {
		return preparedRange{}, false, ErrConflict
	}
	return segment, true, nil
}

func (r *PostgresRepository) ResumePrepared(ctx context.Context, chainID string, target BlockRange, end common.Hash, tip *Anchor, lease *BackfillLease) (bool, error) {
	if lease != nil {
		if err := validateBackfillLease(*lease); err != nil {
			return false, err
		}
		if chainID != lease.ChainID {
			return false, ErrLeaseLost
		}
	}
	if target.Start > target.End || target.End-target.Start >= MaxBackfillRangeBlocks {
		return false, ErrConflict
	}
	segment, found, err := loadPrepared(ctx, dbgen.New(r.db), chainID, target, end)
	if err != nil || !found {
		return false, err
	}
	_, err = r.attach(ctx, chainID, segment, tip, lease)
	return err == nil, err
}

func (p preparedRange) check(ctx context.Context, tx pgx.Tx, chainID string) error {
	if len(p.revisions) == 0 {
		return nil
	}
	n, err := dbgen.New(tx).StoreValidRevisions(ctx, chainID, bundleRuleVersion, p.revisions)
	if err != nil {
		return err
	}
	if n != int64(len(p.revisions)) {
		return fmt.Errorf("%w: prepared revision changed", ErrConflict)
	}
	return nil
}
