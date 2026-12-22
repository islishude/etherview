package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/store"
)

var ErrHeadDisagreement = errors.New("head sources have not confirmed the selected replacement")

type RPCSource struct {
	HeadNames []string
	Pool      *ethrpc.Pool
	Fetcher   ethrpc.Fetcher

	markerMu sync.Mutex
	markers  map[markerKey]markerProbe
}

type markerKey struct{ endpoint, tag string }
type markerProbe struct {
	available bool
	retryAt   time.Time
}

func (s *RPCSource) BundleByNumber(ctx context.Context, purpose ethrpc.Purpose, number uint64) (chainbundle.Bundle, error) {
	endpoint, err := s.endpoint(purpose)
	if err != nil {
		return chainbundle.Bundle{}, err
	}
	bundle, err := s.Fetcher.ByNumber(ctx, endpoint, number)
	if err != nil {
		s.Pool.ReportFailure(endpoint.Name)
		return chainbundle.Bundle{}, err
	}
	s.Pool.ReportSuccess(endpoint.Name)
	return bundle, nil
}

func (s *RPCSource) finality(ctx context.Context, endpoint *ethrpc.Endpoint) (*store.BlockRef, *store.BlockRef, error) {
	safe, err := s.marker(ctx, endpoint, "safe", ethrpc.CapabilitySafeTag)
	if err != nil {
		s.Pool.ReportFailure(endpoint.Name)
		return nil, nil, err
	}
	finalized, err := s.marker(ctx, endpoint, "finalized", ethrpc.CapabilityFinalizedTag)
	if err != nil {
		s.Pool.ReportFailure(endpoint.Name)
		return nil, nil, err
	}
	s.Pool.ReportSuccess(endpoint.Name)
	return safe, finalized, nil
}

// A fresh consensus node can return null until its first checkpoint. Retry
// absent tags independently on the observed endpoint. Once a tag has worked,
// a failed read must follow the same error path as a successful startup probe.
func (s *RPCSource) marker(ctx context.Context, endpoint *ethrpc.Endpoint, tag, capability string) (*store.BlockRef, error) {
	if endpoint.Capabilities.Status(capability) == ethrpc.AvailabilityAvailable {
		return blockRefByTag(ctx, endpoint, tag)
	}
	key := markerKey{endpoint.Name, tag}
	s.markerMu.Lock()
	probe := s.markers[key]
	if probe.available {
		s.markerMu.Unlock()
		return blockRefByTag(ctx, endpoint, tag)
	}
	now := time.Now()
	if now.Before(probe.retryAt) {
		s.markerMu.Unlock()
		return nil, nil
	}
	if s.markers == nil {
		s.markers = make(map[markerKey]markerProbe)
	}
	s.markers[key] = markerProbe{retryAt: now.Add(time.Minute)}
	s.markerMu.Unlock()

	ref, err := blockRefByTag(ctx, endpoint, tag)
	if err != nil {
		return nil, ctx.Err()
	}
	s.markerMu.Lock()
	s.markers[key] = markerProbe{available: true}
	s.markerMu.Unlock()
	return ref, nil
}

func (s *RPCSource) endpoint(purpose ethrpc.Purpose) (*ethrpc.Endpoint, error) {
	if s == nil || s.Pool == nil {
		return nil, errors.New("RPC sync source has no pool")
	}
	return s.Pool.Acquire(purpose)
}

func blockRefByTag(ctx context.Context, endpoint *ethrpc.Endpoint, tag string) (*store.BlockRef, error) {
	var raw json.RawMessage
	if err := endpoint.CallContext(
		ctx, &raw, "eth_getBlockByNumber", tag, false,
	); err != nil {
		return nil, fmt.Errorf(
			"fetch %s block: %w",
			tag,
			ethrpc.SanitizeError(err),
		)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("fetch %s block: result is null or incomplete", tag)
	}
	header, err := chainbundle.DecodeHeader(raw)
	if err != nil || header.Number == nil || !header.Number.IsUint64() {
		return nil, fmt.Errorf("fetch %s block: result is invalid", tag)
	}
	return &store.BlockRef{
		Number: header.Number.Uint64(), Hash: header.Hash(),
		ParentHash: header.ParentHash,
	}, nil
}

// HeadObservation binds the lightweight identity and any subsequent bundle to
// one endpoint. Fetch never falls back to another height or endpoint.
type HeadObservation struct {
	Reference      store.BlockRef
	confirmRemoval func(context.Context, bool) error
	Fetch          func(context.Context) (chainbundle.Bundle, error)
	At             func(context.Context, uint64) (HeadObservation, error)
	Finality       func(context.Context) (*store.BlockRef, *store.BlockRef, error)
}

func (s *RPCSource) ObserveHead(ctx context.Context) (HeadObservation, error) {
	endpoint, err := s.endpoint(ethrpc.PurposeHead)
	if err != nil {
		return HeadObservation{}, err
	}
	var number hexutil.Uint64
	if err := endpoint.CallContext(ctx, &number, "eth_blockNumber"); err != nil {
		s.Pool.ReportFailure(endpoint.Name)
		return HeadObservation{}, ethrpc.SanitizeError(err)
	}
	return s.observeAt(ctx, endpoint, uint64(number))
}

func (s *RPCSource) observeAt(ctx context.Context, endpoint *ethrpc.Endpoint, number uint64) (HeadObservation, error) {
	ref, err := blockRefByTag(ctx, endpoint, hexutil.EncodeUint64(number))
	if err != nil {
		s.Pool.ReportFailure(endpoint.Name)
		return HeadObservation{}, err
	}
	if ref.Number != number {
		s.Pool.ReportFailure(endpoint.Name)
		return HeadObservation{}, errors.New("RPC head header height mismatch")
	}
	s.Pool.ReportSuccess(endpoint.Name)
	return HeadObservation{Reference: *ref,
		confirmRemoval: func(ctx context.Context, shorten bool) error {
			return s.confirmRemoval(ctx, endpoint.Name, *ref, shorten)
		},
		At:       func(ctx context.Context, n uint64) (HeadObservation, error) { return s.observeAt(ctx, endpoint, n) },
		Finality: func(ctx context.Context) (*store.BlockRef, *store.BlockRef, error) { return s.finality(ctx, endpoint) },
		Fetch: func(ctx context.Context) (chainbundle.Bundle, error) {
			bundle, err := s.Fetcher.ByHash(ctx, endpoint, ref.Hash)
			if err != nil {
				s.Pool.ReportFailure(endpoint.Name)
				return chainbundle.Bundle{}, err
			}
			if bundle.Block.NumberU64() != ref.Number {
				return chainbundle.Bundle{}, errors.New("RPC head bundle height mismatch")
			}
			s.Pool.ReportSuccess(endpoint.Name)
			return bundle, nil
		}}, nil
}

// Only a destructive selection needs corroboration. A matching header at N
// on a node already past N does not prove that the selected chain got shorter.
func (s *RPCSource) confirmRemoval(ctx context.Context, selected string, ref store.BlockRef, shorten bool) error {
	names := s.HeadNames
	if len(names) == 0 {
		names = s.Pool.Names(ethrpc.PurposeHead)
	}
	for _, name := range names {
		if name == selected {
			continue
		}
		peer, err := s.Pool.AcquireNamed(ethrpc.PurposeHead, name)
		if err != nil {
			return ErrHeadDisagreement
		}
		if shorten {
			var n hexutil.Uint64
			if err := peer.CallContext(ctx, &n, "eth_blockNumber"); err != nil {
				s.Pool.ReportFailure(name)
				return ErrHeadDisagreement
			}
			if uint64(n) != ref.Number {
				return ErrHeadDisagreement
			}
		}
		other, err := s.observeAt(ctx, peer, ref.Number)
		if err != nil || other.Reference.Hash != ref.Hash {
			return ErrHeadDisagreement
		}
	}
	return nil
}
