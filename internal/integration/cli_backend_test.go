//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/app"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/cli"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func TestCLIBackendPersistsMigrationsMaintenanceAndAdminState(t *testing.T) {
	db := newIsolatedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	var schema string
	if err := db.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read integration schema: %v", err)
	}
	databaseURL := isolatedDatabaseURL(t, schema)
	configPath := filepath.Join(t.TempDir(), "etherview.yaml")
	configBody := fmt.Sprintf(
		"database:\n  url: %s\nsecurity:\n  api_key_pepper: %s\n",
		strconv.Quote(databaseURL), strconv.Quote(strings.Repeat("p", 32)),
	)
	if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
		t.Fatalf("write CLI integration config: %v", err)
	}

	runner := newCLIRunner()
	code, stdout, stderr := runner.run(ctx, "migrate", "status", "--config", configPath)
	if code != 1 || !strings.Contains(stdout, `"status": "incompatible"`) || !strings.Contains(stderr, "pending migrations") {
		t.Fatalf("pre-migration status code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runner.run(ctx, "migrate", "up", "--config="+configPath)
	if code != 0 || !strings.Contains(stdout, `"status": "compatible"`) || stderr != "" {
		t.Fatalf("migrate up code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runner.run(ctx, "migrate", "status", "--config", configPath)
	if code != 0 || !strings.Contains(stdout, `"status": "compatible"`) || stderr != "" {
		t.Fatalf("post-migration status code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if _, err := db.Exec(ctx, `INSERT INTO chains (chain_id) VALUES (1)`); err != nil {
		t.Fatalf("bind integration chain: %v", err)
	}
	code, _, stderr = runner.run(ctx,
		"repair", "--from", "10", "--to", "20", "--reason", "restore canonical gap", "--config", configPath,
	)
	if code != 0 || stderr != "" {
		t.Fatalf("repair code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runner.run(ctx,
		"reindex", "--config="+configPath, "--from", "10", "--to", "20", "--stage", "token", "--reason", "rebuild token state",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("reindex code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runner.run(ctx,
		"reindex", "--config="+configPath, "--from", "10", "--to", "20", "--stage", "native_balance", "--reason", "rebuild BAL balances",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("native balance reindex code=%d stderr=%q", code, stderr)
	}
	rows, err := db.Query(ctx, `
		SELECT operation, stage, from_block::text, to_block::text, reason, status
		FROM repair_requests
		ORDER BY id`)
	if err != nil {
		t.Fatalf("query repair audit records: %v", err)
	}
	defer rows.Close() //nolint:errcheck
	wantRepairs := [][]string{
		{"repair", "core", "10", "20", "restore canonical gap", "queued"},
		{"reindex", "token", "10", "20", "rebuild token state", "queued"},
		{"reindex", "native_balance", "10", "20", "rebuild BAL balances", "queued"},
	}
	for index, want := range wantRepairs {
		if !rows.Next() {
			t.Fatalf("repair audit row %d is missing", index)
		}
		got := make([]string, len(want))
		if err := rows.Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
			t.Fatalf("scan repair audit row %d: %v", index, err)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("repair audit row %d = %v, want %v", index, got, want)
		}
	}
	if rows.Next() {
		t.Fatal("unexpected extra repair audit row")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate repair audit records: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("close repair audit rows: %v", err)
	}
	const nestedFailure = "postgres://operator:secret@database/etherview"
	if _, err := db.Exec(ctx, `
		UPDATE repair_requests
		SET status = 'failed', completed_at = now(), last_error = $1
		WHERE chain_id = 1 AND operation = 'reindex'`, nestedFailure); err != nil {
		t.Fatalf("record repair failure fixture: %v", err)
	}
	code, stdout, stderr = runner.run(ctx, "admin", "repair", "list", "--limit", "1", "--config", configPath)
	if code != 0 || stderr != "" || !strings.Contains(stdout, `"operation": "reindex"`) ||
		!strings.Contains(stdout, `"failure_present": true`) || strings.Contains(stdout, `"operation": "repair"`) ||
		strings.Contains(stdout, "last_error") || strings.Contains(stdout, nestedFailure) {
		t.Fatalf("repair status list code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runner.run(ctx, "admin", "repair", "list", "--limit", "1", "--format", "table", "--config", configPath)
	if code != 0 || stderr != "" || !strings.Contains(strings.ToLower(stdout), "reindex") ||
		!strings.Contains(stdout, "FAILURE_PRESENT") || !strings.Contains(stdout, "true") ||
		strings.Contains(stdout, "last_error") || strings.Contains(stdout, nestedFailure) {
		t.Fatalf("repair status table code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	address := "0x0000000000000000000000000000000000000001"
	code, _, stderr = runner.run(ctx, "admin", "label", "set", "address", address, "treasury", "--config", configPath)
	if code != 0 || stderr != "" {
		t.Fatalf("label set code=%d stderr=%q", code, stderr)
	}
	code, stdout, stderr = runner.run(ctx, "admin", "label", "list", "--config", configPath)
	if code != 0 || !strings.Contains(stdout, `"label": "treasury"`) || stderr != "" {
		t.Fatalf("label list code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, _, stderr = runner.run(ctx, "admin", "label", "delete", "address", address, "--config", configPath)
	if code != 0 || stderr != "" {
		t.Fatalf("label delete code=%d stderr=%q", code, stderr)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM operator_labels WHERE chain_id = 1`, 0)
	code, stdout, stderr = runner.run(ctx, "admin", "label", "list", "--config", configPath)
	if code != 0 || strings.TrimSpace(stdout) != "[]" || stderr != "" {
		t.Fatalf("empty label list code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runner.run(ctx,
		"admin", "api-key", "create", "--name", "integration-reader", "--rate", "10", "--burst", "20", "--config", configPath,
	)
	if code != 0 || stderr != "" {
		t.Fatalf("API key create code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var issued struct {
		Token  string `json:"token"`
		Prefix string `json:"prefix"`
	}
	if err := json.Unmarshal([]byte(stdout), &issued); err != nil {
		t.Fatalf("decode API key create output: %v", err)
	}
	if !strings.HasPrefix(issued.Token, "evk_") || len(issued.Prefix) != 10 {
		t.Fatalf("issued API key output = %+v", issued)
	}
	var persistedDigest []byte
	if err := db.QueryRow(ctx, `SELECT digest FROM api_keys WHERE prefix = $1`, issued.Prefix).Scan(&persistedDigest); err != nil {
		t.Fatalf("read persisted API key: %v", err)
	}
	if len(persistedDigest) != 32 || bytes.Contains(persistedDigest, []byte(issued.Token)) {
		t.Fatalf("persisted API key is not a 32-byte digest")
	}
	code, stdout, stderr = runner.run(ctx, "admin", "api-key", "list", "--config", configPath)
	if code != 0 || strings.Contains(stdout, issued.Token) || !strings.Contains(stdout, issued.Prefix) || stderr != "" {
		t.Fatalf("API key list code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runner.run(ctx, "admin", "api-key", "rotate", issued.Prefix, "--config", configPath)
	if code != 0 || stderr != "" {
		t.Fatalf("API key rotate code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var replacement struct {
		Token       string `json:"token"`
		Prefix      string `json:"prefix"`
		RotatedFrom string `json:"rotated_from"`
		Rate        int    `json:"rate"`
		Burst       int    `json:"burst"`
	}
	if err := json.Unmarshal([]byte(stdout), &replacement); err != nil {
		t.Fatalf("decode API key rotation output: %v", err)
	}
	if replacement.RotatedFrom != issued.Prefix || replacement.Prefix == issued.Prefix ||
		!strings.HasPrefix(replacement.Token, "evk_") || replacement.Rate != 10 || replacement.Burst != 20 {
		t.Fatalf("rotated API key output = %+v", replacement)
	}
	var oldRevoked, replacementActive bool
	var replacementDigest []byte
	if err := db.QueryRow(ctx, `
		SELECT
			(SELECT revoked_at IS NOT NULL FROM api_keys WHERE prefix = $1),
			(SELECT revoked_at IS NULL FROM api_keys WHERE prefix = $2),
			(SELECT digest FROM api_keys WHERE prefix = $2)`,
		issued.Prefix, replacement.Prefix,
	).Scan(&oldRevoked, &replacementActive, &replacementDigest); err != nil {
		t.Fatalf("read rotated API key pair: %v", err)
	}
	if !oldRevoked || !replacementActive || len(replacementDigest) != 32 || bytes.Contains(replacementDigest, []byte(replacement.Token)) {
		t.Fatalf("rotation state old_revoked=%v replacement_active=%v digest_length=%d", oldRevoked, replacementActive, len(replacementDigest))
	}
	code, _, stderr = runner.run(ctx, "admin", "api-key", "rotate", issued.Prefix, "--config", configPath)
	if code != 1 || !strings.Contains(stderr, "revoked") {
		t.Fatalf("re-rotate revoked key code=%d stderr=%q", code, stderr)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM api_keys WHERE revoked_at IS NULL`, 1)
	code, _, stderr = runner.run(ctx, "admin", "api-key", "revoke", replacement.Prefix, "--config", configPath)
	if code != 0 || stderr != "" {
		t.Fatalf("API key revoke code=%d stderr=%q", code, stderr)
	}
	var revoked bool
	if err := db.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM api_keys WHERE prefix = $1`, replacement.Prefix).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("API key revoked=%v error=%v", revoked, err)
	}
}

func TestCLIOperatorLabelsAreCanonicalChainScopedAndSearchable(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	blockHash, transactionHash := testHash(82_000), testHash(82_100)
	chainOne := testBundle(0, blockHash, testHash(0), transactionHash, "label-chain-one")
	blockHash = chainOne.Block.Hash()
	transactionHash = chainOne.Block.Transactions()[0].Hash()
	commitCanonical(t, ctx, repository, chainOne)
	chainTwo := testBundle(0, testHash(83_000), testHash(0), testHash(83_100), "label-chain-two")
	if err := repository.ConfigureIndex(ctx, "2", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CommitCanonicalSegment(ctx, "2", []chainbundle.Bundle{chainTwo}); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := db.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	databaseURL := isolatedDatabaseURL(t, schema)
	configDirectory := t.TempDir()
	configPaths := make(map[uint64]string, 2)
	for _, chainID := range []uint64{1, 2} {
		path := filepath.Join(configDirectory, fmt.Sprintf("chain-%d.yaml", chainID))
		body := fmt.Sprintf("chain:\n  id: %d\ndatabase:\n  url: %s\n", chainID, strconv.Quote(databaseURL))
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		configPaths[chainID] = path
	}
	upperHex := func(value string) string {
		return "0x" + strings.ToUpper(strings.TrimPrefix(value, "0x"))
	}
	labels := []struct {
		kind, inputKey, key, label string
	}{
		{"address", " 0x52908400098527886E0F7030069857D2E4169EE7 ", "0x52908400098527886e0f7030069857d2e4169ee7", "CLI address label"},
		{"token", " 0xde709f2102306220921060314715629080e2fb77 ", "0xde709f2102306220921060314715629080e2fb77", "CLI token label"},
		{"contract", " 0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed ", "0x5aaeb6053f3e94c9b9a09f33669435e7ef1beaed", "CLI contract label"},
		{"block", " 0 ", "0", "CLI block height label"},
		{"block", " " + upperHex(blockHash.String()) + " ", strings.ToLower(blockHash.String()), "CLI block hash label"},
		{"transaction", " " + upperHex(transactionHash.String()) + " ", strings.ToLower(transactionHash.String()), "CLI transaction label"},
	}
	runner := newCLIRunner()
	for _, item := range labels {
		code, stdout, stderr := runner.run(
			ctx, "admin", "label", "set", " "+strings.ToUpper(item.kind)+" ", item.inputKey, " "+item.label+" ",
			"--config", configPaths[1],
		)
		var output struct {
			Status string `json:"status"`
			Kind   string `json:"kind"`
			Key    string `json:"key"`
		}
		if decodeErr := json.Unmarshal([]byte(stdout), &output); code != 0 || decodeErr != nil || stderr != "" ||
			output.Status != "set" || output.Kind != item.kind || output.Key != item.key {
			t.Fatalf("set %s code=%d output=%+v stdout=%q stderr=%q decode=%v", item.kind, code, output, stdout, stderr, decodeErr)
		}
	}
	code, stdout, stderr := runner.run(ctx, "admin", "label", "list", "--config", configPaths[1])
	var listed []struct {
		Kind string `json:"kind"`
		Key  string `json:"key"`
	}
	if err := json.Unmarshal([]byte(stdout), &listed); code != 0 || err != nil || stderr != "" || len(listed) != len(labels) {
		t.Fatalf("chain-one list code=%d labels=%+v stdout=%q stderr=%q error=%v", code, listed, stdout, stderr, err)
	}
	code, stdout, stderr = runner.run(ctx, "admin", "label", "list", "--config", configPaths[2])
	if code != 0 || strings.TrimSpace(stdout) != "[]" || stderr != "" {
		t.Fatalf("empty chain-two list code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, _, stderr = runner.run(
		ctx, "admin", "label", "set", "address", labels[0].inputKey, "Chain two address", "--config", configPaths[2],
	)
	if code != 0 || stderr != "" {
		t.Fatalf("chain-two set code=%d stderr=%q", code, stderr)
	}
	readerOne, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range labels {
		results, searchErr := readerOne.Search(ctx, item.label, 20)
		found := false
		for _, result := range results {
			if string(result.Kind) == item.kind && strings.EqualFold(result.Key, item.key) {
				found = true
				break
			}
		}
		if searchErr != nil || !found {
			t.Fatalf("search %q results=%+v error=%v", item.label, results, searchErr)
		}
	}
	for _, exact := range []struct {
		query, label string
	}{
		{"0", "CLI block height label"},
		{blockHash.String(), "CLI block hash label"},
		{transactionHash.String(), "CLI transaction label"},
	} {
		results, searchErr := readerOne.Search(ctx, exact.query, 20)
		if searchErr != nil || len(results) != 1 || results[0].Label != exact.label {
			t.Fatalf("exact search %q results=%+v error=%v", exact.query, results, searchErr)
		}
	}
	readerTwo, err := query.NewPostgresReader(db, query.Options{ChainID: 2})
	if err != nil {
		t.Fatal(err)
	}
	chainTwoResults, err := readerTwo.Search(ctx, "Chain two address", 20)
	if err != nil || len(chainTwoResults) != 1 || !strings.EqualFold(chainTwoResults[0].Key, labels[0].key) {
		t.Fatalf("chain-two search results=%+v error=%v", chainTwoResults, err)
	}
	chainOneResults, err := readerOne.Search(ctx, "Chain two address", 20)
	if err != nil || len(chainOneResults) != 0 {
		t.Fatalf("chain-one leaked chain-two label results=%+v error=%v", chainOneResults, err)
	}
	code, stdout, stderr = runner.run(
		ctx, "admin", "label", "delete", " ADDRESS ", labels[0].inputKey, "--config", configPaths[1],
	)
	var deleted struct {
		Status string `json:"status"`
		Kind   string `json:"kind"`
		Key    string `json:"key"`
	}
	if err := json.Unmarshal([]byte(stdout), &deleted); code != 0 || err != nil || stderr != "" ||
		deleted.Status != "deleted" || deleted.Kind != "address" || deleted.Key != labels[0].key {
		t.Fatalf("delete output=%+v code=%d stdout=%q stderr=%q error=%v", deleted, code, stdout, stderr, err)
	}
}

func TestCLIMissingNativeBalanceReindexSurvivesRestart(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	var schema string
	if err := db.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "etherview.yaml")
	configBody := fmt.Sprintf("database:\n  url: %s\n", strconv.Quote(isolatedDatabaseURL(t, schema)))
	if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
		t.Fatal(err)
	}
	core, _ := store.NewPostgresRepository(db)
	if err := core.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	blocks := make([]chainbundle.Bundle, 5)
	var options integrationBundleOptions
	for i := range blocks {
		block, err := newIntegrationBundle(options)
		if err != nil {
			t.Fatal(err)
		}
		blocks[i] = block
		options.Number++
		options.ParentHash = block.Block.Hash()
	}
	if _, err := core.CommitCanonicalSegment(ctx, "1", blocks); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `UPDATE transactional_outbox SET published_at=now()`)
	queue, _ := enrich.NewPostgresJobQueue(db)
	// Block 1 is covered, 2 failed, 3 has no balance job yet, 4 is leased.
	enqueueBalanceStage(t, queue, "1", blocks[1], enrich.NativeBalanceStage, "initial")
	processOne(t, ctx, balanceTestWorker(t, db, queue, false))
	assertRowCount(t, ctx, db, `SELECT count(*) FROM effective_native_balances WHERE block_number=1`, 1)
	claim := func(i int, stage enrich.StageID) enrich.Lease {
		t.Helper()
		enqueueBalanceStage(t, queue, "1", blocks[i], stage, "initial")
		l, ok, err := queue.Claim(ctx, "owner", []enrich.StageID{stage}, time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim %d/%s = %v %v", i, stage, ok, err)
		}
		return l
	}
	missing := claim(2, enrich.NativeBalanceStage)
	diff := claim(3, enrich.StateDiffStage)
	for _, l := range []enrich.Lease{missing, diff} {
		if err := queue.Finish(ctx, l, enrich.StageResult{State: enrich.ResultUnavailable, Error: "input_unavailable"}); err != nil {
			t.Fatal(err)
		}
	}
	active := claim(4, enrich.NativeBalanceStage)
	runner := newCLIRunner()
	submit := func() {
		t.Helper()
		code, stdout, stderr := runner.run(ctx, "reindex", "--config", configPath, "--from", "0", "--to", "4", "--stage", "native_balance", "--only-missing", "--reason", "recover missing balances")
		if code != 0 || stderr != "" || !strings.Contains(stdout, `"only_missing": true`) {
			t.Fatalf("submit = %d %s %s", code, stdout, stderr)
		}
	}
	submit()
	requests, _ := maintenance.NewPostgresRepository(db)
	lease, ok, err := requests.Claim(ctx, "interrupted")
	if err != nil || !ok || !lease.Request.OnlyMissing {
		t.Fatalf("claim missing-only = %+v %v", lease.Request, err)
	}
	if err := requests.Release(ctx, lease); err != nil {
		t.Fatal(err)
	}
	executor, err := maintenance.NewReindexExecutor("1", core, queue)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := maintenance.NewWorker(requests, executor, maintenance.WorkerOptions{WorkerID: "resumed"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if done, err := worker.ProcessOne(ctx); err != nil || !done {
			t.Fatalf("resumed worker = %v %v", done, err)
		}
		if err := queue.Renew(ctx, active, time.Minute); err != nil {
			t.Fatalf("lease stolen: %v", err)
		}
		if i == 0 {
			submit()
		}
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM repair_requests WHERE status='done' AND only_missing`, 2)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='native_balance'`, 4)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='native_balance' AND status='queued' AND payload->>'block_number' IN ('2','3')`, 2)
	assertReplayGeneration(t, ctx, db, missing.Job.ID, replayGenerationState{Status: "queued", Requested: 2, Claimed: 1, Completed: 1})
	assertReplayGeneration(t, ctx, db, diff.Job.ID, replayGenerationState{Status: "failed", Requested: 1, Claimed: 1, Completed: 1})
	assertReplayGeneration(t, ctx, db, active.Job.ID, replayGenerationState{Status: "leased", Requested: 1, Claimed: 1, Leased: true})
	assertRowCount(t, ctx, db, `SELECT count(*) FROM durable_jobs WHERE stage='native_balance' AND requested_generation=1 AND status='succeeded'`, 1)
}

func TestCLIMaintenanceWorkerExecutesRepairAndReindex(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	var schema string
	if err := db.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read integration schema: %v", err)
	}
	configPath := filepath.Join(t.TempDir(), "etherview.yaml")
	configBody := fmt.Sprintf("database:\n  url: %s\n", strconv.Quote(isolatedDatabaseURL(t, schema)))
	if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
		t.Fatalf("write maintenance integration config: %v", err)
	}

	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create core repository: %v", err)
	}
	blockHash := testHash(80_000)
	parentHash := testHash(0)
	transactionHash := testHash(80_100)
	original := testBundle(0, blockHash, parentHash, transactionHash, "repair-original")
	blockHash = original.Block.Hash()
	commitCanonical(t, ctx, repository, original)
	canonicalBefore, found, err := repository.CanonicalBlock(ctx, "1", 0)
	if err != nil || !found {
		t.Fatalf("read canonical block before repair: found=%t error=%v", found, err)
	}
	checkpointBefore, found, err := repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !found {
		t.Fatalf("read checkpoint before repair: found=%t error=%v", found, err)
	}

	runner := newCLIRunner()
	if code, _, stderr := runner.run(ctx,
		"repair", "--from", "0", "--to", "0", "--reason", "replace malformed receipt", "--config", configPath,
	); code != 0 || stderr != "" {
		t.Fatalf("enqueue repair code=%d stderr=%q", code, stderr)
	}
	if code, _, stderr := runner.run(ctx,
		"reindex", "--from", "0", "--to", "0", "--stage", "token", "--reason", "rebuild repaired token facts", "--config", configPath,
	); code != 0 || stderr != "" {
		t.Fatalf("enqueue reindex code=%d stderr=%q", code, stderr)
	}

	queue, err := enrich.NewPostgresJobQueue(db)
	if err != nil {
		t.Fatalf("create enrichment queue: %v", err)
	}
	queued, err := queue.Enqueue(ctx, enrich.EnqueueRequest{
		Stage: enrich.TokenStage, ChainID: "1", BlockHash: blockHash, BlockNumber: 0,
	})
	if err != nil || !queued.Created {
		t.Fatalf("enqueue active token job: created=%t error=%v", queued.Created, err)
	}
	activeLease, found, err := queue.Claim(ctx, "active-enricher", []enrich.StageID{enrich.TokenStage}, time.Minute)
	if err != nil || !found {
		t.Fatalf("claim active token job: found=%t error=%v", found, err)
	}

	refreshed, err := withIntegrationBlockRawField(original, "integrationVariant", "repair-refreshed")
	if err != nil {
		t.Fatalf("build refreshed raw block: %v", err)
	}
	source := &maintenanceBundleSource{bundle: refreshed}
	canonicalizer := &indexer.Canonicalizer{
		ChainID: "1", StartBlock: 0, MaxReorgDepth: 128, Repository: repository,
	}
	requestRepository, err := maintenance.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create maintenance repository: %v", err)
	}
	executor, err := maintenance.NewExecutor("1", source, canonicalizer, repository, queue)
	if err != nil {
		t.Fatalf("create maintenance executor: %v", err)
	}
	reindex, err := maintenance.NewReindexExecutor("1", repository, queue)
	if err != nil {
		t.Fatal(err)
	}
	// Let reindex claim first even though repair is the oldest request.
	for _, item := range []struct {
		op       maintenance.Operation
		executor maintenance.RangeExecutor
	}{
		{maintenance.OperationReindex, reindex}, {maintenance.OperationRepair, executor},
	} {
		scoped, err := requestRepository.ForOperation(item.op)
		if err != nil {
			t.Fatal(err)
		}
		worker, err := maintenance.NewWorker(scoped, item.executor, maintenance.WorkerOptions{WorkerID: string(item.op)})
		if err != nil {
			t.Fatal(err)
		}
		processed, err := worker.ProcessOne(ctx)
		if err != nil || !processed {
			t.Fatalf("process %s: processed=%v error=%v", item.op, processed, err)
		}
		if processed, err := worker.ProcessOne(ctx); err != nil || processed {
			t.Fatalf("unexpected second %s request processed=%v error=%v", item.op, processed, err)
		}
	}

	if len(source.purposes) != 1 || source.purposes[0] != ethrpc.PurposeHistory ||
		len(source.numbers) != 1 || source.numbers[0] != 0 {
		t.Fatalf("repair source purposes=%v numbers=%v", source.purposes, source.numbers)
	}
	assertBlockVariant(t, ctx, db, blockHash, "repair-refreshed")
	canonicalAfter, found, err := repository.CanonicalBlock(ctx, "1", 0)
	if err != nil || !found || canonicalAfter != canonicalBefore {
		t.Fatalf("canonical identity moved: before=%+v after=%+v found=%t error=%v", canonicalBefore, canonicalAfter, found, err)
	}
	checkpointAfter, found, err := repository.Checkpoint(ctx, "1", store.CoreCheckpoint)
	if err != nil || !found || checkpointAfter != checkpointBefore {
		t.Fatalf("checkpoint moved: before=%+v after=%+v found=%t error=%v", checkpointBefore, checkpointAfter, found, err)
	}

	rows, err := db.Query(ctx, `
		SELECT operation, status, started_at IS NOT NULL, completed_at IS NOT NULL, last_error IS NULL
		FROM repair_requests
		ORDER BY id`)
	if err != nil {
		t.Fatalf("query terminal maintenance audit: %v", err)
	}
	defer rows.Close() //nolint:errcheck
	for _, wantOperation := range []string{"repair", "reindex"} {
		if !rows.Next() {
			t.Fatalf("terminal %s audit row is missing", wantOperation)
		}
		var operation, status string
		var started, completed, errorEmpty bool
		if err := rows.Scan(&operation, &status, &started, &completed, &errorEmpty); err != nil {
			t.Fatalf("scan terminal %s audit: %v", wantOperation, err)
		}
		if operation != wantOperation || status != "done" || !started || !completed || !errorEmpty {
			t.Fatalf("terminal audit operation=%q status=%q started=%t completed=%t error_empty=%t",
				operation, status, started, completed, errorEmpty)
		}
	}
	if rows.Next() {
		t.Fatal("unexpected extra terminal maintenance audit row")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	var jobStatus, leasedBy, leaseToken string
	if err := db.QueryRow(ctx, `
		SELECT status, leased_by, lease_token
		FROM durable_jobs
		WHERE id = $1::bigint`, activeLease.Job.ID,
	).Scan(&jobStatus, &leasedBy, &leaseToken); err != nil {
		t.Fatalf("read active enrichment lease after reindex: %v", err)
	}
	if jobStatus != "leased" || leasedBy != "active-enricher" || leaseToken != activeLease.Token {
		t.Fatalf("reindex stole active lease: status=%q worker=%q token_match=%t", jobStatus, leasedBy, leaseToken == activeLease.Token)
	}
}

func isolatedDatabaseURL(t *testing.T, schema string) string {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(testDatabaseEnvironment))
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", testDatabaseEnvironment, err)
		}
		query := parsed.Query()
		query.Set("search_path", schema)
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return raw + " search_path=" + schema
}

type maintenanceBundleSource struct {
	bundle   chainbundle.Bundle
	purposes []ethrpc.Purpose
	numbers  []uint64
}

func (source *maintenanceBundleSource) BundleByNumber(
	_ context.Context,
	purpose ethrpc.Purpose,
	number uint64,
) (chainbundle.Bundle, error) {
	source.purposes = append(source.purposes, purpose)
	source.numbers = append(source.numbers, number)
	return source.bundle, nil
}

type cliRunner struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
	app    *app.Backend
}

func newCLIRunner() *cliRunner {
	runner := &cliRunner{}
	runner.app = &app.Backend{Stdout: &runner.stdout, Stderr: &runner.stderr}
	return runner
}

func (r *cliRunner) run(ctx context.Context, args ...string) (int, string, string) {
	r.stdout.Reset()
	r.stderr.Reset()
	program := cli.Program{Backend: r.app, Stdout: &r.stdout, Stderr: &r.stderr}
	code := program.Run(ctx, args)
	return code, r.stdout.String(), r.stderr.String()
}
