package syncer

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/jackc/pgx/v5"
)

type pollProbe struct {
	dbaccess.Database
	attempts []time.Time
}

func (p *pollProbe) QueryRow(context.Context, string, ...any) pgx.Row {
	p.attempts = append(p.attempts, time.Now())
	return p
}

func (p *pollProbe) Scan(...any) error {
	if len(p.attempts) == 1 {
		return pgx.ErrNoRows
	}
	return errors.New("private storage error")
}

func TestCollectorPollsUntilCancelled(t *testing.T) {
	for _, name := range []string{"bal", "beacon", "stage"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var db pollProbe
				var logs bytes.Buffer
				logger := slog.New(slog.NewTextHandler(&logs, nil))
				var run func(context.Context) error
				var code string
				switch name {
				case "bal":
					run = (&BALCollector{DB: &db, ChainID: "1", PollInterval: time.Minute, Logger: logger}).Run
					code = "bal_acquisition_unavailable"
				case "beacon":
					run = (&BeaconCollector{DB: &db, ChainID: 1, PollInterval: time.Minute, Logger: logger}).Run
					code = "beacon_acquisition_unavailable"
				case "stage":
					run = (&StateInputCollector{DB: &db, ChainID: "1", PollInterval: time.Minute, Logger: logger}).Run
					code = "stage_input_unavailable"
				}
				start := time.Now()
				done := make(chan error, 1)
				go func() { done <- run(ctx) }()
				synctest.Wait()
				time.Sleep(time.Minute)
				synctest.Wait()
				cancel()
				if err := <-done; err != nil || len(db.attempts) != 2 || !db.attempts[0].Equal(start) || !db.attempts[1].Equal(start.Add(time.Minute)) ||
					strings.Count(logs.String(), "error_code=") != 1 || !strings.Contains(logs.String(), "error_code="+code) || strings.Contains(logs.String(), "private storage error") {
					t.Fatalf("failed poll: attempts=%v logs=%s err=%v", db.attempts, &logs, err)
				}
			})
		})
	}
}
