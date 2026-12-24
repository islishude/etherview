package indexer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/store"
)

var (
	ErrGap                = errors.New("candidate head does not connect to indexed coverage")
	ErrStaleHead          = errors.New("candidate head is behind the canonical tip")
	ErrNoCommonAncestor   = errors.New("no common canonical ancestor found")
	ErrReorgTooDeep       = errors.New("reorg exceeds configured maximum depth")
	ErrFinalizedReorg     = errors.New("reorg would cross finalized history")
	ErrSourceInconsistent = errors.New("ancestor source returned an inconsistent chain")
)

type BundleSource interface {
	BundleByHash(ctx context.Context, hash common.Hash) (chainbundle.Bundle, bool, error)
}

type Canonicalizer struct {
	ChainID       string
	StartBlock    uint64
	MaxReorgDepth uint64
	Repository    store.Repository
	Source        BundleSource
	HeadSource    BundleSource
	Now           func() time.Time
}

type Disposition string

const (
	DispositionInitialized  Disposition = "initialized"
	DispositionExtended     Disposition = "extended"
	DispositionReorganized  Disposition = "reorganized"
	DispositionAlreadyKnown Disposition = "already_known"
)

type ApplyResult struct {
	Disposition Disposition
	OldTip      *store.BlockRef
	NewTip      store.BlockRef
	Ancestor    *store.BlockRef
	Detached    []store.BlockRef
	Attached    []store.BlockRef
}

func (c *Canonicalizer) Apply(ctx context.Context, candidate chainbundle.Bundle) (ApplyResult, error) {
	return c.apply(ctx, candidate, false)
}

// Refresh atomically rewrites core facts only when the candidate is already
// the canonical block at that height. It must never call Apply: doing so could
// turn an operator repair into a chain extension or reorg before the
// identity-bound store refresh is reached.
func (c *Canonicalizer) Refresh(
	ctx context.Context,
	candidate chainbundle.Bundle,
	options store.RefreshOptions,
) (ApplyResult, error) {
	if c == nil || c.Repository == nil {
		return ApplyResult{}, errors.New("canonicalizer repository is nil")
	}
	if c.ChainID == "" {
		return ApplyResult{}, errors.New("canonicalizer chain ID is empty")
	}
	if err := chainbundle.Validate(candidate); err != nil {
		return ApplyResult{}, fmt.Errorf("validate refresh candidate: %w", err)
	}
	candidateRef, err := store.RefFromBundle(candidate)
	if err != nil {
		return ApplyResult{}, err
	}
	canonical, exists, err := c.Repository.CanonicalBlock(ctx, c.ChainID, candidateRef.Number)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("read refresh canonical height: %w", err)
	}
	if !exists {
		return ApplyResult{}, fmt.Errorf("%w: refresh block %d is not canonical", ErrGap, candidateRef.Number)
	}
	if canonical.Hash != candidateRef.Hash {
		return ApplyResult{}, fmt.Errorf(
			"%w: refresh block %d hash %s does not match canonical hash %s",
			ErrStaleHead, candidateRef.Number, candidateRef.Hash, canonical.Hash,
		)
	}
	tip, hasTip, err := c.Repository.CanonicalTip(ctx, c.ChainID)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("read canonical tip before refresh: %w", err)
	}
	if !hasTip {
		return ApplyResult{}, fmt.Errorf("%w: canonical chain is empty", ErrGap)
	}
	if err := c.Repository.RefreshCanonical(ctx, c.ChainID, candidate, options); err != nil {
		return ApplyResult{}, fmt.Errorf("refresh canonical block: %w", err)
	}
	return ApplyResult{
		Disposition: DispositionAlreadyKnown,
		OldTip:      &tip,
		NewTip:      tip,
	}, nil
}

// ApplyHead applies a block obtained from the authoritative latest-tag polling
// path. Unlike historical ingestion it may accept a shorter fork-choice head;
// this distinction prevents a stale backfill block from truncating canonical
// state while still handling a node whose latest height moves backwards.
func (c *Canonicalizer) ApplyHead(ctx context.Context, candidate chainbundle.Bundle, markers ...*store.BlockRef) (ApplyResult, error) {
	return c.apply(ctx, candidate, true, markers...)
}

func (c *Canonicalizer) apply(ctx context.Context, candidate chainbundle.Bundle, authoritativeHead bool, markers ...*store.BlockRef) (ApplyResult, error) {
	if c == nil || c.Repository == nil {
		return ApplyResult{}, errors.New("canonicalizer repository is nil")
	}
	if c.ChainID == "" {
		return ApplyResult{}, errors.New("canonicalizer chain ID is empty")
	}
	if err := chainbundle.Validate(candidate); err != nil {
		return ApplyResult{}, fmt.Errorf("validate candidate bundle: %w", err)
	}
	candidateRef, err := store.RefFromBundle(candidate)
	if err != nil {
		return ApplyResult{}, err
	}
	tip, hasTip, err := c.Repository.CanonicalTip(ctx, c.ChainID)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("read canonical tip: %w", err)
	}
	if !hasTip {
		if candidateRef.Number != c.StartBlock {
			return ApplyResult{}, fmt.Errorf("%w: expected start block %d, got %d", ErrGap, c.StartBlock, candidateRef.Number)
		}
		if err := c.Repository.ConfigureIndex(ctx, c.ChainID, c.StartBlock); err != nil {
			return ApplyResult{}, err
		}
		if _, err := c.Repository.CommitCanonicalSegment(ctx, c.ChainID, []chainbundle.Bundle{candidate}); err != nil {
			return ApplyResult{}, fmt.Errorf("commit initial canonical block: %w", err)
		}
		return ApplyResult{
			Disposition: DispositionInitialized,
			NewTip:      candidateRef,
			Attached:    []store.BlockRef{candidateRef},
		}, nil
	}
	oldTip := tip
	anchor, err := c.Repository.CanonicalAnchor(ctx, c.ChainID, tip.Number)
	if err != nil {
		return ApplyResult{}, err
	}
	if anchor.Hash != tip.Hash {
		return ApplyResult{}, store.ErrConflict
	}
	canonical, canonicalExists, err := c.Repository.CanonicalBlock(ctx, c.ChainID, candidateRef.Number)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("read candidate canonical height: %w", err)
	}
	if canonicalExists && canonical.Hash == candidateRef.Hash {
		if authoritativeHead && candidateRef.Number < tip.Number {
			if err := c.CheckMarkers(ctx, canonical, nil, markers...); err != nil {
				return ApplyResult{}, err
			}
			return c.truncateHead(ctx, oldTip, canonical, anchor)
		}
		return ApplyResult{Disposition: DispositionAlreadyKnown, OldTip: &oldTip, NewTip: tip}, nil
	}
	if candidateRef.Number < tip.Number && !authoritativeHead {
		return ApplyResult{}, fmt.Errorf("%w: candidate %d, canonical tip %d", ErrStaleHead, candidateRef.Number, tip.Number)
	}
	if candidateRef.Number > tip.Number && candidateRef.Number-tip.Number > c.maxReorgDepth() {
		return ApplyResult{}, ErrGap
	}
	if candidateRef.Number < tip.Number && tip.Number-candidateRef.Number > c.maxReorgDepth() {
		return ApplyResult{}, ErrReorgTooDeep
	}
	finality, _, err := c.Repository.Finality(ctx, c.ChainID)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("read finality before ancestry traversal: %w", err)
	}
	var old priorBranch

	backward := []chainbundle.Bundle{candidate}
	cursor := candidate
	var ancestor store.BlockRef
	// Every validated parent decreases the height by one. The lower bound
	// below limits work even when neither branch has a local parent.
	for {
		cursorRef, err := store.RefFromBundle(cursor)
		if err != nil {
			return ApplyResult{}, err
		}
		if cursorRef.Number <= tip.Number {
			canonical, exists, err := c.Repository.CanonicalBlock(ctx, c.ChainID, cursorRef.Number)
			if err != nil {
				return ApplyResult{}, fmt.Errorf("read canonical ancestor candidate %d: %w", cursorRef.Number, err)
			}
			distanceBelowTip := tip.Number - cursorRef.Number
			if distanceBelowTip > c.maxReorgDepth() {
				return ApplyResult{}, ErrReorgTooDeep
			}
			if finality.Finalized != nil && cursorRef.Number < finality.Finalized.Number {
				return ApplyResult{}, ErrFinalizedReorg
			}
			if !exists && authoritativeHead {
				canonical, err = old.follow(ctx, c, cursor, cursorRef)
				if err != nil {
					return ApplyResult{}, err
				}
				exists = true
			}
			if exists && canonical.Hash == cursorRef.Hash {
				ancestor = canonical
				backward = backward[:len(backward)-1]
				break
			}
			if distanceBelowTip >= c.maxReorgDepth() {
				return ApplyResult{}, ErrReorgTooDeep
			}
			if finality.Finalized != nil && cursorRef.Number == finality.Finalized.Number {
				return ApplyResult{}, ErrFinalizedReorg
			}
		}
		if err := store.AccountReorgWork(&old.work, cursor); err != nil {
			return ApplyResult{}, err
		}
		if cursorRef.Number == 0 || cursorRef.Number <= c.StartBlock {
			return ApplyResult{}, fmt.Errorf("%w above configured start block %d", ErrNoCommonAncestor, c.StartBlock)
		}
		parent, exists, err := c.parentBundle(ctx, cursorRef.ParentHash, authoritativeHead)
		if err != nil {
			return ApplyResult{}, err
		}
		if !exists {
			return ApplyResult{}, fmt.Errorf("%w: parent %s of block %s is unavailable", ErrGap, cursorRef.ParentHash, cursorRef.Hash)
		}
		if err := chainbundle.Validate(parent); err != nil {
			return ApplyResult{}, fmt.Errorf("%w: invalid parent bundle: %v", ErrSourceInconsistent, err)
		}
		if err := chainbundle.ValidateParent(cursor, parent); err != nil {
			return ApplyResult{}, fmt.Errorf("%w: %v", ErrSourceInconsistent, err)
		}

		backward = append(backward, parent)
		cursor = parent
	}

	attachedBundles := reverseBundles(backward)
	attachedRefs := make([]store.BlockRef, len(attachedBundles))
	for index, bundle := range attachedBundles {
		attachedRefs[index], _ = store.RefFromBundle(bundle)
	}
	if err := c.CheckMarkers(ctx, ancestor, attachedRefs, markers...); err != nil {
		return ApplyResult{}, err
	}
	if ancestor.Hash == tip.Hash {
		if _, err := c.Repository.AppendAfter(ctx, c.ChainID, anchor, attachedBundles); err != nil {
			return ApplyResult{}, fmt.Errorf("commit canonical extension through %d: %w", candidateRef.Number, err)
		}
		return ApplyResult{
			Disposition: DispositionExtended,
			OldTip:      &oldTip,
			NewTip:      candidateRef,
			Ancestor:    &ancestor,
			Attached:    attachedRefs,
		}, nil
	}

	depth := tip.Number - ancestor.Number
	if err := c.validateReorgBoundary(ctx, ancestor, depth); err != nil {
		return ApplyResult{}, err
	}
	boundary := ancestor
	if len(old.proof) > 0 {
		boundary, _ = store.RefFromBundle(old.proof[0])
	}
	detached, err := c.detachedBranch(ctx, tip, boundary)
	if err != nil {
		return ApplyResult{}, err
	}
	reorg := store.Reorg{ExpectedTip: &anchor,
		Ancestor:     ancestor,
		BeforeWindow: reverseBundles(old.proof),
		Detached:     detached,
		Attached:     attachedBundles,
		Checkpoint:   c.checkpoint(candidateRef),
		Reason:       "canonical head ancestry changed",
	}
	if err := c.Repository.ApplyReorg(ctx, c.ChainID, reorg); err != nil {
		return ApplyResult{}, fmt.Errorf("apply canonical reorg: %w", err)
	}
	if len(old.proof) > 0 {
		attachedRefs = append([]store.BlockRef{ancestor}, attachedRefs...)
	}
	return ApplyResult{
		Disposition: DispositionReorganized,
		OldTip:      &oldTip,
		NewTip:      candidateRef,
		Ancestor:    &ancestor,
		Detached:    detached,
		Attached:    attachedRefs,
	}, nil
}

// CheckMarkers validates the retained prefix and the actual replacement path
// before publishing either. Markers beyond the selected segment stay pending.
func (c *Canonicalizer) CheckMarkers(ctx context.Context, ancestor store.BlockRef, branch []store.BlockRef, markers ...*store.BlockRef) error {
	for _, m := range markers {
		if m == nil {
			continue
		}
		if m.Number == ancestor.Number {
			if m.Hash != ancestor.Hash {
				return ErrFinalizedReorg
			}
		} else if m.Number < ancestor.Number {
			b, ok, err := c.Repository.CanonicalBlock(ctx, c.ChainID, m.Number)
			if err != nil {
				return err
			}
			if ok && b.Hash != m.Hash {
				return ErrFinalizedReorg
			}
		} else if offset := m.Number - ancestor.Number - 1; offset < uint64(len(branch)) && branch[offset].Hash != m.Hash {
			return ErrFinalizedReorg
		}
	}
	return nil
}

func (c *Canonicalizer) maxReorgDepth() uint64 {
	if c.MaxReorgDepth == 0 {
		return 128
	}
	return c.MaxReorgDepth
}

// priorBranch follows the parents of the old left edge when a fork predates
// the public window. The store rechecks the proof against L at publication.
type priorBranch struct {
	work   chainbundle.WorkSize
	cursor store.BlockRef
	proof  []chainbundle.Bundle // L-1 down to the common ancestor
}

func (old *priorBranch) follow(ctx context.Context, c *Canonicalizer, candidate chainbundle.Bundle, ref store.BlockRef) (store.BlockRef, error) {
	if ref.Number < c.StartBlock {
		return store.BlockRef{}, ErrNoCommonAncestor
	}
	if len(old.proof) == 0 {
		coverage, _, err := c.Repository.Coverage(ctx, c.ChainID)
		if err != nil {
			return store.BlockRef{}, err
		}
		if coverage.Lowest == nil || ref.Number >= coverage.Lowest.Number {
			return store.BlockRef{}, ErrGap
		}
		old.cursor = *coverage.Lowest
	}
	for old.cursor.Number > ref.Number {
		parent := candidate
		if old.cursor.ParentHash != ref.Hash {
			bundle, found, err := c.parentBundle(ctx, old.cursor.ParentHash, false)
			if err != nil {
				return store.BlockRef{}, err
			}
			if !found {
				return store.BlockRef{}, ErrGap
			}
			if err := chainbundle.Validate(bundle); err != nil {
				return store.BlockRef{}, ErrSourceInconsistent
			}
			parent = bundle
		}
		next, err := store.RefFromBundle(parent)
		if err != nil || next.Hash != old.cursor.ParentHash || next.Number != old.cursor.Number-1 {
			return store.BlockRef{}, ErrSourceInconsistent
		}
		if err := store.AccountReorgWork(&old.work, parent); err != nil {
			return store.BlockRef{}, err
		}
		old.proof = append(old.proof, parent)
		old.cursor = next
	}
	return old.cursor, nil
}

func (c *Canonicalizer) truncateHead(ctx context.Context, oldTip, newTip store.BlockRef, anchor store.Anchor) (ApplyResult, error) {
	if newTip.Number > oldTip.Number {
		return ApplyResult{}, fmt.Errorf("%w: truncated tip is above the current tip", ErrSourceInconsistent)
	}
	depth := oldTip.Number - newTip.Number
	if err := c.validateReorgBoundary(ctx, newTip, depth); err != nil {
		return ApplyResult{}, err
	}
	detached, err := c.detachedBranch(ctx, oldTip, newTip)
	if err != nil {
		return ApplyResult{}, err
	}
	reorg := store.Reorg{ExpectedTip: &anchor,
		Ancestor:   newTip,
		Detached:   detached,
		Checkpoint: c.checkpoint(newTip),
		Reason:     "authoritative head moved to an earlier canonical block",
	}
	if err := c.Repository.ApplyReorg(ctx, c.ChainID, reorg); err != nil {
		return ApplyResult{}, fmt.Errorf("apply canonical head truncation: %w", err)
	}
	return ApplyResult{
		Disposition: DispositionReorganized,
		OldTip:      &oldTip,
		NewTip:      newTip,
		Ancestor:    &newTip,
		Detached:    detached,
	}, nil
}

func (c *Canonicalizer) validateReorgBoundary(ctx context.Context, ancestor store.BlockRef, depth uint64) error {
	maxDepth := c.maxReorgDepth()
	if depth > maxDepth {
		return fmt.Errorf("%w: depth %d exceeds %d", ErrReorgTooDeep, depth, maxDepth)
	}
	finality, hasFinality, err := c.Repository.Finality(ctx, c.ChainID)
	if err != nil {
		return fmt.Errorf("read finality: %w", err)
	}
	if hasFinality && finality.Finalized != nil && ancestor.Number < finality.Finalized.Number {
		return fmt.Errorf("%w: ancestor %d is below finalized block %d", ErrFinalizedReorg, ancestor.Number, finality.Finalized.Number)
	}
	return nil
}

func (c *Canonicalizer) UpdateFinality(ctx context.Context, safe, finalized *store.BlockRef) error {
	if c == nil || c.Repository == nil {
		return errors.New("canonicalizer repository is nil")
	}
	// Canonical membership entails ancestry inside the single linked window.
	// The store checks both markers under the same lock as fork choice.
	return c.Repository.UpdateFinality(ctx, c.ChainID, store.Finality{
		Safe: safe, Finalized: finalized, UpdatedAt: c.now(),
	})
}

func (c *Canonicalizer) parentBundle(
	ctx context.Context,
	hash common.Hash,
	authoritativeHead bool,
) (chainbundle.Bundle, bool, error) {
	if bundle, exists, err := c.Repository.BundleByHash(ctx, c.ChainID, hash); err != nil {
		return chainbundle.Bundle{}, false, fmt.Errorf("read parent bundle from store: %w", err)
	} else if exists {
		return bundle, true, nil
	}
	source := c.Source
	if authoritativeHead && c.HeadSource != nil {
		source = c.HeadSource
	}
	if source == nil {
		return chainbundle.Bundle{}, false, nil
	}
	bundle, exists, err := source.BundleByHash(ctx, hash)
	if err != nil {
		return chainbundle.Bundle{}, false, fmt.Errorf("fetch parent bundle %s: %w", hash, err)
	}
	return bundle, exists, nil
}

func (c *Canonicalizer) detachedBranch(ctx context.Context, tip, ancestor store.BlockRef) ([]store.BlockRef, error) {
	if ancestor.Number > tip.Number {
		return nil, fmt.Errorf("%w: ancestor is above the canonical tip", ErrSourceInconsistent)
	}
	depth := tip.Number - ancestor.Number
	if depth > c.maxReorgDepth() {
		return nil, fmt.Errorf("%w: depth %d exceeds %d", ErrReorgTooDeep, depth, c.maxReorgDepth())
	}
	detached := make([]store.BlockRef, 0, depth)
	for number := tip.Number; number > ancestor.Number; number-- {
		reference, exists, err := c.Repository.CanonicalBlock(ctx, c.ChainID, number)
		if err != nil {
			return nil, fmt.Errorf("read canonical block %d for reorg: %w", number, err)
		}
		if !exists {
			return nil, fmt.Errorf("%w: canonical gap at height %d", ErrGap, number)
		}
		detached = append(detached, reference)
	}
	for index := range detached {
		if index+1 < len(detached) && detached[index].ParentHash != detached[index+1].Hash {
			return nil, fmt.Errorf("%w: canonical ancestry breaks at height %d", ErrSourceInconsistent, detached[index].Number)
		}
	}
	return detached, nil
}

func (c *Canonicalizer) checkpoint(reference store.BlockRef) store.Checkpoint {
	return store.Checkpoint{
		Stage:             store.CoreCheckpoint,
		ContiguousThrough: reference.Number,
		BlockHash:         reference.Hash,
		UpdatedAt:         c.now(),
	}
}

func (c *Canonicalizer) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func reverseBundles(backward []chainbundle.Bundle) []chainbundle.Bundle {
	forward := make([]chainbundle.Bundle, len(backward))
	for index := range backward {
		forward[len(backward)-1-index] = backward[index]
	}
	return forward
}
