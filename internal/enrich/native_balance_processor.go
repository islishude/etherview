package enrich

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/balanceprojection"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	balanceSourceBAL         = "bal"
	balanceOutcomeIndexed    = "indexed"
	balanceOutcomeVerified   = "verified_existing"
	balanceOutcomeConflict   = "integrity_conflict"
	balanceIntegrityConflict = "balance_integrity_conflict"
)

var errBalanceRepairIncomplete = errors.New("balance_repair_incomplete")

type balanceProof struct {
	Balance  string `json:"balance"`
	Endpoint string `json:"endpoint"`
}

type balanceDisputes struct {
	addresses [][]byte
	lateExact map[string]balanceProof
}

type PostgresNativeBalanceProcessor struct {
	db               dbaccess.Database
	stateDiffEnabled bool
}

func NewPostgresNativeBalanceProcessor(db dbaccess.Database, stateDiffEnabled bool) (*PostgresNativeBalanceProcessor, error) {
	if db == nil {
		return nil, errors.New("native balance processor requires database")
	}
	return &PostgresNativeBalanceProcessor{db: db, stateDiffEnabled: stateDiffEnabled}, nil
}
func (*PostgresNativeBalanceProcessor) Stage() StageID { return NativeBalanceStage }
func (p *PostgresNativeBalanceProcessor) ProcessLease(ctx context.Context, lease Lease, queue *PostgresJobQueue) (StageResult, error) {
	return p.Process(ctx, bindStagePublication(lease.Job, lease, queue))
}

type balanceCandidate struct {
	credits                   withdrawalCredits
	deletions                 map[common.Address]balanceDeletion
	source                    string
	values                    map[common.Address]string
	exact                     map[common.Address]string
	incomplete                error
	endpoint                  string
	diffJobID, diffGeneration int64
}

type balanceMember struct {
	Address string `json:"address"`
	Balance string `json:"balance"`
	Exact   bool   `json:"exact"`
	Member  bool   `json:"member"`
}

func (p *PostgresNativeBalanceProcessor) candidate(ctx context.Context, job Job, block *types.Block, chain, number pgtype.Numeric, credits withdrawalCredits) (balanceCandidate, error) {
	if block.Header().BlockAccessListHash != nil {
		id, err := publicationIdentity(job.publication.lease)
		if err != nil {
			return balanceCandidate{}, err
		}
		demand, err := dbgen.New(p.db).BALDemandSubmit(ctx, dbgen.BALDemandSubmitParams{
			ChainID: chain, BlockNumber: number, BlockHash: job.BlockHash[:],
			JobID: id.jobID, Token: job.publication.lease.Token, Generation: id.generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return balanceCandidate{}, ErrLeaseLost
		}
		if err != nil {
			return balanceCandidate{}, err
		}
		switch demand.Code {
		case "ready":
			values, err := balanceprojection.Decode(demand.Observations, block.GasLimit())
			if err != nil {
				return balanceCandidate{}, Permanent(ethrpc.ErrBALInvalid)
			}
			return p.balanceExactInputs(ctx, job, chain, number, balanceCandidate{source: balanceSourceBAL, values: values}, nil)
		case "pending":
			return balanceCandidate{}, errInputPending
		case "unavailable":
			// A pruned body can be reconstructed from this block's own evidence.
		default:
			return balanceCandidate{}, Permanent(ethrpc.ErrBALInvalid)
		}
	}
	return p.fallbackBalances(ctx, job, block, credits)
}

func (p *PostgresNativeBalanceProcessor) Process(ctx context.Context, job Job) (StageResult, error) {
	if err := job.Validate(); err != nil {
		return StageResult{}, Permanent(err)
	}
	if job.Stage != NativeBalanceStage {
		return StageResult{}, Permanent(errors.New("invalid native balance stage"))
	}
	if job.publication == nil {
		return StageResult{}, ErrAtomicPublicationRequired
	}
	var chain, number pgtype.Numeric
	if err := chain.Scan(job.ChainID); err != nil {
		return StageResult{}, Permanent(err)
	}
	number = dbaccess.NumericFromUint64(job.BlockNumber)
	q := dbgen.New(p.db)
	raw, err := q.GetRawBlockByIdentity(ctx, chain, number, job.BlockHash[:])
	if err != nil {
		return StageResult{}, err
	}
	bundle, err := chainbundle.DecodeStoredBlock(raw)
	if err != nil || bundle.Block.Hash() != job.BlockHash || bundle.Block.NumberU64() != job.BlockNumber {
		return StageResult{}, Permanent(ethrpc.ErrBALInvalid)
	}
	canonical, err := q.StateIsCanonical(ctx, chain, number, job.BlockHash[:])
	if err != nil {
		return StageResult{}, err
	}
	var c balanceCandidate
	if job.BlockNumber > 0 && canonical {
		credits := aggregateWithdrawals(bundle.Block.Withdrawals())
		c, err = p.candidate(ctx, job, bundle.Block, chain, number, credits)
		if err != nil {
			if _, terminal := errors.AsType[stageError](err); !terminal || errors.Is(err, errBalanceExact) {
				return StageResult{}, err
			}
			// A replacement source may fail after an exact request was
			// submitted. Drain those requests before retiring this generation.
			// Only the exact answers can be compared with stored evidence.
			c, err = p.balanceExactInputs(ctx, job, chain, number, balanceCandidate{incomplete: err}, nil)
			if err != nil {
				return StageResult{}, err
			}
			c.values = c.exact
		}
		c.credits = credits
	}
	return runStageTransaction(ctx, p.db, job, func(ctx context.Context, tx pgx.Tx) (StageResult, error) {
		if job.BlockNumber == 0 {
			return StageResult{State: ResultComplete, Details: map[string]string{"outcome": "genesis"}}, nil
		}
		q := dbgen.New(tx)
		_, err := q.NativeBalanceLockPublication(ctx, dbgen.NativeBalanceLockPublicationParams{
			ChainID: chain, BlockNumber: number, BlockHash: job.BlockHash[:],
			ExpectedAttachment: job.attachment, ExpectedRevision: job.revision,
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !canonical {
			return StageResult{State: ResultComplete, Details: map[string]string{"outcome": "stale_canonical_skipped"}}, nil
		}
		if err != nil {
			return StageResult{}, err
		}
		return c.publish(ctx, q, job, chain, number)
	})
}

// publish runs under the upstream and balance publication locks and an
// exclusive canonical mapping lock shared with exact observation writers.
func (c balanceCandidate) publish(ctx context.Context, q *dbgen.Queries, job Job, chain, number pgtype.Numeric) (StageResult, error) {
	hash := job.BlockHash[:]
	generation := int64(job.Generation)
	details := map[string]string{"outcome": balanceOutcomeIndexed, "source": c.source, "addresses": strconv.Itoa(len(c.values))}
	if c.source == StateDiffStage.Name {
		valid, err := q.NativeBalanceDiffStillPublished(ctx, dbgen.NativeBalanceDiffStillPublishedParams{ChainID: chain, BlockNumber: number, BlockHash: hash, JobID: c.diffJobID, Generation: c.diffGeneration})
		if err != nil {
			return StageResult{}, err
		}
		if !valid {
			return StageResult{}, errInputPending
		}
		details["state_diff_job_id"] = strconv.FormatInt(c.diffJobID, 10)
		details["state_diff_generation"] = strconv.FormatInt(c.diffGeneration, 10)
	}
	serving, err := q.NativeBalanceEffective(ctx, chain, number, hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return StageResult{}, err
	}
	addresses := make([][]byte, 0, len(c.values))
	for address := range c.values {
		addresses = append(addresses, address.Bytes())
	}
	// A recovered BAL may omit a previously submitted withdrawal or
	// issuance recipient. Lock its proof too, without adding a BAL member.
	for address := range c.exact {
		if _, exists := c.values[address]; !exists {
			addresses = append(addresses, address.Bytes())
		}
	}
	slices.SortFunc(addresses, bytes.Compare)
	conflict, err := q.NativeBalanceConflict(ctx, chain, number, hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return StageResult{}, err
	}
	quarantined := err == nil
	authorized := quarantined && conflict.RepairGeneration == generation
	// The withdrawn member rows survive quarantine. Use their durable
	// generation to check a repair even though it has no serving pointer.
	priorGeneration := serving.JobGeneration
	if authorized {
		priorGeneration = conflict.PreviousGeneration
	}
	prior, err := q.NativeBalancePrior(ctx, dbgen.NativeBalancePriorParams{ChainID: chain, BlockNumber: number, BlockHash: hash, Generation: priorGeneration, Addresses: addresses})
	if err != nil {
		return StageResult{}, err
	}
	jobID, _, err := durableJobGeneration(job)
	if err != nil {
		return StageResult{}, err
	}
	if !quarantined && serving.JobGeneration == 0 && len(prior) > 0 {
		authorized, err = q.NativeBalanceExplicitRepair(ctx, jobID, generation)
		if err != nil {
			return StageResult{}, err
		}
	}
	// This includes pending reads drained after source replacement or
	// failure. A short answer is neither a usable proof nor a repair target.
	for address := range c.credits {
		if c.credits.below(address, c.exact[address]) {
			delete(c.exact, address)
			c.incomplete = Permanent(balanceDiffFailure{errWithdrawalFloor, c.diffGeneration})
		}
		if c.credits.below(address, c.values[address]) {
			delete(c.values, address)
			c.incomplete = Permanent(balanceDiffFailure{errWithdrawalFloor, c.diffGeneration})
		}
	}
	reason, disputed, retire := c.compare(serving, prior, authorized)
	// A repair may expose a new dispute. Record it first. Otherwise
	// finish an incomplete repair under the same lease as its RPC proofs.
	if quarantined && reason == "" && c.incomplete == nil {
		if !authorized {
			c.incomplete = Permanent(errors.New("balance_quarantined"))
		} else {
			var late map[string]balanceProof
			if err := json.Unmarshal(conflict.LateExact, &late); err != nil {
				return StageResult{}, err
			}
			if !c.provesRepair(prior, conflict.DisputedAddresses, late) {
				c.incomplete = Permanent(errBalanceRepairIncomplete)
			}
		}
	}
	write := dbgen.NativeBalanceWriteMembersParams{ChainID: chain, BlockNumber: number, BlockHash: hash, Endpoint: c.endpoint}
	if (reason != "" || c.incomplete != nil) && len(c.exact) > 0 {
		// Even when the set fails, undisputed RPC answers prove individual
		// balances. Never grant membership, replace an immutable amount or
		// promote a disputed answer outside a successful explicit repair.
		proofs := make([]balanceMember, 0, len(c.exact))
		for _, address := range disputed.addresses {
			delete(c.exact, common.Address(address))
		}
		for _, address := range conflict.DisputedAddresses {
			delete(c.exact, common.Address(address))
		}
		for _, row := range prior {
			address := common.Address(row.Address)
			if row.RpcExact || c.exact[address] != row.Balance {
				delete(c.exact, address)
			}
		}
		for address, value := range c.exact {
			proofs = append(proofs, balanceMember{Address: hex.EncodeToString(address[:]), Balance: value, Exact: true})
		}
		if err := writeBalanceBatch(ctx, q, write, proofs); err != nil {
			return StageResult{}, err
		}
	}
	if reason != "" {
		details["outcome"] = balanceOutcomeConflict
		details["reason"] = reason
		if serving.JobGeneration > 0 {
			details["previous_generation"] = strconv.FormatInt(serving.JobGeneration, 10)
		}
		return StageResult{State: ResultFailed, Error: balanceIntegrityConflict, Details: details, balanceDisputes: disputed}, nil
	}
	if c.incomplete != nil {
		state := ResultFailed
		if failure, ok := errors.AsType[stageError](c.incomplete); ok && failure.kind == "unavailable" {
			state = ResultUnavailable
		}
		return stageFailureResult(state, c.incomplete), nil
	}
	if len(retire) > 0 {
		// Only the authorized transaction can retire invalidated, index-only
		// values. Audit, deletion, replacement and final lease CAS are atomic.
		count, err := q.NativeBalanceRetire(ctx, dbgen.NativeBalanceRetireParams{JobID: jobID, Generation: generation, ChainID: chain, BlockNumber: number, BlockHash: hash, Addresses: retire})
		if err != nil {
			return StageResult{}, err
		}
		if count != int64(len(retire)) {
			return StageResult{}, ErrStagePublicationConflict
		}
	}
	membership := generation
	if serving.Source == balanceSourceBAL && c.source == StateDiffStage.Name {
		details["outcome"] = balanceOutcomeVerified
		details["retained_source"] = balanceSourceBAL
		details["retained_generation"] = strconv.FormatInt(serving.JobGeneration, 10)
		membership = serving.JobGeneration
	}
	write.Generation = &membership
	for batch := range slices.Chunk(addresses, 256) {
		members := make([]balanceMember, 0, len(batch))
		for _, raw := range batch {
			address := common.Address(raw)
			_, exact := c.exact[address]
			if membership != generation && !exact {
				continue
			}
			value, member := c.observation(address)
			members = append(members, balanceMember{hex.EncodeToString(raw), value, exact, member})
		}
		if err := writeBalanceBatch(ctx, q, write, members); err != nil {
			return StageResult{}, err
		}
	}
	if quarantined {
		if err := q.NativeBalanceRestoreLateProof(ctx, jobID, generation); err != nil {
			return StageResult{}, err
		}
	}
	return StageResult{State: ResultComplete, Details: details}, nil
}

func (c balanceCandidate) provesRepair(prior []dbgen.NativeBalancePriorRow, disputed [][]byte, late map[string]balanceProof) bool {
	// Membership and RPC disagreements are independent. An omitted
	// member needs a pre-only account proved unchanged, even if it has
	// a valid exact observation. A bare omission proves nothing.
	for _, row := range prior {
		if row.Member {
			if value, _ := c.observation(common.Address(row.Address)); value == "" {
				return false
			}
		}
	}
	for _, raw := range disputed {
		address := common.Address(raw)
		value, member := c.observation(address)
		if !member && (value == "" || c.exact[address] != value) {
			return false
		}
	}
	for address, proof := range late {
		if value, _ := c.observation(common.HexToAddress(address)); value != proof.Balance {
			return false
		}
	}
	return true
}

func writeBalanceBatch(ctx context.Context, q *dbgen.Queries, write dbgen.NativeBalanceWriteMembersParams, members []balanceMember) error {
	if len(members) == 0 {
		return nil
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		return err
	}
	write.Members = encoded
	rows, err := q.NativeBalanceWriteMembers(ctx, write)
	if err != nil {
		return err
	}
	if rows != int64(len(members)) {
		return ErrStagePublicationConflict
	}
	return nil
}

// An exact answer confirming an unchanged pre-only account is an
// independent observation, but not evidence of a balance change. All
// other pending exact answers must agree with the candidate membership.
func (c balanceCandidate) observation(address common.Address) (string, bool) {
	if balance, member := c.values[address]; member {
		return balance, true
	}
	return c.deletions[address].before, false
}

// Equality needs both the complete prior membership and all candidate
// addresses. An unrelated exact observation is never a member on its own.
func (c balanceCandidate) compare(serving dbgen.NativeBalanceEffectiveRow, prior []dbgen.NativeBalancePriorRow, authorized bool) (string, balanceDisputes, [][]byte) {
	var retire [][]byte
	matched := 0
	reason := ""
	disputed := balanceDisputes{addresses: make([][]byte, 0), lateExact: make(map[string]balanceProof)}
	// Compare the submitted answers with independently computed end balances
	// before temporary inputs can be consumed. Keep the first exact proof if
	// there is one in the observation table already.
	incoming := make(map[common.Address]string)
	for address, exact := range c.exact {
		if value, _ := c.observation(address); value != exact {
			incoming[address] = exact
		}
	}
	for _, row := range prior {
		address := common.Address(row.Address)
		value, exists := c.observation(address)
		if row.Member && exists {
			matched++
		}
		exact, acquired := c.exact[address]
		// A previously cached short proof must also disappear from all
		// readers. Keep its immutable amount for conflict investigation.
		if row.RpcExact && c.credits.below(address, row.Balance) {
			disputed.addresses = append(disputed.addresses, row.Address)
			delete(incoming, address)
			continue
		}
		if !exists && !acquired {
			continue
		}
		// Known end balances can contradict an active member or an
		// independent proof even when another address remains unresolved.
		if c.incomplete != nil && (serving.JobGeneration == 0 || !row.Member) && !row.RpcExact {
			continue
		}
		if row.RpcExact {
			if value != row.Balance || acquired && exact != row.Balance {
				disputed.addresses = append(disputed.addresses, row.Address)
				delete(incoming, address)
			}
			continue
		}
		if value != row.Balance {
			if serving.JobGeneration == 0 && authorized {
				retire = append(retire, row.Address)
				continue
			}
			reason = "balance"
			if acquired && exact != row.Balance {
				incoming[address] = exact
			}
		}
	}
	for address, exact := range incoming {
		disputed.addresses = append(disputed.addresses, address.Bytes())
		disputed.lateExact[hex.EncodeToString(address[:])] = balanceProof{Balance: exact, Endpoint: c.endpoint}
	}
	if len(disputed.addresses) > 0 {
		slices.SortFunc(disputed.addresses, bytes.Compare)
		return "rpc_exact", disputed, nil
	}
	if c.incomplete == nil && serving.JobGeneration != 0 && (matched != len(c.values) || matched != int(serving.Addresses)) {
		return "membership", disputed, nil
	}
	return reason, disputed, retire
}
