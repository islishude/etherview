package etherscan

import (
	"encoding/json"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/jsonstrict"
)

func parseAddressParameter(raw, name string) (common.Address, error) {
	address, err := ethrpc.ParseAddress(strings.TrimSpace(raw))
	if err != nil {
		return common.Address{}, invalidParameter("%s is not a valid address", name)
	}
	return address, nil
}

func compactJSON(raw []byte) (string, error) {
	var value any
	if err := jsonstrict.DecodeSingle(raw, &value); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
