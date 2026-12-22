package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/indexer"
	"github.com/islishude/etherview/internal/store"
)

type hostileHeadRPCError struct {
	code    int
	message string
}

func (err hostileHeadRPCError) Error() string  { return err.message }
func (err hostileHeadRPCError) ErrorCode() int { return err.code }

type hostileHeadRPCService struct{ secret string }

func (service hostileHeadRPCService) BlockNumber(context.Context) (hexutil.Uint64, error) {
	return 0, hostileHeadRPCError{code: -32000, message: service.secret}
}

func TestRPCSourceSanitizesProviderJSONRPCError(t *testing.T) {
	t.Parallel()
	const secret = "sync-provider-secret"
	server := rpc.NewServer()
	if err := server.RegisterName(
		"eth",
		hostileHeadRPCService{secret: secret},
	); err != nil {
		t.Fatal(err)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(func() {
		client.Close()
		server.Stop()
	})
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{
		Name:     "hostile-head",
		Client:   client,
		Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeHead: true},
	}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	source := RPCSource{Pool: pool}
	_, err = source.ObserveHead(t.Context())
	if err == nil ||
		strings.Contains(err.Error(), secret) ||
		err.Error() != "JSON-RPC error code -32000" {
		t.Fatalf("ObserveHead() error = %v", err)
	}
}

type observedHeadRPC struct {
	bundle                     chainbundle.Bundle
	height                     uint64
	headers, bundles, receipts atomic.Int32
	finalized                  atomic.Bool
	finalityReads              atomic.Int32
}

func (s *observedHeadRPC) BlockNumber(context.Context) (hexutil.Uint64, error) {
	return hexutil.Uint64(s.height), nil
}
func (s *observedHeadRPC) GetBlockByNumber(_ context.Context, tag string, full bool) (json.RawMessage, error) {
	if !full && tag == "finalized" {
		s.finalityReads.Add(1)
		if s.finalized.Load() {
			return s.bundle.RawBlock, nil
		}
		return nil, nil
	}
	if full || tag != hexutil.EncodeUint64(s.height) {
		return nil, errors.New("expected lightweight exact-height header")
	}
	s.headers.Add(1)
	return s.bundle.RawBlock, nil
}
func (s *observedHeadRPC) GetBlockByHash(_ context.Context, hash common.Hash, full bool) (json.RawMessage, error) {
	if !full || hash != s.bundle.Block.Hash() {
		return nil, errors.New("expected full exact-hash block")
	}
	s.bundles.Add(1)
	return s.bundle.RawBlock, nil
}
func (s *observedHeadRPC) GetBlockReceipts(_ context.Context, hash common.Hash) ([]json.RawMessage, error) {
	if hash != s.bundle.Block.Hash() {
		return nil, errors.New("expected receipts pinned to observed hash")
	}
	s.receipts.Add(1)
	return s.bundle.RawReceipts, nil
}

func observedHeadPool(t *testing.T, services []*observedHeadRPC) *ethrpc.Pool {
	t.Helper()
	endpoints := make([]ethrpc.Endpoint, len(services))
	for index, service := range services {
		server := rpc.NewServer()
		if err := server.RegisterName("eth", service); err != nil {
			t.Fatal(err)
		}
		client := rpc.DialInProc(server)
		t.Cleanup(func() { client.Close(); server.Stop() })
		endpoints[index] = ethrpc.Endpoint{Name: fmt.Sprint(index), Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeHead: true}}
	}
	pool, err := ethrpc.NewPool(endpoints, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestFinalityAppearsAfterHeadStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		chain := syncTestChain(2, 1)
		repo := store.NewMemoryRepository()
		if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.CommitCanonicalSegment(ctx, "1", chain); err != nil {
			t.Fatal(err)
		}
		node := &observedHeadRPC{bundle: chain[1], height: 1}
		source := &RPCSource{Pool: observedHeadPool(t, []*observedHeadRPC{node})}
		service := &Service{ChainID: "1", Source: source, Repository: repo, Tracker: &Tracker{},
			Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
		for range 3 {
			if err := service.Cycle(ctx); err != nil {
				t.Fatal(err)
			}
		}
		before, _, err := repo.Finality(ctx, "1")
		if err != nil || before.Finalized != nil || node.finalityReads.Load() > 1 {
			t.Fatalf("unavailable marker: %+v reads=%d err=%v", before, node.finalityReads.Load(), err)
		}
		node.finalized.Store(true)
		time.Sleep(time.Minute)
		if err := service.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		after, _, err := repo.Finality(ctx, "1")
		if err != nil || after.Finalized == nil || after.Finalized.Hash != chain[1].Block.Hash() {
			t.Fatalf("unchanged head never finalized: %+v err=%v", after, err)
		}
		node.finalized.Store(false)
		if err := service.Cycle(ctx); err == nil {
			t.Fatal("missing previously observed marker went unreported")
		}
	})
}

func TestLaggingHeadCannotWithdrawSelectedSuffix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	chain := syncTestChain(3, 1)
	repo := store.NewMemoryRepository()
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitCanonicalSegment(ctx, "1", chain); err != nil {
		t.Fatal(err)
	}
	lagging := &observedHeadRPC{bundle: chain[1], height: 1}
	current := &observedHeadRPC{bundle: chain[2], height: 2}
	source := &RPCSource{Pool: observedHeadPool(t, []*observedHeadRPC{lagging, current})}
	service := &Service{ChainID: "1", Source: source, Repository: repo, Tracker: &Tracker{},
		Canonicalizer: &indexer.Canonicalizer{ChainID: "1", Repository: repo}}
	if err := service.Cycle(ctx); !errors.Is(err, ErrHeadDisagreement) || isFatal(err) {
		t.Fatalf("lagging head error=%v", err)
	}
	if tip, _, err := repo.CanonicalTip(ctx, "1"); err != nil || tip.Number != 2 || lagging.bundles.Load() != 0 {
		t.Fatalf("unconfirmed rollback at %+v, err=%v", tip, err)
	}
	current.bundle, current.height = chain[1], 1
	if err := service.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if tip, _, err := repo.CanonicalTip(ctx, "1"); err != nil || tip.Number != 1 {
		t.Fatalf("confirmed shorter tip=%+v err=%v", tip, err)
	}
}

func TestRPCHeadObservationPinsHeaderBundleAndReceipts(t *testing.T) {
	t.Parallel()
	services := []*observedHeadRPC{
		{bundle: testBundle(7, common.Hash{}, 1), height: 7},
		{bundle: testBundle(7, common.Hash{}, 2), height: 7},
	}
	pool := observedHeadPool(t, services)
	source := RPCSource{Pool: pool}
	observation, err := source.ObserveHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	owner := services[0]
	if owner.headers.Load() == 0 {
		owner = services[1]
	}
	if owner.bundles.Load() != 0 || owner.receipts.Load() != 0 {
		t.Fatal("lightweight observation fetched a bundle")
	}
	// A different consumer may rotate the pool between observation and fetch.
	if _, err := pool.Acquire(ethrpc.PurposeHead); err != nil {
		t.Fatal(err)
	}
	bundle, err := observation.Fetch(t.Context())
	if err != nil || bundle.Block.Hash() != observation.Reference.Hash || owner.bundles.Load() != 1 || owner.receipts.Load() != 1 {
		t.Fatalf("pinned fetch=%v bundle calls=%d receipt calls=%d", err, owner.bundles.Load(), owner.receipts.Load())
	}
	for _, service := range services {
		if service != owner && service.bundles.Load()+service.receipts.Load() != 0 {
			t.Fatal("fetch switched endpoints")
		}
	}
}

func TestRPCHeadObservationRejectsMismatchedHeight(t *testing.T) {
	t.Parallel()
	server := rpc.NewServer()
	service := &observedHeadRPC{bundle: testBundle(6, common.Hash{}, 1), height: 7}
	if err := server.RegisterName("eth", service); err != nil {
		t.Fatal(err)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(func() { client.Close(); server.Stop() })
	pool, err := ethrpc.NewPool([]ethrpc.Endpoint{{Name: "wrong-height", Client: client, Purposes: map[ethrpc.Purpose]bool{ethrpc.PurposeHead: true}}}, ethrpc.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	source := RPCSource{Pool: pool}
	if _, err := source.ObserveHead(t.Context()); err == nil || service.bundles.Load() != 0 {
		t.Fatalf("accepted mismatched head: %v", err)
	}
}
