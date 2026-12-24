package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/events"
	"github.com/islishude/etherview/internal/publicquery"
)

type homeReaderFunc func(context.Context) (publicquery.HomeSnapshotState, error)

func (read homeReaderFunc) HomeSnapshot(ctx context.Context) (publicquery.HomeSnapshotState, error) {
	return read(ctx)
}

func TestConcurrentHomeReadsRespectEachFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		h := newHomeHandler(t, func(ctx context.Context) (publicquery.HomeSnapshotState, error) {
			call := calls.Add(1)
			if call == 1 {
				<-release
				return homeState(1, 42), nil
			}
			return homeState(2, 42), nil
		})
		if _, err := h.events.Publish("head", 42); err != nil {
			t.Fatal(err)
		}
		const count = 128
		ready := make(chan string, count)
		waiting := make(chan string, 1)
		request := func(minimum, id string, results chan<- string) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/home?min_event_id="+minimum, nil)
			req.Header.Set("X-Request-ID", id)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var result gen.HomeSnapshotResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Meta.RequestId != id ||
				result.Meta.CoverageStart == nil || *result.Meta.CoverageStart != "0" || result.Meta.CoverageEnd == nil || *result.Meta.CoverageEnd != "42" ||
				result.Data.Status.IndexedBlock != "42" || len(result.Data.Blocks) != 1 || result.Data.Blocks[0].Number != "42" {
				t.Errorf("request %s got %d %s", id, rec.Code, rec.Body)
			}
			results <- result.EventId
		}
		go request("2", "new", waiting)
		synctest.Wait()
		for i := range count {
			go request("1", strconv.Itoa(i), ready)
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if calls.Load() != 1 || len(ready) != count || len(waiting) != 0 {
			t.Fatalf("reads=%d ready=%d waiting results=%d", calls.Load(), len(ready), len(waiting))
		}
		for range count {
			if version := <-ready; version != "1" {
				t.Fatalf("version=%s", version)
			}
		}
		if _, err := h.events.Publish("reorg", 42); err != nil {
			t.Fatal(err)
		}
		if version := <-waiting; version != "2" || calls.Load() != 2 {
			t.Fatalf("after reorg version=%s reads=%d", version, calls.Load())
		}
	})
}

func homeState(eventID, latest uint64) publicquery.HomeSnapshotState {
	return publicquery.HomeSnapshotState{
		EventID: eventID,
		Status: StatusSnapshot{
			LatestBlock: latest, IndexedBlock: latest,
			HighestCoveredBlock: latest, HighestCoveredKnown: true,
			BackfillComplete: true, CoverageStart: 0, CoverageEnd: latest,
			CoreReady: true, Completeness: gen.Completeness{Core: gen.StageStateComplete},
		},
		Blocks: []gen.Block{{Number: quantity(latest)}},
		Transactions: []gen.Transaction{{
			Hash: "0x0000000000000000000000000000000000000000000000000000000000000001",
		}},
	}
}

func newHomeHandler(t *testing.T, read homeReaderFunc) *Handler {
	t.Helper()
	cfg := config.Default()
	cfg.Chain.ID = 1
	h, err := New(Options{Config: cfg, Reader: fakeReader{}, Events: events.NewBroker(8), HomeSnapshots: read})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHomeVersionCancellationDoesNotCancelOtherRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		h := newHomeHandler(t, func(ctx context.Context) (publicquery.HomeSnapshotState, error) {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return publicquery.HomeSnapshotState{}, ctx.Err()
			}
			return homeState(11, 42), nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		get := func(ctx context.Context, rec *httptest.ResponseRecorder) {
			h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/home?min_event_id=11", nil))
		}
		go get(ctx, httptest.NewRecorder())
		synctest.Wait()
		rec := httptest.NewRecorder()
		go get(t.Context(), rec)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"event_id":"11"`) || calls.Load() != 2 {
			t.Fatalf("surviving request got %d %s, reads=%d", rec.Code, rec.Body, calls.Load())
		}
	})
}

func TestHomeWriterTimeoutDoesNotTriggerSharedRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var reads atomic.Int32
		h := newHomeHandler(t, func(context.Context) (publicquery.HomeSnapshotState, error) {
			reads.Add(1)
			<-release
			return publicquery.HomeSnapshotState{}, context.DeadlineExceeded
		})
		var responses [2]*httptest.ResponseRecorder
		for i := range responses {
			responses[i] = httptest.NewRecorder()
			go h.ServeHTTP(responses[i], httptest.NewRequest(http.MethodGet, "/api/v1/home", nil))
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if reads.Load() != 1 || responses[0].Code != 503 || responses[1].Code != 503 {
			t.Fatalf("reads=%d statuses=%d,%d", reads.Load(), responses[0].Code, responses[1].Code)
		}
	})
}

func TestHomeVersionRejectsInvalidOrTimesOutFutureVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		h := newHomeHandler(t, func(context.Context) (publicquery.HomeSnapshotState, error) {
			calls.Add(1)
			return homeState(0, 0), nil
		})
		get := func(value string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/home?min_event_id="+value, nil))
			return rec
		}
		for _, value := range []string{"", "01", "-1", "+1", "9223372036854775808", "1&min_event_id=2"} {
			if rec := get(value); rec.Code != 400 || !strings.Contains(rec.Body.String(), "invalid_event_id") {
				t.Fatalf("minimum %q got %d %s", value, rec.Code, rec.Body)
			}
		}
		start := time.Now()
		rec := get("9223372036854775807")
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "home_snapshot_unavailable") || time.Since(start) != 2*time.Second || calls.Load() != 1 {
			t.Fatalf("future minimum got %d %s after %s and %d reads", rec.Code, rec.Body, time.Since(start), calls.Load())
		}
	})
}

func TestHomeSnapshotFailureAndWriterRecovery(t *testing.T) {
	expired := time.Now().Add(-time.Second)
	consensus := &gen.ConsensusOverview{State: gen.ConsensusStateComplete, BlobState: gen.ConsensusStateDisabled, StaleAt: &expired}
	var calls atomic.Int32
	h := newHomeHandler(t, func(context.Context) (publicquery.HomeSnapshotState, error) {
		switch calls.Add(1) {
		case 1:
			return publicquery.HomeSnapshotState{}, errors.New("private database error")
		case 2:
			return publicquery.HomeSnapshotState{Blocks: make([]gen.Block, homeSnapshotItemLimit+1)}, nil
		default:
			return publicquery.HomeSnapshotState{EventID: 9007199254740993, Status: StatusSnapshot{Consensus: consensus}}, nil
		}
	})
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/home?min_event_id=0", nil))
		return rec
	}
	for range 2 {
		if rec := get(); rec.Code != 503 || !strings.Contains(rec.Body.String(), "home_snapshot_unavailable") || strings.Contains(rec.Body.String(), "private") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	rec := get()
	var response gen.HomeSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != 200 || response.EventId != "9007199254740993" ||
		response.Data.Blocks == nil || response.Data.Transactions == nil ||
		response.Data.Status.Consensus == nil || !response.Data.Status.Consensus.Stale || consensus.Stale {
		t.Fatalf("recovered snapshot=%s, err=%v", rec.Body, err)
	}
}
