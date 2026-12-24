//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestAddressWithdrawalsUseNumericIndexOrderingAcrossStablePages(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	address, other := testAddress(1), testAddress(2)
	block := func(number uint64, parent common.Hash, withdrawals ...*types.Withdrawal) chainbundle.Bundle {
		t.Helper()
		bundle, err := newIntegrationBundle(integrationBundleOptions{
			Number: number, ParentHash: parent, Withdrawals: withdrawals,
		})
		if err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	block10 := block(10, testHash(9), &types.Withdrawal{Index: 2, Address: address, Validator: 102, Amount: 2})
	block11 := block(11, block10.Block.Hash(), &types.Withdrawal{Index: 9, Address: address, Validator: 109, Amount: 1})
	orphan12 := block(12, block11.Block.Hash(), &types.Withdrawal{Index: 999, Address: address, Validator: 999, Amount: 1})
	for _, bundle := range []chainbundle.Bundle{block10, block11, orphan12} {
		commitCanonical(t, ctx, repo, bundle)
	}
	block12 := block(12, block11.Block.Hash(),
		&types.Withdrawal{Index: 10, Address: address, Validator: 110, Amount: 3_200_000_000},
		&types.Withdrawal{Index: 11, Address: other, Validator: 200, Amount: 1})
	if err := repo.ApplyReorg(ctx, "1", store.Reorg{
		Ancestor: mustBlockRef(t, block11), Detached: []store.BlockRef{mustBlockRef(t, orphan12)},
		Attached: []chainbundle.Bundle{block12}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, block12)),
		Reason: "replace withdrawal at the same height",
	}); err != nil {
		t.Fatal(err)
	}

	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1, StartBlock: 10})
	if err != nil {
		t.Fatal(err)
	}
	first, page, err := reader.AddressWithdrawals(ctx, address.Hex(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].Index != "10" || first[1].Index != "9" || page.NextCursor == "" {
		t.Fatalf("first page=%+v cursor=%q", first, page.NextCursor)
	}

	// The configured history starts at 10. This is a complete range,
	// unlike a connected suffix with missing configured blocks.
	if b := page.Browsing; b == nil || b.State != "complete" || b.FromBlock != "10" || b.ToBlock != "12" || b.BlockHash != block12.Block.Hash().Hex() {
		t.Fatalf("withdrawal coverage: %+v", b)
	}
	canonical, err := reader.Block(ctx, "12")
	if err != nil || canonical.Withdrawals == nil || len(*canonical.Withdrawals) != 2 {
		t.Fatalf("replacement block withdrawals: %v err=%v", canonical.Withdrawals, err)
	}
	w := (*canonical.Withdrawals)[0]
	if first[0].BlockHash != canonical.Hash || first[0].Index != w.Index || first[0].Address != w.Address ||
		first[0].Amount != w.Amount || first[0].ValidatorIndex != w.ValidatorIndex {
		t.Fatalf("address withdrawal %+v disagrees with block %+v", first[0], w)
	}

	block13 := block(13, block12.Block.Hash(), &types.Withdrawal{Index: 12, Address: address, Validator: 111, Amount: 1})
	commitCanonical(t, ctx, repo, block13)
	second, next, err := reader.AddressWithdrawals(ctx, address.Hex(), page.NextCursor, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Index != "2" || next.NextCursor != "" || next.Browsing == nil || *next.Browsing != *page.Browsing {
		t.Fatalf("second page=%+v next=%q coverage=%+v", second, next.NextCursor, next.Browsing)
	}

	if err := repo.ApplyReorg(ctx, "1", store.Reorg{
		Ancestor: mustBlockRef(t, block11), Detached: []store.BlockRef{mustBlockRef(t, block13), mustBlockRef(t, block12)},
		Attached: []chainbundle.Bundle{orphan12}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, orphan12)),
		Reason: "detach the withdrawal snapshot",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reader.AddressWithdrawals(ctx, address.Hex(), page.NextCursor, 2); err == nil || err != httpapi.ErrInvalidCursor {
		t.Fatalf("detached snapshot cursor error=%v, want invalid cursor", err)
	}
}
