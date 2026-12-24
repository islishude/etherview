//go:build integration

package integration_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/deficontract"
	"github.com/islishude/etherview/internal/defiread"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5/pgtype"
)

func defiNumeric(s string) pgtype.Numeric { var n pgtype.Numeric; _ = n.Scan(s); return n }
func TestLidoClaimReceiptRequiresExactOwnerQueueAndCanonicalRun(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	owner, queue, receiver := testAddress(45), testAddress(46), testAddress(47)
	topic := crypto.Keccak256Hash([]byte("WithdrawalClaimed(uint256,address,address,uint256)"))
	request := common.Hash{31: 8}
	genesis := testBundle(0, testHash(419), common.Hash{}, testHash(420), "claims")
	commitCanonical(t, ctx, repo, genesis)
	block, err := newIntegrationBundle(integrationBundleOptions{Number: 1, ParentHash: genesis.Block.Hash(), Transactions: []integrationTransactionOptions{{To: &queue, Logs: []*types.Log{{Address: queue, Topics: []common.Hash{topic, request, common.BytesToHash(owner[:]), common.BytesToHash(receiver[:])}, Data: common.Hash{31: 7}.Bytes()}}}}})
	if err != nil {
		t.Fatal(err)
	}
	commitCanonical(t, ctx, repo, block)
	params := dbgen.DeFiWithdrawalClaimParams{ChainID: defiNumeric("1"), StartBlock: defiNumeric("0"), EndBlock: defiNumeric("1"), Queue: queue.Bytes(), Signature: topic.Bytes(), Request: request.Bytes(), Owner: common.BytesToHash(owner[:]).Bytes()}
	q := dbgen.New(db)
	rows, err := q.DeFiWithdrawalClaim(ctx, params)
	if err != nil || len(rows) != 1 || common.BytesToAddress(rows[0].Topic3) != receiver || rows[0].Amount != (common.Hash{31: 7}).Hex() {
		t.Fatalf("withdrawal %+v %v", rows, err)
	}
	for _, change := range []func(*dbgen.DeFiWithdrawalClaimParams){
		func(p *dbgen.DeFiWithdrawalClaimParams) { p.Owner = common.BytesToHash(receiver[:]).Bytes() },
		func(p *dbgen.DeFiWithdrawalClaimParams) { p.Queue = owner.Bytes() },
		func(p *dbgen.DeFiWithdrawalClaimParams) { p.EndBlock = defiNumeric("0") },
		func(p *dbgen.DeFiWithdrawalClaimParams) { p.Request = common.Hash{}.Bytes() },
	} {
		other := params
		change(&other)
		if got, e := q.DeFiWithdrawalClaim(ctx, other); e != nil || len(got) != 0 {
			t.Fatalf("different claim %+v %v", got, e)
		}
	}
}

func TestDeFiPublicationCursorAndCanonicalFences(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repository, e := store.NewPostgresRepository(db)
	if e != nil {
		t.Fatal(e)
	}
	if e = repository.ConfigureIndex(ctx, "1", 0); e != nil {
		t.Fatal(e)
	}
	owner, token := testAddress(71), testAddress(72)
	block := derivedTokenBundle(t, 0, testHash(771), testHash(0), testHash(772), "defi", token, testAddress(0), owner, 10)
	if _, e = repository.CommitCanonicalSegment(ctx, "1", []chainbundle.Bundle{block}); e != nil {
		t.Fatal(e)
	}
	q := dbgen.New(db)
	chain := defiNumeric("1")
	source := "source"
	digest := strings.Repeat("ab", 32)
	if e = q.RegisterDeFiSource(ctx, dbgen.RegisterDeFiSourceParams{ID: source, ChainID: chain, Deployment: "v2", Protocol: "uniswap-v2", ManifestDigest: digest}); e != nil {
		t.Fatal(e)
	}
	reader := &defiread.Reader{DB: db, Digest: digest, Sources: []defiread.Source{{ID: source, Deployment: "v2", Protocol: deficontract.UniswapV2}}}
	req := deficontract.Request{Owner: owner.Hex(), Limit: 1}
	page, e := reader.Positions(ctx, req)
	if e != nil || len(page.Positions) != 0 || page.Deployments[5].State == "complete" {
		t.Fatal(page, e)
	}
	attachment, e := q.DeFiCanonicalBlock(ctx, chain, defiNumeric("0"), block.Block.Hash().Bytes())
	if e != nil {
		t.Fatal(e)
	}
	lease := uuid.NewString()
	if _, e = q.ClaimDeFiSource(ctx, &lease, source); e != nil {
		t.Fatal(e)
	}
	contender := uuid.NewString()
	if _, e = q.ClaimDeFiSource(ctx, &contender, source); e == nil {
		t.Fatal("second owner claimed active lease")
	}
	run := uuid.NewString()
	if e = q.InsertDeFiRun(ctx, dbgen.InsertDeFiRunParams{ID: run, SourceID: source, BlockNumber: defiNumeric("0"), BlockHash: block.Block.Hash().Bytes(), Attachment: attachment, CoverageStart: defiNumeric("0"), ScanNumber: defiNumeric("0"), ScanIndex: -1, State: "candidates"}); e != nil {
		t.Fatal(e)
	}
	contracts := []common.Address{token, testAddress(73), testAddress(74), testAddress(75), testAddress(76), testAddress(77)}
	keyFor := func(contract common.Address) string {
		return strings.ToLower(contract.Hex()) + "::" + strings.ToLower(owner.Hex())
	}
	for _, contract := range contracts {
		if e = q.InsertDeFiCandidate(ctx, dbgen.InsertDeFiCandidateParams{RunID: run, Key: keyFor(contract), Owner: owner.Bytes(), Candidate: []byte(`{}`)}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = q.AdvanceDeFiRun(ctx, dbgen.AdvanceDeFiRunParams{ID: run, State: "observations", ScanNumber: defiNumeric("0")}); e != nil {
		t.Fatal(e)
	}
	for i, contract := range contracts {
		key := keyFor(contract)
		p := deficontract.Position{ID: key, Protocol: deficontract.UniswapV2, Deployment: "v2", Owner: owner.Hex(), Contract: contract.Hex(), Kind: "liquidity", State: "available", Assets: []deficontract.Asset{{Kind: "erc20", Address: token.Hex(), Amount: "9007199254740993"}}, Debts: []deficontract.Asset{}, Claimable: []deficontract.Asset{}, UnsettledFees: []deficontract.Asset{}, Limitations: []string{}, BlockNumber: "0", BlockHash: block.Block.Hash().Hex()}
		// Exercise classification independently of the protocol adapter.
		switch i {
		case 1:
			p.Kind = "liquidity-nft"
			p.Range = &deficontract.Range{LowerTick: -1, UpperTick: 1, CurrentTick: 1, InRange: false}
		case 2:
			p.Kind = "withdrawal"
			p.State = "claimable"
		case 3:
			p.Kind = "borrow"
		case 4:
			p.State = "unsupported"
		case 5:
			// Until the last position is known closed, even the five ready
			// positions and their summary must stay private.
			page, e = reader.Positions(ctx, req)
			if e != nil || page.Summary.Positions != 0 || len(page.Positions) != 0 || page.NextCursor != "" {
				t.Fatal("unfinished owner visible", page, e)
			}
			p.State = "closed"
		}
		raw, _ := json.Marshal(p)
		if e = q.InsertDeFiObservation(ctx, dbgen.InsertDeFiObservationParams{RunID: run, Key: key, Owner: owner.Bytes(), State: p.State, Position: raw}); e != nil {
			t.Fatal(e)
		}
		p.Assets[0].Amount = "1"
		conflict, _ := json.Marshal(p)
		if e = q.InsertDeFiObservation(ctx, dbgen.InsertDeFiObservationParams{RunID: run, Key: key, Owner: owner.Bytes(), State: p.State, Position: conflict}); e == nil {
			t.Fatal("different exact observation overwrote first")
		}
	}
	page, e = reader.Positions(ctx, req)
	if e != nil || len(page.Positions) != 1 || page.NextCursor == "" || len(page.NextCursor) > 1024 {
		t.Fatal("complete owner hidden until deployment completion", page, e)
	}
	e = dbaccess.WithTransaction(ctx, db, func(tx *dbgen.Queries) error {
		if _, err := tx.FenceDeFiSource(ctx, source, &lease); err != nil {
			return err
		}
		_, err := tx.AdvanceDeFiRun(ctx, dbgen.AdvanceDeFiRunParams{ID: run, State: "complete", ScanNumber: defiNumeric("0")})
		return err
	})
	if e != nil {
		t.Fatal(e)
	}
	want := deficontract.Summary{Protocols: 1, Positions: 5, Liquidity: 3, Lending: 1, Withdrawal: 1, Claimable: 1, OutOfRange: 1, Unresolved: 1}
	if page.Summary != want {
		t.Fatal(page.Summary)
	}
	for filter, contract := range map[deficontract.Filter]common.Address{"out_of_range": testAddress(73), "claimable": testAddress(74), "lending": testAddress(75), "unresolved": testAddress(76), "withdrawal": testAddress(74)} {
		filtered, err := reader.Positions(ctx, deficontract.Request{Owner: req.Owner, Limit: 1, Filter: filter})
		if err != nil || filtered.Summary != want || len(filtered.Positions) != 1 || filtered.Positions[0].Contract != contract.Hex() || filtered.NextCursor != "" {
			t.Fatal(filter, filtered, err)
		}
	}
	empty, err := reader.Positions(ctx, deficontract.Request{Owner: req.Owner, Filter: "staking"})
	if err != nil || empty.Summary != want || len(empty.Positions) != 0 || empty.NextCursor != "" {
		t.Fatal(empty, err)
	}
	req.Cursor = page.NextCursor
	changed := req
	changed.Filter = "liquidity"
	if _, err = reader.Positions(ctx, changed); !errors.Is(err, deficontract.ErrCursor) {
		t.Fatal("filter crossed cursor", err)
	}
	next, e := reader.Positions(ctx, req)
	if e != nil || next.Summary != want || len(next.Positions) != 1 || next.Positions[0].ID == page.Positions[0].ID {
		t.Fatal(next, e)
	}
	// API traversal cannot cross owner identity.
	other := req
	other.Owner = testAddress(74).Hex()
	if _, e = reader.Positions(ctx, other); !errors.Is(e, deficontract.ErrCursor) {
		t.Fatal(e)
	}
	// A timestamp is not a canonical identity. Repairing the same hash
	// invalidates the publication even when the attachment is unchanged.
	execFixture(t, ctx, db, `UPDATE canonical_blocks SET updated_at=updated_at+interval '1 second' WHERE chain_id=1 AND number=0`)
	if _, e = reader.Positions(ctx, req); e != nil {
		t.Fatal("timestamp changed a live cursor", e)
	}
	if e = repository.RefreshCanonical(ctx, "1", block, store.RefreshOptions{}); e != nil {
		t.Fatal(e)
	}
	if _, e = reader.Positions(ctx, req); !errors.Is(e, deficontract.ErrCursor) {
		t.Fatal("cursor crossed a same-hash correction", e)
	}
	req.Cursor = ""
	page, e = reader.Positions(ctx, req)
	if e != nil || page.Summary.Positions != 0 || len(page.Positions) != 0 {
		t.Fatal("invalidated publication leaked", page, e)
	}
	if _, e = db.Exec(ctx, `UPDATE defi_sources SET lease_until=$1 WHERE id=$2`, time.Now().Add(-time.Minute), source); e != nil {
		t.Fatal(e)
	}
	if _, e = q.FenceDeFiSource(ctx, source, &lease); e == nil {
		t.Fatal("expired lease accepted")
	}
	if _, e = q.ClaimDeFiSource(ctx, &contender, source); e != nil {
		t.Fatal(e)
	}
	if _, e = q.FenceDeFiSource(ctx, source, &lease); e == nil {
		t.Fatal("stale owner accepted after takeover")
	}
}

func TestDeFiPortfolioPinsOneTargetAcrossProtocols(t *testing.T) {
	ctx, db := t.Context(), newMigratedPostgres(t)
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	genesis := testBundle(0, testHash(961), common.Hash{}, testHash(962), "defi-genesis")
	next := testBundle(1, testHash(963), genesis.Block.Hash(), testHash(964), "defi-tip")
	commitCanonical(t, ctx, repo, genesis)
	commitCanonical(t, ctx, repo, next)
	owner := testAddress(79)
	chain := defiNumeric("1")
	q := dbgen.New(db)
	reader := defiread.Reader{DB: db, Digest: strings.Repeat("af", 32)}
	for _, protocol := range deficontract.Protocols() {
		reader.Sources = append(reader.Sources, defiread.Source{
			ID: string(protocol), Deployment: string(protocol), Protocol: protocol,
		})
	}
	publish := func(source defiread.Source, block chainbundle.Bundle) {
		t.Helper()
		if err := q.RegisterDeFiSource(ctx, dbgen.RegisterDeFiSourceParams{ID: source.ID, ChainID: chain, Deployment: source.Deployment, Protocol: string(source.Protocol), ManifestDigest: reader.Digest}); err != nil {
			t.Fatal(err)
		}
		n := block.Block.Number().String()
		hash := block.Block.Hash()
		attachment, err := q.DeFiCanonicalBlock(ctx, chain, defiNumeric(n), hash[:])
		if err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		if err = q.InsertDeFiRun(ctx, dbgen.InsertDeFiRunParams{ID: id, SourceID: source.ID, BlockNumber: defiNumeric(n), BlockHash: hash[:], Attachment: attachment, CoverageStart: defiNumeric("0"), ScanNumber: defiNumeric(n), State: "observations"}); err != nil {
			t.Fatal(err)
		}
		key := strings.ToLower(testAddress(81).Hex() + "::" + owner.Hex())
		position := deficontract.Position{ID: key, Protocol: source.Protocol, Deployment: source.Deployment, Owner: owner.Hex(), Kind: "liquidity", State: "available", BlockNumber: n, BlockHash: hash.Hex()}
		switch source.Protocol {
		case deficontract.UniswapV3, deficontract.UniswapV4:
			position.Kind = "liquidity-nft"
		case deficontract.AaveV3:
			position.Kind = "borrow"
		case deficontract.Lido:
			position.Kind = "staking"
		}
		raw, err := json.Marshal(position)
		if err != nil {
			t.Fatal(err)
		}
		if err = q.InsertDeFiCandidate(ctx, dbgen.InsertDeFiCandidateParams{RunID: id, Key: key, Owner: owner[:], Candidate: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
		if err = q.InsertDeFiObservation(ctx, dbgen.InsertDeFiObservationParams{RunID: id, Key: key, Owner: owner[:], State: position.State, Position: raw}); err != nil {
			t.Fatal(err)
		}
		if _, err = q.AdvanceDeFiRun(ctx, dbgen.AdvanceDeFiRunParams{ID: id, State: "complete", ScanNumber: defiNumeric(n)}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(cursor string, block chainbundle.Bundle) string {
		t.Helper()
		hash := block.Block.Hash().Hex()
		page, err := reader.Positions(ctx, deficontract.Request{Owner: owner.Hex(), Limit: 3, Cursor: cursor})
		want := deficontract.Summary{Protocols: 6, Positions: 6, Liquidity: 4, Lending: 1, Staking: 1}
		if err != nil || page.Summary != want || len(page.Positions) != 3 || len(page.Deployments) != 6 {
			t.Fatalf("want six protocols at %s, got %+v err=%v", hash, page, err)
		}
		for _, p := range page.Positions {
			if p.BlockHash != hash {
				t.Fatalf("mixed positions %+v", page.Positions)
			}
		}
		for _, d := range page.Deployments {
			if d.State != "complete" || d.BlockHash != hash {
				t.Fatalf("mixed observations %+v", page.Deployments)
			}
		}
		return page.NextCursor
	}
	for _, source := range reader.Sources {
		publish(source, genesis)
	}
	cursor := read("", genesis)
	if cursor == "" {
		t.Fatal("missing second protocol page")
	}
	for _, source := range reader.Sources {
		if source.Protocol != deficontract.Lido {
			publish(source, next)
		}
	}
	read("", genesis)
	borrow, err := reader.Positions(ctx, deficontract.Request{Owner: owner.Hex(), Filter: "lending"})
	if err != nil || borrow.Summary.Positions != 6 || len(borrow.Positions) != 1 ||
		borrow.Positions[0].Protocol != deficontract.AaveV3 || borrow.Positions[0].BlockHash != genesis.Block.Hash().Hex() {
		t.Fatalf("filter changed the portfolio target %+v err=%v", borrow, err)
	}
	single, err := reader.Positions(ctx, deficontract.Request{Owner: owner.Hex(), Protocol: deficontract.UniswapV2})
	if err != nil || len(single.Positions) != 1 || single.Positions[0].BlockHash != next.Block.Hash().Hex() {
		t.Fatal(single, err)
	}
	for _, source := range reader.Sources {
		if source.Protocol == deficontract.Lido {
			publish(source, next)
		}
	}
	read("", next)
	if read(cursor, genesis) != "" {
		t.Fatal("late publication changed previous page")
	}
	other := testBundle(1, testHash(965), genesis.Block.Hash(), testHash(966), "defi-alternate")
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{next}, []chainbundle.Bundle{other}, "replace defi tip")
	applyDerivedReorg(t, ctx, repo, genesis, []chainbundle.Bundle{other}, []chainbundle.Bundle{next}, "reattach defi tip")
	read("", genesis)
	for _, source := range reader.Sources {
		publish(source, next)
	}
	read("", next)
	if err = repo.RefreshCanonical(ctx, "1", genesis, store.RefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	page, err := reader.Positions(ctx, deficontract.Request{Owner: owner.Hex()})
	if err != nil || len(page.Positions) != 0 || page.Summary.Positions != 0 {
		t.Fatalf("prefix correction left stale positions %+v err=%v", page, err)
	}
	if _, err = reader.Positions(ctx, deficontract.Request{Owner: owner.Hex(), Cursor: cursor}); !errors.Is(err, deficontract.ErrCursor) {
		t.Fatal("prior cursor accepted", err)
	}
}
