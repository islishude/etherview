//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/islishude/etherview/internal/accelerator"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/apiops"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/billing"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/etherscan"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/publicquery"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
)

type pricedBlobReader struct {
	*query.PostgresReader
	hash    string
	content []byte
	reads   int
}

func (b *pricedBlobReader) BlobContent(_ context.Context, hash string, index uint64) ([]byte, error) {
	b.reads++
	if hash != b.hash || index != 2 {
		return nil, publicquery.ErrNotFound
	}
	return b.content, nil
}

type developerStateRPC struct{ *exactBalanceRPC }

func (s *developerStateRPC) Call(_ context.Context, request map[string]any, selector rpc.BlockNumberOrHash) (hexutil.Bytes, error) {
	if selector.BlockHash == nil || *selector.BlockHash != s.hash || !selector.RequireCanonical || !strings.EqualFold(request["to"].(string), testAddress(77).Hex()) {
		return nil, errors.New("unexpected token selector")
	}
	switch request["data"] {
	case "0x18160ddd":
		return bytes.Repeat([]byte{0xff}, 32), nil
	case "0x70a08231" + hex.EncodeToString(common.LeftPadBytes(testAddress(88).Bytes(), 32)):
		return make([]byte, 32), nil
	}
	return nil, errors.New("unexpected calldata")
}

type developerClient struct {
	userID                 string
	user, operator, verify auth.IssuedAPIKey
	ledger                 *billing.PrepaidLedger
	blob                   *pricedBlobReader
	get                    func(string, string, int) []byte
	setPrice               func(string)
	adminID                string
	handler                func() http.Handler
	now                    *time.Time
}

func newDeveloperClient(t *testing.T, db *pgxpool.Pool, current *state.Reader, options catalog.Options, hash string) developerClient {
	t.Helper()
	ctx := t.Context()
	userID := uuid.NewString()
	execFixture(t, ctx, db, `INSERT INTO users(id,chain_id,address,role,status,created_at,updated_at)
		VALUES($1::uuid,1,$2,'user','active',now(),now())`, userID, testAddress(1).Bytes())
	adminID := uuid.NewString()
	execFixture(t, ctx, db, `INSERT INTO users(id,chain_id,address,role,status,created_at,updated_at) VALUES($1,1,$2,'admin','active',now(),now())`, adminID, testAddress(111).Bytes())
	keys, err := auth.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.Manager{Repository: keys, Pepper: bytes.Repeat([]byte{7}, 32)}
	user, err := manager.CreateForUser(ctx, userID, "developer", []auth.Scope{auth.ScopeRead}, 100, 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := manager.CreateScoped(ctx, "operator", 1, 1, []auth.Scope{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	verify, err := manager.CreateScoped(ctx, "verify", 1, 1, []auth.Scope{auth.ScopeVerification})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := billing.NewPrepaidLedger(db, billing.PrepaidOptions{ChainID: 1, TopupTTL: 10 * time.Minute, UsageTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err = ledger.EnsureAccount(ctx, userID, now); err != nil {
		t.Fatal(err)
	}
	base, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	blob := &pricedBlobReader{PostgresReader: base, hash: hash, content: bytes.Repeat([]byte{0x37}, accelerator.ArchiveBlobBytes)}
	tokens, err := catalog.NewPostgres(db, options)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := etherscan.NewPostgresBackend(db, etherscan.PostgresOptions{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	rate := auth.Limit{Rate: 100, Burst: 100}
	rates := auth.RateMiddleware{Ingress: rate, Anonymous: rate, Limiter: auth.NewMemoryLimiter(func() time.Time { return now })}
	api := func(price string) http.Handler {
		cfg := config.Default()
		cfg.Chain.ID = 1
		cfg.Server.PublicURL = "https://explorer.example"
		cfg.Consensus.Blobs.Enabled = true
		cfg.Features.APIBilling = price != ""
		var usage *billing.UsageDispatcher
		if cfg.Features.APIBilling {
			prices, err := apiops.UsagePrices(price)
			if err != nil {
				t.Fatal(err)
			}
			usage, err = billing.NewUsageDispatcher(billing.UsageDispatcherOptions{Ledger: ledger, Prices: prices, MaxBodyBytes: 1 << 20, MaxHeaderBytes: 4096})
			if err != nil {
				t.Fatal(err)
			}
		}
		handler, err := httpapi.New(httpapi.Options{CursorPrefix: "53db79a3-9030-4fa1-b513-316f08e8d271.", Config: cfg, Reader: base, ConsensusReader: blob, Catalog: tokens, Usage: usage,
			DeveloperReader: base, BlockReader: &catalog.BlockReader{DB: db, ChainID: 1}, CurrentState: current, BalanceHistory: state.BalanceHistory{DB: db, ChainID: 1},
			Etherscan: etherscan.Handler{ChainID: 1, Backend: backend, PublicOrigin: cfg.Server.PublicURL, Usage: usage, APIBilling: cfg.Features.APIBilling},
		})
		if err != nil {
			t.Fatal(err)
		}
		return rates.WrapWithAuthentication(manager, handler)
	}
	handler := api("3")
	get := func(path, key string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			req.Header.Set("X-API-Key", key)
		} else {
			req.AddCookie(&http.Cookie{Name: "etherview_session", Value: "browser"})
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s status=%d want %d body=%.200s", path, response.Code, status, response.Body.String())
		}
		return response.Body.Bytes()
	}

	return developerClient{adminID: adminID, handler: func() http.Handler { return handler }, userID: userID, user: user, operator: operator, verify: verify, ledger: ledger, blob: blob, get: get, setPrice: func(price string) { handler = api(price) }, now: &now}
}

// Keep the original first-page ledger identity independent of the current
// request parser and endpoint layout. Only tool preflights have two callers.
func assertDeveloperCharge(t *testing.T, db *pgxpool.Pool, prefix, operation, params string, amount, count int) {
	t.Helper()
	module, action, _ := strings.Cut(operation, ".")
	values, err := url.ParseQuery(params)
	if err != nil {
		t.Fatal(err)
	}
	for key, entries := range values {
		values.Set(key, strings.ToLower(entries[0]))
	}
	values.Set("chainid", "1")
	values.Set("module", module)
	values.Set("action", action)
	digest := sha256.Sum256([]byte("GET\nhttps://explorer.example/v2/api?" + values.Encode()))
	var matching, total int
	err = db.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE resource_digest=$3 AND amount_atomic=$4), count(*)
        FROM billing_usage_charges WHERE state='committed' AND operation=$1 AND api_key_prefix=$2`,
		"etherview."+operation, prefix, digest[:], amount).Scan(&matching, &total)
	if err != nil || total != count || matching != count {
		t.Fatalf("%s: %d matching charges of %d, want %d at %d, err=%v", operation, matching, total, count, amount, err)
	}
}

func TestDeveloperReadsSharePreflightQuotaAndPrepaidLedger(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	blocks := make([]chainbundle.Bundle, 129)
	for i := range blocks {
		options := integrationBundleOptions{Coinbase: testAddress(1), Number: uint64(i), Timestamp: 100 + 2*uint64(i)}
		if i > 0 {
			options.ParentHash = blocks[i-1].Block.Hash()
		}
		if i == 127 {
			options.Coinbase = testAddress(2)
		}
		if i == 128 {
			options.Transactions = []integrationTransactionOptions{{Data: []byte("tip")}}
			options.Timestamp++
		}
		blocks[i], err = newIntegrationBundle(options)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = repo.CommitCanonicalSegment(ctx, "1", blocks[128:]); err != nil {
		t.Fatal(err)
	}

	watchLive(t, db)
	cache := state.PostgresNativeBalances{DB: db, ChainID: "1"}
	demand := &state.BalanceDemand{Store: cache, Timeout: 300 * time.Millisecond}
	current := &state.Reader{Canonical: state.PostgresCanonicalSource{DB: db, ChainID: "1"}, BalanceDemand: demand}
	client := newDeveloperClient(t, db, current, catalog.Options{}, blocks[128].Block.Hash().Hex())
	userID, user, operator, verify := client.userID, client.user, client.operator, client.verify
	ledger, blob, get := client.ledger, client.blob, client.get

	const byTime = "/api/v1/developer/blocks/by-time?timestamp=103&closest=after"
	const countdown = "/api/v1/developer/stats/blocks/130/countdown"
	path := "/api/v1/developer/blocks/" + blob.hash + "/blobs/2/content"
	get(path, "", 401)
	get(path, verify.Token, 403)
	get(path, user.Token, 402)
	get(strings.Replace(path, "/2/", "/02/", 1), user.Token, 422)
	get(byTime+"&closest=before", user.Token, 422)
	get(path+"?other=1", user.Token, 422)
	if blob.reads != 0 {
		t.Fatal("rejected read reached archive")
	}
	if _, err = ledger.Adjust(ctx, billing.AdjustmentInput{ActorID: client.adminID, RequestID: uuid.NewString(), UserID: userID, Direction: "credit", AmountAtomic: "450", Reason: "developer test", ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// These historical ledger entries predate the retirement of the aliases.
	// They must remain independently readable after new usage and repricing.
	history := map[string]string{}
	for _, alias := range []string{"etherview.token.tokenbalance", "etherview.token.tokensupply"} {
		hold, err := ledger.ReserveUsage(ctx, billing.ReserveUsageInput{RequestID: uuid.NewString(), PriceWeight: 2, UserID: userID, APIKeyPrefix: user.Record.Prefix, Method: http.MethodGet,
			Operation: alias, AmountAtomic: "6", Resource: sha256.Sum256([]byte(alias)), ObservedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		saved, err := ledger.CommitUsage(ctx, billing.CommitUsageInput{ChargeID: hold.Charge.ID, Owner: hold.Owner, Response: sha256.Sum256([]byte("1")), ResponseBytes: 1, ObservedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		history[saved.ID] = alias
	}
	// A missing Sync input releases the entire hold. Even the known zero
	// remains private, and repeated addresses keep their original positions.
	token, owner := testAddress(77), testAddress(88)
	ref := state.CanonicalRef{Number: 128, Hash: blocks[128].Block.Hash()}
	if err := cache.Save(ctx, ref, map[common.Address]string{owner: "0"}); err != nil {
		t.Fatal(err)
	}
	const developer = "/api/v1/developer/"
	list := owner.Hex() + "," + token.Hex() + "," + owner.Hex()
	batch := developer + "balances?addresses=" + list
	get(batch+"&addresses="+owner.Hex(), user.Token, 422)
	get(developer+"balances?addresses="+strings.Repeat(owner.Hex()+",", 20)+owner.Hex(), user.Token, 422)
	get(developer+"addresses/"+owner.Hex()+"/balance?tag=pending", user.Token, 422)
	var failed struct {
		Error struct {
			Details struct {
				Batch gen.CurrentBalances
				Code  string
			}
		}
	}
	if err := json.Unmarshal(get(batch, user.Token, 503), &failed); err != nil {
		t.Fatal(err)
	}
	diagnostics := failed.Error.Details.Batch
	if failed.Error.Details.Code != "endpoint_unavailable" || diagnostics.BlockHash != blob.hash || len(diagnostics.Items) != 3 {
		t.Fatalf("batch diagnostics=%+v", failed)
	}
	for i, item := range diagnostics.Items {
		if item.Balance != nil || item.Status != []gen.CurrentBalanceItemStatus{"available", "unavailable", "available"}[i] {
			t.Fatalf("failed batch exposed balance or lost item status: %+v", item)
		}
	}
	node := &developerStateRPC{&exactBalanceRPC{hash: ref.Hash}}
	demand.Timeout = 5 * time.Second
	runSummaryCollector(t, &state.BalanceCollector{Store: cache, Pool: newExactStatePool(t, node), Timeout: time.Second})
	var balances gen.CurrentBalancesResponse
	if err := json.Unmarshal(get(batch, user.Token, 200), &balances); err != nil || balances.Data.BlockHash != blob.hash || balances.Data.BlockNumber != "128" || balances.Data.Source != "native_balance" || len(balances.Data.Items) != 3 {
		t.Fatalf("balances=%+v err=%v", balances, err)
	}
	for i, item := range balances.Data.Items {
		if item.Address != []string{owner.Hex(), token.Hex(), owner.Hex()}[i] || item.Status != "available" || item.Balance == nil || *item.Balance != []string{"0", "42", "0"}[i] {
			t.Fatalf("item %d=%+v", i, item)
		}
	}
	get(developer+"addresses/"+owner.Hex()+"/balance", user.Token, 200)
	var amount gen.TokenAmountResponse
	pathToken := developer + "tokens/" + token.Hex()
	if err := json.Unmarshal(get(pathToken+"/balances/"+owner.Hex(), user.Token, 200), &amount); err != nil || amount.Data.Value != "0" || amount.Data.Owner == nil || *amount.Data.Owner != owner.Hex() || amount.Data.BlockHash != blob.hash || amount.Data.Source != "eth_call" {
		t.Fatalf("exact zero=%+v err=%v", amount, err)
	}
	amount = gen.TokenAmountResponse{}
	if err := json.Unmarshal(get(pathToken+"/supply", user.Token, 200), &amount); err != nil || amount.Data.Value != "115792089237316195423570985008687907853269984665640564039457584007913129639935" || amount.Data.Owner != nil || amount.Data.BlockHash != blob.hash {
		t.Fatalf("supply=%+v err=%v", amount, err)
	}
	get(path, operator.Token, 200)
	get("/v2/api?chainid=1&module=contract&action=getabi&address="+token.Hex(), operator.Token, 429)
	get(byTime, user.Token, 503)
	get(countdown, user.Token, 503)
	const counts = "/api/v1/developer/stats/blocks/128/counts"
	beneficiary := "/api/v1/developer/addresses/" + testAddress(1).Hex() + "/blocks?limit=1"
	other := strings.Replace(beneficiary, testAddress(1).Hex(), testAddress(3).Hex(), 1)
	get(beneficiary+"&limit=2", user.Token, 422)
	get(beneficiary+"&page=2", user.Token, 422)
	get(other, user.Token, 503)
	get(strings.Replace(counts, "128", "127", 1), user.Token, 503)
	get(strings.Replace(counts, "128", "129", 1), user.Token, 404)
	missing := developer + "transactions/" + testHash(308).Hex() + "/receipt-status"
	get(missing, user.Token, 503)
	prependHistory(t, ctx, repo, blocks[:128])
	watchLive(t, db)
	get(missing, user.Token, 404)
	get(other, user.Token, 404)
	var page gen.BeneficiaryBlocksResponse
	if err = json.Unmarshal(get(beneficiary, user.Token, 200), &page); err != nil || len(page.Data) != 1 || page.Data[0].Hash != blob.hash || page.Meta.NextCursor == nil || page.Meta.Browsing == nil || page.Meta.Browsing.State != "complete" {
		t.Fatalf("beneficiary page=%+v err=%v", page, err)
	}
	next := "&cursor=" + *page.Meta.NextCursor
	get(beneficiary+"&sort=asc"+next, user.Token, 400)
	get(other+next, user.Token, 400)
	markTokenStageComplete(t, ctx, db, blocks[128])
	markTraceStageComplete(t, ctx, db, blocks[128])
	var full gen.BlockCountsResponse
	if err = json.Unmarshal(get(counts, user.Token, 200), &full); err != nil || full.Data.Hash != blob.hash || full.Data.Transactions != "1" ||
		full.Data.InternalTransactions == nil || full.Data.Erc20Transfers == nil || *full.Data.Erc20Transfers != "0" || full.Data.TokenState != "complete" || full.Data.TraceState != "complete" {
		t.Fatalf("counts=%+v err=%v", full, err)
	}
	get("/api/v1/search?q=1", user.Token, 200)
	get(strings.Replace(path, "/2/", "/3/", 1), user.Token, 404)
	get(strings.Replace(countdown, "130", "128", 1), user.Token, 422)
	blobRequest := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-API-Key", user.Token)
		req.Header.Set("X-Request-ID", "download-1")
		w := httptest.NewRecorder()
		client.handler().ServeHTTP(w, req)
		return w
	}
	if got := blobRequest(path); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), blob.content) {
		t.Fatal("native blob mismatch")
	}
	var by gen.BlockByTimeResponse
	if err = json.Unmarshal(get(byTime, user.Token, 200), &by); err != nil || by.Data.Number != "2" || by.Data.Timestamp != "104" || by.Data.Hash != blocks[2].Block.Hash().Hex() {
		t.Fatalf("time boundary %+v err=%v", by, err)
	}
	var estimate gen.BlockCountdownResponse
	if err = json.Unmarshal(get(countdown, user.Token, 200), &estimate); err != nil || estimate.Data.SampleCount != 128 || estimate.Data.EstimatedSeconds != "5" ||
		estimate.Data.Anchor.Hash != blocks[1].Block.Hash().Hex() || estimate.Data.Tip.Hash != blob.hash || estimate.Data.RemainingBlocks != "2" {
		t.Fatalf("countdown %+v err=%v", estimate, err)
	}
	for _, r := range []struct {
		operation, params string
		price             int
	}{
		{"blob.getblob", "blockhash=" + blob.hash + "&index=2", 15},
		{"block.getblocknobytime", "timestamp=103&closest=after", 6},
		{"block.getblockcountdown", "blockno=130", 6},
		{"block.getblocktxnscount", "blockno=128", 3},
		{"account.getminedblocks", "address=" + testAddress(1).Hex() + "&blocktype=blocks&sort=desc&offset=1&page=1", 15},
		{"account.balance", "address=" + owner.Hex() + "&tag=latest", 6},
		{"account.balancemulti", "address=" + list + "&tag=latest", 120},
		{"account.tokenbalance", "contractaddress=" + token.Hex() + "&address=" + owner.Hex() + "&tag=latest", 6},
		{"stats.tokensupply", "contractaddress=" + token.Hex() + "&tag=latest", 6},
	} {
		assertDeveloperCharge(t, db, user.Record.Prefix, r.operation, r.params, r.price, 1)
	}
	var second gen.BeneficiaryBlocksResponse
	if err = json.Unmarshal(get(beneficiary+next, user.Token, 200), &second); err != nil || len(second.Data) != 1 || second.Data[0].Number != "126" {
		t.Fatalf("second beneficiary page=%+v err=%v", second, err)
	}
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='trace@4' AND block_hash=$1`, blocks[128].Block.Hash().Bytes())
	var partial gen.BlockCountsResponse
	if err = json.Unmarshal(get(counts, user.Token, 200), &partial); err != nil || partial.Data.TraceState != "pending" || partial.Data.InternalTransactions != nil ||
		partial.Data.Transactions != "1" || partial.Data.Erc721Transfers == nil || *partial.Data.Erc721Transfers != "0" {
		t.Fatalf("withdrawn Trace counts=%+v err=%v", partial, err)
	}
	client.setPrice("4")
	reads := blob.reads
	replay := blobRequest(path)
	changed := blobRequest(strings.Replace(path, "/2/", "/3/", 1))
	if replay.Code != 409 || replay.Header().Get("X-Usage-State") != "committed" || replay.Header().Get("X-Usage-Charge") == "" || changed.Code != 409 || !strings.Contains(changed.Body.String(), "billing_request_conflict") || reads != blob.reads {
		t.Fatalf("usage retry: %d %s, conflict: %d %s", replay.Code, replay.Body.String(), changed.Code, changed.Body.String())
	}
	get(path, user.Token, 200)
	client.setPrice("")
	get(path, user.Token, 200)
	limit := developer + "balances?addresses=" + strings.Repeat(owner.Hex()+",", 19) + token.Hex()
	var maxBatch gen.CurrentBalancesResponse
	if err := json.Unmarshal(get(limit, user.Token, 200), &maxBatch); err != nil || len(maxBatch.Data.Items) != 20 || maxBatch.Data.Items[19].Address != token.Hex() {
		t.Fatalf("20 positions: %+v err=%v", maxBatch, err)
	}
	var released int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM billing_usage_charges WHERE state='released'`).Scan(&released); err != nil || released != 13 {
		t.Fatalf("released=%d err=%v", released, err)
	}
	account, err := ledger.Account(ctx, userID)
	if err != nil || account.TotalDebitAtomic != "233" || account.ReservedAtomic != "0" || account.AvailableAtomic != "217" {
		t.Fatalf("account=%+v err=%v", account, err)
	}

	usage, err := ledger.ListUsage(ctx, userID, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range usage {
		if want, ok := history[row.ID]; ok && row.Operation == want && row.State == billing.UsageCommitted && row.AmountAtomic == "6" {
			delete(history, row.ID)
		}
	}
	if len(history) != 0 {
		t.Fatalf("missing historical alias charges: %v", history)
	}

	// Native filters and exact deployment preflight share the prepaid ledger.
	*client.now = client.now.Add(time.Second)
	client.setPrice("3")
	if _, err = ledger.Adjust(ctx, billing.AdjustmentInput{ActorID: client.adminID, RequestID: uuid.NewString(), UserID: userID, Direction: "credit", AmountAtomic: "1000", Reason: "filtered reads", ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	watched := testAddress(2)
	logs := tokenActivityLogs(t, watched)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 129, ParentHash: ref.Hash, Transactions: []integrationTransactionOptions{{To: &watched, Logs: logs, Data: []byte("activity")}}, Withdrawals: []*types.Withdrawal{{Index: 9, Address: watched, Amount: 2}, {Index: 10, Address: owner, Amount: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, block)
	watchLive(t, db)
	single := developer + "addresses/" + owner.Hex() + "/balance?tag="
	for _, tag := range []string{"pending", "01", "0x080", "18446744073709551616", "128&tag=latest"} {
		get(single+tag, user.Token, 422)
	}
	get(single+"safe", user.Token, 503)
	get(single+"earliest", user.Token, 503)
	watchFinalize(t, db, repo, blocks[128])
	for _, tag := range []string{"128", "0x80", blob.hash, "safe", "finalized"} {
		var historical gen.CurrentBalancesResponse
		body := get(single+tag, user.Token, 200)
		if err := json.Unmarshal(body, &historical); err != nil || historical.Data.BlockHash != blob.hash || historical.Data.BlockNumber != "128" || historical.Data.Source != "native_balance" || len(historical.Data.Items) != 1 || historical.Data.Items[0].Balance == nil || *historical.Data.Items[0].Balance != "0" {
			t.Fatalf("balance at %s: %s %v", tag, body, err)
		}
	}
	tx := block.Block.Transactions()[0]
	sender, err := types.Sender(types.LatestSignerForChainID(tx.ChainId()), tx)
	if err != nil {
		t.Fatal(err)
	}
	created, secondCreated := testAddress(440), testAddress(441)
	creations := "contracts/creations?addresses=" + created.Hex()
	get(developer+creations+","+created.Hex(), user.Token, 422)
	get(developer+creations+strings.Repeat(","+owner.Hex(), 5), user.Token, 422)
	get(developer+"erc20-transfers?from_block=129", user.Token, 503)
	get(developer+"internal-transactions?transaction_hash="+tx.Hash().Hex(), user.Token, 503)
	markTokenStageComplete(t, ctx, db, block)
	publishTraceFixture(t, ctx, db, block, nestedImmutableCloneCreationTrace(t, tx, []immutableCloneTraceCreation{
		{kind: "CREATE", address: created, runtime: []byte{1}},
		{kind: "CREATE2", address: secondCreated, runtime: []byte{2}},
	}), enrich.ReplaySource{})
	hash := testHash(9123)
	execFixture(t, ctx, db, `INSERT INTO contract_code_observations(chain_id,address,block_number,block_hash,code_hash,code) VALUES(1,$1,129,$2,$3,$4),(1,$5,129,$2,$3,$4)`, created.Bytes(), block.Block.Hash().Bytes(), hash.Bytes(), []byte{1}, owner.Bytes())
	insertEtherscanVerifiedContractFixture(t, ctx, db, created.Bytes(), hash.Bytes(), 129, "Current", `[{"type":"function","name":"current","inputs":[]}]`, `{"Current.sol":{"content":"contract Current{}"}}`)
	for _, route := range []string{"abi", "source"} {
		get(developer+"contracts/"+owner.Hex()+"/"+route, user.Token, 404)
	}
	get(developer+"contracts/"+token.Hex()+"/source", user.Token, 503)
	mixed := get(developer+creations+","+owner.Hex(), user.Token, 503)
	if !bytes.Contains(mixed, []byte(`"status":"unavailable"`)) || bytes.Contains(mixed, []byte("creation_bytecode")) {
		t.Fatalf("unavailable batch=%s", mixed)
	}
	const interval = "from_block=129&to_block=129&sort=asc&limit=1"
	const resource = "startblock=129&endblock=129&sort=asc&offset=1&page=1"
	directional := "&from=" + sender.Hex() + "&to=" + watched.Hex()
	topics := "&topic0=" + logs[2].Topics[0].Hex() + "&topic2=" + logs[0].Topics[2].Hex() + "&topic0_2_opr=or"
	for _, path := range []string{
		"transactions?from=" + owner.Hex(),
		"transactions?address=" + owner.Hex() + directional + "&operator=or",
		"internal-transactions?transaction_hash=" + tx.Hash().Hex() + "&from_block=129",
		"withdrawals?from_block=3&to_block=2",
		"logs?to_block=100000",
		"logs?topic0_2_opr=or",
		"logs?topic1=" + hash.Hex() + topics,
		"logs?topic4=" + hash.Hex(),
		"logs?sort=asc&sort=desc",
		"erc721-transfers?page=2",
	} {
		get(developer+path, user.Token, 422)
	}
	var logCursor, tokenCursor, callCursor string
	for _, test := range []struct {
		module, action, path, params, want string
		price                              int
	}{
		{"account", "txlist", "transactions?" + interval + directional + "&operator=and", resource + directional + "&fromto_opr=and", tx.Hash().Hex(), 15},
		{"account", "txlistinternal", "internal-transactions?transaction_hash=" + tx.Hash().Hex() + "&sort=asc&limit=1", "txhash=" + tx.Hash().Hex() + "&sort=asc&offset=1&page=1", created.Hex(), 30},
		{"account", "tokentx", "erc20-transfers?" + interval + "&to=" + watched.Hex() + "&operator=or", resource + "&to=" + watched.Hex() + "&fromto_opr=or", `"amount":"123"`, 30},
		{"account", "tokennfttx", "erc721-transfers?" + interval + "&address=" + watched.Hex(), resource + "&address=" + watched.Hex(), `"token_id":"7"`, 30},
		{"account", "token1155tx", "erc1155-transfers?" + interval + "&contract=" + logs[2].Address.Hex(), resource + "&contractaddress=" + logs[2].Address.Hex(), `"token_id":"8"`, 30},
		{"account", "txsBeaconWithdrawal", "withdrawals?" + interval, resource, `"index":"9"`, 15},
		{"logs", "getLogs", "logs?" + interval + topics, "fromBlock=129&toBlock=129&sort=asc&offset=1&page=1" + topics, `"log_index":"0"`, 150},
		{"contract", "getabi", "contracts/" + created.Hex() + "/abi", "address=" + created.Hex(), "current", 3},
		{"contract", "getsourcecode", "contracts/" + created.Hex() + "/source", "address=" + created.Hex(), "Current.sol", 15},
		{"contract", "getcontractcreation", creations, "contractaddresses=" + created.Hex(), `"kind":"CREATE"`, 30},
	} {
		body := get(developer+test.path, user.Token, 200)
		if !bytes.Contains(body, []byte(test.want)) {
			t.Fatalf("%s missing %s: %s", test.path, test.want, body)
		}
		count := 1
		if test.action == "getabi" || test.action == "getsourcecode" {
			resp := get("/v2/api?chainid=1&module=contract&action="+test.action+"&"+test.params, user.Token, 200)
			if !bytes.Contains(resp, []byte(`"status":"1"`)) {
				t.Fatalf("preflight %s=%s", test.action, resp)
			}
			count++
		}
		assertDeveloperCharge(t, db, user.Record.Prefix, test.module+"."+test.action, test.params, test.price, count)
		var envelope struct{ Meta gen.Meta }
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		switch test.action {
		case "getLogs":
			logCursor = *envelope.Meta.NextCursor
		case "token1155tx":
			tokenCursor = *envelope.Meta.NextCursor
		case "txlistinternal":
			callCursor = *envelope.Meta.NextCursor
		}
	}
	account, err = ledger.Account(ctx, userID)
	if err != nil || account.TotalDebitAtomic != "629" || account.AvailableAtomic != "821" || account.ReservedAtomic != "0" {
		t.Fatalf("priced filters=%+v err=%v", account, err)
	}
	// A true empty page retains its coverage and releases the reservation.
	empty := get(developer+"logs?"+interval+"&address="+owner.Hex(), user.Token, 200)
	if !bytes.Contains(empty, []byte(`"data":[]`)) || !bytes.Contains(empty, []byte(`"state":"complete"`)) {
		t.Fatalf("empty logs=%s", empty)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM billing_usage_charges WHERE operation='etherview.logs.getLogs' AND state='released'`, 1)
	client.setPrice("")
	pageLogs := developer + "logs?" + interval + topics
	get(pageLogs+"&address="+watched.Hex()+"&cursor="+logCursor, user.Token, 400)
	get(developer+"withdrawals?"+interval+"&cursor="+logCursor, user.Token, 400)
	if got := get(developer+"logs?from_block=129&topic0="+logs[0].Topics[0].Hex()+"&topic1="+logs[1].Topics[1].Hex()+"&topic0_1_opr=or&topic2="+logs[1].Topics[2].Hex()+"&topic3="+logs[1].Topics[3].Hex(), user.Token, 200); !bytes.Contains(got, []byte(`"log_index":"1"`)) || bytes.Contains(got, []byte(`"log_index":"0"`)) {
		t.Fatalf("left fold=%s", got)
	}
	if got := get(developer+"transactions?from_block=129&from="+owner.Hex()+"&to="+watched.Hex()+"&operator=or", user.Token, 200); !bytes.Contains(got, []byte(tx.Hash().Hex())) {
		t.Fatalf("directional or=%s", got)
	}
	calls := developer + "internal-transactions?transaction_hash=" + tx.Hash().Hex() + "&sort=asc&limit=1&cursor=" + callCursor
	if got := get(calls, user.Token, 200); !bytes.Contains(got, []byte(secondCreated.Hex())) {
		t.Fatalf("second call=%s", got)
	}
	for _, filter := range []string{"from_block=129", "address=" + secondCreated.Hex() + "&from_block=129", "to=" + secondCreated.Hex() + "&operator=and&from_block=129"} {
		if got := get(developer+"internal-transactions?"+filter, user.Token, 200); !bytes.Contains(got, []byte(secondCreated.Hex())) {
			t.Fatalf("calls %s=%s", filter, got)
		}
	}
	transfers := developer + "erc1155-transfers?" + interval + "&contract=" + logs[2].Address.Hex() + "&cursor="
	for i, want := range []string{"1", "2"} {
		var result gen.DeveloperTransfersResponse
		if err := json.Unmarshal(get(transfers+tokenCursor, user.Token, 200), &result); err != nil || len(result.Data) != 1 || result.Data[0].ReceiptStatus != "success" || *result.Data[0].Transfer.TokenId != want || result.Data[0].Transfer.SubIndex != strconv.Itoa(i) {
			t.Fatalf("batch element=%+v err=%v", result, err)
		}
		if i == 0 {
			tokenCursor = *result.Meta.NextCursor
		} else if result.Meta.NextCursor != nil {
			t.Fatal("extra batch cursor")
		}
	}
	if got := get(developer+"withdrawals?from_block=129&address="+owner.Hex(), user.Token, 200); !bytes.Contains(got, []byte(`"index":"10"`)) {
		t.Fatalf("withdrawals=%s", got)
	}
	creation, err := newIntegrationBundle(integrationBundleOptions{Number: 130, ParentHash: block.Block.Hash(), Transactions: []integrationTransactionOptions{{ContractCreation: true, Data: []byte{0x60, 0x01}}}})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, creation)
	if got := get(developer+creations+","+creation.Receipts[0].ContractAddress.Hex(), user.Token, 200); !bytes.Contains(got, []byte(`"creation_bytecode":"0x6001"`)) {
		t.Fatalf("top level=%s", got)
	}
	if got := get(pageLogs+"&cursor="+logCursor, user.Token, 200); !bytes.Contains(got, []byte(`"log_index":"1"`)) {
		t.Fatalf("log continuation=%s", got)
	}
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='trace@4' AND block_hash=$1`, block.Block.Hash().Bytes())
	get(calls, user.Token, 400)
	anchor, err := repo.CanonicalAnchor(ctx, "1", 129)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := withIntegrationBlockRawField(block, "providerNote", "repaired")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RefreshCanonical(ctx, "1", replacement, store.RefreshOptions{Expected: &anchor}); err != nil {
		t.Fatal(err)
	}
	get(pageLogs+"&cursor="+logCursor, user.Token, 400)
}

// A topic miss may consume the scan budget before the first result.
// The continuation must start at the untested row, in either direction.
func TestDeveloperSparseLogsResumeAtScanLimit(t *testing.T) {
	db, ctx := newMigratedPostgres(t), t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	target := testHash(7182)
	logs := make([]*types.Log, 4097)
	for i := range logs {
		logs[i] = &types.Log{Address: testAddress(22), Topics: []common.Hash{testHash(2)}}
	}
	logs[2048].Topics = append(logs[2048].Topics, target)
	b, err := newIntegrationBundle(integrationBundleOptions{Transactions: []integrationTransactionOptions{{Logs: logs}}})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, b)
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, desc := range []bool{true, false} {
		filter := publicquery.ActivityFilter{Kind: publicquery.Logs, Descending: desc, Topics: [4]*common.Hash{1: &target}}
		page, err := reader.Activity(ctx, filter, "", 10)
		if err != nil || len(page.Logs) != 0 || page.Next == "" {
			t.Fatalf("scan desc=%t %+v err=%v", desc, page, err)
		}
		second, err := reader.Activity(ctx, filter, page.Next, 10)
		if err != nil || len(second.Logs) != 1 || second.Logs[0].LogIndex != "2048" || second.Next == "" {
			t.Fatalf("resume desc=%t %+v err=%v", desc, second, err)
		}
		last, err := reader.Activity(ctx, filter, second.Next, 10)
		if err != nil || len(last.Logs) != 0 || last.Next != "" {
			t.Fatalf("end desc=%t %+v err=%v", desc, last, err)
		}
	}
}
