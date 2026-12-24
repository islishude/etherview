package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
)

func TestMemoryCoverageRequiresAdjacentVerifiedSegment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repository := NewMemoryRepository()
	if _, exists, err := repository.Coverage(ctx, "1"); err != nil || exists {
		t.Fatalf("unconfigured coverage exists=%v error=%v", exists, err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 1); !errors.Is(err, ErrIndexConfigurationMismatch) {
		t.Fatalf("configuration mismatch error=%v", err)
	}

	blockZero := storeTestBundle(0, common.Hash{}, 10)
	blockZeroRef := mustStoreTestRef(t, blockZero)
	blockOne := storeTestBundle(1, blockZeroRef.Hash, 11)
	blockOneRef := mustStoreTestRef(t, blockOne)
	blockTwo := storeTestBundle(2, blockOneRef.Hash, 12)
	blockTwoRef := mustStoreTestRef(t, blockTwo)
	coverage, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{blockTwo})
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Lowest == nil || *coverage.Lowest != blockTwoRef || *coverage.Highest != blockTwoRef {
		t.Fatal("initial window does not match the head")
	}
	if _, exists, err := repository.Checkpoint(ctx, "1", CoreCheckpoint); err != nil || exists {
		t.Fatalf("recent window advanced checkpoint: exists=%v error=%v", exists, err)
	}

	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{blockZero}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted disconnected genesis: %v", err)
	}
	badBoundary := storeTestBundle(1, storeTestHash(99), 11)
	badBoundaryRef := mustStoreTestRef(t, badBoundary)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{badBoundary}); !errors.Is(err, ErrConflict) {
		t.Fatalf("boundary mismatch error=%v", err)
	}
	if _, exists, err := repository.CanonicalBlock(ctx, "1", 1); err != nil || exists {
		t.Fatalf("failed segment left canonical block: exists=%v error=%v", exists, err)
	}
	if _, exists, err := repository.BundleByHash(ctx, "1", badBoundaryRef.Hash); err != nil || exists {
		t.Fatalf("failed segment left block facts: exists=%v error=%v", exists, err)
	}
	coverage, exists, err := repository.Coverage(ctx, "1")
	if err != nil || !exists {
		t.Fatalf("coverage exists=%v error=%v", exists, err)
	}
	if coverage.Lowest.Number != 2 || coverage.Highest.Number != 2 {
		t.Fatal("failed commit changed window")
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{blockOne}); !errors.Is(err, ErrConflict) {
		t.Fatalf("unleased prepend accepted: %v", err)
	}
	lease, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 0, End: 1}, "worker", time.Now(), time.Minute)
	if err != nil || !claimed {
		t.Fatalf("claim history=%t err=%v", claimed, err)
	}
	coverage, err = repository.CommitBackfillSegment(ctx, lease, []chainbundle.Bundle{blockZero, blockOne})
	if err != nil || !coverage.FromStart() || *coverage.Highest != blockTwoRef {
		t.Fatalf("window=%+v err=%v", coverage, err)
	}
	checkpoint, exists, err := repository.Checkpoint(ctx, "1", CoreCheckpoint)
	if err != nil || !exists || checkpoint.ContiguousThrough != 2 || checkpoint.BlockHash != blockTwoRef.Hash {
		t.Fatalf("checkpoint=%+v exists=%v error=%v", checkpoint, exists, err)
	}
}

func TestMemoryBackfillRangeLeasesExpireRenewReleaseAndCompleteFromCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repository := NewMemoryRepository()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	chain := storeTestChain(t, 5, 20)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", chain[4:]); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	lease, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 2, End: 3}, "worker-a", now, time.Minute)
	if err != nil || !claimed {
		t.Fatalf("claim=%+v claimed=%v error=%v", lease, claimed, err)
	}
	if _, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 3, End: 4}, "worker-b", now, time.Minute); err != nil || claimed {
		t.Fatalf("overlap claimed=%v error=%v", claimed, err)
	}

	reclaimed, claimed, err := repository.ClaimBackfillRange(
		ctx, "1", lease.Range, "worker-b", now.Add(2*time.Minute), time.Minute,
	)
	if err != nil || !claimed || reclaimed.Token == lease.Token {
		t.Fatalf("reclaim=%+v claimed=%v error=%v", reclaimed, claimed, err)
	}
	if _, err := repository.RenewBackfillRange(ctx, lease, now.Add(2*time.Minute), time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale renew error=%v", err)
	}
	renewed, err := repository.RenewBackfillRange(ctx, reclaimed, now.Add(2*time.Minute+time.Second), 2*time.Minute)
	if err != nil || !renewed.ExpiresAt.After(reclaimed.ExpiresAt) {
		t.Fatalf("renewed=%+v error=%v", renewed, err)
	}
	if _, err := repository.CommitBackfillSegment(ctx, renewed, chain[2:4]); err != nil {
		t.Fatal(err)
	}
	if err := repository.ReleaseBackfillRange(ctx, renewed); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("consumed lease reused with error=%v", err)
	}
	if _, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 1, End: 2}, "worker-c", now, time.Minute); err != nil || claimed {
		t.Fatalf("partly covered range claimed=%v error=%v", claimed, err)
	}

	released, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 0, End: 1}, "worker-c", now, time.Minute)
	if err != nil || !claimed {
		t.Fatalf("release fixture claim=%v error=%v", claimed, err)
	}
	if err := repository.ReleaseBackfillRange(ctx, released); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := repository.ClaimBackfillRange(ctx, "1", released.Range, "worker-d", now, time.Minute); err != nil || !claimed {
		t.Fatalf("released range reclaimed=%v error=%v", claimed, err)
	}
	if _, _, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 10, End: 266}, "worker", now, time.Minute); err == nil {
		t.Fatal("oversized backfill range was accepted")
	}
}

func TestMemoryBackfillLeaseContentionHasSingleWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repository := NewMemoryRepository()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", storeTestChain(t, 22, 1)[21:]); err != nil {
		t.Fatal(err)
	}
	const contenders = 16
	start := make(chan struct{})
	type result struct {
		lease   BackfillLease
		claimed bool
		err     error
	}
	results := make(chan result, contenders)
	var wait sync.WaitGroup
	for index := range contenders {
		wait.Go(func() {
			<-start
			lease, claimed, err := repository.ClaimBackfillRange(
				ctx, "1", BlockRange{Start: 10, End: 20}, fmt.Sprintf("worker-%d", index),
				time.Now().UTC(), time.Minute,
			)
			results <- result{lease: lease, claimed: claimed, err: err}
		})
	}
	close(start)
	wait.Wait()
	close(results)
	winners := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.claimed {
			winners++
			if err := validateBackfillLease(result.lease); err != nil {
				t.Fatalf("winner lease=%+v error=%v", result.lease, err)
			}
		}
	}
	if winners != 1 {
		t.Fatalf("lease winners=%d, want 1", winners)
	}
}

func TestRestartAfterPartialBackfillOnlyReclaimsRemainingHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repository := NewMemoryRepository()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	chain := storeTestChain(t, 3, 1)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", chain[2:]); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	lease, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 0, End: 1}, "old", now, time.Minute)
	if err != nil || !claimed {
		t.Fatalf("lease=%+v claimed=%v error=%v", lease, claimed, err)
	}
	if _, err := repository.CommitBackfillSegment(ctx, lease, chain[1:2]); err != nil {
		t.Fatal(err)
	}
	afterCrash := now.Add(2 * time.Minute)
	if _, claimed, err := repository.ClaimBackfillRange(ctx, "1", lease.Range, "new", afterCrash, time.Minute); err != nil || claimed {
		t.Fatalf("partially committed range reclaimed=%v error=%v", claimed, err)
	}
	next, claimed, err := repository.ClaimBackfillRange(ctx, "1", BlockRange{Start: 0, End: 0}, "new", afterCrash, time.Minute)
	if err != nil || !claimed {
		t.Fatalf("remaining history claimed=%v error=%v", claimed, err)
	}
	coverage, err := repository.CommitBackfillSegment(ctx, next, chain[:1])
	if err != nil || !coverage.FromStart() || coverage.Highest.Number != 2 {
		t.Fatalf("coverage=%+v error=%v", coverage, err)
	}
}

func mustStoreTestRef(t *testing.T, bundle chainbundle.Bundle) BlockRef {
	t.Helper()
	reference, err := RefFromBundle(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func storeTestChain(
	t *testing.T,
	length int,
	firstExtraData byte,
) []chainbundle.Bundle {
	t.Helper()
	chain := make([]chainbundle.Bundle, length)
	var parent common.Hash
	for index := range length {
		chain[index] = storeTestBundle(
			uint64(index),
			parent,
			firstExtraData+byte(index),
		)
		parent = mustStoreTestRef(t, chain[index]).Hash
	}
	return chain
}
