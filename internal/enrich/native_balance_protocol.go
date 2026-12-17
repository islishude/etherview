package enrich

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/islishude/etherview/internal/chaininput"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	errBalanceDiffInvalid = errors.New("native_balance_state_diff_invalid")
	errBalanceProtocol    = errors.New("native_balance_protocol_unsupported")
	errBalanceExact       = errors.New("native_balance_exact_unavailable")
)

// fallbackBalances uses only this block. Core decoded and verified the body,
// including the ordered withdrawal and uncle commitments, before selection.
func (p *PostgresNativeBalanceProcessor) fallbackBalances(ctx context.Context, job Job, block *types.Block) (balanceCandidate, error) {
	var chain pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return balanceCandidate{}, Permanent(err)
	}
	height := dbaccess.NumericFromUint64(job.BlockNumber)
	c := balanceCandidate{source: "protocol_only", values: make(map[common.Address]string)}
	if txs := block.Transactions(); len(txs) != 0 {
		opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := dbaccess.WithTransactionOptions(ctx, p.db, opts, func(q *dbgen.Queries) error {
			return p.balanceStateDiff(ctx, q, job, chain, height, txs, &c)
		})
		if err != nil {
			return balanceCandidate{}, err
		}
	}
	q := dbgen.New(p.db)
	daoFork := job.ChainID == params.MainnetChainConfig.ChainID.String() && job.BlockNumber == params.MainnetChainConfig.DAOForkBlock.Uint64()
	if block.Difficulty().Sign() > 0 || daoFork {
		// A positive difficulty alone does not distinguish Ethash issuance
		// from a private chain with a different reward rule, such as Clique.
		identity, err := q.GetChainIdentity(ctx, chain)
		if err != nil {
			return balanceCandidate{}, err
		}
		mainnet := job.ChainID == params.MainnetChainConfig.ChainID.String() && bytes.Equal(identity.GenesisHash, params.MainnetGenesisHash[:])
		sepolia := job.ChainID == params.SepoliaChainConfig.ChainID.String() && bytes.Equal(identity.GenesisHash, params.SepoliaGenesisHash[:])
		if !mainnet && !sepolia {
			return balanceCandidate{}, Unavailable(errBalanceProtocol)
		}
		if daoFork {
			if err := applyDAOBalances(job.BlockHash, c.values); err != nil {
				return balanceCandidate{}, err
			}
		}
	}
	needed, err := applyBalanceProtocol(block, c.values)
	if err != nil {
		return balanceCandidate{}, err
	}
	return p.balanceExactInputs(ctx, job, chain, height, c, needed)
}

// A replacement State Diff or a BAL recovered after same-hash Core refresh
// can make a pending exact read unnecessary for computation. It still supplies
// independent evidence, even when every balance is now computable.
func (p *PostgresNativeBalanceProcessor) balanceExactInputs(ctx context.Context, job Job, chain, height pgtype.Numeric, c balanceCandidate, needed map[common.Address]bool) (balanceCandidate, error) {
	q := dbgen.New(p.db)
	consumer := job.Stage.String() + "/" + strconv.FormatUint(job.Generation, 10)
	submitted, err := q.BalanceSubmittedInputs(ctx, dbgen.BalanceSubmittedInputsParams{
		ChainID: chain, BlockNumber: height, BlockHash: job.BlockHash[:], Consumer: consumer})
	if err != nil {
		return balanceCandidate{}, err
	}
	requests := make(map[common.Address]bool, len(submitted))
	for _, encoded := range submitted {
		var request chaininput.Request
		if json.Unmarshal(encoded, &request) != nil || request.Kind != "balance" {
			return balanceCandidate{}, Permanent(chaininput.ErrInvalid)
		}
		requests[request.Address] = true
	}
	if len(needed) > 0 {
		addresses := make([][]byte, 0, len(needed))
		for address := range needed {
			addresses = append(addresses, address.Bytes())
		}
		rows, err := q.BalanceProtocolExact(ctx, dbgen.BalanceProtocolExactParams{ChainID: chain, BlockNumber: height, BlockHash: job.BlockHash[:], Addresses: addresses})
		if err != nil {
			return balanceCandidate{}, err
		}
		for _, row := range rows {
			addr := common.BytesToAddress(row.Address)
			c.values[addr] = row.Balance
			delete(needed, addr)
		}
		maps.Copy(requests, needed)
	}
	if len(requests) == 0 {
		return c, nil
	}
	id, err := publicationIdentity(job.publication.lease)
	if err != nil {
		return balanceCandidate{}, err
	}
	session, err := chaininput.OpenBalance(ctx, q, job.BlockHash, id.jobID, id.generation, job.publication.lease.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		return balanceCandidate{}, ErrLeaseLost
	}
	if err != nil {
		return balanceCandidate{}, err
	}
	selector := rpc.BlockNumberOrHashWithHash(job.BlockHash, true)
	c.exact = make(map[common.Address]string, len(requests))
	var pending pendingInputs
	for _, address := range slices.SortedFunc(maps.Keys(requests), common.Address.Cmp) {
		var quantity hexutil.Big
		err := session.CallContext(ctx, &quantity, "eth_getBalance", address, selector)
		switch {
		case pending.deferPending(err):
			continue
		case errors.Is(err, chaininput.ErrUnavailable) || ethrpc.IsExactStateUnavailable(err):
			c.missingExact = true
			continue
		case errors.Is(err, chaininput.ErrInvalid):
			return balanceCandidate{}, Permanent(err)
		case err != nil:
			return balanceCandidate{}, err
		}
		c.exact[address] = quantity.ToInt().String()
		if needed[address] {
			c.values[address] = c.exact[address]
		}
	}
	if pending.err != nil {
		return balanceCandidate{}, pending.err
	}
	if len(c.exact) == 0 {
		return balanceCandidate{}, Unavailable(errBalanceExact)
	}
	c.endpoint, err = session.Endpoint(ctx)
	return c, err
}

// Keep the rejected generation across the gap between the read snapshot
// and terminal publication. A correction may commit during that gap.
type invalidBalanceDiff struct{ generation int64 }

func (invalidBalanceDiff) Error() string { return errBalanceDiffInvalid.Error() }
func (invalidBalanceDiff) Unwrap() error { return errBalanceDiffInvalid }

func (p *PostgresNativeBalanceProcessor) balanceStateDiff(ctx context.Context, q *dbgen.Queries, job Job, chain, height pgtype.Numeric, txs types.Transactions, c *balanceCandidate) error {
	job.Stage = StateDiffStage
	key, err := job.IdempotencyKey()
	if err != nil {
		return Permanent(err)
	}
	d, err := q.BalanceStateDiffDependency(ctx, dbgen.BalanceStateDiffDependencyParams{
		ChainID: chain, BlockNumber: height, BlockHash: job.BlockHash[:],
		StageVersion: int32(StateDiffStage.Version), IdempotencyKey: key,
	})
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	case p.stateDiffEnabled && (d.Status == "queued" || d.Status == "leased"):
		return errInputPending
	case d.State == string(ResultFailed):
		return Permanent(errors.New("native_balance_state_diff_failed"))
	case d.State != string(ResultComplete):
		return Unavailable(errors.New("native_balance_state_diff_unavailable"))
	case d.Outcome != "complete" || d.Transactions != strconv.Itoa(len(txs)):
		return Permanent(invalidBalanceDiff{d.CompletedGeneration})
	}
	// The producer verifies every transaction result before publishing.
	// Unchanged transactions legitimately have no rows in this projection.
	limit := DefaultStateDiffLimits().MaxBlockAccounts
	rows, err := q.BalanceTransactionChanges(ctx, dbgen.BalanceTransactionChangesParams{
		ChainID: chain, BlockNumber: height, BlockHash: job.BlockHash[:], MaxRows: int32(limit + 1),
	})
	if err != nil {
		return err
	}
	if len(rows) > limit {
		return Permanent(ErrStateDiffLimit)
	}
	c.source, c.diffJobID, c.diffGeneration = StateDiffStage.Name, d.ID, d.CompletedGeneration
	if err := projectBalanceChanges(txs, rows, c.values); err != nil {
		return Permanent(invalidBalanceDiff{d.CompletedGeneration})
	}
	return nil
}

func projectBalanceChanges(txs types.Transactions, rows []dbgen.BalanceTransactionChangesRow, values map[common.Address]string) error {
	// In descending order the first actual change is the block's final
	// transaction balance. Retain it even if earlier changes cancel it.
	for i, row := range rows {
		if row.TransactionIndex < 0 || row.TransactionIndex >= int64(len(txs)) || txs[row.TransactionIndex].Hash() != common.BytesToHash(row.TransactionHash) {
			return Permanent(errBalanceDiffInvalid)
		}
		if !decimal.ValidUint256(row.BeforeBalance) || !decimal.ValidUint256(row.AfterBalance) {
			return Permanent(errBalanceDiffInvalid)
		}
		if i != 0 && bytes.Equal(row.Address, rows[i-1].Address) && row.AfterBalance != rows[i-1].BeforeBalance {
			return Permanent(errBalanceDiffInvalid)
		}
		addr := common.BytesToAddress(row.Address)
		if _, seen := values[addr]; !seen && row.BeforeBalance != row.AfterBalance {
			values[addr] = row.AfterBalance
		}
	}
	return nil
}

func applyBalanceProtocol(block *types.Block, values map[common.Address]string) (map[common.Address]bool, error) {
	needed := make(map[common.Address]bool)
	if block.Difficulty().Sign() > 0 {
		// The current-hash value already includes fees, the block reward
		// and any uncle rewards. It replaces an intermediate transaction value.
		if len(block.Uncles()) > 2 || block.Withdrawals() != nil {
			return nil, Unavailable(errBalanceProtocol)
		}
		needed[block.Coinbase()] = true
		for _, uncle := range block.Uncles() {
			needed[uncle.Coinbase] = true
		}
		return needed, nil
	}
	// Bound work even on a custom chain with a larger withdrawal preset.
	const maxBalanceWithdrawals = 256
	if len(block.Uncles()) != 0 || len(block.Withdrawals()) > maxBalanceWithdrawals {
		return nil, Unavailable(errBalanceProtocol)
	}
	credits := make(map[common.Address]*uint256.Int)
	for _, w := range block.Withdrawals() {
		if w.Amount == 0 {
			continue
		}
		if credits[w.Address] == nil {
			credits[w.Address] = new(uint256.Int)
		}
		// uint64 Gwei converted to Wei fits in 94 bits.
		amount := new(uint256.Int).Mul(uint256.NewInt(w.Amount), uint256.NewInt(params.GWei))
		credits[w.Address].Add(credits[w.Address], amount)
	}
	for address, credit := range credits {
		last, ok := values[address]
		if !ok {
			needed[address] = true
			continue
		}
		var end uint256.Int
		if end.SetFromDecimal(last) != nil {
			return nil, Permanent(errBalanceDiffInvalid)
		}
		if _, overflow := end.AddOverflow(&end, credit); overflow {
			return nil, Permanent(errors.New("native_balance_withdrawal_overflow"))
		}
		values[address] = end.Dec()
	}
	return needed, nil
}
