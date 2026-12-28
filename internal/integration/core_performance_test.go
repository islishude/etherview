//go:build integration

package integration_test

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chainbundle/testfixture"
	"github.com/islishude/etherview/internal/query"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
)

var (
	benchmarkCoverageSink    store.CoreCoverage
	benchmarkBlockPageSink   int
	benchmarkTransactionSink int
)

func BenchmarkCorePersistenceAndProjection(b *testing.B) {
	for _, shape := range []struct {
		name               string
		transactions       int
		logsPerTransaction int
	}{
		{name: "typical", transactions: 20, logsPerTransaction: 1},
		{name: "large", transactions: 200, logsPerTransaction: 2},
	} {
		b.Run(shape.name, func(b *testing.B) {
			db := newMigratedPostgres(b)
			repository, err := store.NewPostgresRepository(db)
			if err != nil {
				b.Fatal(err)
			}
			bundle := benchmarkCoreBundle(b, shape.transactions, shape.logsPerTransaction)
			if err := store.BindChainIdentity(b.Context(), db, "1", bundle.Block.Hash()); err != nil {
				b.Fatal(err)
			}
			if err := repository.ConfigureIndex(b.Context(), "1", 0); err != nil {
				b.Fatal(err)
			}
			coverage, err := repository.CommitCanonicalSegment(
				b.Context(), "1", []chainbundle.Bundle{bundle},
			)
			if err != nil {
				b.Fatal(err)
			}
			benchmarkCoverageSink = coverage
			reader, err := query.NewPostgresReader(db, query.Options{ChainID: 1})
			if err != nil {
				b.Fatal(err)
			}
			rawBytes := benchmarkBundleInputBytes(bundle)

			b.Run("idempotent_core_commit", func(b *testing.B) {
				b.ReportAllocs()
				b.ReportMetric(float64(rawBytes), "input-bytes")
				for b.Loop() {
					coverage, commitErr := repository.CommitCanonicalSegment(
						b.Context(), "1", []chainbundle.Bundle{bundle},
					)
					if commitErr != nil {
						b.Fatal(commitErr)
					}
					benchmarkCoverageSink = coverage
				}
			})
			b.Run("block_page", func(b *testing.B) {
				b.ReportAllocs()
				b.ReportMetric(float64(rawBytes), "stored-block-bytes")
				for b.Loop() {
					items, _, readErr := reader.Blocks(b.Context(), "", 25)
					if readErr != nil {
						b.Fatal(readErr)
					}
					benchmarkBlockPageSink = len(items)
				}
			})
			b.Run("transaction_page", func(b *testing.B) {
				b.ReportAllocs()
				b.ReportMetric(float64(rawBytes), "stored-block-bytes")
				for b.Loop() {
					items, _, readErr := reader.Transactions(b.Context(), "", 100)
					if readErr != nil {
						b.Fatal(readErr)
					}
					benchmarkTransactionSink = len(items)
				}
			})
		})
	}
}

func TestTransactionPageBoundsMethodLookups(t *testing.T) {
	db := newMigratedPostgres(t)
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	bundle := benchmarkCoreBundle(t, 100, 1)
	commitCanonical(t, t.Context(), repository, bundle)
	execFixture(t, t.Context(), db, "UPDATE transactional_outbox SET published_at = clock_timestamp()")
	publishABIStateDiff(t, t.Context(), db, mustBlockRef(t, bundle), nil)
	execFixture(t, t.Context(), db, "ANALYZE transaction_inclusions")
	execFixture(t, t.Context(), db, "ANALYZE receipts")

	// The 20-item runtime page fetches one extra row to determine the next cursor.
	const pageSize = 21
	var raw []byte
	err = db.QueryRow(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF) "+
		testpgx.Statement("QueryListTransactionsWithMethod"), "1", "0", nil, "0", int32(pageSize)).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		Relation string  `json:"Relation Name"`
		Rows     float64 `json:"Actual Rows"`
		Loops    int     `json:"Actual Loops"`
		Plans    []node
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 || plans[0].Plan.Rows != pageSize {
		t.Fatal("expected a full transaction page")
	}
	var probes int
	var visit func(node)
	visit = func(n node) {
		if strings.HasPrefix(n.Relation, "transaction_effective_execution_identities") ||
			strings.HasPrefix(n.Relation, "transaction_execution_code_resolutions") {
			probes = max(probes, n.Loops)
		}
		for _, child := range n.Plans {
			visit(child)
		}
	}
	visit(plans[0].Plan)
	if probes == 0 || probes > pageSize {
		t.Errorf("execution identity probes = %d, want 1..%d", probes, pageSize)
	}
}

func benchmarkCoreBundle(b testing.TB, transactionCount, logsPerTransaction int) chainbundle.Bundle {
	b.Helper()
	transactionTypes := make([]uint8, transactionCount)
	for index := range transactionTypes {
		transactionTypes[index] = types.DynamicFeeTxType
	}
	bundle, err := testfixture.New(testfixture.Options{
		Number: 0, ExtraData: []byte("core-performance"),
		TransactionTypes: transactionTypes, LogsPerTransaction: logsPerTransaction,
		BaseFee: big.NewInt(1),
	})
	if err != nil {
		b.Fatal(err)
	}
	return bundle
}

func benchmarkBundleInputBytes(bundle chainbundle.Bundle) int {
	total := len(bundle.RawBlock)
	for _, raw := range bundle.RawReceipts {
		total += len(raw)
	}
	for _, raw := range bundle.RawUncles {
		total += len(raw)
	}
	return total
}
