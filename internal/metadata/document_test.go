package metadata

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidateDocumentRequiresBoundedObjectAndKnownFieldTypes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		document  string
		wantError string
	}{
		{name: "valid", document: `{"name":"NFT","image":"ipfs://bafybeigdyrzt1234567890/1.png","attributes":[{"trait_type":"level","value":3}]}`},
		{name: "array root", document: `[]`, wantError: "root must be an object"},
		{name: "typed image", document: `{"image":{"url":"https://example.invalid"}}`, wantError: `field "image" must be a string`},
		{name: "typed attributes", document: `{"attributes":{}}`, wantError: `field "attributes" must be an array`},
		{name: "multiple values", document: `{} {}`, wantError: "multiple JSON values"},
		{name: "oversized string", document: `{"description":"` + strings.Repeat("x", maxDocumentStringSize+1) + `"}`, wantError: "string exceeds"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateDocument([]byte(test.document))
			if test.wantError == "" && err != nil {
				t.Fatalf("validate document: %v", err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("error = %v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestValidateDocumentRejectsValuesPostgresJSONBCannotStore(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		document  []byte
		wantError string
	}{
		{name: "invalid UTF-8", document: []byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}, wantError: "valid UTF-8"},
		{name: "NUL escape", document: []byte(`{"x":"\u0000"}`), wantError: "NUL escape"},
		{name: "literal escape text", document: []byte(`{"x":"\\u0000"}`)},
		{name: "unpaired high surrogate", document: []byte(`{"x":"\ud800"}`), wantError: "unpaired"},
		{name: "unpaired low surrogate", document: []byte(`{"x":"\udc00"}`), wantError: "unpaired"},
		{name: "oversized exponent", document: []byte(`{"x":1e1001}`), wantError: "exponent"},
		{name: "valid surrogate pair", document: []byte(`{"x":"\ud83d\ude80"}`)},
		{name: "bounded exponent", document: []byte(`{"x":1e1000}`)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateDocument(test.document)
			if test.wantError == "" && err != nil {
				t.Fatalf("validate document: %v", err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("error = %v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestValidateDocumentRejectsExcessiveDepthAndCardinality(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`{"x":`, maxDocumentDepth+1) + `null` + strings.Repeat(`}`, maxDocumentDepth+1)
	if err := validateDocument([]byte(deep)); err == nil || !strings.Contains(err.Error(), "nesting depth") {
		t.Fatalf("deep document error = %v", err)
	}

	values := make([]string, maxDocumentNodes+1)
	for index := range values {
		values[index] = fmt.Sprintf("%d", index)
	}
	wide := `{"values":[` + strings.Join(values, ",") + `]}`
	if err := validateDocument([]byte(wide)); err == nil || !strings.Contains(err.Error(), "values") {
		t.Fatalf("wide document error = %v", err)
	}
}
