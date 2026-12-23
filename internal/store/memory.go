package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/ethrpc"
)

// MemoryRepository implements exactly the same canonical transition contract
// as PostgreSQL. It is intended for deterministic unit tests, not production.
type MemoryRepository struct {
	liveMu sync.Mutex
	mu     sync.RWMutex
	chains map[string]*memoryChain
}

type memoryChain struct {
	halted          bool
	seq             int64
	slots           map[uint64]int64
	blocks          map[string]chainbundle.Bundle
	canonical       map[uint64]common.Hash
	checkpoints     map[string]Checkpoint
	finality        *Finality
	journals        map[string][]JournalEntry
	configuredStart *uint64
	coverage        *BlockRange
	backfillLease   *BackfillLease
}

func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{chains: make(map[string]*memoryChain)}
}

func (r *MemoryRepository) CanonicalTip(_ context.Context, chainID string) (BlockRef, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return BlockRef{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil || len(chain.canonical) == 0 {
		return BlockRef{}, false, nil
	}
	var height uint64
	var initialized bool
	for candidate := range chain.canonical {
		if !initialized || candidate > height {
			height = candidate
			initialized = true
		}
	}
	return memoryCanonicalRef(chain, height)
}

func (r *MemoryRepository) CanonicalAnchor(_ context.Context, chainID string, number uint64) (Anchor, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil || chain.slots[number] == 0 {
		return Anchor{}, ErrConflict
	}
	return chain.anchor(number), nil
}

func (chain *memoryChain) anchor(number uint64) Anchor {
	return Anchor{Number: number, Hash: chain.canonical[number], Attachment: chain.slots[number]}
}

func (r *MemoryRepository) CanonicalBlock(_ context.Context, chainID string, number uint64) (BlockRef, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return BlockRef{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil {
		return BlockRef{}, false, nil
	}
	return memoryCanonicalRef(chain, number)
}

func (r *MemoryRepository) BundleByHash(_ context.Context, chainID string, hash common.Hash) (chainbundle.Bundle, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return chainbundle.Bundle{}, false, err
	}
	if _, err := ethrpc.ParseHash(hash.String()); err != nil {
		return chainbundle.Bundle{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil {
		return chainbundle.Bundle{}, false, nil
	}
	bundle, exists := chain.blocks[memoryHashKey(hash)]
	if !exists {
		return chainbundle.Bundle{}, false, nil
	}
	copy, err := cloneBundle(bundle)
	return copy, true, err
}

func (r *MemoryRepository) RefreshCanonical(
	_ context.Context,
	chainID string,
	bundle chainbundle.Bundle,
	options RefreshOptions,
) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	copy, err := cloneBundle(bundle)
	if err != nil {
		return err
	}
	reference, err := RefFromBundle(copy)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chains[chainID]
	if chain == nil {
		return fmt.Errorf("%w: canonical chain is empty", ErrConflict)
	}
	canonicalHash, exists := chain.canonical[reference.Number]
	if !exists || canonicalHash != reference.Hash {
		return fmt.Errorf("%w: block %d hash %s is not canonical", ErrConflict, reference.Number, reference.Hash)
	}
	if options.Expected != nil && chain.anchor(reference.Number) != *options.Expected {
		return ErrConflict
	}
	if err := validateMemoryRefreshParent(chain, reference); err != nil {
		return err
	}
	if !options.AllowFinalized && chain.finality != nil && chain.finality.Finalized != nil &&
		reference.Number <= chain.finality.Finalized.Number {
		return fmt.Errorf(
			"%w: block %d is at or below finalized height %d",
			ErrFinalizedRefresh, reference.Number, chain.finality.Finalized.Number,
		)
	}
	delete(chain.journals, memoryHashKey(reference.Hash))
	chain.blocks[memoryHashKey(reference.Hash)] = copy
	return nil
}

func (r *MemoryRepository) ApplyReorg(_ context.Context, chainID string, reorg Reorg) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	reorg, err = planReorg(reorg)
	if err != nil {
		return err
	}
	for i, bundle := range reorg.Attached {
		reorg.Attached[i], err = cloneBundle(bundle)
		if err != nil {
			return fmt.Errorf("own attached block %d: %w", i, err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chain(chainID)
	ancestor, exists, err := memoryCanonicalRef(chain, reorg.Ancestor.Number)
	if err != nil {
		return err
	}
	if len(reorg.BeforeWindow) == 0 && (!exists || ancestor.Hash != reorg.Ancestor.Hash) {
		return fmt.Errorf("%w: common ancestor is not canonical", ErrConflict)
	}
	tip, exists, err := memoryTip(chain)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: canonical chain is empty", ErrConflict)
	}
	if len(reorg.Detached) > 0 && tip.Hash != reorg.Detached[0].Hash {
		return fmt.Errorf("%w: detached branch does not start at canonical tip", ErrConflict)
	}
	for _, reference := range reorg.Detached {
		stored, canonical, err := memoryCanonicalRef(chain, reference.Number)
		if err != nil {
			return err
		}
		if !canonical || stored != reference {
			return fmt.Errorf("%w: detached block %d is not canonical", ErrConflict, reference.Number)
		}
	}
	if chain.finality != nil && chain.finality.Finalized != nil && reorg.Ancestor.Number < chain.finality.Finalized.Number {
		return fmt.Errorf("%w: reorg ancestor is below finalized height", ErrConflict)
	}
	if chain.configuredStart == nil {
		return ErrIndexNotConfigured
	}
	next, err := reorgWindow(chain.coverage, *chain.configuredStart, reorg)
	if err != nil {
		return err
	}
	if reorg.ExpectedTip != nil && chain.anchor(tip.Number) != *reorg.ExpectedTip {
		return ErrConflict
	}
	chain.seq++
	nextBlocks := make(map[string]chainbundle.Bundle, len(chain.blocks)+len(reorg.Attached))
	maps.Copy(nextBlocks, chain.blocks)
	nextCanonical := make(map[uint64]common.Hash, len(chain.canonical)+len(reorg.Attached))
	maps.Copy(nextCanonical, chain.canonical)
	for _, bundle := range reorg.Attached {
		reference, _ := RefFromBundle(bundle)
		nextBlocks[memoryHashKey(reference.Hash)] = bundle
	}
	for _, reference := range reorg.Detached {
		delete(nextCanonical, reference.Number)
		delete(chain.slots, reference.Number)
	}
	for _, bundle := range reorg.Attached {
		reference, _ := RefFromBundle(bundle)
		nextCanonical[reference.Number] = reference.Hash
		chain.slots[reference.Number] = chain.seq
	}
	chain.blocks, chain.canonical = nextBlocks, nextCanonical
	chain.coverage = &next
	if len(reorg.BeforeWindow) > 0 {
		chain.backfillLease = nil
	}
	if chain.finality != nil && chain.finality.Safe != nil && chain.finality.Safe.Number > reorg.Ancestor.Number {
		chain.finality.Safe = nil
	}
	for _, reference := range reorg.Detached {
		markMemoryJournals(chain, reference.Hash, false)
	}
	for _, bundle := range reorg.Attached {
		reference, _ := RefFromBundle(bundle)
		markMemoryJournals(chain, reference.Hash, true)
	}
	if next.Start != *chain.configuredStart {
		delete(chain.checkpoints, CoreCheckpoint)
		return nil
	}
	setMemoryCheckpoint(chain, reorg.Checkpoint)
	return nil
}

func (r *MemoryRepository) Checkpoint(_ context.Context, chainID, stage string) (Checkpoint, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return Checkpoint{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil {
		return Checkpoint{}, false, nil
	}
	checkpoint, exists := chain.checkpoints[stage]
	return checkpoint, exists, nil
}

func (r *MemoryRepository) Finality(_ context.Context, chainID string) (Finality, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return Finality{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil || chain.finality == nil {
		return Finality{}, false, nil
	}
	return cloneFinality(*chain.finality), true, nil
}

func (r *MemoryRepository) UpdateFinality(_ context.Context, chainID string, finality Finality) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	if err := ValidateFinality(finality); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chain(chainID)
	for name, reference := range map[string]*BlockRef{"safe": finality.Safe, "finalized": finality.Finalized} {
		if reference == nil {
			continue
		}
		canonical, exists, err := memoryCanonicalRef(chain, reference.Number)
		if err != nil {
			return err
		}
		if !exists || canonical.Hash != reference.Hash {
			return fmt.Errorf("%w: %s block is not canonical", ErrConflict, name)
		}
	}
	if chain.finality != nil {
		if err := checkFinalityRegression(*chain.finality, finality); err != nil {
			return err
		}
	}
	copy := cloneFinality(finality)
	if copy.UpdatedAt.IsZero() {
		copy.UpdatedAt = time.Now().UTC()
	}
	chain.finality = &copy
	return nil
}

func (r *MemoryRepository) AppendJournal(_ context.Context, chainID string, entry JournalEntry) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	if entry.Stage == "" {
		return errors.New("journal stage is empty")
	}
	if !json.Valid(entry.Payload) {
		return errors.New("journal payload is not valid JSON")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chain(chainID)
	if _, exists := chain.blocks[memoryHashKey(entry.BlockHash)]; !exists {
		return fmt.Errorf("%w: journal block is unknown", ErrConflict)
	}
	entries := chain.journals[memoryHashKey(entry.BlockHash)]
	for _, existing := range entries {
		if existing.Stage == entry.Stage && existing.Sequence == entry.Sequence {
			return fmt.Errorf("%w: duplicate journal sequence", ErrConflict)
		}
	}
	entry.Payload = append(json.RawMessage(nil), entry.Payload...)
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	entry.Canonical = memoryHashCanonical(chain, entry.BlockHash)
	chain.journals[memoryHashKey(entry.BlockHash)] = append(entries, entry)
	return nil
}

func (r *MemoryRepository) JournalsByBlock(_ context.Context, chainID string, hash common.Hash) ([]JournalEntry, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return nil, err
	}
	if _, err := ethrpc.ParseHash(hash.String()); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil {
		return nil, nil
	}
	entries := append([]JournalEntry(nil), chain.journals[memoryHashKey(hash)]...)
	for index := range entries {
		entries[index].Payload = append(json.RawMessage(nil), entries[index].Payload...)
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Stage == entries[right].Stage {
			return entries[left].Sequence < entries[right].Sequence
		}
		return entries[left].Stage < entries[right].Stage
	})
	return entries, nil
}

func (r *MemoryRepository) chain(chainID string) *memoryChain {
	chain := r.chains[chainID]
	if chain == nil {
		chain = &memoryChain{
			blocks:    make(map[string]chainbundle.Bundle),
			canonical: make(map[uint64]common.Hash), slots: make(map[uint64]int64),
			checkpoints: make(map[string]Checkpoint),
			journals:    make(map[string][]JournalEntry),
		}
		r.chains[chainID] = chain
	}
	return chain
}

func memoryCanonicalRef(chain *memoryChain, number uint64) (BlockRef, bool, error) {
	hash, exists := chain.canonical[number]
	if !exists {
		return BlockRef{}, false, nil
	}
	bundle, exists := chain.blocks[memoryHashKey(hash)]
	if !exists {
		return BlockRef{}, false, fmt.Errorf("canonical block %d has no stored bundle", number)
	}
	reference, err := RefFromBundle(bundle)
	return reference, true, err
}

func memoryTip(chain *memoryChain) (BlockRef, bool, error) {
	if len(chain.canonical) == 0 {
		return BlockRef{}, false, nil
	}
	var height uint64
	var initialized bool
	for candidate := range chain.canonical {
		if !initialized || candidate > height {
			height = candidate
			initialized = true
		}
	}
	return memoryCanonicalRef(chain, height)
}

func validateMemoryRefreshParent(chain *memoryChain, reference BlockRef) error {
	if reference.Number == 0 {
		return nil
	}
	parent, exists, err := memoryCanonicalRef(chain, reference.Number-1)
	if err != nil {
		return err
	}
	if exists {
		if reference.ParentHash != parent.Hash {
			return fmt.Errorf(
				"%w: block %d parent %s does not match canonical block %d hash %s",
				ErrConflict, reference.Number, reference.ParentHash, parent.Number, parent.Hash,
			)
		}
		return nil
	}
	for number := range chain.canonical {
		if number < reference.Number {
			return fmt.Errorf("%w: canonical gap before block %d", ErrConflict, reference.Number)
		}
	}
	return nil
}

func checkMemoryCheckpoint(chain *memoryChain, checkpoint Checkpoint, allowRegression bool) error {
	if previous, exists := chain.checkpoints[checkpoint.Stage]; exists && !allowRegression {
		if checkpoint.ContiguousThrough < previous.ContiguousThrough {
			return ErrCheckpointRegress
		}
		if checkpoint.ContiguousThrough == previous.ContiguousThrough && checkpoint.BlockHash != previous.BlockHash {
			return fmt.Errorf("%w: hash changed at height %d", ErrCheckpointRegress, checkpoint.ContiguousThrough)
		}
	}
	return nil
}

func setMemoryCheckpoint(chain *memoryChain, checkpoint Checkpoint) {
	if checkpoint.UpdatedAt.IsZero() {
		checkpoint.UpdatedAt = time.Now().UTC()
	}
	chain.checkpoints[checkpoint.Stage] = checkpoint
}

func markMemoryJournals(chain *memoryChain, hash common.Hash, canonical bool) {
	key := memoryHashKey(hash)
	entries := chain.journals[key]
	for index := range entries {
		entries[index].Canonical = canonical
	}
	chain.journals[key] = entries
}

func memoryHashCanonical(chain *memoryChain, hash common.Hash) bool {
	for _, canonicalHash := range chain.canonical {
		if canonicalHash == hash {
			return true
		}
	}
	return false
}

func memoryHashKey(hash common.Hash) string { return strings.ToLower(hash.String()) }

func cloneBundle(bundle chainbundle.Bundle) (chainbundle.Bundle, error) {
	return bundle.Clone()
}

func cloneFinality(finality Finality) Finality {
	copy := finality
	if finality.Safe != nil {
		safe := *finality.Safe
		copy.Safe = &safe
	}
	if finality.Finalized != nil {
		finalized := *finality.Finalized
		copy.Finalized = &finalized
	}
	return copy
}

func checkFinalityRegression(previous, next Finality) error {
	before, after := previous.Finalized, next.Finalized
	if before == nil {
		return nil
	}
	if after == nil || after.Number < before.Number ||
		after.Number == before.Number && after.Hash != before.Hash {
		return ErrFinalityRegress
	}
	return nil
}

func (r *MemoryRepository) WriterIdentity() (string, int64) { return "", 0 }

func (r *MemoryRepository) HaltWriter(_ context.Context, chainID, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chain(chainID).halted = true
	return nil
}

// WithChainWriter models exclusive selection for deterministic unit tests.
func (r *MemoryRepository) WithChainWriter(ctx context.Context, chainID string, _ time.Duration, work func(context.Context, Repository) error) (bool, error) {
	if !r.liveMu.TryLock() {
		return false, nil
	}
	defer r.liveMu.Unlock()
	r.mu.Lock()
	halted := r.chain(chainID).halted
	r.mu.Unlock()
	if halted {
		return false, nil
	}
	return true, work(ctx, r)
}

// The in-memory test store has no durable preparation across restarts.
func (r *MemoryRepository) ResumePrepared(context.Context, string, BlockRange, common.Hash, *Anchor, *BackfillLease) (bool, error) {
	return false, nil
}
