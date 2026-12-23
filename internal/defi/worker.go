package defi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/chaininput"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/deficontract"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type Worker struct {
	DB       dbaccess.Database
	Pool     *ethrpc.Pool
	Manifest Manifest
	Logger   *slog.Logger
}

func (*Worker) Name() string { return "defi-index" }
func (w *Worker) Run(ctx context.Context) error {
	if w.DB == nil || w.Manifest.Validate() != nil {
		return deficontract.ErrInput
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			for _, d := range w.Manifest.Deployments {
				step, cancel := context.WithTimeout(ctx, 40*time.Second)
				e := w.Step(step, d)
				cancel()
				if e != nil && ctx.Err() == nil && w.Logger != nil {
					w.Logger.Warn("DeFi step unavailable", "deployment", d.ID, "code", failureCode(e))
				}
			}
			timer.Reset(time.Second)
		}
	}
}
func numeric(s string) pgtype.Numeric          { var n pgtype.Numeric; _ = n.Scan(s); return n }
func sourceID(m Manifest, d Deployment) string { return m.Digest() + ":" + d.ID }
func failureCode(e error) string {
	if errors.Is(e, deficontract.ErrUnsupported) {
		return "unsupported"
	}
	if errors.Is(e, deficontract.ErrIntegrity) {
		return "integrity"
	}
	return "unavailable"
}
func (w *Worker) Step(ctx context.Context, d Deployment) (resultErr error) {
	q := dbgen.New(w.DB)
	source := sourceID(w.Manifest, d)
	chain := numeric(w.Manifest.ChainID)
	if e := q.RegisterDeFiSource(ctx, dbgen.RegisterDeFiSourceParams{ID: source, ChainID: chain, Deployment: d.ID, Protocol: string(d.Protocol), ManifestDigest: w.Manifest.Digest()}); e != nil {
		return e
	}
	lease := uuid.NewString()
	if _, e := q.ClaimDeFiSource(ctx, &lease, source); e != nil {
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		return e
	}
	defer func() {
		if resultErr == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if !errors.Is(resultErr, chaininput.ErrPending) && !errors.Is(ctx.Err(), context.Canceled) {
			_, _ = q.FailDeFiSource(cleanup, failureCode(resultErr), source, &lease)
			return
		}
		_, _ = q.ReleaseDeFiSource(cleanup, 1, source, &lease)
	}()
	run, e := q.ActiveDeFiRun(ctx, source)
	if errors.Is(e, pgx.ErrNoRows) {
		err := w.startRun(ctx, d, source, lease, chain)
		// Yield a contested deployment or target to Core. The transaction
		// rolled back, so release in a fresh statement without a protocol failure.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "55P03" {
			return releaseSource(ctx, q, source, lease, 1)
		}
		return err
	}
	if e != nil {
		return e
	}
	attachment, e := q.DeFiCanonicalBlock(ctx, chain, run.BlockNumber, run.BlockHash)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && attachment != run.Attachment {
		return dbaccess.WithTransaction(ctx, w.DB, func(tx *dbgen.Queries) error {
			if _, e := tx.FenceDeFiSource(ctx, source, &lease); e != nil {
				return e
			}
			if err := tx.InvalidateDeFiRun(ctx, run.ID); err != nil {
				return err
			}
			return releaseSource(ctx, tx, source, lease, 1)
		})
	}
	if e != nil {
		return e
	}
	state := &State{Hash: common.BytesToHash(run.BlockHash), cache: make(map[string][]byte)}
	var inputs *chaininput.Session
	if w.Pool != nil {
		endpoint, err := w.Pool.Acquire(ethrpc.PurposeState)
		if err != nil {
			return deficontract.ErrUnavailable
		}
		state.RPC = endpoint
	} else {
		inputs, e = chaininput.Open(ctx, w.DB, chain, run.BlockNumber, state.Hash, source)
		if e != nil {
			return e
		}
		state.RPC = inputs
		defer func() {
			if err := inputs.Err(); err != nil && (!errors.Is(err, chaininput.ErrPending) || resultErr == nil || errors.Is(resultErr, deficontract.ErrUnavailable)) {
				resultErr = err
			}
		}()
	}
	if e = state.Verify(ctx, d); e != nil {
		return e
	}
	return w.advanceRun(ctx, d, source, lease, chain, run, state, inputs)
}

func (w *Worker) advanceRun(ctx context.Context, d Deployment, source, lease string, chain pgtype.Numeric, run dbgen.DefiRun, state *State, inputs *chaininput.Session) error {
	q := dbgen.New(w.DB)
	var e error
	advance := dbgen.AdvanceDeFiRunParams{ID: run.ID, State: run.State, InstrumentOffset: run.InstrumentOffset, ScanNumber: run.ScanNumber, ScanIndex: run.ScanIndex, AfterCandidate: run.AfterCandidate}
	var instruments []Instrument
	var candidates []Candidate
	var positions []deficontract.Position
	var pending []string
	switch run.State {
	case "seed_instruments":
		after := common.Address{}
		if run.AfterCandidate != "" {
			after = common.HexToAddress(run.AfterCandidate)
		}
		rows, err := q.ListDeFiSeedInstruments(ctx, *run.PreviousRun, after[:])
		e = err
		if e == nil {
			for _, row := range rows[:min(len(rows), 200)] {
				a := common.BytesToAddress(row.Address)
				instruments = append(instruments, Instrument{Address: a, Pool: common.BytesToAddress(row.Pool), Kind: row.Kind})
				advance.AfterCandidate = a.Hex()
			}
			if len(rows) <= 200 {
				advance.State = "instruments"
				advance.AfterCandidate = ""
			}
		}
	case "seed_candidates":
		rows, err := q.ListDeFiSeedCandidates(ctx, *run.PreviousRun, run.AfterCandidate, run.ID)
		e = err
		if e == nil {
			for _, row := range rows[:min(len(rows), 200)] {
				var c Candidate
				if json.Unmarshal(row.Candidate, &c) != nil {
					return deficontract.ErrIntegrity
				}
				candidates = append(candidates, c)
				advance.AfterCandidate = row.Key
			}
			if len(rows) <= 200 {
				advance.State = "candidates"
				advance.AfterCandidate = ""
			}
		}
	case "instruments":
		var next uint64
		var done bool
		instruments, next, done, e = Instruments(ctx, state, d, uint64(run.InstrumentOffset))
		advance.InstrumentOffset = int64(next)
		if done {
			advance.State = "candidates"
			if run.PreviousRun != nil {
				advance.State = "seed_candidates"
			}
		}
	case "candidates":
		logs, err := q.ListDeFiCandidateLogs(ctx, dbgen.ListDeFiCandidateLogsParams{RunID: run.ID, ChainID: chain, StartBlock: run.CoverageStart, EndBlock: run.BlockNumber, AfterNumber: run.ScanNumber, AfterIndex: run.ScanIndex, TransferTopic: transferTopic[:]})
		e = err
		if e == nil {
			for _, row := range logs[:min(len(logs), 200)] {
				found, log, err := Candidates(row.Raw, row.Kind, common.BytesToAddress(row.Pool))
				if err != nil {
					e = err
					break
				}
				candidates = append(candidates, found...)
				advance.ScanNumber = dbaccess.NumericFromUint64(log.BlockNumber)
				advance.ScanIndex = int64(log.Index)
			}
			if len(logs) <= 200 {
				advance.State = "observations"
			}
		}
	case "observations":
		rows, err := q.ListDeFiCandidates(ctx, run.ID)
		e = err
		text, err := dbaccess.NumericText(run.BlockNumber)
		if err != nil {
			return err
		}
		if e == nil {
			for _, row := range rows[:min(len(rows), 10)] {
				if !hasStepBudget(ctx) {
					if len(positions)+len(pending) == 0 {
						return deficontract.ErrUnavailable
					}
					break
				}
				var candidate Candidate
				if json.Unmarshal(row.Candidate, &candidate) != nil {
					return deficontract.ErrIntegrity
				}
				p, err := observeCandidate(ctx, state, inputs, d, candidate, row.Settlement, text.String)
				if errors.Is(err, chaininput.ErrPending) {
					pending = append(pending, row.Key)
					continue
				}
				if err != nil {
					return err
				}
				positions = append(positions, p)
			}
			if len(rows) <= 10 && len(positions) == len(rows) {
				advance.State = "complete"
			}
		}
	default:
		return deficontract.ErrIntegrity
	}
	if e != nil {
		return e
	}
	for _, item := range instruments {
		if item.FailureCode != "" {
			advance.FailureCode = "partial"
		}
	}
	if inputs != nil && inputs.Err() != nil {
		return inputs.Err()
	}
	return w.publishBatch(ctx, d, source, lease, chain, run, workBatch{advance, instruments, candidates, positions, pending})
}

type workBatch struct {
	advance     dbgen.AdvanceDeFiRunParams
	instruments []Instrument
	candidates  []Candidate
	positions   []deficontract.Position
	pending     []string
}

func (w *Worker) publishBatch(ctx context.Context, d Deployment, source, lease string, chain pgtype.Numeric, run dbgen.DefiRun, batch workBatch) error {
	advance, instruments, candidates, positions := batch.advance, batch.instruments, batch.candidates, batch.positions
	return dbaccess.WithTransaction(ctx, w.DB, func(tx *dbgen.Queries) error {
		current, e := tx.DeFiCanonicalBlock(ctx, chain, run.BlockNumber, run.BlockHash)
		if e != nil || current != run.Attachment {
			return deficontract.ErrUnavailable
		}
		if _, e = tx.FenceDeFiSource(ctx, source, &lease); e != nil {
			return e
		}
		for _, i := range instruments {
			if e = tx.InsertDeFiInstrument(ctx, dbgen.InsertDeFiInstrumentParams{RunID: run.ID, Address: i.Address[:], Pool: i.Pool[:], Kind: i.Kind}); e != nil {
				return e
			}
		}
		for _, c := range candidates {
			raw, err := json.Marshal(c)
			if err != nil {
				return err
			}
			if e = tx.InsertDeFiCandidate(ctx, dbgen.InsertDeFiCandidateParams{RunID: run.ID, Key: c.Key(), Owner: c.Owner[:], Candidate: raw}); e != nil {
				return e
			}
		}
		if len(batch.pending) != 0 {
			if err := tx.DeferDeFiCandidates(ctx, run.ID, batch.pending); err != nil {
				return err
			}
		}
		for _, p := range positions {
			if p.State == "claimed" && p.Protocol == deficontract.Lido {
				if err := recordWithdrawalClaim(ctx, tx, chain, run, &p); err != nil {
					return err
				}
			}
			raw, err := json.Marshal(p)
			if err != nil {
				return err
			}
			owner := common.HexToAddress(p.Owner)
			if e = tx.InsertDeFiObservation(ctx, dbgen.InsertDeFiObservationParams{RunID: run.ID, Key: p.ID, Owner: owner[:], State: p.State, Position: raw}); e != nil {
				return e
			}
		}
		changed, e := tx.AdvanceDeFiRun(ctx, advance)
		if e != nil {
			return e
		}
		if changed != 1 {
			return deficontract.ErrUnavailable
		}
		if e = tx.ClearDeFiSourceFailure(ctx, source, &lease); e != nil {
			return e
		}
		if advance.State == "complete" || len(positions) > 0 || run.State == "candidates" && advance.State == "observations" {
			text, err := dbaccess.NumericText(run.BlockNumber)
			if err != nil {
				return err
			}
			if err = tx.EmitDeFiPublication(ctx, chain, d.ID, text.String); err != nil {
				return err
			}
		}
		if advance.State == "complete" {
			return releaseSource(ctx, tx, source, lease, 60)
		}
		return releaseSource(ctx, tx, source, lease, 1)
	})
}

// Check the still-live claim after all writes, including the publication event.
// A lease that expired during the transaction rolls back the entire batch.
func releaseSource(ctx context.Context, tx *dbgen.Queries, source, lease string, delay int32) error {
	changed, err := tx.ReleaseDeFiSource(ctx, delay, source, &lease)
	if err != nil {
		return err
	}
	if changed != 1 {
		return deficontract.ErrUnavailable
	}
	return nil
}

// A paid request is final. The batch has already verified the queue
// code at this hash. Recheck metadata and the unique receipt separately.
func observeCandidate(ctx context.Context, state *State, inputs *chaininput.Session, d Deployment, candidate Candidate, settlement []byte, height string) (deficontract.Position, error) {
	point := State{RPC: state.RPC, Hash: state.Hash, cache: state.cache}
	var probe *chaininput.Session
	if inputs != nil {
		probe = inputs.ForObservation()
		point.RPC = probe
	}
	sub, cancel := context.WithTimeout(ctx, 3*time.Second)
	var p deficontract.Position
	var err error
	if len(settlement) != 0 {
		p, err = settledWithdrawal(d, candidate, settlement, state.Hash, height)
		if err != nil {
			cancel()
			return p, err
		}
		point.displayMetadata(sub, &p)
	} else {
		p, err = Observe(sub, &point, d, candidate, height)
	}
	cancel()
	if probe != nil && probe.Err() != nil {
		return p, probe.Err()
	}
	if err != nil {
		p.Assets = []deficontract.Asset{}
		p.Debts = []deficontract.Asset{}
		p.Claimable = []deficontract.Asset{}
		p.UnsettledFees = []deficontract.Asset{}
		p.RequestedAsset = nil
		p.Claim = nil
		p.ReceiptAmount = ""
		p.ReceiptAsset = nil
		p.Liquidity = ""
		p.Range = nil
		p.State = "unavailable"
		if errors.Is(err, deficontract.ErrUnsupported) {
			p.State = "unsupported"
		}
		p.Limitations = append(p.Limitations, failureCode(err))
	}

	return p, nil
}

func settledWithdrawal(d Deployment, c Candidate, raw []byte, hash common.Hash, height string) (deficontract.Position, error) {
	var p deficontract.Position
	if json.Unmarshal(raw, &p) != nil || d.Protocol != deficontract.Lido || p.ID != c.Key() || p.Deployment != d.ID || c.Contract != d.Address("withdrawal_queue") {
		return deficontract.Position{}, deficontract.ErrIntegrity
	}
	p.BlockHash, p.BlockNumber = hash.Hex(), height
	p.Claim = nil
	return p, nil
}

var claimTopic = crypto.Keccak256Hash([]byte("WithdrawalClaimed(uint256,address,address,uint256)"))

func recordWithdrawalClaim(ctx context.Context, q *dbgen.Queries, chain pgtype.Numeric, run dbgen.DefiRun, p *deficontract.Position) error {
	id, err := tokenID(p.TokenID)
	if err != nil {
		return err
	}
	rows, err := q.DeFiWithdrawalClaim(ctx, dbgen.DeFiWithdrawalClaimParams{ChainID: chain, StartBlock: run.CoverageStart, EndBlock: run.BlockNumber, Queue: common.HexToAddress(p.Contract).Bytes(), Signature: claimTopic[:], Request: uintWord(id), Owner: addrWord(common.HexToAddress(p.Owner))})
	if err != nil {
		return err
	}
	if len(rows) == 1 {
		r := rows[0]
		receiver, err := addressWord(r.Topic3, 0)
		amount, decodeErr := hexutil.Decode(r.Amount)
		if err == nil && receiver != (common.Address{}) && decodeErr == nil && len(amount) == 32 {
			p.Claim = &deficontract.WithdrawalClaim{Receiver: receiver.Hex(), AmountWei: common.BytesToHash(amount).Big().String(), TransactionHash: common.BytesToHash(r.TxHash).Hex(), BlockHash: common.BytesToHash(r.BlockHash).Hex(), LogIndex: strconv.FormatInt(r.LogIndex, 10)}
			return nil
		}
	}
	p.Limitations = append(p.Limitations, "withdrawal_receipt_unavailable")
	return nil
}

func (w *Worker) startRun(ctx context.Context, d Deployment, source, lease string, chain pgtype.Numeric) error {
	return dbaccess.WithTransaction(ctx, w.DB, func(q *dbgen.Queries) error {
		block, e := q.LatestDeFiBlock(ctx, dbgen.LatestDeFiBlockParams{
			GenesisHash: w.Manifest.Genesis[:], ChainID: chain, StartBlock: dbaccess.NumericFromUint64(d.Start),
			SourceID: source, ManifestDigest: w.Manifest.Digest(),
		})
		if errors.Is(e, pgx.ErrNoRows) {
			// Core history may still be synchronizing. This is not an adapter failure.
			return releaseSource(ctx, q, source, lease, 30)
		}
		if e != nil {
			return e
		}
		if !bytes.Equal(block.StartHash, d.StartHash[:]) {
			return deficontract.ErrUnsupported
		}
		input := dbgen.InsertDeFiRunParams{ID: uuid.NewString(), SourceID: source, BlockNumber: numeric(block.Number), BlockHash: block.BlockHash, Attachment: block.Attachment, CoverageStart: dbaccess.NumericFromUint64(d.Start), ScanNumber: dbaccess.NumericFromUint64(d.Start), ScanIndex: -1, State: "instruments"}
		previous, err := q.LastDeFiRun(ctx, source)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			if bytes.Equal(previous.BlockHash, block.BlockHash) {
				attempts, err := q.CountDeFiBlockPublications(ctx, source, block.BlockHash, block.Attachment)
				if err != nil {
					return err
				}
				// A temporary per-position RPC failure must recover even when Core's
				// head is stationary. Each repair is a new immutable publication.
				if !previous.Partial || attempts >= 5 {
					return releaseSource(ctx, q, source, lease, 60)
				}
			}
			input.PreviousRun = &previous.ID
			input.ScanNumber = previous.BlockNumber
			input.ScanIndex = math.MaxInt64
			if d.Protocol == deficontract.Curve {
				input.ScanNumber = dbaccess.NumericFromUint64(d.Start)
				input.ScanIndex = -1
			}
			if d.Protocol == deficontract.UniswapV2 {
				input.State = "seed_instruments"
				input.InstrumentOffset = previous.InstrumentOffset
			}
		}
		if _, e := q.FenceDeFiSource(ctx, source, &lease); e != nil {
			return e
		}
		if err := q.InsertDeFiRun(ctx, input); err != nil {
			return err
		}
		return releaseSource(ctx, q, source, lease, 1)
	})
}

// Reserve time for the lease-fenced transaction after external RPC work.
func hasStepBudget(ctx context.Context) bool {
	deadline, bounded := ctx.Deadline()
	return !bounded || time.Until(deadline) >= 5*time.Second
}
