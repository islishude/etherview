// Package enrich contains asynchronous, block-scoped enrichment primitives.
// It deliberately has no dependency on the core indexer so slow or unavailable
// optional capabilities cannot delay the core checkpoint.
package enrich

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abicontract"
)

func ParseAddress(value string) (common.Address, error) {
	decoded, err := decodeFixedHex(value, common.AddressLength)
	if err != nil {
		return common.Address{}, fmt.Errorf("parse address: %w", err)
	}
	return common.BytesToAddress(decoded), nil
}

func ParseWord(value string) (common.Hash, error) {
	decoded, err := decodeFixedHex(value, common.HashLength)
	if err != nil {
		return common.Hash{}, fmt.Errorf("parse word: %w", err)
	}
	return common.BytesToHash(decoded), nil
}

func WordFromBytes(value []byte) (common.Hash, error) {
	if len(value) != common.HashLength {
		return common.Hash{}, fmt.Errorf("word must be 32 bytes, got %d", len(value))
	}
	return common.BytesToHash(value), nil
}

func decodeFixedHex(value string, size int) ([]byte, error) {
	if !strings.HasPrefix(value, "0x") {
		return nil, errors.New("value must start with 0x")
	}
	if len(value) != 2+size*2 {
		return nil, fmt.Errorf("value must be %d bytes", size)
	}
	decoded, err := hex.DecodeString(value[2:])
	if err != nil {
		return nil, fmt.Errorf("invalid hex: %w", err)
	}
	return decoded, nil
}

func decodeDataHex(value string) ([]byte, error) {
	if !strings.HasPrefix(value, "0x") {
		return nil, errors.New("data must start with 0x")
	}
	if len(value)%2 != 0 {
		return nil, errors.New("data must contain an even number of hex digits")
	}
	decoded, err := hex.DecodeString(value[2:])
	if err != nil {
		return nil, fmt.Errorf("invalid data hex: %w", err)
	}
	return decoded, nil
}

type Confidence = abicontract.Confidence

const (
	// ConfidenceVerified is reserved for ABI material verified against deployed
	// bytecode. Callers cannot obtain it from signature-database registration.
	ConfidenceVerified = abicontract.ConfidenceVerified
	ConfidenceHigh     = abicontract.ConfidenceHigh
	ConfidenceInferred = abicontract.ConfidenceInferred
	ConfidenceGuess    = abicontract.ConfidenceGuess
)

func confidenceRank(value Confidence) int {
	return abicontract.ConfidenceRank(value)
}
