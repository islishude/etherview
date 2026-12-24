package abidecode

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abicontract"
)

// DelegateRoute describes successful direct DELEGATECALL children in one
// storage context. Only unchanged input can identify the parent's function.
type DelegateRoute struct {
	Address   common.Address
	CodeHash  common.Hash
	seen      bool
	ambiguous bool
}

func (route *DelegateRoute) Observe(address common.Address, codeHash common.Hash, unchanged bool) {
	if !unchanged || route.seen && (address != route.Address || codeHash != route.CodeHash) {
		route.ambiguous = true
	}
	route.seen = true
	route.Address, route.CodeHash = address, codeHash
}

// NeedsDelegate is evaluated for mutable proxies. An upgrade may remove
// a method entirely, so a miss in the block-end ABI still needs a route.
func (result DecodeResult) NeedsDelegate() bool {
	return result.Status == DecodeUnknown || result.Source == abicontract.SourceProxyImplementation ||
		result.Source == abicontract.SourceSignatureDatabase
}

func (route DelegateRoute) Exact() bool {
	return route.seen && !route.ambiguous && route.Address != (common.Address{}) && route.CodeHash != (common.Hash{})
}

func (route DelegateRoute) Decode(registry *Registry, parent Identity, input, output []byte) CallDecodeResult {
	if !route.Exact() {
		return CallDecodeResult{Input: DecodeResult{
			Kind: KindFunction, Status: DecodeAmbiguous, Warning: "no unique delegate is proven for the original calldata",
		}, ReturnStatus: ReturnUnknown}
	}
	if registry != nil {
		parent.Address, parent.CodeHash = route.Address, route.CodeHash
		decoded := registry.DecodeCall(parent, input, output, false)
		if decoded.Input.Source == abicontract.SourceVerified {
			decoded.Input.Source = abicontract.SourceProxyImplementation
			decoded.Input.Confidence = decoded.Input.Source.Confidence()
			return decoded
		}
		if decoded.Input.Status == DecodeAmbiguous {
			return decoded
		}
	}
	return CallDecodeResult{Input: DecodeResult{
		Kind: KindFunction, Status: DecodeUnknown, Warning: "the executed delegate has no matching verified ABI",
	}, ReturnStatus: ReturnUnknown}
}
