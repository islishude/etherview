//go:build integration

package integration_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestAddressDelegationHistoryUsesNumericPositionOrderingAcrossPages(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.ConfigureIndex(ctx, "1", 8); err != nil {
		t.Fatal(err)
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	authority := crypto.PubkeyToAddress(key.PublicKey)
	a, b, c, d := testAddress(41), testAddress(42), testAddress(43), testAddress(44)
	var clear common.Address
	code := func(address common.Address) string {
		if address == clear {
			return "0x"
		}
		return hexutil.Encode(types.AddressToDelegation(address))
	}
	// The two final changes share a transaction. Pad both position components
	// across 9/10 with ordinary transfers and skipped authorizations.
	blocks := make([]chainbundle.Bundle, 0, 4)
	service := &abiStateDiffByTransactionService{db: db, raw: make(map[common.Hash]json.RawMessage)}
	var parent common.Hash
	var previous common.Address
	var nonce, preNonce uint64
	for i, changes := range [][][]common.Address{{{a}}, {{b}}, {{clear}, {c}}, {{d, clear}}} {
		number := uint64(8 + i)
		var transactions []integrationTransactionOptions
		if number >= 10 {
			transactions = make([]integrationTransactionOptions, 9)
		}
		for _, targets := range changes {
			var auths []types.SetCodeAuthorization
			if number == 11 {
				for range 9 {
					skipped, err := types.SignSetCode(key, types.SetCodeAuthorization{Nonce: 99, Address: a})
					if err != nil {
						t.Fatal(err)
					}
					auths = append(auths, skipped)
				}
			}
			for _, target := range targets {
				auth, err := types.SignSetCode(key, types.SetCodeAuthorization{Nonce: nonce, Address: target})
				if err != nil {
					t.Fatal(err)
				}
				auths = append(auths, auth)
				nonce++
			}
			transactions = append(transactions, integrationTransactionOptions{Type: types.SetCodeTxType, To: &authority, Authorizations: auths})
		}
		for j := range transactions {
			transactions[j].Data = []byte{byte(number)}
		}
		block, err := newIntegrationBundle(integrationBundleOptions{Number: number, ParentHash: parent, Transactions: transactions, Withdrawals: []*types.Withdrawal{}})
		if err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, block)
		parent = block.Block.Hash()
		for j, transaction := range block.Block.Transactions() {
			if transaction.Type() != types.SetCodeTxType {
				service.raw[transaction.Hash()] = json.RawMessage(`{"pre":{},"post":{}}`)
				continue
			}
			sender, err := types.Sender(types.LatestSignerForChainID(transaction.ChainId()), transaction)
			if err != nil {
				t.Fatal(err)
			}
			auths := transaction.SetCodeAuthorizations()
			last := auths[len(auths)-1]
			raw, err := json.Marshal(map[string]any{
				"pre": map[string]any{
					sender.Hex():    map[string]any{"nonce": j},
					authority.Hex(): map[string]any{"nonce": preNonce, "code": code(previous)},
				},
				"post": map[string]any{
					sender.Hex():    map[string]any{"nonce": j + 1},
					authority.Hex(): map[string]any{"nonce": last.Nonce + 1, "code": code(last.Address)},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			service.raw[transaction.Hash()] = raw
			previous, preNonce = last.Address, last.Nonce+1
		}
	}
	if _, err := core.CommitCanonicalSegment(ctx, "1", blocks[1:]); err != nil {
		t.Fatal(err)
	}
	publish := func(block chainbundle.Bundle) {
		t.Helper()
		execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now() WHERE topic='core.block.canonical' AND message_key=$1`, block.Block.Hash().Hex())
		publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), service)
	}
	for _, block := range blocks[1:] {
		publish(block)
	}
	reader, err := catalog.NewPostgres(newMigratedPostgres(t), catalog.Options{PositionDB: db})
	if err != nil {
		t.Fatal(err)
	}
	read := func(cursor string, limit int) (catalog.DelegationHistoryPage, error) {
		return reader.AddressDelegations(ctx, catalog.AddressDelegationRequest{ChainID: "1", Address: authority.Hex(), Cursor: cursor, Limit: limit})
	}
	var items []catalog.DelegationHistoryItem
	cursor := ""
	for {
		page, err := read(cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		if page.Snapshot.Browsing == nil || page.Snapshot.Browsing.State != "partial" || page.Snapshot.Browsing.FromBlock != "9" || page.Snapshot.BlockNumber != "11" {
			t.Fatalf("unfrozen snapshot %+v", page.Snapshot)
		}
		if cursor == "" {
			prependHistory(t, ctx, core, blocks[:1])
			publish(blocks[0])
			commitCanonical(t, ctx, core, testBundle(12, testHash(55512), parent, testHash(55612), "after-delegation"))
		}
		items = append(items, page.Items...)
		if page.NextCursor == "" {
			break
		}
		if len(items) >= 5 {
			t.Fatal("delegation traversal did not terminate")
		}
		cursor = page.NextCursor
	}
	positions := []string{"11/9/10", "11/9/9", "10/10/0", "10/9/0", "9/0/0"}
	kinds := []string{"cleared", "redelegated", "delegated", "cleared", "redelegated"}
	if len(items) != len(positions) {
		t.Fatalf("history=%+v", items)
	}
	for i, item := range items {
		if item.BlockNumber+"/"+item.TransactionIndex+"/"+item.AuthorizationIndex != positions[i] || item.Kind != kinds[i] {
			t.Fatalf("item %d = %+v", i, item)
		}
	}
	if items[4].PreviousDelegate == nil || *items[4].PreviousDelegate != a.Hex() {
		t.Fatalf("prior delegate outside window: %+v", items[4])
	}
	fresh, err := read("", 10)
	if err != nil || len(fresh.Items) != 6 || fresh.Snapshot.BlockNumber != "12" {
		t.Fatalf("refresh=%+v err=%v", fresh, err)
	}
	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	word, _ := enrich.ParseWord(blocks[2].Block.Hash().Hex())
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{Stage: enrich.StateDiffStage, ChainID: "1", BlockHash: word, BlockNumber: 10, Replay: enrich.ReplaySource{Kind: "delegation-test", Key: "replay"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := read(cursor, 2); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("withdrawn evidence cursor=%v", err)
	}
	gap, err := read("", 10)
	if err != nil || len(gap.Items) != 4 || gap.Items[1].PreviousDelegate == nil || *gap.Items[1].PreviousDelegate != c.Hex() {
		t.Fatalf("gap history=%+v err=%v", gap, err)
	}
}

func TestAddressDelegationHistoryExistenceUsesCanonicalAppliedRowsAtReference(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	core, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	one := testBundle(1, testHash(1701), testHash(0), testHash(1801), "delegation")
	two := testBundle(2, testHash(1702), one.Block.Hash(), testHash(1802), "cleared")
	three := testBundle(3, testHash(1703), two.Block.Hash(), testHash(1803), "future")
	for _, block := range []chainbundle.Bundle{one, two, three} {
		commitCanonical(t, ctx, core, block)
		execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now() WHERE topic='core.block.canonical'`)
		publishABIStateDiffService(t, ctx, db, mustBlockRef(t, block), &abiStateDiffService{db: db, raw: json.RawMessage(`{"pre":{},"post":{}}`)})
	}
	cleared, skipped, future := testAddress(11), testAddress(12), testAddress(13)
	add := func(block chainbundle.Bundle, address, delegate common.Address, status string) {
		t.Helper()
		execFixture(t, ctx, db, `INSERT INTO eip7702_authorizations (
			chain_id,block_number,block_hash,transaction_hash,transaction_index,
			authorization_index,authorization_chain_id,authorization_nonce,
			delegate_address,y_parity,r,s,authority,signature_status,
			application_status,skip_reason
		) VALUES (1,$1,$2,$3,0,$4,1,0,$5,0,$6,$6,$7,'valid',$8,
		CASE WHEN $8='skipped' THEN 'nonce_mismatch' END)`,
			block.Block.NumberU64(), block.Block.Hash().Bytes(), block.Block.Transactions()[0].Hash().Bytes(), int(address[19]), delegate.Bytes(), testHash(1).Bytes(), address.Bytes(), status)
	}
	add(one, cleared, testAddress(14), "applied")
	add(two, cleared, common.Address{}, "applied")
	add(two, skipped, testAddress(15), "skipped")
	add(three, future, testAddress(16), "applied")
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []common.Address{cleared, skipped, future} {
		has, err := reader.HasAddressDelegationHistory(ctx, address.Hex(), 2, two.Block.Hash())
		if err != nil || has != (address == cleared) {
			t.Fatalf("history %s=%t err=%v", address, has, err)
		}
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=NULL WHERE topic='core.block.canonical' AND message_key=$1`, three.Block.Hash().Hex())
	if has, err := reader.HasAddressDelegationHistory(ctx, future.Hex(), 3, three.Block.Hash()); err != nil || has {
		t.Fatalf("unpublished history=%t err=%v", has, err)
	}
	replacement := testBundle(3, testHash(1704), two.Block.Hash(), testHash(1804), "replacement")
	applyDerivedReorg(t, ctx, core, two, []chainbundle.Bundle{three}, []chainbundle.Bundle{replacement}, "detach delegation")
	if _, err := reader.HasAddressDelegationHistory(ctx, future.Hex(), 3, three.Block.Hash()); !errors.Is(err, publicquery.ErrNotReady) {
		t.Fatalf("detached reference=%v", err)
	}
	if has, err := reader.HasAddressDelegationHistory(ctx, future.Hex(), 3, replacement.Block.Hash()); err != nil || has {
		t.Fatalf("orphan history=%t err=%v", has, err)
	}
}
