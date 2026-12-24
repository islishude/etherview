package state

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
)

// CurrentBalances returns the writer's proof for one selected block. Sync
// acquires missing inputs. A failed batch can report availability at that
// same block, but never returns any of the values from a failed read.
func (r *Reader) CurrentBalances(ctx context.Context, addresses []common.Address) (gen.CurrentBalances, error) {
	if len(addresses) == 0 || len(addresses) > publicquery.MaxBalanceAddresses {
		return gen.CurrentBalances{}, publicquery.ErrInvalidInput
	}
	if r.BalanceDemand == nil {
		return gen.CurrentBalances{}, publicquery.ErrUnavailable
	}
	ref, err := r.stateReference(ctx)
	if err != nil {
		return gen.CurrentBalances{}, err
	}
	values, err := r.BalanceDemand.Read(ctx, ref, addresses)
	result := gen.CurrentBalances{BlockNumber: strconv.FormatUint(ref.Number, 10), BlockHash: ref.Hash.Hex(), Source: gen.NativeBalance,
		Items: make([]gen.CurrentBalanceItem, len(addresses))}
	if err == nil {
		for i, address := range addresses {
			result.Items[i] = gen.CurrentBalanceItem{Address: address.Hex(), Status: gen.CurrentBalanceItemStatusAvailable, Balance: &values[i]}
		}
		return result, nil
	}
	var failure CapabilityError
	if !errors.As(err, &failure) {
		return gen.CurrentBalances{}, err
	}
	// Re-read all positions in one statement. A concurrent repair may
	// have withdrawn a proof that was available before the wait.
	rows, readErr := r.BalanceDemand.Store.observations(ctx, ref, addresses)
	if readErr != nil {
		return gen.CurrentBalances{}, readErr
	}
	if len(rows) == 0 {
		return gen.CurrentBalances{}, publicquery.ErrNotReady
	}
	statuses := make(map[common.Address]gen.CurrentBalanceItemStatus, len(rows))
	for _, row := range rows {
		status := gen.CurrentBalanceItemStatusUnavailable
		switch {
		case row.Disputed:
			status = gen.CurrentBalanceItemStatusBalanceIntegrityConflict
		case row.Balance != "":
			status = gen.CurrentBalanceItemStatusAvailable
		}
		statuses[common.BytesToAddress(row.Address)] = status
	}
	for i, address := range addresses {
		result.Items[i] = gen.CurrentBalanceItem{Address: address.Hex(), Status: statuses[address]}
	}
	return result, publicquery.NewCapabilityUnavailableError("native_balance", "unavailable", failure.Code)
}

// TokenSupplyAt serves an already selected token directory. A tip change
// during metadata lookup must not move this call to another block.
func (r *Reader) TokenSupplyAt(ctx context.Context, snapshot catalog.Snapshot, address string) (string, error) {
	ref, _, err := validateTokenSnapshot(snapshot)
	if err != nil {
		return "", err
	}
	input, err := r.accountInput(ctx, ref, tokenSupply, common.HexToAddress(address), nil)
	return input.TokenValue, err
}

// TokenAmount reads totalSupply when owner is nil and balanceOf otherwise.
// The returned block is the original call target, even if the tip advanced.
func (r *Reader) TokenAmount(ctx context.Context, contract common.Address, owner *common.Address) (gen.TokenAmount, error) {
	ref, err := r.stateReference(ctx)
	if err != nil {
		return gen.TokenAmount{}, err
	}
	op := tokenSupply
	var arg []byte
	amount := gen.TokenAmount{TokenAddress: contract.Hex(), Source: gen.EthCall, BlockNumber: strconv.FormatUint(ref.Number, 10), BlockHash: ref.Hash.Hex()}
	if owner != nil {
		op, arg = tokenBalance, owner[:]
		amount.Owner = new(owner.Hex())
	}
	input, err := r.accountInput(ctx, ref, op, contract, arg)
	if err != nil {
		return gen.TokenAmount{}, err
	}
	if !decimal.ValidUint256(input.TokenValue) {
		return gen.TokenAmount{}, publicquery.ErrUnavailable
	}
	amount.Value = input.TokenValue
	return amount, nil
}

// AccountKind returns the current account classification bound to one exact
// canonical block. First-funding reads only need account code, so skip
// origin, delegation history, balances and nonces.
func (r *Reader) AccountKind(ctx context.Context, address string) (string, string, string, error) {
	parsed, err := ethrpc.ParseAddress(address)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid account address: %w", err)
	}
	reference, err := r.stateReference(ctx)
	if err != nil {
		return "", "", "", err
	}
	input, err := r.accountInput(ctx, reference, accountCode, parsed, nil)
	if err != nil {
		return "", "", "", err
	}
	kind, _ := classifyCode(input.Code)
	return string(kind), strconv.FormatUint(reference.Number, 10), strings.ToLower(reference.Hash.Hex()), nil
}

var (
	erc20BalanceOfSelector   = []byte{0x70, 0xa0, 0x82, 0x31}
	erc20TotalSupplySelector = []byte{0x18, 0x16, 0x0d, 0xdd}
)

func (r *Reader) stateReference(ctx context.Context) (CanonicalRef, error) {
	if r == nil || r.Canonical == nil || (r.Pool == nil && r.BalanceDemand == nil) {
		return CanonicalRef{}, CapabilityError{Code: "not_configured"}
	}
	return r.Canonical.Tip(ctx)
}

func canonicalSelector(reference CanonicalRef) rpc.BlockNumberOrHash {
	return rpc.BlockNumberOrHashWithHash(reference.Hash, true)
}
