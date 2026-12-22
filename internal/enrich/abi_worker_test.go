package enrich

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abidecode"
)

func TestTruncateUTF8BytesPreservesPostgresTextBoundary(t *testing.T) {
	t.Parallel()

	value := strings.Repeat("a", 4095) + "界" + "tail"
	truncated := truncateUTF8Bytes(value, 4096)
	if !utf8.ValidString(truncated) {
		t.Fatalf("truncated warning is not valid UTF-8: %q", truncated)
	}
	if len(truncated) != 4095 || truncated != strings.Repeat("a", 4095) {
		t.Fatalf("truncated warning length/value = %d/%q", len(truncated), truncated)
	}

	invalid := truncateUTF8Bytes("ok\xfftail", 64)
	if !utf8.ValidString(invalid) || invalid != "ok\uFFFDtail" {
		t.Fatalf("invalid warning was not normalized: %q", invalid)
	}
}

func TestBuiltinErrorsExcludedFromWorkerCandidates(t *testing.T) {
	observations := []*abiObservation{
		{objectKind: abiObjectTraceRevert, input: append(selectorBytes("Error(string)"), make([]byte, 32)...)},
		{objectKind: abiObjectTraceRevert, input: append(selectorBytes("Panic(uint256)"), make([]byte, 32)...)},
		{objectKind: abiObjectTraceRevert, input: append(selectorBytes("Custom(uint256)"), make([]byte, 32)...)},
	}
	identifiers := observedABIIdentifiers(observations)
	if len(identifiers) != 1 || !bytes.Equal(identifiers[0].bytes, selectorBytes("Custom(uint256)")) {
		t.Fatalf("identifiers=%+v", identifiers)
	}
	for _, signature := range []string{"Error(string)", "Panic(uint256)"} {
		selector := selectorBytes(signature)
		name, inputType := "Error", "string"
		if signature == "Panic(uint256)" {
			name, inputType = "Panic", "uint256"
		}
		entry := []byte(`{"type":"error","name":"` + name + `","inputs":[{"name":"value","type":"` + inputType + `"}]}`)

		if abidecode.MatchesSignatureCandidate(abidecode.KindError, selector, signature, entry, abidecode.DefaultLimits()) {
			t.Fatalf("accepted decoder-local builtin %s as a signature candidate", signature)
		}
	}
}

func testAddress(last byte) common.Address {
	var address common.Address
	address[19] = last
	return address
}

func addressWord(address common.Address) common.Hash {
	var word common.Hash
	copy(word[12:], address[:])
	return word
}

func uintWord(value uint64) common.Hash {
	var word common.Hash
	for index := range 8 {
		word[31-index] = byte(value)
		value >>= 8
	}
	return word
}

func encodeDynamicBytes(value []byte) []byte {
	result := append([]byte(nil), wordBytes(uintWord(32))...)
	result = append(result, wordBytes(uintWord(uint64(len(value))))...)
	result = append(result, value...)
	result = append(result, bytes.Repeat([]byte{0}, (32-len(value)%32)%32)...)
	return result
}
