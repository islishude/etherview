// Package balanceprojection encodes a temporary, authenticated BAL projection.
// The projection cannot authenticate itself. Sync verifies the entire BAL first.
package balanceprojection

import (
	"bytes"
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

const width = common.AddressLength + 32
const maxBytes = 32 << 20

var errInvalid = errors.New("invalid balance projection")

func Encode(list bal.BlockAccessList) ([]byte, error) {
	raw := make([]byte, 0)
	for _, account := range list {
		if len(account.BalanceChanges) == 0 {
			continue
		}
		if len(raw) > maxBytes-width {
			return nil, errInvalid
		}
		last := account.BalanceChanges[len(account.BalanceChanges)-1].PostBalance.Bytes32()
		raw = append(raw, account.Address[:]...)
		raw = append(raw, last[:]...)
	}
	return raw, nil
}

func Decode(raw []byte, gasLimit uint64) (map[common.Address]string, error) {
	if raw == nil || len(raw) > maxBytes || len(raw)%width != 0 || uint64(len(raw)/width) > gasLimit/params.BALItemCost {
		return nil, errInvalid
	}
	values := make(map[common.Address]string, len(raw)/width)
	var previous []byte
	for len(raw) > 0 {
		address := raw[:common.AddressLength]
		if bytes.Compare(previous, address) >= 0 {
			return nil, errInvalid
		}
		values[common.Address(address)] = new(uint256.Int).SetBytes(raw[common.AddressLength:width]).Dec()
		previous = address
		raw = raw[width:]
	}
	return values, nil
}
