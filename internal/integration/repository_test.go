//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/store"
)

func TestPostgresRepositoryCanonicalReorgRetainsOrphansAndRejectsFinalizedCrossing(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create PostgreSQL repository: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(100), testHash(0), testHash(1_000), "genesis")
	oldOne := testBundle(1, testHash(101), testHash(100), testHash(1_001), "old-one")
	oldTwo := testBundle(2, testHash(102), testHash(101), testHash(1_002), "old-two")
	for _, bundle := range []chainbundle.Bundle{genesis, oldOne, oldTwo} {
		commitCanonical(t, ctx, repository, bundle)
	}

	tip, exists, err := repository.CanonicalTip(ctx, "1")
	if err != nil || !exists || tip.Hash != testHash(102) || tip.Number != 2 {
		t.Fatalf("canonical tip = %+v, exists=%t, err=%v", tip, exists, err)
	}
	checkpoint, exists, err := repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !exists || checkpoint.ContiguousThrough != 2 || checkpoint.BlockHash != testHash(102) {
		t.Fatalf("core checkpoint = %+v, exists=%t, err=%v", checkpoint, exists, err)
	}
	if err := repository.AppendJournal(ctx, "1", store.JournalEntry{
		BlockHash: testHash(101), Stage: "token", Sequence: 1,
		Payload: json.RawMessage(`{"kind":"old-branch"}`),
	}); err != nil {
		t.Fatalf("append old-branch journal: %v", err)
	}

	newOne := testBundle(1, testHash(201), testHash(100), testHash(2_001), "new-one")
	newTwo := testBundle(2, testHash(202), testHash(201), testHash(2_002), "new-two")
	reorg := store.Reorg{
		Ancestor:   mustBlockRef(t, genesis),
		Detached:   []store.BlockRef{mustBlockRef(t, oldTwo), mustBlockRef(t, oldOne)},
		Attached:   []chainbundle.Bundle{newOne, newTwo},
		Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, newTwo)),
		Reason:     "integration fork",
	}
	if err := repository.ApplyReorg(ctx, "1", reorg); err != nil {
		t.Fatalf("apply reorg: %v", err)
	}
	for number, wantHash := range map[uint64]common.Hash{0: testHash(100), 1: testHash(201), 2: testHash(202)} {
		canonical, found, err := repository.CanonicalBlock(ctx, "1", number)
		if err != nil || !found || canonical.Hash != wantHash {
			t.Fatalf("canonical block %d = %+v, found=%t, err=%v, want %s", number, canonical, found, err, wantHash)
		}
	}
	for _, orphan := range []chainbundle.Bundle{oldOne, oldTwo} {
		hash, _ := orphan.BlockHash()
		stored, found, err := repository.BundleByHash(ctx, "1", hash)
		if err != nil || !found {
			t.Fatalf("orphan bundle %s found=%t err=%v", hash, found, err)
		}
		storedHash, _ := stored.BlockHash()
		if storedHash != hash || len(stored.Receipts) != 1 {
			t.Fatalf("orphan bundle %s was not retained: %+v", hash, stored)
		}
	}
	journals, err := repository.JournalsByBlock(ctx, "1", testHash(101))
	if err != nil || len(journals) != 1 || journals[0].Canonical {
		t.Fatalf("detached journals = %+v, err=%v", journals, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM transaction_inclusions WHERE chain_id = 1 AND block_hash = $1`, 1, mustBytes(t, testHash(101)))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM reorg_events WHERE chain_id = 1`, 1)

	finalized := mustBlockRef(t, newOne)
	if err := repository.UpdateFinality(ctx, "1", store.Finality{Safe: &finalized, Finalized: &finalized}); err != nil {
		t.Fatalf("update finality: %v", err)
	}
	thirdOne := testBundle(1, testHash(301), testHash(100), testHash(3_001), "third-one")
	thirdTwo := testBundle(2, testHash(302), testHash(301), testHash(3_002), "third-two")
	finalizedCrossing := store.Reorg{
		Ancestor:   mustBlockRef(t, genesis),
		Detached:   []store.BlockRef{mustBlockRef(t, newTwo), mustBlockRef(t, newOne)},
		Attached:   []chainbundle.Bundle{thirdOne, thirdTwo},
		Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, thirdTwo)),
		Reason:     "must be rejected",
	}
	if err := repository.ApplyReorg(ctx, "1", finalizedCrossing); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("finalized-crossing reorg error = %v, want ErrConflict", err)
	}
	canonicalTwo, found, err := repository.CanonicalBlock(ctx, "1", 2)
	if err != nil || !found || canonicalTwo.Hash != testHash(202) {
		t.Fatalf("canonical block changed after rejected reorg: %+v, found=%t, err=%v", canonicalTwo, found, err)
	}
	checkpoint, exists, err = repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !exists || checkpoint.BlockHash != testHash(202) {
		t.Fatalf("checkpoint changed after rejected reorg: %+v, exists=%t, err=%v", checkpoint, exists, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM reorg_events WHERE chain_id = 1`, 1)
}

func TestPostgresWindowLeaseRestartAndForkRepair(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	oldZero := testBundle(0, testHash(600), testHash(0), testHash(6_000), "old-zero")
	oldOne := testBundle(1, testHash(601), testHash(600), testHash(6_001), "old-one")
	oldTwo := testBundle(2, testHash(602), testHash(601), testHash(6_002), "old-two")
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{oldTwo}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{oldZero}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("disconnected genesis=%v", err)
	}
	newOne := testBundle(1, testHash(611), testHash(600), testHash(6_011), "new-one")
	newTwo := testBundle(2, testHash(612), testHash(611), testHash(6_012), "new-two")
	newThree := testBundle(3, testHash(613), testHash(612), testHash(6_013), "new-three")
	newFour := testBundle(4, testHash(614), testHash(613), testHash(6_014), "new-four")
	now := time.Now().UTC()
	firstLease, claimed, err := repository.ClaimBackfillRange(
		ctx, "1", store.BlockRange{Start: 0, End: 1}, "worker-a", now, time.Minute,
	)
	if err != nil || !claimed {
		t.Fatalf("first lease=%+v claimed=%v error=%v", firstLease, claimed, err)
	}
	restarted, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := restarted.ClaimBackfillRange(
		ctx, "1", firstLease.Range, "worker-b", now, time.Minute,
	); err != nil || claimed {
		t.Fatalf("overlapping restart claim=%v error=%v", claimed, err)
	}
	// Simulate a dead worker without depending on the host clock.
	execFixture(t, ctx, db, `UPDATE core_backfill_leases SET claimed_at = now() - interval '2 minutes',
		expires_at = now() - interval '1 minute' WHERE chain_id = 1`)
	reclaimed, claimed, err := restarted.ClaimBackfillRange(
		ctx, "1", firstLease.Range, "worker-b", now, time.Minute,
	)
	if err != nil || !claimed || reclaimed.Token == firstLease.Token {
		t.Fatalf("reclaimed=%+v claimed=%v error=%v", reclaimed, claimed, err)
	}

	if _, err := restarted.CommitBackfillSegment(ctx, firstLease, []chainbundle.Bundle{oldOne}); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("stale owner publication: %v", err)
	}
	if _, ok, err := restarted.BundleByHash(ctx, "1", oldOne.Block.Hash()); err != nil || ok {
		t.Fatalf("stale facts visible=%v err=%v", ok, err)
	}
	// The live edge can move while an already claimed history batch downloads.
	oldThree := testBundle(3, testHash(603), oldTwo.Block.Hash(), testHash(6_003), "old-three")
	if _, err := restarted.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{oldThree}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.CommitBackfillSegment(ctx, reclaimed, []chainbundle.Bundle{oldOne}); err != nil {
		t.Fatal(err)
	}
	coverage, err := restarted.CommitBackfillSegment(ctx, reclaimed, []chainbundle.Bundle{oldZero})
	if err != nil || !coverage.FromStart() || coverage.Highest.Hash != oldThree.Block.Hash() {
		t.Fatalf("window=%+v err=%v", coverage, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM core_backfill_leases WHERE chain_id = 1`, 0)
	oldSafe := mustBlockRef(t, oldTwo)
	if err := restarted.UpdateFinality(ctx, "1", store.Finality{Safe: &oldSafe}); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ApplyReorg(ctx, "1", store.Reorg{
		Ancestor: mustBlockRef(t, oldZero), Detached: []store.BlockRef{mustBlockRef(t, oldThree), oldSafe, mustBlockRef(t, oldOne)},
		Attached: []chainbundle.Bundle{newOne, newTwo}, Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, newTwo)), Reason: "fork at overlap",
	}); err != nil {
		t.Fatal(err)
	}
	if f, _, err := restarted.Finality(ctx, "1"); err != nil || f.Safe != nil {
		t.Fatalf("detached safe retained: %v %v", f, err)
	}
	coverage, err = restarted.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{newThree, newFour})
	if err != nil || !coverage.FromStart() || coverage.Highest.Hash != newFour.Block.Hash() {
		t.Fatalf("catchup=%v err=%v", coverage, err)
	}
	checkpoint, exists, err := restarted.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !exists || checkpoint.ContiguousThrough != 4 || checkpoint.BlockHash != testHash(614) {
		t.Fatalf("checkpoint=%+v exists=%v error=%v", checkpoint, exists, err)
	}
	if err := restarted.ConfigureIndex(ctx, "1", 1); !errors.Is(err, store.ErrIndexConfigurationMismatch) {
		t.Fatalf("configuration mismatch error=%v", err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM reorg_events WHERE chain_id = 1`, 1)
	for _, orphanHash := range []common.Hash{testHash(601), testHash(602), oldThree.Block.Hash()} {
		if _, exists, err := restarted.BundleByHash(ctx, "1", orphanHash); err != nil || !exists {
			t.Fatalf("orphan %s retained=%v error=%v", orphanHash, exists, err)
		}
	}
}

func TestPostgresForkPredatingWindowCancelsStaleBackfill(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	ancestor := testBundle(1, testHash(660), testHash(659), testHash(6_060), "ancestor")
	oldTwo := testBundle(2, testHash(661), ancestor.Block.Hash(), testHash(6_061), "unselected")
	oldTip := testBundle(3, testHash(662), oldTwo.Block.Hash(), testHash(6_062), "old")
	newTwo := testBundle(2, testHash(671), ancestor.Block.Hash(), testHash(6_071), "new-two")
	newTip := testBundle(3, testHash(672), newTwo.Block.Hash(), testHash(6_072), "new-tip")
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{oldTip}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := repository.ClaimBackfillRange(ctx, "1", store.BlockRange{Start: 0, End: 2}, "old", time.Now(), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim=%v err=%v", ok, err)
	}
	if err := repository.ApplyReorg(ctx, "1", store.Reorg{
		Ancestor: mustBlockRef(t, ancestor), BeforeWindow: []chainbundle.Bundle{ancestor, oldTwo},
		Detached: []store.BlockRef{mustBlockRef(t, oldTip)}, Attached: []chainbundle.Bundle{newTwo, newTip},
		Checkpoint: store.NewCoreCheckpoint(mustBlockRef(t, newTip)), Reason: "fork before left edge",
	}); err != nil {
		t.Fatal(err)
	}
	window, _, err := repository.Coverage(ctx, "1")
	if err != nil || window.FromStart() || window.Lowest.Hash != ancestor.Block.Hash() || window.Highest.Hash != newTip.Block.Hash() {
		t.Fatalf("replacement window=%+v err=%v", window, err)
	}
	if block, ok, err := repository.CanonicalBlock(ctx, "1", 2); err != nil || !ok || block.Hash != newTwo.Block.Hash() {
		t.Fatalf("replacement block=%+v ok=%v err=%v", block, ok, err)
	}
	if _, err := repository.RenewBackfillRange(ctx, lease, time.Now(), time.Minute); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("detached lease still valid: %v", err)
	}
	if _, claimed, err := repository.ClaimBackfillRange(ctx, "1", store.BlockRange{Start: 0, End: 0}, "new", time.Now(), time.Minute); err != nil || !claimed {
		t.Fatalf("new history delayed by detached lease: claimed=%t err=%v", claimed, err)
	}
}

func TestPostgresRepositoryRefreshCanonicalIsIdentityBoundAndInvalidatesReplayableDerivedState(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create PostgreSQL repository: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	genesis := testBundle(0, testHash(400), testHash(0), testHash(4_000), "genesis")
	original := testBundle(1, testHash(401), testHash(400), testHash(4_001), "original")
	for _, bundle := range []chainbundle.Bundle{genesis, original} {
		commitCanonical(t, ctx, repository, bundle)
	}
	if err := repository.AppendJournal(ctx, "1", store.JournalEntry{
		BlockHash: testHash(400), Stage: "stats", Sequence: 1,
		Payload: json.RawMessage(`{"keep":true}`),
	}); err != nil {
		t.Fatalf("append genesis journal: %v", err)
	}
	if err := repository.AppendJournal(ctx, "1", store.JournalEntry{
		BlockHash: testHash(401), Stage: "token", Sequence: 1,
		Payload: json.RawMessage(`{"stale":true}`),
	}); err != nil {
		t.Fatalf("append refreshed-block journal: %v", err)
	}
	insertRefreshFixtures(t, ctx, db, original)

	wrongHash := testBundle(1, testHash(499), testHash(400), testHash(4_099), "wrong-hash")
	if err := repository.RefreshCanonical(ctx, "1", wrongHash, store.RefreshOptions{}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wrong-hash refresh error = %v, want ErrConflict", err)
	}
	wrongParent := testBundle(1, testHash(498), testHash(499), testHash(4_098), "wrong-parent")
	if err := repository.RefreshCanonical(ctx, "1", wrongParent, store.RefreshOptions{}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wrong-parent refresh error = %v, want ErrConflict", err)
	}
	assertBlockVariant(t, ctx, db, testHash(401), "original")
	assertRefreshFixtures(t, ctx, db, original, 1, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_journals WHERE chain_id = 1 AND block_hash = $1`, 1, mustBytes(t, testHash(401)))

	finalized := mustBlockRef(t, original)
	if err := repository.UpdateFinality(ctx, "1", store.Finality{Safe: &finalized, Finalized: &finalized}); err != nil {
		t.Fatalf("finalize original block: %v", err)
	}
	refreshed, err := withIntegrationBlockRawField(original, "integrationVariant", "refreshed")
	if err != nil {
		t.Fatalf("build refreshed bundle: %v", err)
	}
	if err := repository.RefreshCanonical(ctx, "1", refreshed, store.RefreshOptions{}); !errors.Is(err, store.ErrFinalizedRefresh) {
		t.Fatalf("finalized refresh error = %v, want ErrFinalizedRefresh", err)
	}
	assertBlockVariant(t, ctx, db, testHash(401), "original")
	assertRefreshFixtures(t, ctx, db, original, 1, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_journals WHERE chain_id = 1 AND block_hash = $1`, 1, mustBytes(t, testHash(401)))

	checkpointBefore, exists, err := repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !exists {
		t.Fatalf("checkpoint before refresh = %+v, exists=%t, err=%v", checkpointBefore, exists, err)
	}
	if err := repository.RefreshCanonical(ctx, "1", refreshed, store.RefreshOptions{AllowFinalized: true}); err != nil {
		t.Fatalf("authorized finalized refresh: %v", err)
	}
	assertBlockVariant(t, ctx, db, testHash(401), "refreshed")
	assertRefreshFixtures(t, ctx, db, original, 0, 1)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_journals WHERE chain_id = 1 AND block_hash = $1`, 0, mustBytes(t, testHash(401)))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM block_journals WHERE chain_id = 1 AND block_hash = $1`, 1, mustBytes(t, testHash(400)))
	checkpointAfter, exists, err := repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !exists || checkpointAfter.ContiguousThrough != checkpointBefore.ContiguousThrough ||
		checkpointAfter.BlockHash != checkpointBefore.BlockHash || !checkpointAfter.UpdatedAt.Equal(checkpointBefore.UpdatedAt) {
		t.Fatalf("refresh moved checkpoint: before=%+v after=%+v exists=%t err=%v", checkpointBefore, checkpointAfter, exists, err)
	}
	canonical, exists, err := repository.CanonicalBlock(ctx, "1", 1)
	if err != nil || !exists || canonical.Hash != testHash(401) || canonical.ParentHash != testHash(400) {
		t.Fatalf("refresh moved canonical identity: %+v, exists=%t err=%v", canonical, exists, err)
	}
	finality, exists, err := repository.Finality(ctx, "1")
	if err != nil || !exists || finality.Finalized == nil || finality.Finalized.Hash != testHash(401) {
		t.Fatalf("refresh moved finality: %+v, exists=%t err=%v", finality, exists, err)
	}
	stored, found, err := repository.BundleByHash(ctx, "1", testHash(401))
	if err != nil || !found || len(stored.Receipts) != 1 || len(stored.Receipts[0].Logs) != 1 {
		t.Fatalf("refreshed bundle = %+v, found=%t err=%v", stored, found, err)
	}
	if got, want := stored.Block.Transactions()[0].Data(), original.Block.Transactions()[0].Data(); !bytes.Equal(got, want) {
		t.Fatalf("refresh changed consensus transaction input: got=%x want=%x", got, want)
	}
	if got, want := stored.Receipts[0].Logs[0].Data, original.Receipts[0].Logs[0].Data; !bytes.Equal(got, want) {
		t.Fatalf("refresh changed consensus log data: got=%x want=%x", got, want)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM withdrawals WHERE chain_id = 1 AND block_hash = $1`, 1, mustBytes(t, testHash(401)))
}

func prependHistory(t *testing.T, ctx context.Context, repo *store.PostgresRepository, bundles []chainbundle.Bundle) {
	t.Helper()
	target := store.BlockRange{Start: bundles[0].Block.NumberU64(), End: bundles[len(bundles)-1].Block.NumberU64()}
	lease, claimed, err := repo.ClaimBackfillRange(ctx, "1", target, "history", time.Now(), time.Minute)
	if err != nil || !claimed {
		t.Fatalf("claim history=%t err=%v", claimed, err)
	}
	if _, err := repo.CommitBackfillSegment(ctx, lease, bundles); err != nil {
		t.Fatal(err)
	}
}

func commitCanonical(t *testing.T, ctx context.Context, repository *store.PostgresRepository, bundle chainbundle.Bundle) {
	t.Helper()
	reference := mustBlockRef(t, bundle)
	if _, configured, err := repository.Coverage(ctx, "1"); err != nil {
		t.Fatal(err)
	} else if !configured {
		if err := repository.ConfigureIndex(ctx, "1", reference.Number); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{bundle}); err != nil {
		t.Fatalf("commit canonical block %d (%s): %v", reference.Number, reference.Hash, err)
	}
}

func insertRefreshFixtures(t *testing.T, ctx context.Context, db *pgxpool.Pool, bundle chainbundle.Bundle) {
	t.Helper()
	reference := mustBlockRef(t, bundle)
	transaction := bundle.Block.Transactions()[0]
	blockHash := mustBytes(t, reference.Hash)
	transactionHash := mustBytes(t, transaction.Hash())
	tokenAddress := mustBytes(t, testAddress(10))
	ownerAddress := mustBytes(t, testAddress(11))
	codeHash := mustBytes(t, testHash(5_000))

	execFixture(t, ctx, db, `
		INSERT INTO block_stage_results (
			chain_id, block_number, block_hash, stage, stage_version, state, details
		) VALUES (1, $1, $2, 'token', 2, 'complete', '{"events":1}')`, reference.Number, blockHash)
	execFixture(t, ctx, db, `
		INSERT INTO token_events (
			chain_id, block_number, block_hash, log_index, sub_index,
			transaction_hash, token_address, standard, event_kind,
			from_address, to_address, amount, confidence, raw
		) VALUES (1, $1, $2, 0, 0, $3, $4, 'erc20', 'transfer',
			$5, $6, 1, 'high', '{}')`,
		reference.Number, blockHash, transactionHash, tokenAddress, ownerAddress, tokenAddress)
	execFixture(t, ctx, db, `
		INSERT INTO token_balance_deltas (
			chain_id, block_number, block_hash, log_index, sub_index,
			token_address, owner_address, delta
		) VALUES (1, $1, $2, 0, 0, $3, $4, 1)`,
		reference.Number, blockHash, tokenAddress, ownerAddress)
	execFixture(t, ctx, db, `
		INSERT INTO normalized_traces (
			chain_id, block_number, block_hash, transaction_hash, transaction_index,
			trace_path, depth, call_type, from_address, to_address, value,
			reverted
		) VALUES (1, $1, $2, $3, 0, '0', 0, 'CALL', $4, $5, 1, FALSE)`,
		reference.Number, blockHash, transactionHash, ownerAddress, tokenAddress)
	execFixture(t, ctx, db, `
		INSERT INTO address_activities (
			chain_id, block_number, block_hash, transaction_hash, activity_index,
			address, activity_kind, details
		) VALUES (1, $1, $2, $3, 0, $4, 'transaction', '{}')`,
		reference.Number, blockHash, transactionHash, ownerAddress)
	execFixture(t, ctx, db, `
		INSERT INTO block_statistics (
			chain_id, block_number, block_hash, transaction_count,
			gas_used, gas_limit
		) VALUES (1, $1, $2, 1, 21000, 30000000)`, reference.Number, blockHash)

	// These rows are state-RPC observations, not direct derivatives of the
	// transaction/receipt/log bundle. Refresh intentionally preserves them.
	execFixture(t, ctx, db, `
		INSERT INTO contract_code_observations (
			chain_id, address, block_number, block_hash, code_hash, code
		) VALUES (1, $1, $2, $3, $4, '\x6000')`,
		tokenAddress, reference.Number, blockHash, codeHash)
	execFixture(t, ctx, db, `
		INSERT INTO proxy_observations (
			chain_id, proxy_address, block_number, block_hash, proxy_code_hash,
			proxy_kind, confidence, details
		) VALUES (1, $1, $2, $3, $4, 'unknown', 'inferred', '{}')`,
		tokenAddress, reference.Number, blockHash, codeHash)
	execFixture(t, ctx, db, `
		INSERT INTO token_contracts (
			chain_id, address, code_hash, standard, confidence, metadata_state,
			observed_block_number, observed_block_hash
		) VALUES (1, $1, $2, 'erc20', 'high', 'complete', $3, $4)`,
		tokenAddress, codeHash, reference.Number, blockHash)
	// ENS source facts have their own replay lifecycle and survive core refresh.
	execFixture(t, ctx, db, `WITH source AS (
      INSERT INTO ens_sync_sources(target_chain_id,source_chain_id,genesis_hash,policy_digest,manifest_digest,start_number,start_hash)
      VALUES(1,1,$1,$1,$1,$2,$1) RETURNING id
    ), block AS (
      INSERT INTO ens_sync_block_refs(source_id,chain_id,hash,core_attachment,core_bundle_revision)
      SELECT s.id,1,$1,c.attachment,c.bundle_revision FROM source s JOIN canonical_blocks c ON c.chain_id=1 AND c.number=$2 AND c.block_hash=$1 RETURNING source_id
    ), deployment AS (
      INSERT INTO ens_sync_deployments(source_id,address,protocol,block_hash,code_hash,abi_digest)
      SELECT source_id,$4,'v1',$1,$1,$1 FROM block RETURNING source_id
    ) INSERT INTO ens_sync_projections(source_id,revision,kind,key,deployment,block_hash,payload)
      SELECT source_id,1,'resolver_record','integration.eth',$4,$1,jsonb_build_object('address',encode($3::bytea,'hex')) FROM deployment`, blockHash, reference.Number, ownerAddress, tokenAddress)

}

func assertRefreshFixtures(
	t *testing.T,
	ctx context.Context,
	db *pgxpool.Pool,
	bundle chainbundle.Bundle,
	replayableCount int,
	stateObservationCount int,
) {
	t.Helper()
	reference := mustBlockRef(t, bundle)
	blockHash := mustBytes(t, reference.Hash)
	for _, table := range []string{
		"block_stage_results",
		"token_balance_deltas",
		"token_events",
		"normalized_traces",
		"address_activities",
		"block_statistics",
	} {
		assertRowCount(t, ctx, db,
			fmt.Sprintf(`SELECT count(*) FROM %s WHERE chain_id = 1 AND block_hash = $1`, table),
			replayableCount, blockHash,
		)
	}
	for _, table := range []string{
		"contract_code_observations",
		"proxy_observations",
	} {
		assertRowCount(t, ctx, db,
			fmt.Sprintf(`SELECT count(*) FROM %s WHERE chain_id = 1 AND block_hash = $1`, table),
			stateObservationCount, blockHash,
		)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM ens_sync_projections WHERE block_hash=$1`, stateObservationCount, blockHash)

	assertRowCount(t, ctx, db,
		`SELECT count(*) FROM token_contracts WHERE chain_id = 1 AND observed_block_hash = $1`,
		stateObservationCount, blockHash,
	)
}

func assertBlockVariant(t *testing.T, ctx context.Context, db *pgxpool.Pool, hash common.Hash, want string) {
	t.Helper()
	var variant string
	if err := db.QueryRow(ctx, `
		SELECT raw->>'integrationVariant'
		FROM blocks
		WHERE chain_id = 1 AND hash = $1`, mustBytes(t, hash)).Scan(&variant); err != nil {
		t.Fatalf("query block variant %s: %v", hash, err)
	}
	if variant != want {
		t.Fatalf("block %s variant = %q, want %q", hash, variant, want)
	}
}

func execFixture(t *testing.T, ctx context.Context, db *pgxpool.Pool, query string, arguments ...any) {
	t.Helper()
	if _, err := db.Exec(ctx, query, arguments...); err != nil {
		t.Fatalf("insert integration fixture: %v\nquery:%s", err, query)
	}
}

func assertRowCount(t *testing.T, ctx context.Context, db *pgxpool.Pool, query string, want int, arguments ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(ctx, query, arguments...).Scan(&got); err != nil {
		t.Fatalf("query row count: %v\nquery:%s", err, query)
	}
	if got != want {
		t.Fatalf("row count = %d, want %d\nquery:%s", got, want, query)
	}
}
