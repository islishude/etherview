package ethrpc

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

func TestParseQuantityReturnsStandardBigIntAndRejectsNonCanonicalForms(t *testing.T) {
	t.Parallel()
	const maximum = "0xffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	value, err := ParseQuantity(maximum)
	if err != nil {
		t.Fatal(err)
	}
	if value.BitLen() != 256 {
		t.Fatalf("bit length = %d", value.BitLen())
	}
	for _, input := range []string{"0x", "0x00", "0X1", "0xA", "1"} {
		if _, err := ParseQuantity(input); !errors.Is(err, ErrInvalidQuantity) {
			t.Errorf("ParseQuantity(%q) error = %v", input, err)
		}
	}
	if value := QuantityFromUint64(math.MaxUint64); value != hexutil.Uint64(math.MaxUint64) {
		t.Fatalf("QuantityFromUint64() = %v", value)
	}
}

func TestParseDataHashAndAddressReturnGethTypes(t *testing.T) {
	t.Parallel()
	data, err := ParseData("0xABcd")
	if err != nil {
		t.Fatal(err)
	}
	if data.String() != "0xabcd" {
		t.Fatalf("data = %s", data.String())
	}
	hash, err := ParseHash("0x" + strings.Repeat("00", common.HashLength))
	if err != nil {
		t.Fatal(err)
	}
	if hash != (common.Hash{}) {
		t.Fatalf("hash = %s", hash)
	}
	address, err := ParseAddress("0x" + strings.Repeat("00", common.AddressLength))
	if err != nil {
		t.Fatal(err)
	}
	if address != (common.Address{}) {
		t.Fatalf("address = %s", address)
	}
	for _, input := range []string{"0X00", "0x0", "0xzz"} {
		if _, err := ParseData(input); !errors.Is(err, ErrInvalidData) {
			t.Errorf("ParseData(%q) error = %v", input, err)
		}
	}
}

func TestChecksumAddressEIP55Vectors(t *testing.T) {
	t.Parallel()
	for _, expected := range []string{
		"0x52908400098527886E0F7030069857D2E4169EE7",
		"0xde709f2102306220921060314715629080e2fb77",
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed",
	} {
		actual, err := ChecksumAddress(strings.ToLower(expected))
		if err != nil {
			t.Fatal(err)
		}
		if actual != expected {
			t.Errorf("ChecksumAddress(%q) = %q, want %q", strings.ToLower(expected), actual, expected)
		}
	}
}
