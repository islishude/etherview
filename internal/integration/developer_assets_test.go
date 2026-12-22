//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/billing"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/state"
	"github.com/islishude/etherview/internal/store"
)

func TestDeveloperFundingReceiptsAndAssets(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	owner := testAddress(88)
	logs := tokenActivityLogs(t, owner)
	token, nft := logs[0].Address, logs[1].Address
	logs[1].Topics[1] = common.Hash{}
	other := *logs[1]
	other.Topics = append([]common.Hash(nil), logs[1].Topics...)
	other.Topics[3] = common.BigToHash(big.NewInt(10))
	genesis, err := newIntegrationBundle(integrationBundleOptions{Transactions: []integrationTransactionOptions{{
		To: &owner, Value: big.NewInt(11), Logs: append(logs, &other),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	tip, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &owner, Value: big.NewInt(13), Failed: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{genesis, tip}); err != nil {
		t.Fatal(err)
	}
	ref := mustBlockRef(t, genesis)
	if err := repo.UpdateFinality(ctx, "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
		t.Fatal(err)
	}
	markTraceStageComplete(t, ctx, db, genesis)
	failed := tip.Block.Transactions()[0]
	raw := bytes.Replace(traceStageCallTracerResponse(t, failed), []byte(`"output":"0x"`), []byte(`"error":"execution reverted","output":"0x4e487b71`+strings.Repeat("0", 62)+`11"`), 1)
	publishTraceFixture(t, ctx, db, tip, raw, enrich.ReplaySource{})
	markTokenStageComplete(t, ctx, db, genesis)
	markTokenStageComplete(t, ctx, db, tip)
	insertTokenObservation(t, ctx, db, tip, token, testHash(500), "Fungible")
	insertTokenObservation(t, ctx, db, genesis, nft, testHash(501), "Collection")
	insertTokenObservation(t, ctx, db, genesis, logs[2].Address, testHash(502), "Multi")
	execFixture(t, ctx, db, `UPDATE token_contracts SET total_supply=0 WHERE address=$1`, token.Bytes())
	execFixture(t, ctx, db, `UPDATE token_contracts SET standard='erc721',decimals=NULL,total_supply=NULL WHERE address=$1`, nft.Bytes())
	execFixture(t, ctx, db, `UPDATE token_contracts SET standard='erc1155',decimals=NULL,total_supply=NULL WHERE address=$1`, logs[2].Address.Bytes())
	execFixture(t, ctx, db, `INSERT INTO erc20_holder_rules(chain_id,token_address,code_hash,review,initial_holders) VALUES(1,$1,$2,'read test','{}')`, token.Bytes(), testHash(500).Bytes())
	execFixture(t, ctx, db, `INSERT INTO erc20_holder_snapshots(rule_id,chain_id,block_number,block_hash,attachment,bundle_revision,state,endpoint)
        SELECT r.id,c.chain_id,c.number,c.block_hash,c.attachment,c.bundle_revision,'balances','test'
        FROM erc20_holder_rules r JOIN canonical_blocks c ON c.chain_id=r.chain_id WHERE c.number=0`)
	execFixture(t, ctx, db, `INSERT INTO erc20_holder_balances(release_id,holder_address,balance)
        SELECT id,$1::bytea,7 FROM erc20_holder_snapshots UNION ALL SELECT id,$2::bytea,3 FROM erc20_holder_snapshots`, owner.Bytes(), testAddress(89).Bytes())
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET state='published',holder_count=2,balance_sum=10,total_supply=10 WHERE state='balances'`)

	canonical := state.PostgresCanonicalSource{DB: db, ChainID: "1"}
	current := &state.Reader{Canonical: canonical, Pool: newExactStatePool(t, &exactBalanceRPC{hash: tip.Block.Hash()})}
	erc20, err := state.NewTokenReconciler(db, newExactStatePool(t, &exactERC20Caller{balance: "7"}), canonical)
	if err != nil {
		t.Fatal(err)
	}
	erc721, err := state.NewTokenReconciler(db, newExactStatePool(t, &exactNFTCaller{owner: owner}), canonical)
	if err != nil {
		t.Fatal(err)
	}
	client := newDeveloperClient(t, db, current, catalog.Options{ERC20State: erc20, NFTState: erc721}, tip.Block.Hash().Hex())
	if _, err := client.ledger.Adjust(ctx, billing.AdjustmentInput{ActorID: client.adminID, RequestID: uuid.NewString(), UserID: client.userID, Direction: "credit", AmountAtomic: "3000", Reason: "developer assets", ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	const root = "/api/v1/developer/"
	address := "addresses/" + owner.Hex()
	transaction := "transactions/" + failed.Hash().Hex()
	contract := "tokens/" + token.Hex()
	holders := contract + "/holders"
	inventory := address + "/erc721-holdings/" + nft.Hex() + "/inventory"
	byAddress := "address=" + owner.Hex()
	byToken := "contractaddress=" + token.Hex()
	byHash := "txhash=" + failed.Hash().Hex()
	var funding gen.FirstFundingResponse
	var status gen.DeveloperTransactionStatusResponse
	var receipt gen.DeveloperReceiptStatusResponse
	var info gen.TokenResponse
	var members gen.TokenHolderListResponse
	var count gen.TokenHolderCountResponse
	var balances, collections gen.DeveloperHoldingResponse
	var items gen.DeveloperInventoryItemResponse
	get := func(path string, code int) []byte { t.Helper(); return client.get(root+path, client.user.Token, code) }
	for _, test := range []struct {
		module, action, path, params string
		price                        int
		out                          any
	}{
		{"account", "fundedby", address + "/first-funding", byAddress, 30, &funding},
		{"transaction", "getstatus", transaction + "/status", byHash, 3, &status},
		{"transaction", "gettxreceiptstatus", transaction + "/receipt-status", byHash, 3, &receipt},
		{"token", "tokeninfo", contract, byToken, 6, &info},
		{"token", "tokenholderlist", holders + "?limit=1", byToken + "&offset=1&page=1", 15, &members},
		{"token", "tokenholdercount", holders + "/count", byToken, 3, &count},
		{"account", "addresstokenbalance", address + "/erc20-holdings?limit=1", byAddress + "&offset=1&page=1", 300, &balances},
		{"account", "addresstokennftbalance", address + "/erc721-holdings?limit=1", byAddress + "&offset=1&page=1", 300, &collections},
		{"account", "addresstokennftinventory", inventory + "?limit=1", byAddress + "&contractaddress=" + nft.Hex() + "&offset=1&page=1", 300, &items},
	} {
		if err := json.Unmarshal(get(test.path, 200), test.out); err != nil {
			t.Fatal(err)
		}
		assertDeveloperCharge(t, db, client.user.Record.Prefix, test.module+"."+test.action, test.params, test.price, 1)
	}
	if f := funding.Data; f.ObservedBlockHash != tip.Block.Hash().Hex() || f.ValueWei != "11" || f.BlockHash != genesis.Block.Hash().Hex() || f.TransactionHash != genesis.Block.Transactions()[0].Hash().Hex() || f.TransactionIndex != "0" || f.TracePath != "" || f.AccountType != "eoa" {
		t.Fatalf("funding=%+v", f)
	}
	if status.Data.Status != "failure" || status.Data.FailureReason == nil || !strings.Contains(*status.Data.FailureReason, "overflow") || receipt.Data.Status != "0" || receipt.Data.BlockHash != tip.Block.Hash().Hex() {
		t.Fatalf("status=%+v receipt=%+v", status, receipt)
	}
	if info.Data.Standard != "erc20" || info.Data.TotalSupply == nil || *info.Data.TotalSupply != "0" || info.Data.ObservedBlockHash != tip.Block.Hash().Hex() {
		t.Fatalf("token=%+v", info)
	}
	if len(members.Data) != 1 || members.Data[0].HolderAddress != owner.Hex() || members.Data[0].Balance != "7" || members.Meta.NextCursor == nil || members.Meta.ReleaseId != count.Meta.ReleaseId || count.Data.HolderCount != "2" || count.Meta.TotalSupply != "10" {
		t.Fatalf("holders=%+v count=%+v", members, count)
	}
	if len(balances.Data) != 1 || balances.Data[0].TokenAddress != token.Hex() || balances.Data[0].Balance != "7" || len(collections.Data) != 1 || collections.Data[0].TokenAddress != nft.Hex() || collections.Data[0].Balance != "2" || len(items.Data) != 1 || items.Data[0].TokenId != "7" || items.Meta.NextCursor == nil {
		t.Fatalf("balances=%+v collections=%+v inventory=%+v", balances, collections, items)
	}
	client.get(root+address+"/erc20-holdings", client.operator.Token, 200)
	client.get("/api/v1/tokens/"+token.Hex()+"/holders", client.user.Token, 200)
	empty := get("addresses/"+testAddress(101).Hex()+"/erc20-holdings", 200)
	if !bytes.Contains(empty, []byte(`"data":[]`)) {
		t.Fatalf("empty=%s", empty)
	}
	execFixture(t, ctx, db, `UPDATE erc20_holder_snapshots SET state='withdrawn'`)
	get(holders+"?limit=1&cursor="+*members.Meta.NextCursor, 400)
	get(holders+"/count?release_id="+count.Meta.ReleaseId, 400)
	get(holders+"/count", 503)
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='trace@4' AND block_hash=$1`, tip.Block.Hash().Bytes())
	get(address+"/first-funding", 503)
	execFixture(t, ctx, db, `UPDATE receipts SET raw = (raw - 'status') || jsonb_build_object('root',$1::text) WHERE block_number = 0`, testHash(9).Hex())
	get("transactions/"+genesis.Block.Transactions()[0].Hash().Hex()+"/receipt-status", 422)
	account, err := client.ledger.Account(ctx, client.userID)
	if err != nil || account.TotalDebitAtomic != "960" || account.AvailableAtomic != "2040" || account.ReservedAtomic != "0" {
		t.Fatalf("account=%+v err=%v", account, err)
	}
	assertRowCount(t, ctx, db, `SELECT count(*) FROM billing_usage_charges WHERE state='released'`, 6)
	if body := get(transaction+"/status", 200); bytes.Contains(body, []byte("failure_reason")) || !bytes.Contains(body, []byte(`"status":"failure"`)) {
		t.Fatalf("unproven reason=%s", body)
	}
	next := inventory + "?limit=1&cursor=" + *items.Meta.NextCursor
	head, err := newIntegrationBundle(integrationBundleOptions{Number: 2, ParentHash: tip.Block.Hash()})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, head)
	var last gen.DeveloperInventoryItemResponse
	if err := json.Unmarshal(get(next, 200), &last); err != nil || len(last.Data) != 1 || last.Data[0].TokenId != "10" || last.Meta.NextCursor != nil || last.Meta.Browsing == nil || last.Meta.Browsing.Snapshot.BlockHash != tip.Block.Hash().Hex() {
		t.Fatalf("last=%+v err=%v", last, err)
	}
	get(inventory, 503)
	markTokenStageComplete(t, ctx, db, head)
	if body := get(contract, 200); bytes.Contains(body, []byte("total_supply")) {
		t.Fatalf("stale supply=%s", body)
	}
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='token@2' AND block_hash=$1`, tip.Block.Hash().Bytes())
	get(next, 400)
}

// The last ownership result is deliberately unavailable on the first read.
// A page of one must still wait for the second batch before returning a count.
type collectionEvidence struct {
	catalog.NFTStateReconciler
	missing bool
	batches []int
}

func (e *collectionEvidence) Balances(_ context.Context, _ catalog.Snapshot, _ string, items []catalog.NFTBalanceCandidate) ([]catalog.NFTBalanceObservation, error) {
	e.batches = append(e.batches, len(items))
	out := make([]catalog.NFTBalanceObservation, len(items))
	for i, item := range items {
		if e.missing && item.TokenID == "201" {
			continue
		}
		out[i] = catalog.NFTBalanceObservation{Balance: "1", Confidence: catalog.NFTStateConfidenceRPCExact}
		if item.TokenID == "1" {
			out[i].Balance = "0"
		}
	}
	return out, nil
}

func TestDeveloperHoldingsRequireWholeCollection(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	owner := testAddress(88)
	sample := tokenActivityLogs(t, owner)[1]
	sample.Topics[1] = common.Hash{}
	logs := make([]*types.Log, 1001)
	for i := range logs {
		log := *sample
		log.Topics = append([]common.Hash(nil), sample.Topics...)
		log.Topics[3] = common.BigToHash(big.NewInt(int64(i + 1)))
		logs[i] = &log
	}
	genesis, err := newIntegrationBundle(integrationBundleOptions{Transactions: []integrationTransactionOptions{{Logs: logs[:201]}}})
	if err != nil {
		t.Fatal(err)
	}
	tip, err := newIntegrationBundle(integrationBundleOptions{ParentHash: genesis.Block.Hash(), Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range []chainbundle.Bundle{genesis, tip} {
		commitCanonical(t, ctx, repo, block)
		markTokenStageComplete(t, ctx, db, block)
	}
	insertTokenObservation(t, ctx, db, genesis, sample.Address, testHash(100), "Collection")
	execFixture(t, ctx, db, `UPDATE token_contracts SET standard='erc721',decimals=NULL,total_supply=NULL`)
	evidence := &collectionEvidence{missing: true}
	client := newDeveloperClient(t, db, &state.Reader{}, catalog.Options{NFTState: evidence}, tip.Block.Hash().Hex())
	if _, err := client.ledger.Adjust(ctx, billing.AdjustmentInput{ActorID: client.adminID, RequestID: uuid.NewString(), UserID: client.userID, Direction: "credit", AmountAtomic: "1000", Reason: "whole collection", ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/developer/addresses/" + owner.Hex() + "/erc721-holdings"
	client.get(path+"?limit=1", client.user.Token, 503)
	assertRowCount(t, ctx, db, `SELECT count(*) FROM billing_usage_charges WHERE state='released' AND amount_atomic=300`, 1)
	evidence.missing = false
	var counts gen.DeveloperHoldingResponse
	if err := json.Unmarshal(client.get(path+"?limit=1", client.user.Token, 200), &counts); err != nil || len(counts.Data) != 1 || counts.Data[0].Balance != "200" || counts.Meta.NextCursor != nil || !slices.Equal(evidence.batches, []int{200, 1, 200, 1}) {
		t.Fatalf("counts=%+v batches=%v err=%v", counts, evidence.batches, err)
	}
	inventory := path + "/" + sample.Address.Hex() + "/inventory?limit=1"
	var first gen.DeveloperInventoryItemResponse
	if err := json.Unmarshal(client.get(inventory, client.user.Token, 200), &first); err != nil || len(first.Data) != 1 || first.Data[0].TokenId != "2" || first.Meta.NextCursor == nil {
		t.Fatalf("inventory=%+v err=%v", first, err)
	}
	next := "&cursor=" + *first.Meta.NextCursor
	client.get(path+"?limit=1"+next, client.user.Token, 400)
	replacement, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Timestamp: 1_700_000_099,
		Transactions: []integrationTransactionOptions{{Logs: logs[201:]}}})
	if err != nil {
		t.Fatal(err)
	}
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{tip}, []chainbundle.Bundle{replacement}, "replace inventory tip")
	client.get(inventory+next, client.user.Token, 400)
	// A one-row page still requires proof for the entire collection.
	markTokenStageComplete(t, ctx, db, replacement)
	before := len(evidence.batches)
	body := client.get(path+"?limit=1", client.user.Token, 503)
	if !strings.Contains(string(body), "holding_window_unavailable") || len(evidence.batches) != before {
		t.Fatalf("oversized collection: %s batches=%v", body, evidence.batches)
	}
	// Missing evidence, cross-route cursor, orphaned cursor and oversized window.
	assertRowCount(t, ctx, db, `SELECT count(*) FROM billing_usage_charges WHERE state='released' AND amount_atomic=300`, 4)
}
