package syncer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/store"
)

// liveOnceOwned uses the current chain writer term. One observation
// either resolves the overlap or appends a bounded piece of the backlog.
func (s *Service) liveOnceOwned(ctx context.Context, repository store.Repository, canonicalizer *indexer.Canonicalizer) error {
	head, err := s.Source.ObserveHead(ctx)
	if err != nil {
		return fmt.Errorf("read authoritative head: %w", err)
	}
	n := head.Reference.Number
	s.latest.Store(&headSample{BlockRef: head.Reference, at: s.now().UTC()})
	tip, present, err := repository.CanonicalTip(ctx, s.ChainID)
	if err != nil {
		return fmt.Errorf("read canonical tip: %w", err)
	}
	if present && n <= tip.Number && head.Reference.Hash != tip.Hash && head.confirmRemoval != nil {
		if err := head.confirmRemoval(ctx, n < tip.Number); err != nil {
			return err
		}
	}
	if n < s.StartBlock {
		if present {
			return indexer.ErrNoCommonAncestor
		}
		return fmt.Errorf("configured start block %d is above current head %d", s.StartBlock, n)
	}

	safe, finalized, markerErr := head.Finality(ctx)
	if safe != nil && finalized != nil && (safe.Number < finalized.Number || safe.Number == finalized.Number && safe.Hash != finalized.Hash) {
		return indexer.ErrSourceInconsistent
	}
	if safe != nil && finalized != nil && safe.Number > 0 && safe.Number-1 == finalized.Number && safe.ParentHash != finalized.Hash {
		return indexer.ErrFinalizedReorg
	}
	for _, m := range []*store.BlockRef{safe, finalized} {
		// Check the original observation before selecting even a prepared
		// prefix. The batch end or reorg overlap can replace head below.
		if m != nil && (m.Number == n && m.Hash != head.Reference.Hash ||
			n > 0 && m.Number == n-1 && m.Hash != head.Reference.ParentHash) {
			return indexer.ErrFinalizedReorg
		}
	}
	if finalized != nil {
		current, _, err := repository.Finality(ctx, s.ChainID)
		if err != nil {
			return err
		}
		// A contradiction at or below an accepted finality anchor stops
		// publication before even a valid-looking append can become visible.
		if current.Finalized != nil && finalized.Number <= current.Finalized.Number {
			if _, err := s.selectedMarker(ctx, repository, finalized); err != nil {
				return err
			}
			finalized = nil
		}
	}
	if err := s.selectHead(ctx, repository, canonicalizer, head, tip, present, safe, finalized); err != nil {
		return err
	}
	if markerErr != nil {
		return fmt.Errorf("read safe/finalized heads: %w", markerErr)
	}
	return s.updateAvailableFinality(ctx, repository, canonicalizer, safe, finalized)
}

func (s *Service) selectHead(ctx context.Context, repository store.Repository, canonicalizer *indexer.Canonicalizer, head HeadObservation, tip store.BlockRef, present bool, markers ...*store.BlockRef) error {
	n := head.Reference.Number
	switch {
	case !present:
		// A single verified block is the smallest useful initial window.
		if resumed, err := repository.ResumePrepared(ctx, s.ChainID, store.BlockRange{Start: n, End: n}, head.Reference.Hash, nil, nil); err != nil || resumed {
			if resumed {
				s.signalEvents()
			}
			return err
		}
		bundle, err := fetchObserved(ctx, head, head.Reference.Number)
		if err != nil {
			return err
		}
		if _, err = repository.CommitCanonicalSegment(ctx, s.ChainID, []chainbundle.Bundle{bundle}); err != nil {
			return err
		}
		s.signalEvents()
	case n <= tip.Number:
		if head.Reference.Hash != tip.Hash {
			if err := s.applyOverlap(ctx, canonicalizer, head, markers...); err != nil {
				return err
			}
		}
	default:
		// The selected header at H on this same authority supplies the overlap.
		// No work or allocation here is proportional to N-H.
		if n-tip.Number > 1 || head.Reference.ParentHash != tip.Hash {
			overlap, err := head.At(ctx, tip.Number)
			if err != nil {
				return fmt.Errorf("observe overlap: %w", err)
			}
			if n-tip.Number == 1 && head.Reference.ParentHash != overlap.Reference.Hash {
				return indexer.ErrGap
			}
			if overlap.Reference.Hash != tip.Hash {
				if overlap.confirmRemoval != nil {
					if err := overlap.confirmRemoval(ctx, false); err != nil {
						return err
					}
				}
				return s.applyOverlap(ctx, canonicalizer, overlap, markers...)
			}
		}
		if err := canonicalizer.CheckMarkers(ctx, tip, nil, markers...); err != nil {
			return err
		}
		target := store.BlockRange{Start: tip.Number + 1, End: tip.Number + min(n-tip.Number, s.backfillBatchBlocks())}
		path, err := s.constrainedPath(ctx, tip, target, head, markers)
		if err != nil {
			return err
		}
		if len(path) > 0 {
			head = path[len(path)-1]
			target.End = head.Reference.Number
		}
		return s.extend(ctx, tip, target, nil, repository, head, path)
	}
	return nil
}

// constrainedPath proves the whole bounded parent chain through the
// furthest observed marker before any prepared range or prefix can be
// selected. A nearer marker must agree with that same chain.
func (s *Service) constrainedPath(ctx context.Context, edge store.BlockRef, target store.BlockRange, head HeadObservation, markers []*store.BlockRef) ([]HeadObservation, error) {
	end := edge.Number
	for _, m := range markers {
		if m != nil && m.Number <= target.End {
			end = max(end, m.Number)
		}
	}
	if end == edge.Number {
		return nil, nil
	}
	path := make([]HeadObservation, end-edge.Number)
	var group sync.WaitGroup
	failures := make([]error, len(path))
	for start := 0; start < len(path); start += s.workerCount() {
		for i := start; i < min(start+s.workerCount(), len(path)); i++ {
			n := target.Start + uint64(i)
			if n == head.Reference.Number {
				path[i] = head
				continue
			}
			group.Go(func() { path[i], failures[i] = head.At(ctx, n) })
		}
		group.Wait()
		for i := start; i < min(start+s.workerCount(), len(path)); i++ {
			if failures[i] != nil {
				return nil, failures[i]
			}
			ref := path[i].Reference
			if ref.Number != edge.Number+1 || ref.ParentHash != edge.Hash {
				return nil, indexer.ErrFinalizedReorg
			}
			for _, m := range markers {
				if m != nil && m.Number == ref.Number && m.Hash != ref.Hash {
					return nil, indexer.ErrFinalizedReorg
				}
			}
			edge = ref
		}
	}
	return path, nil
}

func fetchObserved(ctx context.Context, head HeadObservation, height uint64) (chainbundle.Bundle, error) {
	if height != head.Reference.Number {
		var err error
		head, err = head.At(ctx, height)
		if err != nil {
			return chainbundle.Bundle{}, err
		}
	}
	bundle, err := head.Fetch(ctx)
	if err != nil {
		return chainbundle.Bundle{}, err
	}
	if ref, err := store.RefFromBundle(bundle); err != nil || ref != head.Reference {
		return chainbundle.Bundle{}, indexer.ErrSourceInconsistent
	}
	return bundle, nil
}

func (s *Service) applyOverlap(ctx context.Context, c *indexer.Canonicalizer, observation HeadObservation, markers ...*store.BlockRef) error {
	bundle, err := fetchObserved(ctx, observation, observation.Reference.Number)
	if err != nil {
		return err
	}
	result, err := c.ApplyHead(ctx, bundle, markers...)
	if err != nil {
		return err
	}
	s.publish(result)
	return nil
}

func (s *Service) updateAvailableFinality(ctx context.Context, repo store.Repository, c *indexer.Canonicalizer, safe, finalized *store.BlockRef) error {
	if safe == nil && finalized == nil {
		return nil
	}
	current, _, err := repo.Finality(ctx, s.ChainID)
	if err != nil {
		return err
	}
	finalized, err = s.selectedMarker(ctx, repo, finalized)
	if err != nil {
		return err
	}
	safe, err = s.selectedMarker(ctx, repo, safe)
	if err != nil {
		return err
	}
	if safe == nil && finalized == nil {
		return nil
	}
	if finalized == nil {
		finalized = current.Finalized
	}
	if safe == nil {
		safe = current.Safe
	}
	if safe != nil && finalized != nil && safe.Number < finalized.Number {
		safe = nil
	}
	return c.UpdateFinality(ctx, safe, finalized)
}

func (s *Service) selectedMarker(ctx context.Context, repo store.Repository, ref *store.BlockRef) (*store.BlockRef, error) {
	if ref == nil {
		return nil, nil
	}
	block, exists, err := repo.CanonicalBlock(ctx, s.ChainID, ref.Number)
	if err != nil || !exists {
		// Markers outside the window have no local ancestry proof yet.
		return nil, err
	}
	if block.Hash != ref.Hash {
		return nil, indexer.ErrFinalizedReorg
	}
	return &block, nil
}

// Only the owner of the batch adjacent to L may prepend history. Its fetches
// run in parallel. A replica cannot create a second public interval.
func (s *syncSession) backfillOnce(ctx context.Context, owner string) (bool, error) {
	coverage, exists, err := s.writer.Coverage(ctx, s.ChainID)
	if err != nil {
		return false, fmt.Errorf("read chain window: %w", err)
	}
	if !exists {
		return false, store.ErrIndexNotConfigured
	}
	if coverage.Lowest == nil || coverage.FromStart() {
		return false, nil
	}
	left := *coverage.Lowest
	count := min(left.Number-coverage.ConfiguredStart, s.backfillBatchBlocks())
	target := store.BlockRange{Start: left.Number - count, End: left.Number - 1}
	lease, claimed, err := s.writer.ClaimBackfillRange(ctx, s.ChainID, target, owner, s.now(), s.leaseDuration())
	if err != nil || !claimed {
		return false, err
	}
	err = s.extend(ctx, left, target, &lease, s.writer, HeadObservation{}, nil)
	if err != nil {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(s.leaseDuration(), 5*time.Second))
		defer cancel()
		_ = s.writer.ReleaseBackfillRange(release, lease)
		return true, err
	}
	return true, nil
}

// extend consumes parallel downloads in parent order starting at the selected
// edge. Every commit is in ascending height order, including left expansions.
// A missing block flushes only the already verified adjacent portion.
func (s *Service) extend(ctx context.Context, edge store.BlockRef, target store.BlockRange, lease *store.BackfillLease, repo store.Repository, head HeadObservation, path []HeadObservation) error {
	left := lease != nil
	var tip *store.Anchor
	if !left {
		anchor, err := repo.CanonicalAnchor(ctx, s.ChainID, edge.Number)
		if err != nil {
			return err
		}
		if anchor.Hash != edge.Hash {
			return store.ErrConflict
		}
		tip = &anchor
	}
	// Prior evidence is reusable only after re-observing the exact right
	// endpoint. The selected left edge already authenticates its parent.
	if left || target.End == head.Reference.Number {
		endHash := head.Reference.Hash
		if left {
			endHash = edge.ParentHash
		}
		if resumed, err := repo.ResumePrepared(ctx, s.ChainID, target, endHash, tip, lease); err != nil || resumed {
			if resumed {
				s.signalEvents()
			}
			return err
		}
	}
	limit := chainbundle.WorkSize{RawBytes: s.backfillBatchBytes() / 2, Rows: s.backfillBatchRows() / 2}
	var work chainbundle.WorkSize
	var pending []chainbundle.Bundle
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		var err error
		if left {
			slices.Reverse(pending)
			_, err = repo.CommitBackfillSegment(ctx, *lease, pending)
		} else {
			_, err = repo.AppendAfter(ctx, s.ChainID, *tip, pending)
		}
		if err != nil {
			return err
		}
		pending = nil
		work = chainbundle.WorkSize{}
		s.signalEvents()
		return nil
	}
	count := target.End - target.Start + 1
	for offset := uint64(0); offset < count; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if left && s.now().Add(s.leaseDuration()/2).After(lease.ExpiresAt) {
			next, err := repo.RenewBackfillRange(ctx, *lease, s.now(), s.leaseDuration())
			if err != nil {
				return err
			}
			*lease = next
		}
		type download struct {
			height uint64
			bundle chainbundle.Bundle
			err    error
		}
		batch := make([]download, min(count-offset, uint64(s.workerCount())))
		var group sync.WaitGroup
		for i := range batch {
			item := &batch[i]
			index := offset + uint64(i)
			group.Go(func() {
				if left {
					item.height = target.End - index
					item.bundle, item.err = s.Source.BundleByNumber(ctx, ethrpc.PurposeHistory, item.height)
				} else {
					item.height = target.Start + index
					observed := head
					if len(path) != 0 {
						observed = path[index]
					}
					item.bundle, item.err = fetchObserved(ctx, observed, item.height)
				}
			})
		}
		group.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, item := range batch {
			if errors.Is(item.err, indexer.ErrSourceInconsistent) {
				return item.err
			}
			if item.err != nil {
				return errors.Join(flush(), fmt.Errorf("fetch block %d: %w", item.height, item.err))
			}
			ref, err := store.RefFromBundle(item.bundle)
			if err != nil || ref.Number != item.height {
				return indexer.ErrSourceInconsistent
			}
			if left && ref.Hash != edge.ParentHash || !left && ref.ParentHash != edge.Hash {
				return fmt.Errorf("%w: boundary changed at %d", indexer.ErrGap, item.height)
			}
			size, err := chainbundle.MeasureWork(item.bundle)
			if err != nil {
				return errors.Join(flush(), err)
			}
			if size.RawBytes > limit.RawBytes || size.Rows > limit.Rows {
				return errors.Join(flush(), fmt.Errorf("%w: block %d", ErrBackfillWorkLimit, item.height))
			}
			if size.RawBytes > limit.RawBytes-work.RawBytes || size.Rows > limit.Rows-work.Rows {
				if err := flush(); err != nil {
					return err
				}
				if !left {
					// This partial flush installed the parent of the next chunk.
					*tip, err = repo.CanonicalAnchor(ctx, s.ChainID, edge.Number)
					if err != nil {
						return err
					}
				}
			}
			work.RawBytes += size.RawBytes
			work.Rows += size.Rows
			pending = append(pending, item.bundle)
			edge = ref
		}
		offset += uint64(len(batch))
	}
	return flush()
}
