package apiops

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/islishude/etherview/internal/decimal"
)

// Usage is the stable ledger identity of a prepaid developer read. Module
// and action also form part of the canonical resource digest.
type Usage struct {
	ID, Module, Action string
	ComplexityWeight   uint64
	CostReason         string
}

func usage(module, action string, weight uint64, reason string) Usage {
	return Usage{ID: "etherview." + module + "." + action, Module: module, Action: action, ComplexityWeight: weight, CostReason: reason}
}

func LookupUsage(id string) (Usage, bool) {
	for _, spec := range catalog {
		if spec.Usage.ID != "" && spec.Usage.ID == id {
			return spec.Usage, true
		}
	}
	return Usage{}, false
}

func UsageOperations() []Usage {
	var reads []Usage
	for _, spec := range catalog {
		if spec.Usage.ID != "" {
			reads = append(reads, spec.Usage)
		}
	}
	slices.SortFunc(reads, func(a, b Usage) int { return strings.Compare(a.ID, b.ID) })
	return reads
}

// UsagePrices derives the complete price schedule. Missing prices never
// grant free access to a paid operation.
func UsagePrices(base string) (map[string]string, error) {
	value, ok := decimal.ParsePositiveUint256(base)
	if !ok {
		return nil, fmt.Errorf("billing.base_price_atomic must be a canonical positive uint256")
	}
	prices := make(map[string]string)
	for _, spec := range UsageOperations() {
		if spec.ComplexityWeight == 0 || spec.ComplexityWeight > 2147483647 || spec.CostReason == "" {
			return nil, fmt.Errorf("billing operation %q requires a positive complexity weight and reason", spec.ID)
		}
		amount := new(big.Int).Mul(value, new(big.Int).SetUint64(spec.ComplexityWeight))
		if amount.BitLen() > 256 {
			return nil, fmt.Errorf("billing operation %q price exceeds uint256", spec.ID)
		}
		if _, duplicate := prices[spec.ID]; duplicate {
			return nil, fmt.Errorf("duplicate billing operation %q", spec.ID)
		}
		prices[spec.ID] = amount.String()
	}
	return prices, nil
}
