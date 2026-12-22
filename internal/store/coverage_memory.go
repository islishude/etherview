package store

import (
	"context"
	"fmt"
	"maps"
	"math"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
)

func (r *MemoryRepository) ConfigureIndex(_ context.Context, chainID string, configuredStart uint64) error {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chain(chainID)
	if chain.configuredStart != nil {
		if *chain.configuredStart != configuredStart {
			return fmt.Errorf("%w: stored=%d requested=%d", ErrIndexConfigurationMismatch, *chain.configuredStart, configuredStart)
		}
		return nil
	}
	if len(chain.canonical) != 0 {
		return fmt.Errorf("%w: configure the index before publishing blocks", ErrConflict)
	}
	chain.configuredStart = &configuredStart
	return nil
}

func (r *MemoryRepository) Coverage(_ context.Context, chainID string) (CoreCoverage, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return CoreCoverage{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	chain := r.chains[chainID]
	if chain == nil || chain.configuredStart == nil {
		return CoreCoverage{}, false, nil
	}
	coverage, err := memoryCoverageLocked(chain)
	return coverage, true, err
}

func (r *MemoryRepository) CommitCanonicalSegment(_ context.Context, chainID string, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	return r.commitSegment(chainID, bundles, nil, nil)
}

func (r *MemoryRepository) AppendAfter(_ context.Context, chainID string, tip Anchor, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	return r.commitSegment(chainID, bundles, &tip, nil)
}

func (r *MemoryRepository) CommitBackfillSegment(_ context.Context, lease BackfillLease, bundles []chainbundle.Bundle) (CoreCoverage, error) {
	if err := validateBackfillLease(lease); err != nil {
		return CoreCoverage{}, err
	}
	return r.commitSegment(lease.ChainID, bundles, nil, &lease)
}

func (r *MemoryRepository) commitSegment(chainID string, bundles []chainbundle.Bundle, tip *Anchor, lease *BackfillLease) (CoreCoverage, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return CoreCoverage{}, err
	}
	references, copies, err := validateCanonicalSegment(bundles)
	if err != nil {
		return CoreCoverage{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chains[chainID]
	if chain == nil || chain.configuredStart == nil {
		return CoreCoverage{}, ErrIndexNotConfigured
	}
	first, last := references[0], references[len(references)-1]
	if tip != nil && (chain.coverage == nil || chain.coverage.End != tip.Number || first.Number <= tip.Number || chain.anchor(tip.Number) != *tip) {
		return CoreCoverage{}, ErrConflict
	}
	if first.Number < *chain.configuredStart {
		return CoreCoverage{}, fmt.Errorf("%w: segment starts before configured height %d", ErrConflict, *chain.configuredStart)
	}
	for _, reference := range references {
		existing, exists, err := memoryCanonicalRef(chain, reference.Number)
		if err != nil {
			return CoreCoverage{}, err
		}
		if exists && (existing.Hash != reference.Hash || existing.ParentHash != reference.ParentHash) {
			return CoreCoverage{}, fmt.Errorf("%w: height %d already maps to another canonical identity", ErrConflict, reference.Number)
		}
	}
	if first.Number > 0 {
		lower, exists, err := memoryCanonicalRef(chain, first.Number-1)
		if err != nil {
			return CoreCoverage{}, err
		}
		if exists && first.ParentHash != lower.Hash {
			return CoreCoverage{}, fmt.Errorf("%w: segment parent does not match lower canonical boundary", ErrConflict)
		}
	}
	if last.Number < math.MaxUint64 {
		upper, exists, err := memoryCanonicalRef(chain, last.Number+1)
		if err != nil {
			return CoreCoverage{}, err
		}
		if exists && upper.ParentHash != last.Hash {
			return CoreCoverage{}, fmt.Errorf("%w: upper canonical boundary does not descend from segment", ErrConflict)
		}
	}
	next, err := extendWindow(chain.coverage, BlockRange{Start: first.Number, End: last.Number}, lease)
	if err != nil {
		return CoreCoverage{}, err
	}
	nextBlocks := make(map[string]chainbundle.Bundle, len(chain.blocks)+len(copies))
	maps.Copy(nextBlocks, chain.blocks)
	nextCanonical := make(map[uint64]common.Hash, len(chain.canonical)+len(references))
	maps.Copy(nextCanonical, chain.canonical)
	for index, reference := range references {
		nextBlocks[memoryHashKey(reference.Hash)] = copies[index]
		nextCanonical[reference.Number] = reference.Hash
	}
	shadow := *chain
	shadow.blocks, shadow.canonical, shadow.coverage = nextBlocks, nextCanonical, &next
	coverage, err := memoryCoverageLocked(&shadow)
	if err != nil {
		return CoreCoverage{}, err
	}
	var checkpoint *Checkpoint
	if coverage.FromStart() {
		value := NewCoreCheckpoint(*coverage.Highest)
		if err := checkMemoryCheckpoint(chain, value, false); err != nil {
			return CoreCoverage{}, err
		}
		checkpoint = &value
	}
	if lease != nil {
		current, exists := memoryLease(chain)
		if !exists || !sameLeaseOwner(current, *lease) || !current.ExpiresAt.After(time.Now()) {
			return CoreCoverage{}, ErrLeaseLost
		}
		if next.Start == lease.Range.Start {
			chain.backfillLease = nil
		}
	}
	chain.seq++
	for _, ref := range references {
		if chain.slots[ref.Number] == 0 {
			chain.slots[ref.Number] = chain.seq
		}
	}
	chain.blocks, chain.canonical, chain.coverage = nextBlocks, nextCanonical, &next
	if checkpoint != nil {
		setMemoryCheckpoint(chain, *checkpoint)
	}
	return coverage, nil
}

func (r *MemoryRepository) ClaimBackfillRange(
	_ context.Context,
	chainID string,
	target BlockRange,
	owner string,
	now time.Time,
	ttl time.Duration,
) (BackfillLease, bool, error) {
	chainID, err := normalizeChainID(chainID)
	if err != nil {
		return BackfillLease{}, false, err
	}
	if err := validateBackfillClaim(target, owner, now, ttl); err != nil {
		return BackfillLease{}, false, err
	}
	now = now.UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chains[chainID]
	if chain == nil || chain.configuredStart == nil {
		return BackfillLease{}, false, ErrIndexNotConfigured
	}
	if target.Start < *chain.configuredStart {
		return BackfillLease{}, false, fmt.Errorf("%w: backfill range starts before configured height %d", ErrConflict, *chain.configuredStart)
	}
	if !canPrepend(chain.coverage, target) || chain.backfillLease != nil && chain.backfillLease.ExpiresAt.After(now) {
		return BackfillLease{}, false, nil
	}
	lease := newBackfillLease(chainID, target, owner, now, ttl)
	chain.backfillLease = &lease
	return lease, true, nil
}

func (r *MemoryRepository) RenewBackfillRange(
	_ context.Context,
	lease BackfillLease,
	now time.Time,
	ttl time.Duration,
) (BackfillLease, error) {
	if err := validateBackfillLease(lease); err != nil {
		return BackfillLease{}, err
	}
	if err := validateBackfillClaim(lease.Range, lease.Owner, now, ttl); err != nil {
		return BackfillLease{}, err
	}
	chainID, _ := normalizeChainID(lease.ChainID)
	now = now.UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chains[chainID]
	current, exists := memoryLease(chain)
	if !exists || !sameLeaseOwner(current, lease) || !current.ExpiresAt.After(now) {
		return BackfillLease{}, ErrLeaseLost
	}
	current.ExpiresAt = now.Add(ttl)
	chain.backfillLease = &current
	return current, nil
}

func (r *MemoryRepository) ReleaseBackfillRange(_ context.Context, lease BackfillLease) error {
	if err := validateBackfillLease(lease); err != nil {
		return err
	}
	chainID, _ := normalizeChainID(lease.ChainID)
	r.mu.Lock()
	defer r.mu.Unlock()
	chain := r.chains[chainID]
	current, exists := memoryLease(chain)
	if !exists || !sameLeaseOwner(current, lease) || !current.ExpiresAt.After(time.Now().UTC()) {
		return ErrLeaseLost
	}
	chain.backfillLease = nil
	return nil
}

func memoryCoverageLocked(chain *memoryChain) (CoreCoverage, error) {
	return readEdges(*chain.configuredStart, chain.coverage, func(height uint64) (BlockRef, bool, error) {
		return memoryCanonicalRef(chain, height)
	})
}

func memoryLease(chain *memoryChain) (BackfillLease, bool) {
	if chain == nil || chain.backfillLease == nil {
		return BackfillLease{}, false
	}
	return *chain.backfillLease, true
}

func sameLeaseOwner(left, right BackfillLease) bool {
	return left.ChainID == right.ChainID && left.Range == right.Range && left.Owner == right.Owner && left.Token == right.Token
}
