package state

import (
	"errors"

	"github.com/islishude/etherview/internal/catalog"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ethrpc"
)

const maxBalanceCandidates = 256

// TokenReconciler turns bounded event-derived ERC-20 and NFT candidates into
// exact observations at one canonical block hash. PostgreSQL retains immutable
// observations; only cache misses require an endpoint-pinned RPC batch.
type TokenReconciler struct {
	inputs    *Reader
	db        dbaccess.Database
	pool      *ethrpc.Pool
	canonical CanonicalSource
}

var (
	_ catalog.NFTStateReconciler   = (*TokenReconciler)(nil)
	_ catalog.ERC20StateReconciler = (*TokenReconciler)(nil)
)

func NewStoredTokenReconciler(d *BalanceDemand, canonical CanonicalSource) *TokenReconciler {
	return &TokenReconciler{db: d.Store.DB, canonical: canonical, inputs: &Reader{BalanceDemand: d, Canonical: canonical}}
}

func NewTokenReconciler(db dbaccess.Database, pool *ethrpc.Pool, canonical CanonicalSource) (*TokenReconciler, error) {
	if db == nil {
		return nil, errors.New("token reconciler requires PostgreSQL")
	}
	if pool == nil {
		return nil, errors.New("token reconciler requires a state RPC pool")
	}
	if canonical == nil {
		return nil, errors.New("token reconciler requires a canonical source")
	}
	return &TokenReconciler{db: db, pool: pool, canonical: canonical}, nil
}

func validateTokenSnapshot(snapshot catalog.Snapshot) (CanonicalRef, string, error) {
	_, ok := decimal.ParsePositiveUint256(snapshot.ChainID)
	if !ok {
		return CanonicalRef{}, "", errors.New("invalid token state chain ID")
	}
	blockNumber, err := decimal.ParseUint64(snapshot.BlockNumber)
	if err != nil {
		return CanonicalRef{}, "", errors.New("invalid token state block number")
	}
	blockHash, err := ethrpc.ParseHash(snapshot.BlockHash)
	if err != nil {
		return CanonicalRef{}, "", errors.New("invalid token state block hash")
	}
	return CanonicalRef{Number: blockNumber, Hash: blockHash}, snapshot.ChainID, nil
}
