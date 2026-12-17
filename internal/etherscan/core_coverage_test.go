package etherscan

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/islishude/etherview/internal/testpgx"
)

func TestCanonicalCoreRangeAcceptsAnIsolatedCoveredInterval(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t, coreCoverageExpectation("10", "20", "20", "0", "10", "20"))
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	tip, err := backend.requireCanonicalCoreRange(t.Context(), db, "10", new("20"))
	if err != nil || tip != "20" {
		t.Fatalf("covered interval tip=%q error=%v", tip, err)
	}
}

func TestCanonicalCoreRangeRequiresTip(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t, sqlExpectation{contains: "FROM core_coverage_ranges AS candidate", columns: fakeColumns(4)})
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	if _, err := backend.requireCanonicalCoreRange(t.Context(), db, "0", nil); !errors.Is(err, ErrCoreUnavailable) {
		t.Fatalf("missing tip error=%v", err)
	}
}

func TestGenesisQueriesRejectLateIndexStart(t *testing.T) {
	t.Parallel()
	for _, request := range []Request{
		{Module: "account", Action: "getminedblocks", Values: url.Values{"address": {testSender}}},
		{Module: "block", Action: "getblocknobytime", Values: url.Values{"timestamp": {"100"}, "closest": {"before"}}},
	} {
		db := fakeDatabase(t, coreCoverageExpectation("0", "", "20", "10", nil, nil))
		backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
		if _, err := backend.Execute(t.Context(), request); !errors.Is(err, ErrCoreUnavailable) {
			t.Errorf("%s error=%v, want core unavailable", request.Action, err)
		}
	}
}

func TestStageRangeRejectsMissingCoreBeforeEnrichmentProof(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t, coreCoverageExpectation("0", "", "20", "0", nil, nil))
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	_, err := backend.requireCanonicalStageRange(
		context.Background(), db, tokenStage, "0", nil, ErrTokenUnavailable,
	)
	if !errors.Is(err, ErrCoreUnavailable) || errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("error=%v, want core unavailable before token-stage proof", err)
	}
}

func TestMissingTransactionRequiresGlobalCoreCoverage(t *testing.T) {
	t.Parallel()
	for _, action := range []struct {
		name, module, action string
		lookup               sqlExpectation
	}{
		{
			name: "internal transactions", module: "account", action: "txlistinternal",
			lookup: sqlExpectation{
				contains: "FROM transaction_inclusions AS inclusion JOIN canonical_blocks AS canonical",
				columns:  fakeColumns(1),
			},
		},
		{
			name: "transaction status", module: "transaction", action: "getstatus",
			lookup: sqlExpectation{
				contains: "FROM receipts AS receipt JOIN canonical_blocks AS canonical",
				columns:  fakeColumns(5),
			},
		},
	} {
		t.Run(action.name, func(t *testing.T) {
			t.Parallel()
			for _, coverage := range []struct {
				name        string
				expectation sqlExpectation
				want        error
			}{
				{"gap is unavailable", coreCoverageExpectation("0", "", "20", "0", nil, nil), ErrCoreUnavailable},
				{"complete history proves absence", completeCoreCoverageExpectation("0", "", "20"), ErrNotFound},
			} {
				t.Run(coverage.name, func(t *testing.T) {
					t.Parallel()
					db := fakeDatabase(t, action.lookup, coverage.expectation)
					backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
					_, err := backend.Execute(context.Background(), Request{
						Module: action.module, Action: action.action,
						Values: url.Values{"txhash": {testHash(99)}},
					})
					if !errors.Is(err, coverage.want) {
						t.Fatalf("error=%v, want %v", err, coverage.want)
					}
				})
			}
		})
	}
}

func TestBlockCountdownNeverSamplesAcrossCoverageIslands(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		expectation sqlExpectation
		want        error
	}{
		{
			name: "missing tip coverage is unavailable",
			expectation: sqlExpectation{
				contains: "tip_coverage AS", columns: fakeColumns(8),
			},
			want: ErrCoreUnavailable,
		},
		{
			name: "single block tip island cannot estimate",
			expectation: sqlExpectation{
				contains: "tip_coverage AS", columns: fakeColumns(8),
				rows: [][]any{{"2", "102", "2", "102", "1", "0", "2", "2"}},
			},
			want: ErrEstimateUnavailable,
		},
		{
			name: "missing canonical height is rejected",
			expectation: sqlExpectation{
				contains: "tip_coverage AS", columns: fakeColumns(8),
				rows: [][]any{{"2", "102", "0", "100", "2", "0", "0", "2"}},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			backend := testPostgresBackend(t, fakeDatabase(t, test.expectation), PostgresOptions{ChainID: 1})
			_, err := backend.Execute(context.Background(), Request{
				Module: "block", Action: "getblockcountdown", Values: url.Values{"blockno": {"4"}},
			})
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("error=%v, want %v", err, test.want)
			}
			if test.want == nil && (err == nil || !strings.Contains(err.Error(), "not continuous")) {
				t.Fatalf("error=%v, want continuity failure", err)
			}
		})
	}
}

func completeCoreCoverageExpectation(start, end, tip string) sqlExpectation {
	return coreCoverageExpectation(start, end, tip, "0", "0", tip)
}

func coreCoverageExpectation(start, end, tip string, configured, coveredStart, coveredEnd any) sqlExpectation {
	return sqlExpectation{
		contains: "FROM core_coverage_ranges AS candidate",
		columns:  fakeColumns(4),
		rows:     [][]any{{tip, configured, coveredStart, coveredEnd}},
		check: func(arguments []any) error {
			if len(arguments) != 3 || !testpgx.NumericEquals(arguments[0], "1") || !testpgx.NumericEquals(arguments[1], start) {
				return fmt.Errorf("core coverage arguments=%v", arguments)
			}
			if end == "" && !testpgx.NumericNull(arguments[2]) || end != "" && !testpgx.NumericEquals(arguments[2], end) {
				return fmt.Errorf("core coverage end argument=%v want=%q", arguments[2], end)
			}
			return nil
		},
	}
}
