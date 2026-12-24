//go:build integration

package integration_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/watchlist"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pushRecorder struct {
	stop     func()
	onSend   func(context.Context) error
	mu       sync.Mutex
	payloads [][]byte
	status   int
}

func (s *pushRecorder) Send(ctx context.Context, _, _, _ string, payload []byte) (int, error) {
	if s.onSend != nil {
		if err := s.onSend(ctx); err != nil {
			return 0, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payloads = append(s.payloads, append([]byte(nil), payload...))
	return s.status, nil
}
func (s *pushRecorder) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.payloads) }
func watchTestDevice(t *testing.T, db *pgxpool.Pool, user string) string {
	t.Helper()
	session := watchTestSession(t, db, user)
	key, e := ecdh.P256().GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	service, e := watchlist.New(db, 1, watchlist.PushOptions{Enabled: true, PublicKey: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())})
	if e != nil {
		t.Fatal(e)
	}
	_, e = service.SavePushSubscription(t.Context(), user, session, gen.PushSubscriptionInput{Endpoint: "https://push.example/" + session, P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), Auth: base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("a", 16))), Language: "en"})
	if e != nil {
		t.Fatal(e)
	}
	return session
}

func startPushWorker(t *testing.T, db *pgxpool.Pool, user string) *pushRecorder {
	t.Helper()
	watchTestDevice(t, db, user)
	sender := &pushRecorder{status: 201}
	runPushWorker(t, db, sender)
	return sender
}
func runPushWorker(t *testing.T, db *pgxpool.Pool, sender *pushRecorder) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	worker, e := watchlist.NewPushWorker(db, 1, sender, nil)
	if e != nil {
		t.Fatal(e)
	}
	go func() { defer close(done); _ = worker.Run(ctx) }()
	sender.stop = func() { cancel(); <-done }
	t.Cleanup(sender.stop)
	// The worker owns this physical connection until it stops.
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, e := db.Acquire(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		var locked bool
		e = conn.QueryRow(t.Context(), `SELECT pg_try_advisory_lock(hashtext('etherview:browser-push'),hashtext('1'))`).Scan(&locked)
		if locked {
			_, _ = conn.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtext('etherview:browser-push'),hashtext('1'))`)
		}
		conn.Release()
		if e != nil {
			t.Fatal(e)
		}
		if !locked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("push worker did not acquire leader lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func waitPushCount(t *testing.T, s *pushRecorder, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if s.count() == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("push deliveries=%d want=%d", s.count(), want)
}
func assertPushQuiet(t *testing.T, s *pushRecorder, want int) {
	t.Helper()
	time.Sleep(2200 * time.Millisecond)
	if s.count() != want {
		t.Fatalf("unexpected repeated push: %d want %d", s.count(), want)
	}
}

func watchTestSession(t *testing.T, db *pgxpool.Pool, user string) string {
	t.Helper()
	id := uuid.NewString()
	execFixture(t, t.Context(), db, `INSERT INTO user_sessions(id,user_id,token_digest,csrf_digest,created_at,expires_at,last_used_at)
    VALUES($1,$2,$3,$4,now(),now()+interval '1 hour',now())`, id, user, []byte(strings.ReplaceAll(id, "-", "")), []byte(strings.Repeat("c", 32)))
	return id
}

func watchRepository(t *testing.T, db *pgxpool.Pool) (*store.PostgresRepository, error) {
	t.Helper()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		return nil, err
	}
	if err = repo.ConfigureIndex(t.Context(), "1", 0); err != nil {
		return nil, err
	}
	ready := make(chan *store.PostgresRepository)
	done := make(chan error, 1)
	go func() {
		_, err := repo.WithChainWriter(t.Context(), "1", time.Minute, func(ctx context.Context, w store.Repository) error {
			ready <- w.(*store.PostgresRepository)
			<-ctx.Done()
			return nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("watch writer unavailable: %v", err)
	case w := <-ready:
		t.Cleanup(func() {
			if err := <-done; err != nil && !errors.Is(err, store.ErrWriterLost) {
				t.Error(err)
			}
		})
		return w, nil
	}
	return nil, err
}

func watchLive(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	execFixture(t, t.Context(), db, `INSERT INTO sync_runtime_status(chain_id,writer_term,indexed_hash,latest_number,indexed_number,highest_covered_number,ready,last_poll_at)
    SELECT r.chain_id,w.term,c.block_hash,range_end,range_end,range_end,true,now()
    FROM core_coverage_ranges r JOIN chain_writers w USING(chain_id)
    JOIN canonical_blocks c ON c.chain_id=r.chain_id AND c.number=r.range_end WHERE r.chain_id=1
    ON CONFLICT(chain_id) DO UPDATE SET latest_number=EXCLUDED.latest_number,indexed_number=EXCLUDED.indexed_number,
    writer_term=EXCLUDED.writer_term,indexed_hash=EXCLUDED.indexed_hash,
    highest_covered_number=EXCLUDED.highest_covered_number,ready=true,last_poll_at=now()`)
}

func watchFinalize(t *testing.T, db *pgxpool.Pool, repo *store.PostgresRepository, b chainbundle.Bundle) {
	t.Helper()
	ref := mustBlockRef(t, b)
	if err := repo.UpdateFinality(t.Context(), "1", store.Finality{Safe: &ref, Finalized: &ref}); err != nil {
		t.Fatal(err)
	}
	watchLive(t, db)
}
