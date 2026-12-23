//go:build integration

package integration_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/enrich"

	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
)

func TestAddressLogsTopicPaginationAndReorg(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	var blocks []chainbundle.Bundle
	parent := testHash(0)
	address := testAddress(30)
	for n := range uint64(3) {
		b := derivedTokenBundle(t, n, testHash(330000+n), parent, testHash(331000+n), "address-log", address, testAddress(31), testAddress(32), 10+n)
		if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{b}); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
		parent = b.Block.Hash()
	}
	reader, _ := catalog.NewPostgres(db, catalog.Options{})

	for _, test := range []struct {
		from, to string
		count    int
		first    string
	}{{"1", "1", 1, "1"}, {"1", "", 2, "2"}, {"", "1", 2, "1"}, {"2", "9999", 1, "2"}, {"3", "", 0, ""}, {"9007199254740993", "", 0, ""}} {
		page, err := reader.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: test.from, ToBlock: test.to})
		if err != nil || len(page.Items) != test.count {
			t.Fatalf("range %+v: %+v %v", test, page, err)
		}
		if test.count > 0 && page.Items[0].BlockNumber != test.first {
			t.Fatal(page)
		}
		if test.count == 0 && page.Snapshot.Browsing.State != "pending" {
			t.Fatal("future range falsely complete", page)
		}
	}
	r := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), Limit: 1}
	first, err := reader.AddressLogs(ctx, r)
	if err != nil || len(first.Items) != 1 || first.Items[0].BlockNumber != "2" || first.NextCursor == "" || first.Snapshot.Browsing.State != "complete" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	changed := r
	changed.Cursor = first.NextCursor
	changed.FromBlock = "1"
	if _, err := reader.AddressLogs(ctx, changed); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatal("cursor accepted changed range", err)
	}
	r.Cursor = first.NextCursor
	second, err := reader.AddressLogs(ctx, r)
	if err != nil || len(second.Items) != 1 || second.Items[0].BlockNumber != "1" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	for i, topic := range first.Items[0].Log.Topics {
		r.Cursor = ""
		r.Topics = [4]string{}
		r.Topics[i] = topic
		page, err := reader.AddressLogs(ctx, r)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("topic%d=%+v err=%v", i, page, err)
		}
	}
	r.Topics = [4]string{}
	copy(r.Topics[:], first.Items[0].Log.Topics)
	combined, err := reader.AddressLogs(ctx, r)
	if err != nil || len(combined.Items) != 1 || combined.NextCursor == "" {
		t.Fatal(combined, err)
	}
	r.Cursor = combined.NextCursor
	r.Topics[1] = testHash(999).Hex()
	if _, err = reader.AddressLogs(ctx, r); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatal("cursor accepted changed AND predicate", err)
	}
	r.Cursor = ""
	r.Topics = [4]string{"", "", "", testHash(9).Hex()}
	page, err := reader.AddressLogs(ctx, r)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("absent topic3=%+v err=%v", page, err)
	}
	r.Topics = [4]string{}
	r.Address = testAddress(99).Hex()
	page, err = reader.AddressLogs(ctx, r)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("other emitter=%+v err=%v", page, err)
	}
	r.Address = address.Hex()
	r.Cursor = first.NextCursor
	bounded := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), Limit: 1, ToBlock: "1"}
	before, err := reader.AddressLogs(ctx, bounded)
	if err != nil || before.NextCursor == "" {
		t.Fatalf("bounded first page=%+v err=%v", before, err)
	}
	bounded.Cursor = before.NextCursor
	replacement := derivedTokenBundle(t, 2, testHash(340002), blocks[1].Block.Hash(), testHash(341002), "replacement", address, testAddress(31), testAddress(32), 99)
	applyDerivedReorg(t, ctx, repository, blocks[1], []chainbundle.Bundle{blocks[2]}, []chainbundle.Bundle{replacement}, "address log fork")
	after, err := reader.AddressLogs(ctx, bounded)
	if err != nil || len(after.Items) != 1 || after.Items[0].BlockNumber != "0" || after.Snapshot.BlockHash != blocks[1].Block.Hash().Hex() {
		t.Errorf("reorg above filter changed page=%+v err=%v", after, err)
	}
	if _, err = reader.AddressLogs(ctx, r); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("reorg cursor=%v", err)
	}
}

func TestAddressLogsQueryPlansAcrossPartitions(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, _ := store.NewPostgresRepository(db)
	address := testAddress(30)
	parent := testHash(0)
	for n := uint64(999999); n < 1000002; n++ {
		b := derivedTokenBundle(t, n, testHash(430000+n), parent, testHash(431000+n), "log-plan", address, testAddress(31), testAddress(32), 10)
		commitCanonical(t, ctx, repository, b)
		parent = b.Block.Hash()
		writeStart := time.Now()
		execFixture(t, ctx, db, `INSERT INTO logs(chain_id,block_number,block_hash,log_index,tx_index,tx_hash,address,raw)
    SELECT l.chain_id,l.block_number,l.block_hash,g,l.tx_index,l.tx_hash,l.address,
      jsonb_set(l.raw,'{topics}',jsonb_build_array(l.raw->'topics'->0,l.raw->'topics'->1,l.raw->'topics'->2,
        CASE WHEN g%1000=0 THEN '0x'||repeat('ab',32) ELSE '0x'||lpad(to_hex(g),64,'0') END))
    FROM logs l CROSS JOIN generate_series(1,10000) g WHERE l.block_hash=$1 AND l.log_index=0`, b.Block.Hash().Bytes())
		t.Logf("10000 indexed log insert duration=%s", time.Since(writeStart))
	}
	execFixture(t, ctx, db, `ANALYZE logs`)
	for _, test := range []struct {
		name  string
		args  []any
		index string
	}{
		{"AddressLogsAll", []any{"1", address.Bytes(), "1000001", "1000000", "1000001", int64(1 << 62), int64(1 << 62), int32(26)}, "address"},
		{"AddressLogsTopic3", []any{"1", address.Bytes(), "1000001", "1000000", "1000001", int64(1 << 62), int64(1 << 62), common.HexToHash("0x" + strings.Repeat("ab", 32)).Bytes(), nil, nil, nil, nil, int32(26)}, "topic3"},
		{"AddressLogsTopic3", []any{"1", address.Bytes(), "1000001", "1000000", "1000001", int64(1 << 62), int64(1 << 62), common.HexToHash("0x" + strings.Repeat("ab", 32)).Bytes(), nil, common.LeftPadBytes(testAddress(31).Bytes(), 32), nil, nil, int32(26)}, "topic3"},
	} {
		rows, err := db.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+testpgx.Statement(test.name), test.args...)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("%s\n%s", test.name, plan)
		if !strings.Contains(plan, test.index) || (test.name == "AddressLogsAll" && !strings.Contains(plan, "address_block_number")) {
			t.Fatalf("missing indexed access: %s", plan)
		}
	}
	var size int64
	if err := db.QueryRow(ctx, `SELECT sum(pg_indexes_size(relid))::bigint FROM pg_partition_tree('logs') WHERE isleaf`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	t.Logf("30003 logs, index bytes=%d", size)
}

func TestAddressLogsPublishedDirectoryAndReplay(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, _ := store.NewPostgresRepository(db)
	if err := repository.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	address := testAddress(730)
	runtime := []byte{0x60, 0x00}
	code := crypto.Keccak256Hash(runtime)
	abiJSON := `[
 {"type":"event","name":"Changed","inputs":[{"name":"value","type":"uint256"}]},
 {"type":"event","name":"Changed","inputs":[{"name":"value","type":"bytes32"}]},
 {"type":"event","name":"Hidden","anonymous":true,"inputs":[{"name":"value","type":"uint256"}]},
 {"type":"event","name":"Four","inputs":[{"name":"a","type":"bytes32","indexed":true},{"name":"b","type":"bytes32","indexed":true},{"name":"c","type":"bytes32","indexed":true}]}]`
	var blocks []chainbundle.Bundle
	parent := testHash(0)
	processor, _ := enrich.NewPostgresABIProcessor(db)
	for n := range uint64(2) {
		logs := []*types.Log{
			{Address: address, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Changed(uint256)"))}, Data: abiUintWord(1)},
			{Address: address, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Changed(bytes32)"))}, Data: abiUintWord(2)},
			{Address: address, Topics: []common.Hash{}, Data: abiUintWord(3)},
			{Address: address, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Four(bytes32,bytes32,bytes32)")), testHash(41), testHash(42), testHash(43)}, Data: []byte{}},
		}
		for range 250 {
			logs = append(logs, &types.Log{Address: address, Topics: []common.Hash{crypto.Keccak256Hash([]byte("Changed(uint256)"))}, Data: abiUintWord(7)})
		}
		b, err := newIntegrationBundle(integrationBundleOptions{Number: n, ParentHash: parent, ExtraData: []byte("address-event-directory"), Transactions: []integrationTransactionOptions{{To: &address, Logs: logs}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{b}); err != nil {
			t.Fatal(err)
		}
		ref := mustBlockRef(t, b)
		insertABICodeObservation(t, ctx, db, ref, address, code)
		if n == 0 {
			insertVerifiedContractFixture(t, ctx, db, address.Bytes(), code.Bytes(), 0, nil, "0.8.30", "Events", abiJSON, `{}`, `{}`)
		}
		publishABIProxyStage(t, ctx, db, ref, map[string]proxyContractState{address.Hex(): {code: runtime}})
		publishABIStage(t, ctx, db, processor, ref)
		blocks = append(blocks, b)
		parent = b.Block.Hash()
	}
	reader, _ := catalog.NewPostgres(db, catalog.Options{})
	assertRowCount(t, ctx, db, "SELECT count(*) FROM abi_decodings WHERE object_kind='log' AND status='decoded' AND arguments='[]'::jsonb", 508)
	// Omitting either stored ABI field would let this oversized detail fit.
	var firstBytes int
	if err := db.QueryRow(ctx, `SELECT octet_length(l.raw::text) + octet_length(d.arguments::text) + octet_length(d.candidates::text)
		FROM logs l JOIN abi_decodings d ON d.block_hash=l.block_hash AND d.transaction_hash=l.tx_hash
		WHERE l.block_number=1 AND l.log_index=0 AND d.object_kind='log' AND d.object_index='0'`).Scan(&firstBytes); err != nil {
		t.Fatal(err)
	}
	bounded, err := catalog.NewPostgres(db, catalog.Options{MaxTraceDataBytes: firstBytes - 1})
	if err != nil {
		t.Fatal(err)
	}
	txRequest := catalog.TransactionResourceRequest{ChainID: "1", TransactionHash: blocks[1].Block.Transactions()[0].Hash().Hex(), Limit: 1}
	if _, err := bounded.TransactionLogs(ctx, txRequest); !errors.Is(err, catalog.ErrUnavailable) {
		t.Errorf("oversized ABI log error = %v", err)
	}
	request := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), Name: "ch", Limit: 1}
	first, err := reader.AddressLogEvents(ctx, request)
	if err != nil || len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("first names=%+v err=%v", first, err)
	}
	later := testBundle(2, testHash(930002), blocks[1].Block.Hash(), testHash(931002), "later-directory-head")
	if _, err := repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{later}); err != nil {
		t.Fatal(err)
	}
	request.Cursor = first.NextCursor
	second, err := reader.AddressLogEvents(ctx, request)
	if err != nil || len(second.Items) != 1 || second.Items[0].Name != "Changed" || second.Items[0].Signature == first.Items[0].Signature {
		t.Fatalf("overload names=%+v err=%v", second, err)
	}
	hiddenRequest := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), EventSignature: "Hidden(uint256)", Limit: 1}
	hidden, err := reader.AddressLogs(ctx, hiddenRequest)
	if err != nil || len(hidden.Items) != 1 || len(hidden.Items[0].Log.Topics) != 0 || hidden.NextCursor == "" {
		t.Fatalf("anonymous logs=%+v err=%v", hidden, err)
	}
	topicPage, err := reader.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), Topics: [4]string{"", "", "", testHash(43).Hex()}})
	if err != nil || len(topicPage.Items) != 2 {
		t.Fatalf("topic3=%+v err=%v", topicPage, err)
	}
	rawRequest := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), Limit: 1}
	raw, err := reader.AddressLogs(ctx, rawRequest)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, `ANALYZE address_event_logs; ANALYZE address_event_blocks; ANALYZE address_event_directory`)
	for _, test := range []struct {
		name string
		args []any
	}{
		{"AddressLogEvents", []any{"1", address.Bytes(), nil, "%", int64(0), "2", "0", int32(25)}},
		{"AddressLogsSignature", []any{"1", address.Bytes(), "2", "0", "2", int64(1 << 62), int64(1 << 62), "Changed(uint256)", nil, nil, nil, nil, nil, int32(26)}},
	} {
		rows, err := db.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+testpgx.Statement(test.name), test.args...)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("%s (508 logs, four directory entries)\n%s", test.name, plan)
		if test.name == "AddressLogEvents" && (strings.Contains(plan, " on logs_") || strings.Contains(plan, " on abi_decodings")) {
			t.Fatalf("directory scanned historical log bodies: %s", plan)
		}
		if test.name == "AddressLogsSignature" && !strings.Contains(plan, "Index Scan using address_event_logs_p_0_1000000_lookup_idx") {
			t.Fatalf("signature page lost ordered projection index: %s", plan)
		}
	}
	rangedNames := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "1", ToBlock: "1", Limit: 1}
	namesBefore, err := reader.AddressLogEvents(ctx, rangedNames)
	if err != nil || namesBefore.NextCursor == "" {
		t.Fatal(namesBefore, err)
	}
	rangedNames.Cursor = namesBefore.NextCursor
	rangedLogs := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "1", ToBlock: "1", EventSignature: "Changed(uint256)", Limit: 1}
	logsBefore, err := reader.AddressLogs(ctx, rangedLogs)
	if err != nil || logsBefore.NextCursor == "" {
		t.Fatal(logsBefore, err)
	}
	rangedLogs.Cursor = logsBefore.NextCursor
	for position, topic := range topicPage.Items[0].Log.Topics {
		page, err := reader.AddressLogs(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "1", ToBlock: "1", Topics: func() [4]string { var result [4]string; result[position] = topic; return result }()})
		if err != nil || len(page.Items) != 1 || page.Items[0].BlockNumber != "1" {
			t.Fatal("ranged topic", position, page, err)
		}
	}
	emptyNames, err := reader.AddressLogEvents(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "2", ToBlock: "2"})
	if err != nil || len(emptyNames.Items) != 0 {
		t.Fatal("range directory leaked historical names", emptyNames, err)
	}
	queue, _ := enrich.NewPostgresJobQueue(db)
	word, _ := enrich.ParseWord(blocks[0].Block.Hash().Hex())
	if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{ChainID: "1", Stage: enrich.ABIStage, BlockNumber: 0, BlockHash: word, Replay: enrich.ReplaySource{Kind: "address-event-test", Key: "replay"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.AddressLogEvents(ctx, rangedNames); err != nil {
		t.Fatal("out-of-range replay invalidated directory", err)
	}
	if _, err := reader.AddressLogs(ctx, rangedLogs); err != nil {
		t.Fatal("out-of-range replay invalidated logs", err)
	}
	if _, err := reader.AddressLogEvents(ctx, request); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("directory replay cursor=%v", err)
	}
	hiddenRequest.Cursor = hidden.NextCursor
	if _, err := reader.AddressLogs(ctx, hiddenRequest); !errors.Is(err, catalog.ErrInvalidCursor) {
		t.Fatalf("signature replay cursor=%v", err)
	}
	rawRequest.Cursor = raw.NextCursor
	if _, err := reader.AddressLogs(ctx, rawRequest); err != nil {
		t.Fatalf("ABI replay invalidated raw logs: %v", err)
	}
	const visibleLogs = `SELECT count(*) FROM address_event_logs l
		JOIN canonical_blocks c ON c.chain_id=l.chain_id AND c.number=l.block_number AND c.block_hash=l.block_hash
		JOIN published_block_stage_results p ON p.chain_id=l.chain_id AND p.block_number=l.block_number AND p.block_hash=l.block_hash
		WHERE l.chain_id=1 AND l.address=$1 AND p.stage='abi' AND p.stage_version=5 AND p.state='complete'`
	var publication string
	if err := db.QueryRow(ctx, `SELECT xmin::text FROM address_event_logs WHERE block_hash=$1 LIMIT 1`, blocks[1].Block.Hash().Bytes()).Scan(&publication); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, ctx, db, visibleLogs, 254, address.Bytes())
	publishABIStage(t, ctx, db, processor, mustBlockRef(t, blocks[0]))
	assertRowCount(t, ctx, db, visibleLogs, 508, address.Bytes())
	replacement := testBundle(1, testHash(940001), blocks[0].Block.Hash(), testHash(941001), "event-directory-detach")
	applyDerivedReorg(t, ctx, repository, blocks[0], []chainbundle.Bundle{blocks[1], later}, []chainbundle.Bundle{replacement}, "event directory detach")
	assertRowCount(t, ctx, db, visibleLogs, 254, address.Bytes())
	applyDerivedReorg(t, ctx, repository, blocks[0], []chainbundle.Bundle{replacement}, []chainbundle.Bundle{blocks[1], later}, "event directory reattach")
	assertRowCount(t, ctx, db, visibleLogs, 254, address.Bytes())
	// Reattachment retains the index bytes but does not republish them.
	assertRowCount(t, ctx, db, `SELECT count(*) FROM address_event_logs WHERE block_hash=$1 AND xmin::text=$2`, 254, blocks[1].Block.Hash().Bytes(), publication)
	if page, err := reader.AddressLogEvents(ctx, catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "1", ToBlock: "1", Limit: 1}); err != nil || len(page.Items) != 0 {
		t.Fatalf("unpublished event directory=%+v error=%v", page, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM canonical_abi_decodings
		WHERE block_hash=$1 AND object_kind='log' AND object_index='0'`, 1, blocks[1].Block.Hash().Bytes())
	txLogs, err := bounded.TransactionLogs(ctx, txRequest)
	if err != nil || len(txLogs.Items) != 1 || txLogs.Identity.BlockHash != blocks[1].Block.Hash().Hex() ||
		txLogs.Items[0].Decoding.Signature != "Changed(uint256)" {
		t.Errorf("reattached transaction log fallback: %+v, err=%v", txLogs, err)
	}
	reattached := catalog.AddressLogRequest{ChainID: "1", Address: address.Hex(), FromBlock: "1", ToBlock: "1", Limit: 1}
	addressLogs, err := bounded.AddressLogs(ctx, reattached)
	if err != nil || len(addressLogs.Items) != 1 || addressLogs.Items[0].Log.Data != common.BytesToHash(abiUintWord(7)).Hex() {
		t.Errorf("reattached raw address log: %+v, err=%v", addressLogs, err)
	}
	// Address reads have a separate budget for loading ABI candidates.
	addressLogs, err = reader.AddressLogs(ctx, reattached)
	if err != nil || len(addressLogs.Items) != 1 || addressLogs.Items[0].Log.Decoding.Signature != "Changed(uint256)" {
		t.Errorf("reattached address log fallback: %+v, err=%v", addressLogs, err)
	}
	ref := mustBlockRef(t, blocks[1])
	reattachedWord, _ := enrich.ParseWord(ref.Hash.Hex())
	for _, stage := range []enrich.StageID{enrich.ProxyStage, enrich.ABIStage} {
		if _, err := queue.Enqueue(ctx, enrich.EnqueueRequest{ChainID: "1", Stage: stage, BlockNumber: ref.Number, BlockHash: reattachedWord,
			Replay: enrich.ReplaySource{Kind: "address-event-test", Key: "reattach"}}); err != nil {
			t.Fatal(err)
		}
	}
	publishABIProxyStage(t, ctx, db, ref, map[string]proxyContractState{address.Hex(): {code: runtime}})
	publishABIStage(t, ctx, db, processor, ref)
	if _, err := bounded.TransactionLogs(ctx, txRequest); !errors.Is(err, catalog.ErrUnavailable) {
		t.Errorf("republished ABI log error = %v", err)
	}
	assertRowCount(t, ctx, db, visibleLogs, 508, address.Bytes())
}
