package etherscan

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/testpgx"

	"github.com/islishude/etherview/internal/ethrpc"
)

const (
	testSender   = "0x52908400098527886e0f7030069857d2e4169ee7"
	testContract = "0x27b1fdb04752bbc536007a920d24acb045561c26"
)

func TestNewPostgresBackendRejectsZeroChainID(t *testing.T) {
	t.Parallel()
	if _, err := NewPostgresBackend(fakeDatabase(t), PostgresOptions{}); err == nil {
		t.Fatal("zero chain ID was accepted")
	}
}

func TestVerifiedContractABIAndSource(t *testing.T) {
	t.Parallel()
	codeHash := testHashBytes(9)
	abi := []byte(`[ { "type": "function", "name": "x", "inputs": [] } ]`)
	sources := []byte(`{"A.sol":{"content":"contract A{}"}}`)
	settings := []byte(`{"optimizer":{"enabled":true,"runs":200},"evmVersion":"paris","libraries":{"A.sol":{"L":"0x0000000000000000000000000000000000000001"}},"constructorArguments":"00","licenseType":"MIT"}`)
	expectations := verifiedArtifactExpectations(codeHash, codeHash, abi, sources, settings)
	expectations = append(expectations, verifiedArtifactExpectations(codeHash, codeHash, abi, sources, settings)...)
	expectations = append(expectations, sqlExpectation{contains: "JOIN verified_proxy_bindings AS binding", columns: fakeColumns(1)})
	db := fakeDatabase(t, expectations...)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	values := url.Values{"address": {testContract}}
	abiResult, err := backend.Execute(context.Background(), Request{Module: "contract", Action: "getabi", Values: values})
	if err != nil || abiResult != `[{"inputs":[],"name":"x","type":"function"}]` {
		t.Fatalf("ABI=%#v error=%v", abiResult, err)
	}
	sourceAny, err := backend.Execute(context.Background(), Request{Module: "contract", Action: "getsourcecode", Values: values})
	if err != nil {
		t.Fatal(err)
	}
	source := sourceAny.([]sourceCodeResult)
	if len(source) != 1 || source[0].SourceCode != string(sources) || source[0].CompilerType != "solc" ||
		source[0].ContractFileName != "" || source[0].OptimizationUsed != "1" || source[0].Runs != "200" ||
		source[0].EVMVersion != "paris" || source[0].MatchKind != "full" {
		t.Fatalf("source=%+v", source)
	}
}

func TestVerifiedGeasContractExposesEmptyABIAndRuntimeFile(t *testing.T) {
	t.Parallel()
	codeHash := testHashBytes(19)
	abi := []byte(`[]`)
	sources := []byte(`{"withdrawals/main.eas":{"content":"push 1"}}`)
	settings := []byte(`{"runtime_entrypoint":"withdrawals/main.eas","stack_check":true}`)
	artifact := func() []sqlExpectation {
		return []sqlExpectation{
			currentArtifactTargetExpectation(codeHash),
			{
				contains: "FROM verified_contracts AS verified", columns: fakeColumns(24),
				rows: [][]any{{
					true, testAddressBytes(testContract), codeHash, "7", nil,
					"123e4567-e89b-42d3-a456-426614174000", testHashBytes(8),
					"withdrawals/main.eas", "Withdrawals", "geas", "0.3.3", "full",
					abi, sources, settings, []byte(`{}`), []byte(`{}`), []byte(`{}`),
					nil, []byte(`{"match_type":"full","transformations":[],"values":{}}`),
					nil, []byte(`{}`), false, time.Unix(100, 0).UTC(),
				}},
			},
		}
	}
	expectations := append(artifact(), artifact()...)
	expectations = append(expectations, sqlExpectation{
		contains: "JOIN verified_proxy_bindings AS binding", columns: fakeColumns(1),
	})
	db := fakeDatabase(t, expectations...)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	values := url.Values{"address": {testContract}}
	abiResult, err := backend.Execute(context.Background(), Request{
		Module: "contract", Action: "getabi", Values: values,
	})
	if err != nil || abiResult != "[]" {
		t.Fatalf("ABI=%#v error=%v", abiResult, err)
	}
	sourceAny, err := backend.Execute(context.Background(), Request{
		Module: "contract", Action: "getsourcecode", Values: values,
	})
	if err != nil {
		t.Fatal(err)
	}
	source := sourceAny.([]sourceCodeResult)
	if len(source) != 1 || source[0].CompilerType != "geas" ||
		source[0].ContractFileName != "withdrawals/main.eas" || source[0].ABI != "[]" ||
		source[0].SourceCode != string(sources) || source[0].CompilerVersion != "0.3.3" ||
		source[0].OptimizationUsed != "0" || source[0].Runs != "0" {
		t.Fatalf("source=%+v", source)
	}
}

func verifiedArtifactExpectations(
	targetCodeHash []byte,
	sourceCodeHash []byte,
	abi []byte,
	sources []byte,
	settings []byte,
) []sqlExpectation {
	return []sqlExpectation{
		currentArtifactTargetExpectation(targetCodeHash),
		verifiedArtifactSourceExpectation(true, sourceCodeHash, abi, sources, settings),
	}
}

func currentArtifactTargetExpectation(codeHash []byte) sqlExpectation {
	return sqlExpectation{
		contains: "FROM contract_code_observations AS candidate", columns: fakeColumns(4),
		rows: [][]any{{codeHash, "7", testHashBytes(3), "10"}},
	}
}

func verifiedArtifactSourceExpectation(
	exact bool,
	codeHash []byte,
	abi []byte,
	sources []byte,
	settings []byte,
) sqlExpectation {
	return sqlExpectation{
		contains: "FROM verified_contracts AS verified", columns: fakeColumns(24),
		rows: [][]any{{
			exact, testAddressBytes(testContract), codeHash, "7", nil,
			"123e4567-e89b-42d3-a456-426614174000", testHashBytes(8),
			"A.sol", "A", "solidity", "v0.8.30+commit.73712a01", "full",
			abi, sources, settings, []byte(`{}`), []byte(`{}`), []byte(`{}`),
			nil, []byte(`{"match_type":"full","transformations":[],"values":{}}`),
			nil, []byte(`{}`), false, time.Unix(100, 0).UTC(),
		}},
	}
}

func TestProxyVerificationQueriesAvoidHeightDependentCoverageScans(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"VerifiedProxyImplementation", "VerifyProxySubmissionTarget", "VerifyLegacyProxyVerificationCurrentTarget"} {
		query := testpgx.Statement(name)
		for _, scan := range []string{"required_interaction_stage", "canonical_blocks AS coverage_block", "generate_series", "dense_rank()"} {
			if strings.Contains(query, scan) {
				t.Fatalf("%s retains height-dependent coverage scan %q", name, scan)
			}
		}
	}
}

func TestUnverifiedContractIsNotAnEmptySuccess(t *testing.T) {
	t.Parallel()
	currentCodeHash := testHashBytes(10)
	db := fakeDatabase(t,
		currentArtifactTargetExpectation(currentCodeHash),
		sqlExpectation{contains: "FROM verified_contracts AS verified", columns: fakeColumns(24)},
	)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	result, err := backend.Execute(context.Background(), Request{Module: "contract", Action: "getabi", Values: url.Values{"address": {testContract}}})
	if result != "" || !errors.Is(err, ErrContractUnverified) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
}

func TestVerifiedContractWithoutCanonicalCodeIsUnavailable(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t, sqlExpectation{
		contains: "FROM contract_code_observations AS candidate", columns: fakeColumns(4),
	})
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	result, err := backend.Execute(context.Background(), Request{Module: "contract", Action: "getabi", Values: url.Values{"address": {testContract}}})
	if result != "" || !errors.Is(err, ErrStateUnavailable) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
}

func TestVerifiedContractRejectsMismatchedStoredCodeHash(t *testing.T) {
	t.Parallel()
	db := fakeDatabase(t,
		currentArtifactTargetExpectation(testHashBytes(11)),
		verifiedArtifactSourceExpectation(false, testHashBytes(12), []byte(`[]`), []byte(`{}`), []byte(`{}`)),
	)
	backend := testPostgresBackend(t, db, PostgresOptions{ChainID: 1})
	result, err := backend.Execute(context.Background(), Request{Module: "contract", Action: "getabi", Values: url.Values{"address": {testContract}}})
	if result != "" || err == nil || errors.Is(err, ErrContractUnverified) || errors.Is(err, ErrStateUnavailable) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
}

func testPostgresBackend(t *testing.T, db *etherscanFakeConn, options PostgresOptions) *PostgresBackend {
	t.Helper()
	backend, err := NewPostgresBackend(db, options)
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

func testHash(value byte) string { return fmt.Sprintf("0x%064x", value) }

func testHashBytes(value byte) []byte {
	result := make([]byte, 32)
	result[len(result)-1] = value
	return result
}

func testAddressBytes(value string) []byte {
	address, err := ethrpc.ParseAddress(value)
	if err != nil {
		panic(err)
	}
	return address.Bytes()
}
