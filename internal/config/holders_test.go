package config

import (
	"github.com/ethereum/go-ethereum/common"
	"gopkg.in/yaml.v3"
	"testing"
)

func TestReviewedHolderRules(t *testing.T) {
	var rules []HolderRule
	if err := yaml.Unmarshal([]byte(`
- chain_id: 1
  token: "0x1000000000000000000000000000000000000000"
  runtime_code_hash: "0x1111111111111111111111111111111111111111111111111111111111111111"
  review: "allocation audit"
  initial_holders: ["0x2000000000000000000000000000000000000000"]
`), &rules); err != nil {
		t.Fatal(err)
	}
	if err := validateHolderRules(1, rules); err != nil {
		t.Fatal(err)
	}
	if validateHolderRules(2, rules) == nil || validateHolderRules(1, append(rules, rules...)) == nil {
		t.Fatal("accepted a different network or two rules for one asset")
	}
	rules[0].InitialHolders = append(rules[0].InitialHolders, common.Address{})
	if validateHolderRules(1, rules) == nil {
		t.Fatal("accepted zero initial holder")
	}
}
