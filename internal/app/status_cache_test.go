package app

import (
	"context"
	"encoding/json"
	"github.com/islishude/etherview/internal/api/gen"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/httpapi"
)

type appStatusReader struct {
	httpapi.Reader
	snapshot httpapi.StatusSnapshot
	calls    int
}

func (reader *appStatusReader) Status(context.Context) (httpapi.StatusSnapshot, error) {
	reader.calls++
	return reader.snapshot, nil
}

type appStatusCache struct {
	value      []byte
	generation int64
	storedAt   int64
	key        string
}

func (cache *appStatusCache) CacheLoad(context.Context, string, int) ([]byte, int64, bool) {
	return append([]byte(nil), cache.value...), cache.generation, cache.value != nil
}

func (cache *appStatusCache) CacheStore(_ context.Context, key string, generation int64, value []byte) {
	cache.key = key
	cache.storedAt = generation
	cache.value = append([]byte(nil), value...)
}

func TestRedisStatusReaderCachesOnlyBoundedSnapshotAtObservedGeneration(t *testing.T) {
	t.Parallel()
	fallback := &appStatusReader{snapshot: httpapi.StatusSnapshot{LatestBlock: 12, IndexedBlock: 10, CoreReady: true}}
	cache := &appStatusCache{generation: 7}
	reader := redisStatusReader{Reader: fallback, cache: cache, chainID: 11155111}
	first, err := reader.Status(context.Background())
	if err != nil || first.LatestBlock != 12 || fallback.calls != 1 || cache.storedAt != 7 || cache.key != "status:11155111" {
		t.Fatalf("first=%+v calls=%d cache=%+v err=%v", first, fallback.calls, cache, err)
	}
	fallback.snapshot.CoreReady = false
	second, err := reader.Status(context.Background())
	if err != nil || second.CoreReady || fallback.calls != 2 {
		t.Fatalf("second=%+v calls=%d err=%v", second, fallback.calls, err)
	}
	readiness, err := reader.ReadinessStatus(context.Background())
	if err != nil || readiness.CoreReady || fallback.calls != 3 {
		t.Fatalf("readiness=%+v calls=%d err=%v", readiness, fallback.calls, err)
	}
}

func TestRedisStatusReaderCorruptCacheFallsBackToPostgreSQL(t *testing.T) {
	t.Parallel()
	fallback := &appStatusReader{snapshot: httpapi.StatusSnapshot{LatestBlock: 2}}
	cache := &appStatusCache{generation: 3, value: []byte(`{"unknown":true}`)}
	reader := redisStatusReader{Reader: fallback, cache: cache, chainID: 1}
	status, err := reader.Status(context.Background())
	if err != nil || status.LatestBlock != 2 || fallback.calls != 1 || cache.storedAt != 3 {
		t.Fatalf("status=%+v calls=%d cache=%+v err=%v", status, fallback.calls, cache, err)
	}
}

func TestCachedConsensusFreshnessExpiresWithoutCoreReadinessChange(t *testing.T) {
	deadline := time.Now().Add(-time.Second)
	snapshot := httpapi.StatusSnapshot{CoreReady: false, Consensus: &gen.ConsensusOverview{State: gen.ConsensusStateComplete, BlobState: gen.ConsensusStateDisabled, StaleAt: &deadline}}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	fallback := &appStatusReader{}
	reader := redisStatusReader{Reader: fallback, cache: &appStatusCache{value: raw}, chainID: 1}
	got, err := reader.Status(t.Context())
	if err != nil || got.CoreReady || got.Consensus == nil || !got.Consensus.Stale || fallback.calls != 0 || snapshot.Consensus.Stale {
		t.Fatalf("snapshot=%+v err=%v", got, err)
	}
}
