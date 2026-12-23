package publicquery

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
)

// HistoricalBalanceRequest selects one local marker, canonical hash or
// explicit number (including block zero). There is no latest selector.
type HistoricalBalanceRequest struct {
	Address     common.Address
	BlockHash   *common.Hash
	BlockNumber uint64
	Marker      string // safe or finalized
}

type HistoricalBalanceReader interface {
	HistoricalBalance(context.Context, HistoricalBalanceRequest) (gen.HistoricalBalance, error)
}

// MaxBalanceAddresses bounds the current balance operation in both protocols.
const MaxBalanceAddresses = 20

type CurrentStateReader interface {
	catalog.AccountClassifier
	catalog.TokenSupplyReader
	CurrentBalances(context.Context, []common.Address) (gen.CurrentBalances, error)
	TokenAmount(context.Context, common.Address, *common.Address) (gen.TokenAmount, error)
}
