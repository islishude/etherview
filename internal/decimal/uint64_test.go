package decimal

import (
	"errors"
	"math"
	"strconv"
	"testing"
)

func TestCanonicalUint64(t *testing.T) {
	for _, tc := range []struct {
		text     string
		want     uint64
		valid    bool
		overflow bool
	}{
		{"0", 0, true, false}, {"10000", 10000, true, false},
		{"18446744073709551615", math.MaxUint64, true, false},
		{"18446744073709551616", math.MaxUint64, false, true},
		{"", 0, false, false}, {"01", 0, false, false}, {"+1", 0, false, false},
		{"-1", 0, false, false}, {" 1", 0, false, false}, {"1.0", 0, false, false},
		{"０", 0, false, false}, {"0x10", 0, false, false},
	} {
		got, err := ParseUint64(tc.text)
		if got != tc.want || (err == nil) != tc.valid || errors.Is(err, strconv.ErrRange) != tc.overflow {
			t.Errorf("parse %q = %d, %v", tc.text, got, err)
		}
	}
}
