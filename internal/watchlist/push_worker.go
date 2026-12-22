package watchlist

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/polling"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PushWorker struct {
	db      *pgxpool.Pool
	service *Service
	sender  PushSender
	observe func(string)
}

func NewPushWorker(db *pgxpool.Pool, chain uint64, sender PushSender, observe func(string)) (*PushWorker, error) {
	if db == nil || sender == nil {
		return nil, ErrInvalid
	}
	s, e := New(db, chain, PushOptions{})
	if e != nil {
		return nil, e
	}
	if observe == nil {
		observe = func(string) {}
	}
	return &PushWorker{db: db, service: s, sender: sender, observe: observe}, nil
}
func (*PushWorker) Name() string { return "browser-push" }
func (w *PushWorker) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if e := w.lead(ctx); e != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "browser push temporarily unavailable", "error_code", "browser_push_unavailable")
		}
		if err := polling.Delay(ctx, time.Second); err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (w *PushWorker) lead(parent context.Context) error {
	conn, e := w.db.Acquire(parent)
	if e != nil {
		return e
	}
	locked, e := dbgen.New(conn).PushLeaderLock(parent, w.service.chain)
	if e != nil {
		dbaccess.Discard(context.WithoutCancel(parent), conn)
		return e
	}
	if !locked {
		conn.Release()
		return nil
	}
	// Always close a lock-owning physical session; uncertain unlocks cannot leak.
	defer dbaccess.Discard(context.WithoutCancel(parent), conn)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	q := dbgen.New(w.db)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check, stop := context.WithTimeout(ctx, time.Second)
				e := conn.Conn().Ping(check)
				stop()
				if e != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone }()
	for ctx.Err() == nil {
		if e = q.PushCleanup(ctx); e != nil {
			return e
		}
		if e = q.ExportCleanup(ctx); e != nil {
			return e
		}
		if e = q.WatchActivate(ctx, w.service.numeric); e != nil {
			return e
		}
		if e = q.PushActivate(ctx, w.service.numeric); e != nil {
			return e
		}
		// Limit each turn and alternate inputs, including during catch-up.
		var advanced int64
		for _, token := range []bool{false, true} {
			n, err := q.PushScan(ctx, w.service.numeric, token)
			if err != nil {
				return err
			}
			advanced += n
		}
		sent, err := w.dispatch(ctx, q)
		if err != nil {
			return err
		}
		if advanced == 0 && !sent {
			if err = polling.Delay(ctx, time.Second); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func (w *PushWorker) dispatch(ctx context.Context, q *dbgen.Queries) (bool, error) {
	slots := make(chan struct{}, 8)
	var group sync.WaitGroup
	defer group.Wait()
	for i := range 128 {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		claim, err := q.PushClaim(ctx, w.service.numeric)
		if errors.Is(err, pgx.ErrNoRows) {
			return i > 0, nil
		}
		if err != nil {
			return false, err
		}
		if claim.Outcome == "cancelled" {
			<-slots
			w.observe("dropped")
			continue
		}
		group.Go(func() {
			defer func() { <-slots }()
			outcome := w.send(ctx, claim)
			if outcome != "unknown" {
				if _, err := q.PushFinish(ctx, outcome, claim.ID); err != nil {
					outcome = "unknown"
				}
			}
			if outcome == "expired" {
				_ = q.PushDeleteExpiredEndpoint(ctx, dbgen.PushDeleteExpiredEndpointParams{ID: claim.SubscriptionID, SessionID: claim.SessionID, P256dh: claim.P256dh, Auth: claim.Auth})
			}
			w.observe(outcome)
		})
	}
	return true, nil
}

func (w *PushWorker) send(parent context.Context, recipient dbgen.PushClaimRow) string {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	address := common.BytesToAddress(recipient.Address).Hex()
	activity, e := decodeActivity(recipient.Activity, address)
	if e != nil {
		return "failed"
	}
	label := recipient.Label
	if label == "" {
		label = address[:8] + "…" + address[len(address)-4:]
	}
	title, direction := "Watchlist activity", activity.Direction
	if recipient.Language == "zh" {
		title = "关注地址有新活动"
		switch direction {
		case "in":
			direction = "转入"
		case "out":
			direction = "转出"
		case "self":
			direction = "自转账"
		}
	}
	payload, e := json.Marshal(struct {
		Title   string `json:"title"`
		Body    string `json:"body"`
		Path    string `json:"path"`
		Tag     string `json:"tag"`
		Expires int64  `json:"expires"`
	}{title, label + " · " + activity.Kind + " · " + direction, "/tx/" + activity.TransactionHash, "etherview:" + strconv.FormatInt(recipient.ID, 10) + ":" + common.BytesToHash(recipient.BlockHash).Hex() + ":" + recipient.SourceKey, time.Now().Add(10 * time.Second).UnixMilli()})
	if e != nil {
		return "failed"
	}
	status, e := w.sender.Send(ctx, recipient.Endpoint, recipient.P256dh, recipient.Auth, payload)
	switch {
	case status == 404 || status == 410:
		return "expired"
	case e != nil:
		return "unknown"
	case status < 200 || status >= 300:
		return "failed"
	default:
		return "sent"
	}
}
