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
	errWithdrawalFloor    = errors.New("native_balance_below_withdrawal_credit")
)

// fallbackBalances uses only this block. Core decoded and verified the body,
// including the ordered withdrawal and uncle commitments, before selection.
func (p *PostgresNativeBalanceProcessor) fallbackBalances(ctx context.Context, job Job, block *types.Block, credits withdrawalCredits) (balanceCandidate, error) {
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
	ethash := block.Difficulty().Sign() > 0
	systemCalls := block.BeaconRoot() != nil || block.RequestsHash() != nil
	if ethash || daoFork || systemCalls {
		// A positive difficulty alone does not distinguish Ethash issuance
		// from a private chain with a different reward rule, such as Clique.
		identity, err := q.GetChainIdentity(ctx, chain)
		if err != nil {
			return balanceCandidate{}, err
		}
		mainnet := job.ChainID == params.MainnetChainConfig.ChainID.String() && bytes.Equal(identity.GenesisHash, params.MainnetGenesisHash[:])
		sepolia := job.ChainID == params.SepoliaChainConfig.ChainID.String() && bytes.Equal(identity.GenesisHash, params.SepoliaGenesisHash[:])
		hoodi := job.ChainID == params.HoodiChainConfig.ChainID.String() && bytes.Equal(identity.GenesisHash, params.HoodiGenesisHash[:])
		if (ethash || daoFork) && !mainnet && !sepolia {
			return balanceCandidate{}, Unavailable(errBalanceProtocol)
		}
		if systemCalls && !mainnet && !sepolia && !hoodi {
			if err := verifyBalanceSystemCalls(ctx, q, job, block, c.diffGeneration); err != nil {
				return balanceCandidate{}, err
			}
		}
		if daoFork {
			if err := applyDAOBalances(job.BlockHash, c.values); err != nil {
				return balanceCandidate{}, err
			}
		}
	}
	needed, err := applyBalanceProtocol(block, c.values, credits)
	if err != nil {
		if errors.Is(err, errBalanceProtocol) {
			return balanceCandidate{}, err
		}
		return balanceCandidate{}, balanceDiffFailure{err, c.diffGeneration}
	}
	// A missing post account is only a possible deletion. Geth's
	// prestateTracer can omit it even when an outer frame reverted.
	// Earlier transaction changes, issuance and withdrawals independently
	// establish membership even if the final balance equals the last pre.
	for address, deletion := range c.deletions {
		if _, changed := c.values[address]; changed || needed[address] || deletion.otherChange {
			delete(c.deletions, address)
		}
		needed[address] = true
	}
	if len(needed) > maxBalanceProofs {
		return balanceCandidate{}, Unavailable(balanceDiffFailure{errBalanceProtocol, c.diffGeneration})
	}
	c, err = p.balanceExactInputs(ctx, job, chain, height, c, needed)
	if err != nil {
		return balanceCandidate{}, err
	}
	for address, deletion := range c.deletions {
		// Keep the pre-balance for comparison when a replacement omits
		// this address and has no computed end balance of its own.
		value, known := c.values[address]
		if !known {
			continue
		}
		if value == deletion.before {
			delete(c.values, address)
		} else {
			delete(c.deletions, address)
		}
	}
	return c, nil
}

// Transaction tracers cannot see system calls. On private chains even the
// EIP-4788 address can contain arbitrary code that transfers ETH. Under the
// post-Cancun deletion rules, pre-existing code survives SELFDESTRUCT, so
// the same block's end state suffices for these system contracts.
func verifyBalanceSystemCalls(ctx context.Context, q *dbgen.Queries, job Job, block *types.Block, diffGeneration int64) error {
	session, err := openBalanceInputs(ctx, q, job, diffGeneration)
	if err != nil {
		return err
	}
	type contract struct {
		address common.Address
		code    []byte
	}
	var calls []contract
	if block.BeaconRoot() != nil {
		calls = append(calls, contract{params.BeaconRootsAddress, params.BeaconRootsCode})
	}
	if block.RequestsHash() != nil {
		calls = append(calls,
			contract{params.HistoryStorageAddress, params.HistoryStorageCode},
			contract{params.WithdrawalQueueAddress, params.WithdrawalQueueCode},
			contract{params.ConsolidationQueueAddress, params.ConsolidationQueueCode},
		)
		if block.BlockAccessListHash() != nil {
			calls = append(calls,
				contract{params.BuilderDepositAddress, params.BuilderDepositCode},
				contract{params.BuilderExitAddress, params.BuilderExitCode},
			)
		}
	}
	selector := rpc.BlockNumberOrHashWithHash(job.BlockHash, true)
	var pending pendingInputs
	for _, call := range calls {
		var code hexutil.Bytes
		err := session.CallContext(ctx, &code, "eth_getCode", call.address, selector)
		switch {
		case pending.deferPending(err):
			continue
		case errors.Is(err, chaininput.ErrUnavailable) || ethrpc.IsExactStateUnavailable(err):
			return Unavailable(errBalanceProtocol)
		case errors.Is(err, chaininput.ErrInvalid):
			return Permanent(err)
		case err != nil:
			return err
		case len(code) > 0 && !bytes.Equal(code, call.code):
			return Unavailable(errBalanceProtocol)
		}
	}
	return pending.err
}

func openBalanceInputs(ctx context.Context, q *dbgen.Queries, job Job, diffGeneration int64) (*chaininput.Session, error) {
	id, err := publicationIdentity(job.publication.lease)
	if err != nil {
		return nil, err
	}
	session, err := chaininput.OpenBalance(ctx, q, job.BlockHash, id.jobID, id.generation, job.publication.lease.Token, diffGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLeaseLost
	}
	return session, err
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
	type balanceRequest struct {
		generation int64
		before     string
	}
	requests := make(map[common.Address]balanceRequest, len(submitted))
	for _, input := range submitted {
		var request chaininput.Request
		if json.Unmarshal(input.Request, &request) != nil {
			return balanceCandidate{}, Permanent(chaininput.ErrInvalid)
		}
		switch request.Kind {
		case "code":
			continue // System contract probes carry no balance evidence.
		case "balance":
			requests[request.Address] = balanceRequest{input.DiffGeneration, request.PreBalance}
		default:
			return balanceCandidate{}, Permanent(chaininput.ErrInvalid)
		}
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
		for address := range needed {
			// A transaction-only amount for a reward recipient is not its
			// final balance. Only restore it after an exact answer.
			delete(c.values, address)
			if _, submitted := requests[address]; !submitted {
				requests[address] = balanceRequest{c.diffGeneration, c.deletions[address].before}
			}
		}
	}
	// A replacement Diff can introduce new recipients while the original
	// requests are still pending. Reject the union before issuing more.
	// Process drains the already submitted requests on terminal failure.
	if len(requests) > maxBalanceProofs {
		return balanceCandidate{}, Unavailable(balanceDiffFailure{errBalanceProtocol, c.diffGeneration})
	}
	if len(requests) == 0 {
		return c, c.incomplete
	}
	session, err := openBalanceInputs(ctx, q, job, c.diffGeneration)
	if err != nil {
		return balanceCandidate{}, err
	}
	c.exact = make(map[common.Address]string, len(requests))
	var pending pendingInputs
	var missing bool
	var failedDiff int64
	for _, address := range slices.SortedFunc(maps.Keys(requests), common.Address.Cmp) {
		request := requests[address]
		amount, err := session.Balance(ctx, address, request.before)
		switch {
		case pending.deferPending(err):
			continue
		case errors.Is(err, chaininput.ErrUnavailable) || ethrpc.IsExactStateUnavailable(err):
			// A corrected Diff can arrive before we resume. Bind failure to
			// the newest Diff that actually submitted a missing request.
			missing = true
			failedDiff = max(failedDiff, request.generation)
			continue
		case errors.Is(err, chaininput.ErrInvalid):
			return balanceCandidate{}, Permanent(err)
		case err != nil:
			return balanceCandidate{}, err
		}
		c.exact[address] = amount
		if needed[address] {
			c.values[address] = amount
		} else if _, changed := c.values[address]; !changed && request.before != "" {
			// The replacement omitted this possible deletion. Compare the
			// answer to the original pre without creating a changed member.
			if c.deletions == nil {
				c.deletions = make(map[common.Address]balanceDeletion)
			}
			c.deletions[address] = balanceDeletion{before: request.before}
		}
	}
	if pending.err != nil {
		return balanceCandidate{}, pending.err
	}
	if missing && c.incomplete == nil {
		c.incomplete = Unavailable(balanceDiffFailure{errBalanceExact, failedDiff})
	}
	if len(c.exact) == 0 {
		if len(c.values) == 0 {
			return balanceCandidate{}, c.incomplete
		}
		return c, nil
	}
	c.endpoint, err = session.Endpoint(ctx)
	return c, err
}

// Keep the rejected generation across the gap between the read snapshot
// and terminal publication. A correction may commit during that gap.
type balanceDiffFailure struct {
	cause      error
	generation int64
}

func (e balanceDiffFailure) Error() string { return e.cause.Error() }
func (e balanceDiffFailure) Unwrap() error { return e.cause }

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
		return Permanent(balanceDiffFailure{errBalanceDiffInvalid, d.CompletedGeneration})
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
		return Permanent(balanceDiffFailure{ErrStateDiffLimit, d.CompletedGeneration})
	}
	c.source, c.diffJobID, c.diffGeneration = StateDiffStage.Name, d.ID, d.CompletedGeneration
	if err := projectBalanceChanges(txs, rows, c); err != nil {
		return Permanent(balanceDiffFailure{errBalanceDiffInvalid, d.CompletedGeneration})
	}
	return nil
}

type balanceDeletion struct {
	before      string
	otherChange bool
}

func projectBalanceChanges(txs types.Transactions, rows []dbgen.BalanceTransactionChangesRow, c *balanceCandidate) error {
	c.deletions = make(map[common.Address]balanceDeletion)
	// In descending order the first actual change is the block's final
	// transaction balance. Retain it even if earlier changes cancel it.
	for i, row := range rows {
		if row.TransactionIndex < 0 || row.TransactionIndex >= int64(len(txs)) || txs[row.TransactionIndex].Hash() != common.BytesToHash(row.TransactionHash) {
			return Permanent(errBalanceDiffInvalid)
		}
		if !decimal.ValidUint256(row.BeforeBalance) {
			return Permanent(errBalanceDiffInvalid)
		}
		addr := common.BytesToAddress(row.Address)
		later := i != 0 && bytes.Equal(row.Address, rows[i-1].Address)
		var after string
		if row.AfterBalance == nil {
			if !later {
				c.deletions[addr] = balanceDeletion{before: row.BeforeBalance}
				continue
			}
			// A later transaction's pre balance resolves an earlier
			// ambiguous deletion without another RPC read.
			after = rows[i-1].BeforeBalance
		} else {
			after = *row.AfterBalance
			if !decimal.ValidUint256(after) || later && after != rows[i-1].BeforeBalance {
				return Permanent(errBalanceDiffInvalid)
			}
		}
		if _, seen := c.values[addr]; seen || row.BeforeBalance == after {
			continue
		}
		if deletion, pending := c.deletions[addr]; pending {
			deletion.otherChange = true
			c.deletions[addr] = deletion
		} else {
			c.values[addr] = after
		}
	}
	return nil
}

// Bound exact reads even on custom chains and untrusted State Diff input.
const maxBalanceProofs = 256

type withdrawalCredits map[common.Address]*uint256.Int

// EIP-4895 applies every credit after user transactions. The sum also
// bounds exact end balances when no transaction balance is available.
func aggregateWithdrawals(withdrawals types.Withdrawals) withdrawalCredits {
	if len(withdrawals) == 0 || len(withdrawals) > maxBalanceProofs {
		return nil
	}
	credits := make(withdrawalCredits)
	for _, w := range withdrawals {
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
	return credits
}

func (credits withdrawalCredits) below(address common.Address, amount string) bool {
	minimum := credits[address]
	if minimum == nil || amount == "" {
		return false
	}
	var value uint256.Int
	return value.SetFromDecimal(amount) != nil || value.Lt(minimum)
}

func applyBalanceProtocol(block *types.Block, values map[common.Address]string, credits withdrawalCredits) (map[common.Address]bool, error) {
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
	if len(block.Uncles()) != 0 || len(block.Withdrawals()) > maxBalanceProofs {
		return nil, Unavailable(errBalanceProtocol)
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
