package enrich

import (
	_ "embed"
	"encoding/json"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// EIP-779 drains only funded accounts. The final zero balances alone cannot
// establish membership. This one-time Mainnet witness records eth_getBalance
// for every params.DAODrainList address at canonical hash
// 0xa218e2c611f21232d857e3c8cecdcdf1f65f25a4477f98f6f47e4063807f2308.
// The refund contract held zero. At the fork hash below all drain addresses
// held zero and the refund contract held exactly the sum of the 64 debits.
// Construction never needs the preceding block, its observations or its RPC.
//
//go:embed dao_fork_balances.json
var daoForkBalances []byte

func applyDAOBalances(hash common.Hash, values map[common.Address]string) error {
	if hash != common.HexToHash("0x4985f5ca3d2afbec36529aa96f74de3cc10a2a4a6c44f2157a57d2c6059a11bb") {
		return Unavailable(errBalanceProtocol)
	}
	var balances map[common.Address]string
	if err := json.Unmarshal(daoForkBalances, &balances); err != nil {
		return Permanent(errBalanceProtocol)
	}
	var refund uint256.Int
	for _, address := range params.DAODrainList() {
		var debit uint256.Int
		if err := debit.SetFromDecimal(balances[address]); err != nil {
			return Permanent(errBalanceProtocol)
		}
		if debit.IsZero() {
			continue
		}
		refund.Add(&refund, &debit)
		// The fork executes before the first transaction. Later changes win.
		if _, changed := values[address]; !changed {
			values[address] = "0"
		}
	}
	if _, changed := values[params.DAORefundContract]; !changed {
		values[params.DAORefundContract] = refund.Dec()
	}
	return nil
}
