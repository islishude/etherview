package publicquery

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
)

// HistoricalBalanceRequest selects a canonical hash when supplied, otherwise
// the explicit number (including block zero). There is no latest selector.
type HistoricalBalanceRequest struct {
	Address     common.Address
	BlockHash   *common.Hash
	BlockNumber uint64
}

type HistoricalBalanceReader interface {
	HistoricalBalance(context.Context, HistoricalBalanceRequest) (gen.HistoricalBalance, error)
}
