package etherscan

import (
	"testing"

	"github.com/islishude/etherview/internal/contractartifact"
)

func TestVyperPublishedArtifactReadValidation(t *testing.T) {
	record := contractartifact.Source{Language: "vyper", CompilerVersion: "0.4.3", MatchType: "partial", ContractName: "A", Sources: []byte(`{"A.vy":{"content":"@external\ndef value() -> uint256: return 42"}}`), Settings: []byte(`{"optimize":"codesize"}`)}
	if err := validateVerifiedSource(record); err != nil {
		t.Fatal(err)
	}
	settings, err := sourceSettings(record.Settings)
	if err != nil || settings.optimized != "1" || settings.runs != "0" {
		t.Fatalf("settings=%+v err=%v", settings, err)
	}
	record.Language = "unknown"
	if err := validateVerifiedSource(record); err == nil {
		t.Fatal("unknown language accepted")
	}
}
