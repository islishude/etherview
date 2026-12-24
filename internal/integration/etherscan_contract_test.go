//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/etherscan"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
)

func assertUnverifiedPreflights(t *testing.T, ctx context.Context, backend etherscan.Backend, address string) {
	t.Helper()
	for _, action := range []string{"getabi", "getsourcecode"} {
		_, err := backend.Execute(ctx, etherscan.Request{Module: "contract", Action: action, Values: url.Values{"address": {address}}})
		if !errors.Is(err, etherscan.ErrContractUnverified) {
			t.Errorf("%s must report unverified for %s, err=%v", action, address, err)
		}
	}
}

func TestEtherscanVerifiedContractFollowsCanonicalCodeHash(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create PostgreSQL repository: %v", err)
	}
	genesis := testBundle(0, testHash(7_000), testHash(0), testHash(8_000), "genesis")
	oldBlock := testBundle(1, testHash(7_001), testHash(7_000), testHash(8_001), "old-code")
	currentBlock := testBundle(2, testHash(7_002), testHash(7_001), testHash(8_002), "current-code")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, oldBlock)
	commitCanonical(t, ctx, repository, currentBlock)

	address := testAddress(700)
	addressBytes := mustBytes(t, address)
	oldCodeHash := mustBytes(t, testHash(9_001))
	currentCodeHash := mustBytes(t, testHash(9_002))
	execFixture(t, ctx, db, `
		INSERT INTO contract_code_observations (
			chain_id, address, block_number, block_hash, code_hash, code
		) VALUES
			(1, $1, 1, $2, $3, $4),
			(1, $1, 2, $5, $6, $7)`,
		addressBytes,
		mustBytes(t, testHash(7_001)), oldCodeHash, []byte{0x60, 0x01},
		mustBytes(t, testHash(7_002)), currentCodeHash, []byte{0x60, 0x02},
	)
	insertEtherscanVerifiedContractFixture(t, ctx, db, addressBytes, oldCodeHash, 1,
		"Stale", `[{"type":"function","name":"stale","inputs":[]}]`,
		`{"Stale.sol":{"content":"contract Stale{}"}}`)

	backend, err := etherscan.NewPostgresBackend(db, etherscan.PostgresOptions{ChainID: 1})
	if err != nil {
		t.Fatalf("create Etherscan backend: %v", err)
	}
	unknownValues := url.Values{"address": {testAddress(701).String()}}
	if result, err := backend.Execute(ctx, etherscan.Request{Module: "contract", Action: "getabi", Values: unknownValues}); result != "" || !errors.Is(err, etherscan.ErrStateUnavailable) {
		t.Fatalf("unknown current code result=%#v error=%v, want state unavailable", result, err)
	}

	values := url.Values{"address": {address.String()}}
	assertUnverifiedPreflights(t, ctx, backend, address.String())

	insertEtherscanVerifiedContractFixture(t, ctx, db, addressBytes, currentCodeHash, 2,
		"Current", `[{"type":"function","name":"current","inputs":[]}]`,
		`{"Current.sol":{"content":"contract Current{}"}}`)
	abi, err := backend.Execute(ctx, etherscan.Request{Module: "contract", Action: "getabi", Values: values})
	if err != nil {
		t.Fatalf("get current ABI: %v", err)
	}
	if abi != `[{"inputs":[],"name":"current","type":"function"}]` {
		t.Fatalf("current ABI = %#v", abi)
	}

	source, err := backend.Execute(ctx, etherscan.Request{Module: "contract", Action: "getsourcecode", Values: values})
	if err != nil {
		t.Fatalf("get current source: %v", err)
	}
	payload, err := json.Marshal(source)
	if err != nil {
		t.Fatalf("marshal current source result: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(payload, &rows); err != nil {
		t.Fatalf("decode current source result: %v", err)
	}
	if len(rows) != 1 || rows[0]["ContractName"] != "Current" {
		t.Fatalf("current source result = %s", payload)
	}
	sourceCode, _ := rows[0]["SourceCode"].(string)
	if !strings.Contains(sourceCode, "contract Current{}") || strings.Contains(sourceCode, "Stale") {
		t.Fatalf("current source code = %q", sourceCode)
	}
}

func TestDeveloperContractCreationIncludesFactoryTraceFacts(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatalf("create PostgreSQL repository: %v", err)
	}
	genesis := testBundle(0, testHash(17_000), testHash(0), testHash(18_000), "genesis")
	createdAt := testBundle(1, testHash(17_001), testHash(17_000), testHash(18_001), "factory-create")
	commitCanonical(t, ctx, repository, genesis)
	commitCanonical(t, ctx, repository, createdAt)
	transaction := createdAt.Block.Transactions()[0]
	creator, err := types.Sender(types.LatestSignerForChainID(transaction.ChainId()), transaction)
	if err != nil {
		t.Fatalf("recover contract creator: %v", err)
	}

	created := testAddress(1_700)
	factory := *transaction.To()
	runtime := []byte{0x60, 0x01}
	publishTraceFixture(t, ctx, db, createdAt, nestedImmutableCloneCreationTrace(t, transaction, []immutableCloneTraceCreation{{kind: "CREATE2", address: created, runtime: runtime}}), enrich.ReplaySource{})
	reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	addresses := []common.Address{created, testAddress(1701)}
	batch, err := reader.ContractCreations(ctx, addresses)
	if err != nil || batch.HistoryComplete || batch.Items[0].Status != "found" || batch.Items[1].Status != "unavailable" {
		t.Fatalf("incomplete creation batch=%+v err=%v", batch, err)
	}
	markTraceStageComplete(t, ctx, db, genesis)
	batch, err = reader.ContractCreations(ctx, addresses)
	if err != nil || !batch.HistoryComplete || batch.GenesisComplete || batch.Items[1].Status != "not_found" || *batch.Items[0].TracePath != "0" || *batch.Items[0].Kind != "CREATE2" {
		t.Fatalf("complete creation batch=%+v err=%v", batch, err)
	}
	item := batch.Items[0]
	if item.Address != created.Hex() || *item.Creator != creator.Hex() || *item.Factory != factory.Hex() ||
		*item.TransactionHash != transaction.Hash().Hex() || *item.BlockNumber != "1" || *item.Timestamp != "1700000001" ||
		*item.CreationBytecode != "0x6100023d81600a3d39f36001" {
		t.Fatalf("factory contract creation = %+v", item)
	}
	execFixture(t, ctx, db, `DELETE FROM block_journals WHERE stage='trace@4' AND block_hash=$1`, createdAt.Block.Hash().Bytes())
	batch, err = reader.ContractCreations(ctx, addresses)
	if err != nil || batch.Items[0].Status != "unavailable" {
		t.Fatalf("withdrawn creation batch=%+v err=%v", batch, err)
	}
}

func insertEtherscanVerifiedContractFixture(
	t *testing.T,
	ctx context.Context,
	db *pgxpool.Pool,
	address, codeHash []byte,
	validFrom uint64,
	contractName, abi, sources string,
) {
	t.Helper()
	insertVerifiedContractFixture(
		t, ctx, db, address, codeHash, validFrom, nil,
		"v0.8.30+commit.73712a01", contractName, abi, sources,
		`{"optimizer":{"enabled":false,"runs":0}}`,
	)
}
