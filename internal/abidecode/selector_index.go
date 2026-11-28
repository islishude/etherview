package abidecode

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/islishude/etherview/internal/abicontract"
)

// VerifiedFunctionSelector is the bounded, canonical function-only projection
// persisted for a successful verification result. ABIEntry is deliberately a
// singleton function document entry so readers never load a complete ABI.
type VerifiedFunctionSelector struct {
	Selector  [4]byte
	Name      string
	Signature string
	ABIEntry  json.RawMessage
}

// NormalizeVerifiedFunctionSelectors validates an entire verified ABI with the
// same parser and limits as abi@5, then projects only selector-bearing
// functions. Duplicate canonical signatures are collapsed deterministically.
func NormalizeVerifiedFunctionSelectors(data []byte) ([]VerifiedFunctionSelector, error) {
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return []VerifiedFunctionSelector{}, nil
	}
	entries, err := parseABIEntries(data, abicontract.SourceVerified, DefaultLimits())
	if err != nil {
		return nil, err
	}
	selectors := make([]VerifiedFunctionSelector, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.kind != KindFunction || entry.selectorless != "" {
			continue
		}
		key := string(entry.selector[:]) + "\x00" + entry.signature
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		outputs, err := json.Marshal(entry.outputs)
		if err != nil {
			return nil, err
		}
		if !entry.outputsKnown {
			outputs = []byte("null")
		}
		document, err := json.Marshal(abiEntryJSON{
			Type: "function", Name: entry.name, Inputs: entry.inputs, Outputs: outputs,
		})
		if err != nil {
			return nil, err
		}
		selectors = append(selectors, VerifiedFunctionSelector{
			Selector: entry.selector, Name: entry.name, Signature: entry.signature, ABIEntry: document,
		})
	}
	sort.Slice(selectors, func(left, right int) bool {
		if comparison := bytes.Compare(selectors[left].Selector[:], selectors[right].Selector[:]); comparison != 0 {
			return comparison < 0
		}
		return selectors[left].Signature < selectors[right].Signature
	})
	return selectors, nil
}
