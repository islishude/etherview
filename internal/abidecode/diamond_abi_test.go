package abidecode

import (
	"encoding/json"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/abicontract"
)

func TestFilterABIFunctionSelectorKeepsOnlyActiveFacetFunctions(t *testing.T) {
	document := []byte(`[
		{"type":"function","name":"value","stateMutability":"view","inputs":[],"outputs":[{"type":"uint256"}]},
		{"type":"function","name":"setValue","stateMutability":"nonpayable","inputs":[{"type":"uint256"}],"outputs":[]},
		{"type":"event","name":"ValueChanged","anonymous":false,"inputs":[{"type":"uint256","indexed":false}]}
	]`)
	filtered, err := FilterFunctionsBySelector(
		document, abicontract.SourceDiamondFacet, selectorForSignature("setValue(uint256)"), DefaultLimits(),
	)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(filtered, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0]["name"] != "setValue" || entries[0]["type"] != "function" {
		t.Fatalf("filtered ABI=%s", filtered)
	}
}

func TestFilterABIAuxiliaryEntriesMergesOnlyEventsAndErrors(t *testing.T) {
	document := []byte(`[
		{"type":"function","name":"value","stateMutability":"view","inputs":[],"outputs":[{"type":"uint256"}]},
		{"type":"event","name":"Changed","anonymous":false,"inputs":[{"type":"uint256","indexed":false}]},
		{"type":"error","name":"Denied","inputs":[{"type":"address"}]}
	]`)
	filtered, err := FilterFacetEventsAndErrors(document, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(filtered, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0]["type"] != "event" || entries[1]["type"] != "error" {
		t.Fatalf("auxiliary ABI=%s", filtered)
	}
}

func TestDiamondAmbiguityCandidatesRetainFacetProvenance(t *testing.T) {
	left := common.HexToAddress("0x1000000000000000000000000000000000000001")
	right := common.HexToAddress("0x2000000000000000000000000000000000000002")
	entries := []decodedABICandidate{
		{entry: abiEntry{signature: "Changed(uint256)", source: abicontract.SourceDiamondFacet, sourceAddress: left}},
		{entry: abiEntry{signature: "Changed(uint256)", source: abicontract.SourceDiamondFacet, sourceAddress: right}},
	}
	result, selected := chooseDecodedABICandidate(KindEvent, entries)
	if result.Status != DecodeAmbiguous || selected != nil || len(result.Candidates) != 2 ||
		result.Candidates[0] == result.Candidates[1] {
		t.Fatalf("result=%+v selected=%+v", result, selected)
	}
}

func TestFilterABIFunctionSelectorPreservesSelectorCollisionAsAmbiguousCandidates(t *testing.T) {
	// These two canonical signatures intentionally share 0x42966c68.
	document := []byte(`[
		{"type":"function","name":"burn","stateMutability":"nonpayable","inputs":[{"type":"uint256"}],"outputs":[]},
		{"type":"function","name":"collate_propagate_storage","stateMutability":"nonpayable","inputs":[{"type":"bytes16"}],"outputs":[]}
	]`)
	selector := selectorForSignature("burn(uint256)")
	if selector != selectorForSignature("collate_propagate_storage(bytes16)") {
		t.Fatal("test signatures no longer collide")
	}
	filtered, err := FilterFunctionsBySelector(
		document, abicontract.SourceDiamondFacet, selector, DefaultLimits(),
	)
	if err != nil {
		t.Fatal(err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(filtered, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("selector collision was silently reduced: %s", filtered)
	}
}

func selectorForSignature(signature string) [4]byte {
	hash := crypto.Keccak256([]byte(signature))
	var selector [4]byte
	copy(selector[:], hash[:4])
	return selector
}

func TestZeroSelectorCandidatesAndDispatch(t *testing.T) {
	const (
		signature = "blockHashAddendsInexpansible(uint256)"
		function  = `{"type":"function","name":"blockHashAddendsInexpansible","inputs":[{"type":"uint256"}]}`
		receive   = `{"type":"receive","stateMutability":"payable"}`
		fallback  = `{"type":"fallback","stateMutability":"payable"}`
	)
	var zero [4]byte
	if got := selectorForSignature(signature); got != zero {
		t.Fatalf("fixture selector = %x", got)
	}
	document := []byte("[" + receive + "," + function + "," + fallback + "]")
	filtered, err := FilterFunctionsBySelector(document, abicontract.SourceDiamondFacet, zero, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct{ Name, Type string }
	if err := json.Unmarshal(filtered, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Type != "function" || entries[0].Name != "blockHashAddendsInexpansible" {
		t.Errorf("filtered declarations = %s", filtered)
	}
	for _, tc := range []struct {
		signature, declaration string
		want                   bool
	}{
		{signature, function, true},
		{"receive()", receive, false},
		{"fallback()", fallback, false},
	} {
		if got := MatchesSignatureCandidate(KindFunction, zero[:], tc.signature, []byte(tc.declaration), DefaultLimits()); got != tc.want {
			t.Errorf("signature candidate %s: got %t, want %t", tc.signature, got, tc.want)
		}
	}
	registry := NewRegistry()
	identity := testABIIdentity(1, 2, 3)
	if err := registry.RegisterJSON(testABIBinding(identity, abicontract.SourceVerified), document); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input []byte
		want  string
	}{
		{make([]byte, 4+32), signature},
		{[]byte{0xde, 0xad, 0xbe, 0xef}, "fallback()"},
		{nil, "receive()"},
	} {
		result := registry.DecodeCalldata(identity, tc.input)
		if result.Status != DecodeDecoded || result.Signature != tc.want {
			t.Errorf("dispatch %x: got %s %q, want %q", tc.input, result.Status, result.Signature, tc.want)
		}
	}
}
