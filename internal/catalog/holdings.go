package catalog

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
)

const (
	MaxHoldingCandidates = 1000
	holdingStateBatch    = 200
)

var ErrHoldingWindowUnavailable = errors.New("holding result window unavailable")

type HoldingKind string

const (
	ERC20Holdings   HoldingKind = "erc20"
	ERC721Holdings  HoldingKind = "erc721"
	ERC721Inventory HoldingKind = "inventory"
)

type HoldingRequest struct {
	ChainID, Owner, Contract string
	Kind                     HoldingKind
	Cursor                   string
	Limit                    int
}

type Holding struct {
	TokenAddress, TokenID, Balance string
	Name, Symbol                   *string
	Decimals                       *int
}

type HoldingPage struct {
	Snapshot   Snapshot
	Items      []Holding
	NextCursor string
}

type holdingCursor struct {
	Version  int         `json:"v"`
	Kind     HoldingKind `json:"kind"`
	ChainID  string      `json:"chain_id"`
	Owner    string      `json:"owner"`
	Contract string      `json:"contract,omitempty"`
	Number   string      `json:"number"`
	Hash     string      `json:"hash"`
	Revision string      `json:"revision"`
	After    string      `json:"after"`
}

// Holdings paginates a fully verified set. Only the candidate directory and
// exact per-hash observations are durable. A continuation reconstructs the
// same bounded set, including owners whose balance is now zero at a newer tip.
func (c *Postgres) Holdings(ctx context.Context, req HoldingRequest) (HoldingPage, error) {
	if req.Limit < 1 || req.Limit > MaxHoldingCandidates || validateChainID(req.ChainID) != nil {
		return HoldingPage{}, ErrInvalidInput
	}
	owner, ownerText, err := checksumInputAddress(req.Owner)
	if err != nil {
		return HoldingPage{}, err
	}
	var contract []byte
	var contractText string
	switch req.Kind {
	case ERC721Inventory:
		contract, contractText, err = checksumInputAddress(req.Contract)
		if err != nil {
			return HoldingPage{}, err
		}
	case ERC20Holdings, ERC721Holdings:
	default:
		return HoldingPage{}, ErrInvalidInput
	}
	cursor := holdingCursor{Version: cursorVersion, Kind: req.Kind, ChainID: req.ChainID, Owner: ownerText, Contract: contractText}
	continuation := req.Cursor != ""
	if continuation {
		var saved holdingCursor
		if decodeCursor(req.Cursor, &saved) != nil || saved.Version != cursor.Version || saved.Kind != req.Kind ||
			saved.ChainID != req.ChainID || saved.Owner != ownerText || saved.Contract != contractText || saved.After == "" {
			return HoldingPage{}, ErrInvalidCursor
		}
		cursor = saved
	}
	tx, err := beginCatalogRead(ctx, c.options.PositionDB)
	if err != nil {
		return HoldingPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot := Snapshot{ChainID: req.ChainID, BlockNumber: cursor.Number, BlockHash: cursor.Hash, Revision: cursor.Revision}
	if continuation {
		err = validateCanonicalSnapshot(ctx, tx, snapshot)
	} else {
		snapshot, err = readCanonicalSnapshot(ctx, tx, req.ChainID)
	}
	if err != nil {
		return HoldingPage{}, err
	}
	if err := readTokenBrowsing(ctx, tx, &snapshot, continuation); err != nil {
		return HoldingPage{}, err
	}
	if snapshot.Browsing.State != "complete" || snapshot.Browsing.FromBlock != "0" {
		return HoldingPage{}, tokenStateUnavailable(snapshot)
	}
	candidates, err := c.holdingCandidates(ctx, dbgen.New(tx), snapshot, req.Kind, owner, contract)
	if err != nil {
		return HoldingPage{}, err
	}
	if err := commitRead(ctx, tx); err != nil {
		return HoldingPage{}, err
	}

	// Never publish an early page while later ownership or the last
	// collection's size is still unknown. The SQL limit includes a sentinel.
	if len(candidates) > MaxHoldingCandidates {
		return HoldingPage{}, ErrHoldingWindowUnavailable
	}
	for batch := range slices.Chunk(candidates, holdingStateBatch) {
		if err := c.verifyHoldingBatch(ctx, snapshot, ownerText, req.Kind, batch); err != nil {
			return HoldingPage{}, err
		}
	}
	if len(candidates) > 0 {
		if err := c.recheckTokenDirectory(ctx, snapshot, continuation); err != nil {
			return HoldingPage{}, err
		}
	}

	items := slices.DeleteFunc(candidates, func(item Holding) bool { return item.Balance == "0" })
	if req.Kind == ERC721Holdings {
		counts := items[:0]
		for len(items) > 0 {
			n := 1
			for n < len(items) && items[n].TokenAddress == items[0].TokenAddress {
				n++
			}
			item := items[0]
			item.TokenID = ""
			item.Balance = strconv.Itoa(n)
			counts = append(counts, item)
			items = items[n:]
		}
		items = counts
	}
	key := func(item Holding) string {
		if req.Kind == ERC721Inventory {
			return item.TokenID
		}
		return item.TokenAddress
	}
	if continuation {
		i := slices.IndexFunc(items, func(item Holding) bool { return key(item) == cursor.After })
		if i < 0 || i+1 >= len(items) {
			return HoldingPage{}, ErrInvalidCursor
		}
		items = items[i+1:]
	}
	page := HoldingPage{Snapshot: snapshot, Items: items}
	if len(items) > req.Limit {
		page.Items = items[:req.Limit]
		cursor.Hash, cursor.Number, cursor.Revision = snapshot.BlockHash, snapshot.BlockNumber, snapshot.Revision
		cursor.After = key(page.Items[req.Limit-1])
		page.NextCursor, err = encodeCursor(cursor)
	}
	return page, err
}

func (c *Postgres) holdingCandidates(ctx context.Context, q *dbgen.Queries, snapshot Snapshot, kind HoldingKind, owner, contract []byte) ([]Holding, error) {
	var chain, number pgtype.Numeric
	if err := chain.Scan(snapshot.ChainID); err != nil {
		return nil, err
	}
	if err := number.Scan(snapshot.BlockNumber); err != nil {
		return nil, err
	}
	var items []Holding
	if kind == ERC20Holdings {
		rows, err := q.CatalogERC20HoldingCandidates(ctx, dbgen.CatalogERC20HoldingCandidatesParams{ChainID: chain, MaxBlockNumber: number, OwnerAddress: owner, Limit: MaxHoldingCandidates + 1})
		if err != nil {
			return nil, err
		}
		items = make([]Holding, len(rows))
		for i, row := range rows {
			if len(row.TokenAddress) != common.AddressLength {
				return nil, ErrCorruptData
			}
			items[i] = Holding{TokenAddress: common.BytesToAddress(row.TokenAddress).Hex(), Name: row.Name, Symbol: row.Symbol}
			if row.Decimals != nil {
				if *row.Decimals < 0 || *row.Decimals > 255 {
					return nil, ErrCorruptData
				}
				items[i].Decimals = new(int(*row.Decimals))
			}
		}
	} else {
		rows, err := q.CatalogERC721HoldingCandidates(ctx, dbgen.CatalogERC721HoldingCandidatesParams{ChainID: chain, MaxBlockNumber: number, OwnerAddress: owner, TokenAddress: contract, Limit: MaxHoldingCandidates + 1})
		if err != nil {
			return nil, err
		}
		items = make([]Holding, len(rows))
		for i, row := range rows {
			if len(row.TokenAddress) != common.AddressLength || !decimal.ValidUint256(row.TokenID) {
				return nil, ErrCorruptData
			}
			items[i] = Holding{TokenAddress: common.BytesToAddress(row.TokenAddress).Hex(), TokenID: row.TokenID, Name: row.Name, Symbol: row.Symbol}
		}
	}
	for _, item := range items {
		if item.Name != nil && len(*item.Name) > c.options.MaxTextBytes || item.Symbol != nil && len(*item.Symbol) > c.options.MaxTextBytes {
			return nil, ErrLimitExceeded
		}
	}
	return items, nil
}

func (c *Postgres) verifyHoldingBatch(ctx context.Context, snapshot Snapshot, owner string, kind HoldingKind, batch []Holding) error {
	if kind == ERC20Holdings {
		if c.erc20State == nil {
			return tokenStateUnavailable(snapshot)
		}
		candidates := make([]ERC20BalanceCandidate, len(batch))
		for i, item := range batch {
			candidates[i] = ERC20BalanceCandidate{TokenAddress: item.TokenAddress}
		}
		results, err := c.erc20State.ERC20Balances(ctx, snapshot, owner, candidates)
		if err != nil || len(results) != len(batch) {
			return tokenStateUnavailable(snapshot)
		}
		for i, result := range results {
			if result.Confidence != NFTStateConfidenceRPCExact || !decimal.ValidUint256(result.Balance) {
				return tokenStateUnavailable(snapshot)
			}
			batch[i].Balance = result.Balance
		}
		return nil
	}
	if c.nftState == nil {
		return tokenStateUnavailable(snapshot)
	}
	candidates := make([]NFTBalanceCandidate, len(batch))
	for i, item := range batch {
		candidates[i] = NFTBalanceCandidate{Standard: "erc721", TokenAddress: item.TokenAddress, TokenID: item.TokenID}
	}
	results, err := c.nftState.Balances(ctx, snapshot, owner, candidates)
	if err != nil || len(results) != len(batch) {
		return tokenStateUnavailable(snapshot)
	}
	for i, result := range results {
		if result.Confidence != NFTStateConfidenceRPCExact || result.Balance != "0" && result.Balance != "1" {
			return tokenStateUnavailable(snapshot)
		}
		batch[i].Balance = result.Balance
	}
	return nil
}
