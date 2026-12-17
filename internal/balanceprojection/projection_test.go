package balanceprojection

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
)

func TestProjectionBoundaries(t *testing.T) {
	zero := make([]byte, width)
	max := bytes.Repeat([]byte{255}, width)
	raw := bytes.Join([][]byte{zero, max}, nil)
	values, err := Decode(raw, 2*params.BALItemCost)
	if err != nil || len(values) != 2 || values[common.Address{}] != "0" || values[common.Address(max[:20])] != "115792089237316195423570985008687907853269984665640564039457584007913129639935" {
		t.Fatalf("decoded %v: %v", values, err)
	}
	for _, bad := range [][]byte{nil, raw[:width-1], append(max, zero...), append(zero, zero...), make([]byte, (maxBytes/width+1)*width)} {
		if _, err := Decode(bad, ^uint64(0)); err == nil {
			t.Fatalf("accepted invalid projection of length %d", len(bad))
		}
	}
	if _, err := Decode(raw, params.BALItemCost); err == nil {
		t.Fatal("ignored block gas limit")
	}
	empty, err := Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode(empty, 0); err != nil || len(got) != 0 {
		t.Fatalf("empty ready %v: %v", got, err)
	}
}
