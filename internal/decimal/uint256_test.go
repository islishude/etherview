package decimal

import (
	"math/big"
	"strings"
	"testing"
)

func TestCanonicalUint256Bounds(t *testing.T) {
	limit := new(big.Int).Lsh(big.NewInt(1), 256)
	maximum := new(big.Int).Sub(limit, big.NewInt(1)).String()
	for _, tc := range []struct {
		text  string
		valid bool
	}{
		{"0", true}, {"1", true}, {maximum, true}, {limit.String(), false},
		{strings.Repeat("9", 10000), false}, {"", false}, {"00", false}, {"+1", false},
		{"-0", false}, {"-1", false}, {" 1", false}, {"１", false}, {"1e1", false},
	} {
		n, ok := ParseUint256(tc.text)
		_, positive := ParsePositiveUint256(tc.text)
		if ok != tc.valid || ok && n.String() != tc.text || positive != (tc.valid && tc.text != "0") || ValidUint256(tc.text) != tc.valid {
			t.Errorf("unexpected validity for %q", tc.text)
		}
	}
}
