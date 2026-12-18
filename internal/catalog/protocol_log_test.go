package catalog

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/islishude/etherview/internal/nativetransfer"
)

func TestDecodeProtocolLog(t *testing.T) {
	from, to := common.HexToAddress("0x1234"), common.HexToAddress("0x5678")
	amount := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	for _, tc := range []struct {
		name                string
		mutate              func(*types.Log)
		preFork             bool
		recognized, corrupt bool
		status              string
	}{
		{name: "pre fork", preFork: true},
		{name: "receipt", recognized: true, status: "decoded"},
		{name: "erc20 emitter", mutate: func(l *types.Log) { l.Address = from }},
		{name: "topic count", recognized: true, corrupt: true, mutate: func(l *types.Log) { l.Topics = l.Topics[:2] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &types.Log{Address: params.SystemAddress, Topics: []common.Hash{nativetransfer.Topic, common.BytesToHash(from[:]), common.BytesToHash(to[:])}, Data: amount.FillBytes(make([]byte, 32))}
			if tc.mutate != nil {
				tc.mutate(log)
			}
			result, recognized, err := decodeProtocolLog(log, !tc.preFork)
			if recognized != tc.recognized || errors.Is(err, ErrCorruptData) != tc.corrupt || result.Status != tc.status {
				t.Fatalf("result=%+v recognized=%t err=%v", result, recognized, err)
			}
			if recognized && err == nil {
				if result.Protocol != "eip7708" || result.Attribution.Mode != "protocol" || result.ABISource != nil || result.Attribution.ExecutionAddress != "" || len(result.Attribution.TracePath) != 0 {
					t.Fatalf("fabricated provenance: %+v", result)
				}
				if len(result.Arguments) != 3 || result.Arguments[0].Value != from.Hex() || result.Arguments[1].Value != to.Hex() || result.Arguments[2].Value != amount.String() || !result.Arguments[0].Indexed || !result.Arguments[1].Indexed || result.Arguments[2].Indexed {
					t.Fatalf("arguments=%+v", result.Arguments)
				}
			}
		})
	}
}
