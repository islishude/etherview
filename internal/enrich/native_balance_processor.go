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
	source                    string
	values                    map[common.Address]string
	exact                     map[common.Address]bool
	endpoint                  string
	diffJobID, diffGeneration int64
}

type balanceMember struct {
	Address string `json:"address"`
	Balance string `json:"balance"`
	Exact   bool   `json:"exact"`
}

func (p *PostgresNativeBalanceProcessor) candidate(ctx context.Context, job Job, block *types.Block, chain, number pgtype.Numeric) (balanceCandidate, error) {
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
			return balanceCandidate{source: "bal", values: values}, nil
		case "pending":
			return balanceCandidate{}, errInputPending
		case "unavailable":
			// A pruned body can be reconstructed from this block's own evidence.
		default:
			return balanceCandidate{}, Permanent(ethrpc.ErrBALInvalid)
		}
	}
	return p.fallbackBalances(ctx, job, block)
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
		c, err = p.candidate(ctx, job, bundle.Block, chain, number)
		if err != nil {
			return StageResult{}, err
		}
	}
	return runStageTransaction(ctx, p.db, job, func(ctx context.Context, tx pgx.Tx) (StageResult, error) {
		if job.BlockNumber == 0 {
			return StageResult{State: ResultComplete, Details: map[string]string{"outcome": "genesis"}}, nil
		}
		q := dbgen.New(tx)
		_, err := q.NativeBalanceLockPublication(ctx, chain, number, job.BlockHash[:])
		if errors.Is(err, pgx.ErrNoRows) || !canonical && err == nil {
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
	details := map[string]string{"outcome": "indexed", "source": c.source, "addresses": strconv.Itoa(len(c.values))}
	if c.source == "state_diff" {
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
	slices.SortFunc(addresses, bytes.Compare)
	prior, err := q.NativeBalancePrior(ctx, dbgen.NativeBalancePriorParams{ChainID: chain, BlockNumber: number, BlockHash: hash, Generation: serving.JobGeneration, Addresses: addresses})
	if err != nil {
		return StageResult{}, err
	}
	conflict, err := q.NativeBalanceConflict(ctx, chain, number, hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return StageResult{}, err
	}
	quarantined := err == nil
	authorized := quarantined && conflict.RepairGeneration == generation
	reason, disputed, retire := c.compare(serving, prior)
	jobID, _, err := durableJobGeneration(job)
	if err != nil {
		return StageResult{}, err
	}
	if len(retire) > 0 && reason == "" && !quarantined {
		authorized, err = q.NativeBalanceExplicitRepair(ctx, jobID, generation)
		if err != nil {
			return StageResult{}, err
		}
		if !authorized {
			reason = "balance"
		}
	}
	if reason != "" {
		details["outcome"] = "integrity_conflict"
		details["reason"] = reason
		if serving.JobGeneration > 0 {
			details["previous_generation"] = strconv.FormatInt(serving.JobGeneration, 10)
		}
		return StageResult{State: ResultFailed, Error: "balance_integrity_conflict", Details: details, balanceDisputes: disputed}, nil
	}
	// A candidate that cannot restore the block can still contradict
	// another exact baseline. Quarantine all new disputes before deciding
	// whether this generation is authorized and complete enough to repair.
	if quarantined {
		if !authorized {
			return StageResult{}, Permanent(errors.New("balance_quarantined"))
		}
		for _, address := range conflict.DisputedAddresses {
			if _, ok := c.values[common.BytesToAddress(address)]; !ok {
				return StageResult{}, Permanent(errors.New("balance_repair_incomplete"))
			}
		}
		var late map[string]struct{ Balance string }
		if err := json.Unmarshal(conflict.LateExact, &late); err != nil {
			return StageResult{}, err
		}
		for address, proof := range late {
			if c.values[common.HexToAddress(address)] != proof.Balance {
				return StageResult{}, Permanent(errors.New("balance_repair_incomplete"))
			}
		}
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
	if serving.Source == "bal" && c.source == "state_diff" {
		details["outcome"] = "verified_existing"
		details["retained_source"] = "bal"
		details["retained_generation"] = strconv.FormatInt(serving.JobGeneration, 10)
		membership = serving.JobGeneration
	}
	for batch := range slices.Chunk(addresses, 256) {
		members := make([]balanceMember, 0, len(batch))
		for _, raw := range batch {
			address := common.Address(raw)
			if membership != generation && !c.exact[address] {
				continue
			}
			members = append(members, balanceMember{hex.EncodeToString(raw), c.values[address], c.exact[address]})
		}
		if len(members) == 0 {
			continue
		}
		encoded, err := json.Marshal(members)
		if err != nil {
			return StageResult{}, err
		}
		rows, err := q.NativeBalanceWriteMembers(ctx, dbgen.NativeBalanceWriteMembersParams{ChainID: chain, BlockNumber: number, BlockHash: hash, Generation: membership, Endpoint: c.endpoint, Members: encoded})
		if err != nil {
			return StageResult{}, err
		}
		if rows != int64(len(members)) {
			return StageResult{}, ErrStagePublicationConflict
		}
	}
	if quarantined {
		if err := q.NativeBalanceRestoreLateProof(ctx, jobID, generation); err != nil {
			return StageResult{}, err
		}
	}
	return StageResult{State: ResultComplete, Details: details}, nil
}

// Equality needs both the complete prior membership and all candidate
// addresses. An unrelated exact observation is never a member on its own.
func (c balanceCandidate) compare(serving dbgen.NativeBalanceEffectiveRow, prior []dbgen.NativeBalancePriorRow) (string, [][]byte, [][]byte) {
	var retire [][]byte
	matched := 0
	reason := ""
	disputed := make([][]byte, 0)
	for _, row := range prior {
		value, exists := c.values[common.Address(row.Address)]
		if row.Member && exists {
			matched++
		}
		if exists && value != row.Balance {
			if !row.Member && !row.RpcExact && serving.JobGeneration == 0 {
				retire = append(retire, row.Address)
				continue
			}
			reason = "balance"
			if row.RpcExact {
				disputed = append(disputed, row.Address)
			}
		}
	}
	if len(disputed) > 0 {
		return "rpc_exact", disputed, nil
	}
	if serving.JobGeneration != 0 && (matched != len(c.values) || matched != int(serving.Addresses)) {
		return "membership", disputed, nil
	}
	return reason, disputed, retire
}
