package enssync

import (
	"bytes"
	"context"
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chaininput"
	ensresolver "github.com/islishude/etherview/internal/ens"
)

type rpcSession struct {
	endpoint ensresolver.RPCCaller
}

func (s rpcSession) code(ctx context.Context, address common.Address, hash common.Hash) ([]byte, error) {
	var code hexutil.Bytes
	if err := s.endpoint.CallContext(ctx, &code, "eth_getCode", address, gethrpc.BlockNumberOrHashWithHash(hash, true)); err != nil {
		if errors.Is(err, chaininput.ErrPending) {
			return nil, chaininput.ErrPending
		}
		return nil, ErrRPCUnavailable
	}
	if len(code) == 0 || len(code) > 65536 {
		return nil, ErrUnsupportedDeployment
	}
	return code, nil
}
func (s rpcSession) verifyCode(ctx context.Context, d Deployment, hash common.Hash) error {
	code, err := s.code(ctx, d.Address, hash)
	if err != nil {
		return err
	}
	if crypto.Keccak256Hash(code) != d.CodeHash {
		return ErrUnsupportedDeployment
	}
	if d.Implementation != (common.Address{}) {
		var slot hexutil.Bytes
		key := common.HexToHash("0x360894a13ba1a3210667c828492db98dca3e2076cc3735a920a3ca505d382bbc")
		if err := s.endpoint.CallContext(ctx, &slot, "eth_getStorageAt", d.Address, key, gethrpc.BlockNumberOrHashWithHash(hash, true)); err != nil {
			if errors.Is(err, chaininput.ErrPending) {
				return chaininput.ErrPending
			}
			return ErrRPCUnavailable
		}
		if len(slot) != 32 || !bytes.Equal(slot[:12], make([]byte, 12)) || common.BytesToAddress(slot) != d.Implementation {
			return ErrUnsupportedDeployment
		}
		implementation, err := s.code(ctx, d.Implementation, hash)
		if err != nil {
			return err
		}
		if crypto.Keccak256Hash(implementation) != d.ImplementationCodeHash {
			return ErrUnsupportedDeployment
		}
	}
	return nil
}
