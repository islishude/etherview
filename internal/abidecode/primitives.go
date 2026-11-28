package abidecode

import (
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// AddressFromWord decodes the ABI/storage representation of an address and
// rejects non-zero high bytes rather than silently truncating them.
func AddressFromWord(word common.Hash) (common.Address, error) {
	for _, value := range word[:12] {
		if value != 0 {
			return common.Address{}, errors.New("address word has non-zero high bytes")
		}
	}
	return common.BytesToAddress(word[12:]), nil
}

// SignatureHash returns the Ethereum Keccak-256 hash used for event topics and
// error identifiers.
func SignatureHash(signature string) common.Hash { return crypto.Keccak256Hash([]byte(signature)) }

// SignatureSelector returns the first four bytes of an Ethereum ABI signature.
func SignatureSelector(signature string) [4]byte {
	hash := SignatureHash(signature)
	return [4]byte(hash[:4])
}
