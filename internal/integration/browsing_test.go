//go:build integration

package integration_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/store"
)

func TestBrowsingReturnsPublishedIslandsAndFencesLatePublication(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	contract, from, recipient := testAddress(30), testAddress(31), testAddress(32)
	var blocks []chainbundle.Bundle
	parent := testHash(0)
	for n := range uint64(4) {
		block := derivedTokenBundle(t, n, testHash(230000+n), parent, testHash(231000+n), "browsing", contract, from, recipient, 10+n)
		if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, block)
		parent = block.Block.Hash()
	}
	reader, _ := catalog.NewPostgres(db, catalog.Options{})
	request := catalog.TokenEventRequest{ChainID: "1", TokenAddress: contract.String(), Limit: 1}
	pending, err := reader.TokenEvents(ctx, request)
	if err != nil || len(pending.Items) != 0 || pending.Snapshot.Browsing.State != "pending" {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	// A missing latest block and a hole at block 1 must not hide blocks 0 and 2.
	markTokenStageComplete(t, ctx, db, blocks[0])
	markTokenStageComplete(t, ctx, db, blocks[2])
	first, err := reader.TokenEvents(ctx, request)
	if err != nil || len(first.Items) != 1 || first.Items[0].BlockNumber != "2" || first.NextCursor == "" || first.Snapshot.Browsing.State != "partial" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	request.Cursor = first.NextCursor
	second, err := reader.TokenEvents(ctx, request)
	if err != nil || len(second.Items) != 1 || second.Items[0].BlockNumber != "0" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	// Publishing above a frozen snapshot must not invalidate its traversal.
	extra := derivedTokenBundle(t, 4, testHash(230004), parent, testHash(231004), "browsing-later", contract, from, recipient, 14)
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{extra}); err != nil {
		t.Fatal(err)
	}
	markTokenStageComplete(t, ctx, db, extra)
	if _, err := reader.TokenEvents(ctx, request); err != nil {
		t.Fatalf("later block invalidated cursor: %v", err)
	}
	markTokenStageComplete(t, ctx, db, blocks[1])
	if _, err := reader.TokenEvents(ctx, request); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("late publication cursor=%v", err)
	}
	markTokenStageComplete(t, ctx, db, blocks[3])
	request.Cursor = ""
	full, err := reader.TokenEvents(ctx, request)
	if err != nil || full.Snapshot.Browsing.State != "complete" {
		t.Fatalf("full=%+v err=%v", full, err)
	}
	queue, _ := enrich.NewPostgresJobQueue(db)
	word, _ := enrich.ParseWord(blocks[2].Block.Hash().Hex())
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.TokenStage, ChainID: "1", BlockHash: word, BlockNumber: 2, Replay: enrich.ReplaySource{Kind: "browsing-test", Key: "replay"}}); err != nil {
		t.Fatal(err)
	}
	request.Cursor = full.NextCursor
	if _, err := reader.TokenEvents(ctx, request); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("replay cursor=%v", err)
	}
	request.Cursor = ""
	request.Limit = 10
	partial, err := reader.TokenEvents(ctx, request)
	if err != nil || partial.Snapshot.Browsing.State != "partial" {
		t.Fatalf("replay partial=%+v err=%v", partial, err)
	}
	for _, item := range partial.Items {
		if item.BlockNumber == "2" {
			t.Fatal("replay exposed revoked rows")
		}
	}
}

func TestActivityPositionsExcludeLaterHistoryAndDetectRepair(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	contract, from, account := testAddress(30), testAddress(31), testAddress(32)
	parent := testHash(0)
	blocks := make([]chainbundle.Bundle, 3)
	for n := range uint64(len(blocks)) {
		blocks[n] = derivedTokenBundle(t, n, testHash(240000+n), parent, testHash(241000+n), "positions", contract, from, account, n+10)
		parent = blocks[n].Block.Hash()
	}
	if _, err := core.CommitCanonicalSegment(ctx, "1", blocks[1:]); err != nil {
		t.Fatal(err)
	}
	publish := func(block chainbundle.Bundle) {
		t.Helper()
		markTokenStageComplete(t, ctx, db, block)
		// Model event history without any contract observations in [1,2].
		// A newer explicit unknown would shadow the genesis metadata even
		// after refreshing the browsing range.
		execFixture(t, ctx, db, `DELETE FROM token_contracts
          WHERE chain_id=1 AND address=$1 AND observed_block_hash=$2 AND standard='unknown'`,
			contract.Bytes(), block.Block.Hash().Bytes())
		tx := block.Block.Transactions()[0]
		var root map[string]any
		if err := json.Unmarshal(traceStageCallTracerResponse(t, tx), &root); err != nil {
			t.Fatal(err)
		}
		root["calls"] = []any{map[string]any{
			"type": "CALL", "from": tx.To().Hex(), "to": account.Hex(),
			"value": "0x1", "gas": "0x100", "gasUsed": "0x80", "input": "0x", "output": "0x",
		}}
		trace, err := json.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		publishTraceFixture(t, ctx, db, block, trace, enrich.ReplaySource{})
	}
	publish(blocks[1])
	publish(blocks[2])
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	type page struct {
		snapshot catalog.Snapshot
		next     string
		heights  []string
		decimals *uint8
	}
	pages := map[string]func(string) (page, error){
		"logs": func(cursor string) (page, error) {
			result, err := reader.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: contract.Hex(), Limit: 1, Cursor: cursor})
			p := page{snapshot: result.Snapshot, next: result.NextCursor}
			for _, item := range result.Items {
				p.heights = append(p.heights, item.BlockNumber)
			}
			return p, err
		},
		"events": func(cursor string) (page, error) {
			result, err := reader.TokenEvents(ctx, catalog.TokenEventRequest{ChainID: "1", TokenAddress: contract.Hex(), Limit: 1, Cursor: cursor})
			p := page{snapshot: result.Snapshot, next: result.NextCursor}
			for _, item := range result.Items {
				p.heights = append(p.heights, item.BlockNumber)
				p.decimals = item.Decimals
			}
			return p, err
		},
		"transfers": func(cursor string) (page, error) {
			result, err := reader.AddressERC20Transfers(ctx, catalog.AddressActivityRequest{ChainID: "1", Address: account.Hex(), Limit: 1, Cursor: cursor})
			p := page{snapshot: result.Snapshot, next: result.NextCursor}
			for _, item := range result.Items {
				p.heights = append(p.heights, item.BlockNumber)
				p.decimals = item.Decimals
			}
			return p, err
		},
		"internal": func(cursor string) (page, error) {
			result, err := reader.AddressInternalTransactions(ctx, catalog.AddressActivityRequest{ChainID: "1", Address: account.Hex(), Limit: 1, Cursor: cursor})
			p := page{snapshot: result.Snapshot, next: result.NextCursor}
			for _, item := range result.Items {
				p.heights = append(p.heights, item.BlockNumber)
			}
			return p, err
		},
	}
	cursors := map[string]string{}
	for name, read := range pages {
		first, err := read("")
		if err != nil || first.next == "" || first.decimals != nil || len(first.heights) != 1 || first.heights[0] != "2" || first.snapshot.Browsing.State != "partial" {
			t.Fatalf("%s first page=%+v err=%v", name, first, err)
		}
		cursors[name] = first.next
	}
	prependHistory(t, ctx, core, blocks[:1])
	publish(blocks[0])
	insertTokenObservation(t, ctx, db, blocks[0], contract, testHash(242000), "backfilled")
	for name, read := range pages {
		second, err := read(cursors[name])
		if err != nil || second.next != "" || second.decimals != nil || len(second.heights) != 1 || second.heights[0] != "1" ||
			second.snapshot.Browsing.FromBlock != "1" || second.snapshot.Browsing.State != "partial" {
			t.Errorf("%s expanded beyond [1,2] after backfill: page=%+v err=%v", name, second, err)
		}
		fresh, err := read("")
		if err != nil || fresh.snapshot.Browsing.FromBlock != "0" || fresh.snapshot.Browsing.State != "complete" {
			t.Fatalf("%s refreshed page=%+v err=%v", name, fresh, err)
		}
		if (name == "events" || name == "transfers") && (fresh.decimals == nil || *fresh.decimals != 18) {
			t.Fatalf("%s missed refreshed decimals", name)
		}
		middle, err := read(fresh.next)
		if err != nil || middle.next == "" {
			t.Fatalf("%s missing continuation to genesis: page=%+v err=%v", name, middle, err)
		}
		last, err := read(middle.next)
		if err != nil || len(last.heights) != 1 || last.heights[0] != "0" || last.next != "" {
			t.Fatalf("%s missing genesis after refresh: page=%+v err=%v", name, last, err)
		}
		cursors[name] = fresh.next
	}
	repaired, err := withIntegrationBlockRawField(blocks[1], "providerNote", "corrected")
	if err != nil {
		t.Fatal(err)
	}
	if err := core.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	for name, read := range pages {
		if _, err := read(cursors[name]); !errors.Is(err, catalog.ErrInvalidCursor) {
			t.Errorf("%s accepted a same-hash repair: %v", name, err)
		}
	}
}
