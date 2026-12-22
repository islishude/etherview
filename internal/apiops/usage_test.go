package apiops

import (
	"math/big"
	"strconv"
	"testing"
)

func TestDeveloperReadPrices(t *testing.T) {
	// Independent of tool compatibility. A retired alias may occur in
	// historical charges but must never appear on the current price list.
	weights := map[string]int{
		"account.addresstokenbalance":      100,
		"account.addresstokennftbalance":   100,
		"account.addresstokennftinventory": 100,
		"account.balance":                  2,
		"account.balancemulti":             40,
		"account.fundedby":                 10,
		"account.getminedblocks":           5,
		"account.token1155tx":              10,
		"account.tokenbalance":             2,
		"account.tokennfttx":               10,
		"account.tokentx":                  10,
		"account.txlist":                   5,
		"account.txlistinternal":           10,
		"account.txsBeaconWithdrawal":      5,
		"blob.getblob":                     5,
		"block.getblockcountdown":          2,
		"block.getblocknobytime":           2,
		"block.getblocktxnscount":          1,
		"contract.getabi":                  1,
		"contract.getcontractcreation":     10,
		"contract.getsourcecode":           5,
		"logs.getLogs":                     50,
		"stats.tokensupply":                2,
		"token.tokenholdercount":           1,
		"token.tokenholderlist":            5,
		"token.tokeninfo":                  2,
		"transaction.getstatus":            1,
		"transaction.gettxreceiptstatus":   1,
	}
	prices, err := UsagePrices("3")
	if err != nil || len(prices) != len(weights) {
		t.Fatalf("prices=%v err=%v", prices, err)
	}
	for op, weight := range weights {
		if got := prices["etherview."+op]; got != strconv.Itoa(3*weight) {
			t.Errorf("%s price=%s want %d", op, got, 3*weight)
		}
	}
}

func TestPriceBounds(t *testing.T) {
	maximum := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	for _, value := range []string{"", "0", "01", "-1", "1.5", maximum.String()} {
		if _, err := UsagePrices(value); err == nil {
			t.Fatalf("accepted %q", value)
		}
	}
	if _, err := UsagePrices(maximum.Div(maximum, big.NewInt(100)).String()); err != nil {
		t.Fatal(err)
	}
}
