package enrich

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/chaininput"
	"github.com/islishude/etherview/internal/config"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	erc20BalanceOfSelector   = hexutil.Bytes{0x70, 0xa0, 0x82, 0x31}
	erc20TotalSupplySelector = hexutil.Bytes{0x18, 0x16, 0x0d, 0xdd}
	errHolderClaimLost       = errors.New("holder_claim_lost")
)

// HolderPublisher schedules one fixed, confirmed target per reviewed asset.
// A claim only covers one bounded page. The release survives process loss.
type HolderPublisher struct {
	DB                          dbaccess.Database
	ChainID                     uint64
	Rules                       []config.HolderRule
	LeaseDuration, PollInterval time.Duration
	Logger                      *slog.Logger
}

func (*HolderPublisher) Name() string { return "holder-releases" }

func (p *HolderPublisher) Run(ctx context.Context) error {
	if err := p.Register(ctx); err != nil {
		return err
	}
	// Bound cleanup independently of the number of configured assets.
	q := dbgen.New(p.DB)
	nextCleanup := time.Time{}
	// One bounded deletion per turn. Back off when idle, but let an
	// instance with no active rules continue draining retired work.
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		if !time.Now().Before(nextCleanup) {
			n, err := q.HolderCleanupFailed(ctx, dbaccess.NumericFromUint64(p.ChainID))
			if err != nil && p.Logger != nil && ctx.Err() == nil {
				p.Logger.WarnContext(ctx, "holder cleanup deferred", "error_code", "holder_cleanup_unavailable")
			}
			delay := time.Minute
			if err == nil && n > 0 {
				delay = 250 * time.Millisecond
			}
			nextCleanup = time.Now().Add(delay)
		}
		delay := time.Until(nextCleanup)
		if len(p.Rules) > 0 {
			worked, err := p.Step(ctx)
			if err == nil && worked {
				continue
			}
			if err != nil && ctx.Err() == nil && p.Logger != nil {
				p.Logger.WarnContext(ctx, "holder release deferred", "error_code", "holder_release_unavailable")
			}
			delay = min(delay, p.PollInterval)
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return nil
}

// Register atomically withdraws obsolete reviews before installing the
// configured set. Reordering accounts or restarting preserves valid releases.
func (p *HolderPublisher) Register(ctx context.Context) error {
	type rule struct {
		Token   string   `json:"token"`
		Code    string   `json:"code"`
		Review  string   `json:"review"`
		Initial []string `json:"initial"`
	}
	rules := make([]rule, 0, len(p.Rules))
	for _, r := range p.Rules {
		initial := make([]string, 0, len(r.InitialHolders))
		for _, a := range r.InitialHolders {
			initial = append(initial, hex.EncodeToString(a[:]))
		}
		slices.Sort(initial)
		rules = append(rules, rule{Token: hex.EncodeToString(r.Token[:]), Code: hex.EncodeToString(r.RuntimeCodeHash[:]), Review: r.Review, Initial: initial})
	}
	encoded, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	chain := dbaccess.NumericFromUint64(p.ChainID)
	return dbaccess.WithTransaction(ctx, p.DB, func(q *dbgen.Queries) error {
		if err := q.HolderLockRules(ctx, chain); err != nil {
			return err
		}
		if err := q.HolderRetireRules(ctx, chain, encoded); err != nil {
			return err
		}
		return q.HolderRegisterRules(ctx, chain, encoded)
	})
}

func (p *HolderPublisher) Step(ctx context.Context) (bool, error) {
	q := dbgen.New(p.DB)
	chain := dbaccess.NumericFromUint64(p.ChainID)
	if rule, err := q.HolderDueRule(ctx, chain, topicTransfer[:]); err == nil {
		// Admit under the same short fence as a Core correction. No scanning
		// or external work is part of this transaction.
		err = dbaccess.WithTransaction(ctx, p.DB, func(tx *dbgen.Queries) error {
			if err := tx.HolderLockRules(ctx, chain); err != nil {
				return err
			}
			if err := tx.StoreLegacyLockChainStatement1(ctx, new(strconv.FormatUint(p.ChainID, 10))); err != nil {
				return err
			}
			_, err := tx.HolderStart(ctx, rule.ID, rule.PreviousID)
			return err
		})
		if err != nil {
			return false, err
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	task, err := q.HolderClaim(ctx, p.LeaseDuration.Milliseconds(), chain)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = dbaccess.WithTransaction(ctx, p.DB, func(tx *dbgen.Queries) error {
		if task.State == "scan" {
			n, err := tx.HolderScan(ctx, task.ID, task.ClaimToken, topicTransfer[:])
			if err := checkHolderClaim(n, err); err != nil {
				return err
			}
		} else if err := p.balancePage(ctx, tx, task); err != nil {
			return err
		}
		// Publishing retires the page's inputs. That cleanup can wait beyond
		// the original claim even after HolderPublish clears its token.
		return dbaccess.CheckPublicationDeadline(ctx, tx, task.DueAt, errHolderClaimLost)
	})
	return true, err
}

func checkHolderClaim(n int64, err error) error {
	if err == nil && n == 0 {
		return errHolderClaimLost
	}
	return err
}

// The ordered request keys identify code, supply and each balance in the
// page. Only the Sync role issues RPC requests, after the page commits.
func holderInputs(token common.Address, addresses [][]byte) ([][]byte, error) {
	requests := make([][]byte, 2+len(addresses))
	for i := range requests {
		r := chaininput.Request{Kind: "call", Address: token}
		switch i {
		case 0:
			r.Kind = "code"
		case 1:
			r.Data = erc20TotalSupplySelector
		default:
			r.Data = make(hexutil.Bytes, 36)
			copy(r.Data, erc20BalanceOfSelector)
			copy(r.Data[16:], addresses[i-2])
		}
		key, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		requests[i] = key
	}
	return requests, nil
}

func (p *HolderPublisher) balancePage(ctx context.Context, q *dbgen.Queries, task dbgen.HolderClaimRow) error {
	group, err := q.HolderStateInputGroup(ctx, task.ID, task.ClaimToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return errHolderClaimLost
	}
	if err != nil {
		return err
	}
	addresses, err := q.HolderPendingBalances(ctx, task.ID)
	if err != nil {
		return err
	}
	keys, err := holderInputs(common.BytesToAddress(task.TokenAddress), addresses)
	if err != nil {
		return err
	}
	rows, err := q.HolderPageInputs(ctx, group, keys)
	if err != nil {
		return err
	}
	release := func(failure string) error {
		return checkHolderClaim(q.HolderReleaseClaim(ctx, dbgen.HolderReleaseClaimParams{
			Failure: failure, DelayMs: p.PollInterval.Milliseconds(), ReleaseID: task.ID, ClaimToken: task.ClaimToken,
		}))
	}
	for i, row := range rows {
		switch row.Outcome {
		case "":
			return release("")
		case "ready":
			if i == 0 {
				if len(row.Result) == 0 || !bytes.Equal(crypto.Keccak256(row.Result), task.CodeHash) {
					return release("holder_code_mismatch")
				}
			} else if len(row.Result) != 32 {
				return release("holder_state_invalid")
			}
		case "reverted":
			return release("holder_state_invalid")
		default:
			return release("holder_state_unavailable")
		}
	}
	endpoint, err := q.StateInputEndpoint(ctx, group)
	if err != nil {
		return err
	}
	// A replacement endpoint may finish the new group before any of its
	// responses pinned it. Keep discovery, but never mix the old balances.
	if task.Endpoint != nil && *task.Endpoint != endpoint {
		return release("holder_endpoint_changed")
	}
	supply := new(big.Int).SetBytes(rows[1].Result)
	if task.TotalSupply != "" && task.TotalSupply != supply.String() {
		return release("holder_supply_conflict")
	}
	amounts := make([]pgtype.Numeric, len(addresses))
	for i := range addresses {
		amounts[i] = pgtype.Numeric{Int: new(big.Int).SetBytes(rows[i+2].Result), Valid: true}
	}
	err = checkHolderClaim(q.HolderWritePage(ctx, dbgen.HolderWritePageParams{
		ReleaseID: task.ID, ClaimToken: task.ClaimToken, Addresses: addresses, Amounts: amounts, Endpoint: endpoint,
		TotalSupply: pgtype.Numeric{Int: supply, Valid: true},
	}))
	if err != nil {
		return err
	}
	state, err := q.HolderPublish(ctx, task.ID, task.ClaimToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return errHolderClaimLost
	}
	if err != nil || state != "balances" {
		return err
	}
	return q.HolderForgetPage(ctx, group, keys[2:])
}
