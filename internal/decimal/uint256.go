package decimal

import "math/big"

// ValidUint256 reports whether value is a canonical decimal EVM word.
func ValidUint256(value string) bool {
	_, ok := ParseUint256(value)
	return ok
}

// ParseUint256 returns the exact integer for a canonical decimal EVM word.
func ParseUint256(value string) (*big.Int, bool) {
	if len(value) > 78 || !Canonical(value) {
		return nil, false
	}
	n, ok := new(big.Int).SetString(value, 10)
	if !ok || n.BitLen() > 256 {
		return nil, false
	}
	return n, true
}

// ParsePositiveUint256 accepts canonical nonzero EVM word values.
func ParsePositiveUint256(value string) (*big.Int, bool) {
	if value == "0" {
		return nil, false
	}
	return ParseUint256(value)
}
