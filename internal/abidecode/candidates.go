package abidecode

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/islishude/etherview/internal/abicontract"
)

func (entry abiEntry) matchesSelector(selector []byte) bool {
	return entry.selectorless == "" && bytes.Equal(entry.selector[:], selector)
}

// FilterFunctionsBySelector keeps every matching declaration, including collisions.
func FilterFunctionsBySelector(document []byte, source abicontract.Source, selector [4]byte, limits Limits) ([]byte, error) {
	return filterEntries(document, source, limits, func(entry abiEntry) bool {
		return entry.kind == KindFunction && entry.matchesSelector(selector[:])
	})
}

// FilterFacetEventsAndErrors selects the declarations used outside function routing.
func FilterFacetEventsAndErrors(document []byte, limits Limits) ([]byte, error) {
	return filterEntries(document, abicontract.SourceDiamondFacet, limits, func(entry abiEntry) bool {
		return entry.kind == KindEvent || entry.kind == KindError
	})
}

func filterEntries(document []byte, source abicontract.Source, limits Limits, keep func(abiEntry) bool) ([]byte, error) {
	if len(document) == 0 || len(document) > limits.MaxDocumentBytes {
		return nil, errors.New("ABI document exceeds configured bounds")
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(document, &entries); err != nil {
		return nil, err
	}
	if len(entries) > limits.MaxEntries {
		return nil, errors.New("ABI entry count exceeds configured bounds")
	}
	var selected []json.RawMessage
	for _, raw := range entries {
		parsed, err := parseCandidateEntry(raw, source, limits)
		if err != nil {
			return nil, err
		}
		if len(parsed) == 1 && keep(parsed[0]) {
			selected = append(selected, raw)
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	return json.Marshal(selected)
}

func parseCandidateEntry(raw []byte, source abicontract.Source, limits Limits) ([]abiEntry, error) {
	document := make([]byte, 0, len(raw)+2)
	document = append(document, '[')
	document = append(document, raw...)
	return parseABIEntries(append(document, ']'), source, limits)
}

// MatchesSignatureCandidate verifies the supplied kind, selector or topic and canonical signature.
func MatchesSignatureCandidate(kind Kind, identifier []byte, signature string, entry []byte, limits Limits) bool {
	if kind == KindError && len(identifier) == 4 {
		var selector [4]byte
		copy(selector[:], identifier)
		if IsBuiltinErrorSelector(selector) {
			return false
		}
	}
	parsed, err := parseCandidateEntry(entry, abicontract.SourceSignatureDatabase, limits)
	if err != nil || len(parsed) != 1 || parsed[0].kind != kind || parsed[0].signature != signature {
		return false
	}
	if kind == KindEvent {
		return bytes.Equal(parsed[0].topic[:], identifier)
	}
	return parsed[0].matchesSelector(identifier)
}
