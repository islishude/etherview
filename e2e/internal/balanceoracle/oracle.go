// Package balanceoracle captures independent execution-node balances before
// disconnecting the application. It never queries the explorer for inputs.
package balanceoracle

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
)

type Oracle struct {
	Client  string                  `json:"client"`
	Image   string                  `json:"image"`
	Genesis common.Hash             `json:"genesis_hash"`
	Method  string                  `json:"sampling_method"`
	Samples []gen.HistoricalBalance `json:"samples"`
}

// Capture covers every height in a bounded fixture range. A separate client
// pins each reference value to the hash obtained from the execution node.
func Capture(ctx context.Context, client *rpc.Client, image string, first, last uint64, addresses []common.Address) (Oracle, error) {
	const maxFixtureHeight = 4096
	if first > last || last > maxFixtureHeight || len(addresses) == 0 {
		return Oracle{}, fmt.Errorf("invalid balance oracle range %d-%d", first, last)
	}
	out := Oracle{Image: image, Method: "every sampled address at each canonical height with eth_getBalance (requireCanonical block hash)"}
	if err := client.CallContext(ctx, &out.Client, "web3_clientVersion"); err != nil {
		return Oracle{}, err
	}
	var chain hexutil.Big
	if err := client.CallContext(ctx, &chain, "eth_chainId"); err != nil {
		return Oracle{}, err
	}
	for height := uint64(0); height <= last; height++ {
		var block struct {
			Hash   common.Hash    `json:"hash"`
			Number hexutil.Uint64 `json:"number"`
		}
		if err := client.CallContext(ctx, &block, "eth_getBlockByNumber", hexutil.EncodeUint64(height), false); err != nil {
			return Oracle{}, err
		}
		if block.Hash == (common.Hash{}) || uint64(block.Number) != height {
			return Oracle{}, fmt.Errorf("missing canonical oracle block at %d", height)
		}
		if height == 0 {
			out.Genesis = block.Hash
		}
		if height < first {
			continue
		}
		values := make([]*hexutil.Big, len(addresses))
		calls := make([]rpc.BatchElem, len(addresses))
		selector := rpc.BlockNumberOrHashWithHash(block.Hash, true)
		for i, address := range addresses {
			calls[i] = rpc.BatchElem{Method: "eth_getBalance", Args: []any{address, selector}, Result: &values[i]}
		}
		if err := client.BatchCallContext(ctx, calls); err != nil {
			return Oracle{}, err
		}
		for i, address := range addresses {
			if calls[i].Error != nil || values[i] == nil {
				return Oracle{}, fmt.Errorf("oracle balance for %s at %s: %v", address, block.Hash, calls[i].Error)
			}
			out.Samples = append(out.Samples, gen.HistoricalBalance{
				ChainId: chain.ToInt().String(), Address: address.Hex(), Balance: values[i].ToInt().String(),
				BlockNumber: strconv.FormatUint(height, 10), BlockHash: block.Hash.Hex(),
			})
		}
	}
	return out, nil
}

type Results struct {
	Expected   int `json:"expected_queries"`
	Matched    int `json:"matched_queries"`
	Mismatches int `json:"mismatches"`
}

// Compare exercises each selector independently and verifies every field,
// including the chain and canonical identity in the response.
func (oracle Oracle) Compare(read func(string, any) error) (Results, error) {
	out := Results{Expected: len(oracle.Samples) * 2}
	for _, sample := range oracle.Samples {
		for _, selector := range []string{"block_number=" + sample.BlockNumber, "block_hash=" + sample.BlockHash} {
			var response gen.HistoricalBalanceResponse
			if err := read("/api/v1/addresses/"+sample.Address+"/balance?"+selector, &response); err != nil {
				return out, fmt.Errorf("read %s at %s: %w", sample.Address, selector, err)
			}
			if response.Data != sample {
				out.Mismatches++
				return out, fmt.Errorf("balance mismatch at %s: got %+v want %+v", selector, response.Data, sample)
			}
			out.Matched++
		}
	}
	return out, nil
}
