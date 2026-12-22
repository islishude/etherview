package store

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/chainbundle"
)

const MaxBackfillRangeBlocks uint64 = 256

// BlockRange is an inclusive canonical-height interval.
type BlockRange struct {
	Start uint64
	End   uint64
}

// CoreCoverage is either empty or one parent-linked window [Lowest, Highest].
// ConfiguredStart is the historical goal. Reaching it establishes a prefix
// checkpoint, independently of whether the right edge has caught the node.
type CoreCoverage struct {
	ConfiguredStart uint64
	Lowest, Highest *BlockRef
}

func (c CoreCoverage) FromStart() bool {
	return c.Lowest != nil && c.Lowest.Number == c.ConfiguredStart
}

type BackfillLease struct {
	ChainID   string
	Range     BlockRange
	Owner     string
	Token     string
	ExpiresAt time.Time
}

func validateCanonicalSegment(bundles []chainbundle.Bundle) ([]BlockRef, []chainbundle.Bundle, error) {
	if len(bundles) == 0 {
		return nil, nil, errors.New("canonical segment is empty")
	}
	references := make([]BlockRef, len(bundles))
	copies := make([]chainbundle.Bundle, len(bundles))
	for index, bundle := range bundles {
		copy, err := cloneBundle(bundle)
		if err != nil {
			return nil, nil, fmt.Errorf("own canonical segment block %d: %w", index, err)
		}
		reference, err := RefFromBundle(copy)
		if err != nil {
			return nil, nil, fmt.Errorf("canonical segment block %d: %w", index, err)
		}
		if index > 0 {
			previous := references[index-1]
			if previous.Number == math.MaxUint64 || reference.Number != previous.Number+1 ||
				reference.ParentHash != previous.Hash {
				return nil, nil, fmt.Errorf("%w: canonical segment block %d does not descend from block %d", ErrConflict, reference.Number, previous.Number)
			}
		}
		references[index], copies[index] = reference, copy
	}
	return references, copies, nil
}

// extendWindow runs after the store has checked the hashes of any overlap
// and both neighbours. A leased history write must end exactly below L.
func extendWindow(current *BlockRange, segment BlockRange, lease *BackfillLease) (BlockRange, error) {
	if lease != nil {
		if !canPrepend(current, segment) || segment.Start < lease.Range.Start || segment.End > lease.Range.End {
			return BlockRange{}, fmt.Errorf("%w: history no longer meets the left boundary", ErrConflict)
		}
		return BlockRange{Start: segment.Start, End: current.End}, nil
	}
	if current == nil {
		return segment, nil
	}
	if segment.Start < current.Start || segment.Start > current.End && segment.Start-current.End > 1 {
		return BlockRange{}, fmt.Errorf("%w: live segment must extend the right boundary", ErrConflict)
	}
	return BlockRange{Start: current.Start, End: max(current.End, segment.End)}, nil
}

func canPrepend(window *BlockRange, target BlockRange) bool {
	return window != nil && window.Start != 0 && target.End == window.Start-1
}

func validateBackfillClaim(target BlockRange, owner string, now time.Time, ttl time.Duration) error {
	if target.End < target.Start {
		return errors.New("backfill range ends before it starts")
	}
	if target.End-target.Start >= MaxBackfillRangeBlocks {
		return fmt.Errorf("backfill range exceeds %d blocks", MaxBackfillRangeBlocks)
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || len(owner) > 128 {
		return errors.New("backfill lease owner must contain 1 to 128 characters")
	}
	if now.IsZero() {
		return errors.New("backfill lease time is required")
	}
	if ttl < time.Microsecond {
		return errors.New("backfill lease TTL must be at least a microsecond")
	}
	if now.Add(ttl).Before(now) {
		return errors.New("backfill lease expiry overflows time")
	}
	return nil
}

func validateBackfillLease(lease BackfillLease) error {
	if _, err := normalizeChainID(lease.ChainID); err != nil {
		return err
	}
	if lease.Range.End < lease.Range.Start {
		return errors.New("backfill lease range ends before it starts")
	}
	if strings.TrimSpace(lease.Owner) == "" || len(lease.Owner) > 128 {
		return errors.New("backfill lease owner is invalid")
	}
	if _, err := uuid.Parse(lease.Token); err != nil {
		return errors.New("backfill lease token is invalid")
	}
	if lease.ExpiresAt.IsZero() {
		return errors.New("backfill lease expiry is required")
	}
	return nil
}

func newBackfillLease(chainID string, target BlockRange, owner string, now time.Time, ttl time.Duration) BackfillLease {
	return BackfillLease{
		ChainID: chainID, Range: target, Owner: strings.TrimSpace(owner),
		Token: uuid.NewString(), ExpiresAt: now.UTC().Add(ttl),
	}
}

func readEdges(start uint64, window *BlockRange, lookup func(uint64) (BlockRef, bool, error)) (CoreCoverage, error) {
	c := CoreCoverage{ConfiguredStart: start}
	if window == nil {
		return c, nil
	}
	if window.Start < start {
		return c, errors.New("window precedes configured start")
	}
	low, ok, err := lookup(window.Start)
	if err != nil {
		return c, err
	}
	if !ok {
		return c, errors.New("missing left boundary")
	}
	high := low
	if window.End != window.Start {
		high, ok, err = lookup(window.End)
		if err != nil {
			return c, err
		}
		if !ok {
			return c, errors.New("missing right boundary")
		}
	}
	c.Lowest, c.Highest = &low, &high
	return c, nil
}

func reorgWindow(window *BlockRange, start uint64, reorg Reorg) (BlockRange, error) {
	if window == nil {
		return BlockRange{}, fmt.Errorf("%w: no selected window", ErrConflict)
	}
	if len(reorg.Detached) == 0 || reorg.Detached[0].Number != window.End {
		return BlockRange{}, fmt.Errorf("%w: replacement must detach the current head", ErrConflict)
	}
	next := BlockRange{Start: window.Start, End: reorg.Checkpoint.ContiguousThrough}
	if len(reorg.BeforeWindow) > 0 {
		if reorg.Ancestor.Number < start || reorg.Detached[len(reorg.Detached)-1].Number != window.Start {
			return BlockRange{}, fmt.Errorf("%w: left boundary changed", ErrConflict)
		}
		next.Start = reorg.Ancestor.Number
	}
	return next, nil
}
