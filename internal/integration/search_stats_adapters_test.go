//go:build integration

package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	pgtype "github.com/jackc/pgx/v5/pgtype"
	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestCanonicalCatalogSnapshotOrdersNumericHeightsAcrossDecimalBoundaries(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	parent := testHash(0)
	for number := uint64(0); number <= 100; number++ {
		hash := testHash(30_000 + number)
		bundle := testBundle(
			number, hash, parent, testHash(31_000+number), "numeric-snapshot",
		)
		commitCanonical(t, ctx, repository, bundle)
		parent = bundle.Block.Hash()
	}
	reader, err := catalog.NewPostgres(db, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.TokenContracts(ctx, catalog.TokenListRequest{ChainID: "1", Limit: 1})
	if err != nil || page.Snapshot.BlockNumber != "100" || page.Snapshot.Browsing.State != "pending" || len(page.Items) != 0 {
		t.Fatalf("numeric pending snapshot=%+v err=%v", page, err)
	}
}

func TestSearchSuggestionsBoundLiteralPrefixesAndReflectLabelChanges(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	blocks := []struct {
		number uint64
		hash   uint64
		parent uint64
	}{{0, 910, 0}, {1, 911, 910}, {2, 912, 911}}
	for _, block := range blocks {
		commitCanonical(t, ctx, repository, testBundle(block.number, testHash(block.hash), testHash(block.parent), testHash(9_100+block.number), "search"))
	}
	alpha, beta, late := testAddress(910), testAddress(911), testAddress(912)
	for _, item := range []struct{ address, label string }{{alpha.String(), "Treasury Alpha"}, {beta.String(), "Treasury Beta"}} {
		execFixture(t, ctx, db, `
			INSERT INTO operator_labels (chain_id, object_kind, object_key, label)
			VALUES (1, 'address', $1, $2)`, item.address, item.label)
	}
	execFixture(t, ctx, db, `INSERT INTO chains (chain_id) VALUES (2)`)
	if _, err := db.Exec(ctx, `UPDATE operator_labels SET chain_id = 2
		WHERE chain_id = 1 AND object_key = $1`, alpha.String()); err == nil || !strings.Contains(err.Error(), "chain_id is immutable") {
		t.Fatalf("cross-chain source update error=%v", err)
	}
	var originalChain string
	if err := db.QueryRow(ctx, `SELECT chain_id::text FROM operator_labels
		WHERE object_key = $1`, alpha.String()).Scan(&originalChain); err != nil || originalChain != "1" {
		t.Fatalf("label chain=%q error=%v", originalChain, err)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	first, err := reader.Search(ctx, "TREASURY", 1)
	if err != nil || len(first) != 1 || !strings.EqualFold(first[0].Key, alpha.String()) || first[0].Source != gen.SearchResultSourceOperatorLabel {
		t.Fatalf("first=%+v error=%v", first, err)
	}
	execFixture(t, ctx, db, `UPDATE operator_labels SET label = 'Changed Alpha', updated_at = now()
		WHERE chain_id = 1 AND object_key = $1`, alpha.String())
	execFixture(t, ctx, db, `INSERT INTO operator_labels (chain_id, object_kind, object_key, label)
		VALUES (1, 'address', $1, 'treasury')`, late.String())
	execFixture(t, ctx, db, `INSERT INTO operator_labels (chain_id, object_kind, object_key, label)
		SELECT 1, 'address', '0x' || lpad(to_hex(value), 40, '0'), 'treasury_%' || value::text
		FROM generate_series(10000, 10030) AS value`)
	results, err := reader.Search(ctx, "treasury", 20)
	if err != nil || len(results) != 20 || results[0].Key != late.Hex() || results[1].Key != beta.Hex() {
		t.Fatalf("ranked suggestions %+v err=%v", results, err)
	}
	literal, err := reader.Search(ctx, "treasury_%", 1)
	if err != nil || len(literal) != 1 || literal[0].Label != "treasury_%10000" {
		t.Fatalf("literal prefix %+v err=%v", literal, err)
	}
	for _, term := range []string{"easury", "Treasury Alpha", "treasuryX"} {
		if matches, err := reader.Search(ctx, term, 20); err != nil || len(matches) != 0 {
			t.Fatalf("%s matches=%+v err=%v", term, matches, err)
		}
	}
}

func TestStatsPreserveUnknownReceiptOutcome(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	var previous string
	for _, status := range []any{nil, "0x0", "0x1"} {
		block, err := newIntegrationBundle(integrationBundleOptions{Transactions: []integrationTransactionOptions{{ContractCreation: true, Unprotected: true, PostState: testHash(13).Bytes(), ReceiptRawExtra: map[string]any{"status": status}}}})
		if err != nil {
			t.Fatal(err)
		}
		if previous != "" && previous != block.Block.Hash().Hex() {
			t.Fatal("receipt root changed across representations")
		}
		hash := block.Block.Transactions()[0].Hash()
		if previous == "" {
			commitCanonical(t, ctx, repository, block)
		} else if err := repository.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		previous = block.Block.Hash().Hex()
		reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
		if err != nil {
			t.Fatal(err)
		}
		tx, err := reader.Transaction(ctx, hash.Hex())
		if err != nil || tx.Status == nil || *tx.Status != gen.TransactionStatusUnknown {
			t.Fatalf("status %v: %+v %v", status, tx.Status, err)
		}
		if _, err := (catalog.BlockReader{DB: db, ChainID: 1}).Receipt(ctx, hash, false); !errors.Is(err, catalog.ErrNotApplicable) {
			t.Fatalf("compatibility status %v: %v", status, err)
		}
		processor, err := enrich.NewPostgresStatsProcessor(db)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := processor.Process(ctx, derivedJob(t, block, enrich.StatsStage)); err != nil {
			t.Fatal(err)
		}
		assertRowCount(t, ctx, db, `SELECT count(*) FROM block_statistics WHERE block_hash=$1 AND transaction_count=1
		AND failed_transaction_count IS NULL AND contract_creation_count IS NULL`, 1, block.Block.Hash().Bytes())
	}
}

func TestStatsV2ConfiguredStartRemainsParentlessWithRetainedBlockFacts(t *testing.T) {
	db := newMigratedPostgres(t)
	assertSearchConstraintSet(t, t.Context(), db)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	parent := testBundle(6, testHash(914), testHash(0), testHash(9_114), "stats-retained-parent")
	start := testBundle(7, testHash(915), testHash(914), testHash(9_115), "stats-configured-start")
	if err := repository.ConfigureIndex(ctx, "1", 7); err != nil {
		t.Fatal(err)
	}
	// The parent exists by hash outside the configured browsing window.
	execFixture(t, ctx, db, `INSERT INTO blocks (chain_id, number, hash, parent_hash, timestamp, raw)
		VALUES (1, 6, $1, $2, $3, $4)`, parent.Block.Hash().Bytes(), parent.Block.ParentHash().Bytes(), parent.Block.Time(), parent.RawBlock)
	commitCanonical(t, ctx, repository, start)
	processor, err := enrich.NewPostgresStatsProcessor(db)
	if err != nil {
		t.Fatal(err)
	}
	result, err := processor.Process(ctx, derivedJob(t, start, enrich.StatsStage))
	if err != nil || result.State != enrich.ResultComplete {
		t.Fatalf("stats result=%+v error=%v", result, err)
	}
	var interval, transactionsPerSecond pgtype.Text
	if err := db.QueryRow(ctx, `SELECT block_interval_seconds::text,
		transactions_per_second::text FROM block_statistics
		WHERE chain_id = 1 AND block_number = 7 AND block_hash = $1`, mustBytes(t, testHash(915))).Scan(
		&interval, &transactionsPerSecond,
	); err != nil {
		t.Fatal(err)
	}
	if interval.Valid || transactionsPerSecond.Valid {
		t.Fatalf("configured start interval=%v tps=%v", interval, transactionsPerSecond)
	}
}

func TestSearchUsesLatestCanonicalTokenAndContractObservationAcrossReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range []struct{ number, hash, parent uint64 }{{0, 920, 0}, {1, 921, 920}, {2, 922, 921}} {
		bundle := testBundle(block.number, testHash(block.hash), testHash(block.parent), testHash(9_200+block.number), "logical")
		commitCanonical(t, ctx, repository, bundle)
		if block.number > 0 {
			markTokenStageComplete(t, ctx, db, bundle)
		}
	}
	tokenAddress := mustBytes(t, testAddress(923))
	execFixture(t, ctx, db, `INSERT INTO token_contracts
		(chain_id, address, code_hash, standard, confidence, name, symbol, metadata_state,
		 observed_block_number, observed_block_hash)
		VALUES (1, $1, $2, 'erc20', 'inferred', 'Old Coin', 'OLD', 'complete', 1, $3)`,
		tokenAddress, mustBytes(t, testHash(9_231)), mustBytes(t, testHash(921)))
	execFixture(t, ctx, db, `INSERT INTO token_contracts
		(chain_id, address, code_hash, standard, confidence, name, symbol, metadata_state,
		 observed_block_number, observed_block_hash)
		VALUES (1, $1, $2, 'erc20', 'inferred', 'New Coin', 'NEW', 'complete', 2, $3)`,
		tokenAddress, mustBytes(t, testHash(9_232)), mustBytes(t, testHash(922)))
	contractAddress := mustBytes(t, testAddress(924))
	execFixture(t, ctx, db, `INSERT INTO contract_code_observations
		(chain_id, address, block_number, block_hash, code_hash, code)
		VALUES (1, $1, 1, $2, $3, '\x01')`,
		contractAddress, mustBytes(t, testHash(921)), mustBytes(t, testHash(9_241)))
	execFixture(t, ctx, db, `INSERT INTO contract_code_observations
		(chain_id, address, block_number, block_hash, code_hash, code)
		VALUES (1, $1, 2, $2, $3, '\x02')`,
		contractAddress, mustBytes(t, testHash(922)), mustBytes(t, testHash(9_242)))
	oldValidTo := uint64(1)
	insertVerifiedContractFixture(
		t, ctx, db, contractAddress, mustBytes(t, testHash(9_241)), 1, &oldValidTo,
		"0.8.30", "OldVerified", `[]`, `{}`, `{}`,
	)
	insertVerifiedContractFixture(
		t, ctx, db, contractAddress, mustBytes(t, testHash(9_242)), 2, nil,
		"0.8.30", "NewVerified", `[]`, `{}`, `{}`,
	)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	oldTokens, err := reader.Search(ctx, "old coin", 20)
	if err != nil || len(oldTokens) != 0 {
		t.Fatalf("old tokens=%+v error=%v", oldTokens, err)
	}
	newTokens, err := reader.Search(ctx, "new coin", 20)
	if err != nil || len(newTokens) != 1 || newTokens[0].Kind != gen.SearchResultKindToken {
		t.Fatalf("new tokens=%+v error=%v", newTokens, err)
	}
	oldContracts, err := reader.Search(ctx, "oldverified", 20)
	if err != nil || len(oldContracts) != 0 {
		t.Fatalf("old contracts=%+v error=%v", oldContracts, err)
	}
	newContracts, err := reader.Search(ctx, "newverified", 20)
	if err != nil || len(newContracts) != 1 || newContracts[0].Kind != gen.SearchResultKindContract {
		t.Fatalf("new contracts=%+v error=%v", newContracts, err)
	}
	// Only published metadata contributes. The same symbol can identify
	// distinct ERC-20 and NFT contracts, but an unpublished row cannot win.
	execFixture(t, ctx, db, `INSERT INTO token_contracts
		(chain_id,address,code_hash,standard,confidence,name,symbol,metadata_state,observed_block_number,observed_block_hash)
		VALUES (1,$1,$2,'erc721','high','New Collection','NEW','complete',2,$3),
		       (1,$4,$2,'erc1155','high','Unpublished','NEW','complete',0,$5)`,
		testAddress(925).Bytes(), testHash(9233).Bytes(), testHash(922).Bytes(), testAddress(926).Bytes(), testHash(920).Bytes())
	matches, err := reader.Search(ctx, "new", 20)
	if err != nil || len(matches) != 3 || matches[0].Kind != gen.SearchResultKindNft || matches[0].Key != testAddress(925).Hex() ||
		matches[1].Key != testAddress(923).Hex() || matches[2].Label != "NewVerified" || matches[0].Source != gen.SearchResultSourceTokenMetadata {
		t.Fatalf("ambiguous symbol %+v err=%v", matches, err)
	}
	exact, err := reader.Search(ctx, testAddress(925).Hex(), 1)
	if err != nil || len(exact) != 1 || exact[0].Kind != gen.SearchResultKindNft || exact[0].Label != "New Collection" {
		t.Fatalf("exact collection %+v err=%v", exact, err)
	}
	execFixture(t, ctx, db, `DELETE FROM canonical_blocks WHERE chain_id = 1 AND number = 2`)
	oldTokens, err = reader.Search(ctx, "old coin", 20)
	if err != nil || len(oldTokens) != 1 {
		t.Fatalf("reorg old tokens=%+v error=%v", oldTokens, err)
	}
	oldContracts, err = reader.Search(ctx, "oldverified", 20)
	if err != nil || len(oldContracts) != 1 {
		t.Fatalf("reorg old contracts=%+v error=%v", oldContracts, err)
	}
}

func TestExactCoreSearchUsesCurrentOperatorLabels(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	bundle := testBundle(0, testHash(934), testHash(0), testHash(9_340), "exact-label")
	commitCanonical(t, ctx, repository, bundle)
	blockHash := bundle.Block.Hash()
	transactionHash := bundle.Block.Transactions()[0].Hash()
	for _, label := range []struct {
		kind, key, value string
	}{
		{"block", "0", "Height zero label"},
		{"block", blockHash.String(), "Shared identity label"},
		{"transaction", transactionHash.String(), "Shared identity label"},
	} {
		execFixture(t, ctx, db, `INSERT INTO operator_labels
			(chain_id, object_kind, object_key, label) VALUES (1, $1, $2, $3)`,
			label.kind, strings.ToLower(label.key), label.value)
	}
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	byHeight, err := reader.Search(ctx, "0", 20)
	if err != nil || len(byHeight) != 1 || byHeight[0].Label != "Height zero label" {
		t.Fatalf("height results=%+v error=%v", byHeight, err)
	}
	blockResult, err := reader.Search(ctx, blockHash.String(), 20)
	if err != nil || len(blockResult) != 1 || blockResult[0].Kind != gen.SearchResultKindBlock {
		t.Fatalf("exact block results=%+v error=%v", blockResult, err)
	}
	transactionResult, err := reader.Search(ctx, transactionHash.String(), 20)
	if err != nil || len(transactionResult) != 1 || transactionResult[0].Kind != gen.SearchResultKindTransaction {
		t.Fatalf("exact transaction results=%+v error=%v", transactionResult, err)
	}
	both, err := reader.Search(ctx, "Shared identity label", 20)
	if err != nil || len(both) != 2 || both[0].Kind != gen.SearchResultKindBlock || both[1].Kind != gen.SearchResultKindTransaction {
		t.Fatalf("matching labels=%+v error=%v", both, err)
	}
	execFixture(t, ctx, db, `UPDATE operator_labels
		SET label = 'Changed transaction label', updated_at = now()
		WHERE chain_id = 1 AND object_kind = 'transaction' AND object_key = $1`, transactionHash.String())
	current, err := reader.Search(ctx, transactionHash.String(), 1)
	if err != nil || len(current) != 1 || current[0].Source != gen.SearchResultSourceOperatorLabel || current[0].Label != "Changed transaction label" {
		t.Fatalf("updated exact label=%+v error=%v", current, err)
	}
}

func assertSearchConstraintSet(t *testing.T, ctx context.Context, db *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
		WHERE conname LIKE 'block_statistics_v2_%'
		  AND conrelid = 'block_statistics'::regclass
		  AND convalidated`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("validated stats constraints=%d error=%v", count, err)
	}
}
