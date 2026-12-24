package config

import (
	"errors"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// HolderRule records an explicit review of one direct ERC-20 deployment.
// Its Transfer participants plus InitialHolders must enumerate every account
// that can have a positive balance. Any change creates a new rule identity.
type HolderRule struct {
	ChainID         uint64           `yaml:"chain_id"`
	Token           common.Address   `yaml:"token"`
	RuntimeCodeHash common.Hash      `yaml:"runtime_code_hash"`
	Review          string           `yaml:"review"`
	InitialHolders  []common.Address `yaml:"initial_holders"`
}

func validateHolderRules(chainID uint64, rules []HolderRule) error {
	if len(rules) > 1024 {
		return errors.New("holders exceeds 1024 reviewed assets")
	}
	seen := make(map[common.Address]bool, len(rules))
	for _, r := range rules {
		if r.ChainID != chainID || r.Token == (common.Address{}) || seen[r.Token] || r.RuntimeCodeHash == (common.Hash{}) || r.RuntimeCodeHash == crypto.Keccak256Hash(nil) {
			return errors.New("holders requires unique tokens on the configured chain with nonempty runtime code hashes")
		}
		seen[r.Token] = true
		if strings.TrimSpace(r.Review) == "" || len(r.Review) > 256 || strings.ContainsRune(r.Review, 0) {
			return errors.New("holders requires a review reference of at most 256 bytes")
		}
		if len(r.InitialHolders) > 4096 {
			return errors.New("holders initial allocation list exceeds 4096 addresses per token")
		}
		addresses := make(map[common.Address]bool, len(r.InitialHolders))
		for _, a := range r.InitialHolders {
			if a == (common.Address{}) || addresses[a] {
				return errors.New("holders initial addresses must be distinct and nonzero")
			}
			addresses[a] = true
		}
	}
	return nil
}
