package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/islishude/etherview/internal/decimal"
	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func (catalog *Postgres) ERC20Balances(
	ctx context.Context,
	request ERC20BalanceRequest,
) (ERC20BalancePage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return ERC20BalancePage{}, err
	}
	ownerAddress, checksummedOwner, err := checksumInputAddress(request.Owner)
	if err != nil {
		return ERC20BalancePage{}, err
	}
	normalizedOwner := "0x" + hex.EncodeToString(ownerAddress)
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return ERC20BalancePage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return ERC20BalancePage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	var snapshot Snapshot
	hasBoundary := false
	boundaryAddress := make([]byte, 20)
	if request.Cursor == "" {
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
	} else {
		var cursor erc20BalanceCursor
		if decodeErr := decodeCursor(request.Cursor, &cursor); decodeErr != nil ||
			cursor.Version != cursorVersion || cursor.ChainID != request.ChainID ||
			cursor.Owner != normalizedOwner {
			return ERC20BalancePage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{
			ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber,
			BlockHash: cursor.SnapshotHash, Revision: cursor.Revision,
		}
		boundaryAddress, err = decodeFixedHex(cursor.TokenAddress, 20)
		if err != nil || cursor.TokenAddress != "0x"+hex.EncodeToString(boundaryAddress) {
			return ERC20BalancePage{}, ErrInvalidCursor
		}
		hasBoundary = true
		if err = validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return ERC20BalancePage{}, err
		}
	}
	if err != nil {
		return ERC20BalancePage{}, err
	}
	if err := readTokenBrowsing(ctx, tx, &snapshot, hasBoundary); err != nil {
		return ERC20BalancePage{}, err
	}
	rows, err := func() ([][]byte, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(request.ChainID); err != nil {
			return nil, err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return nil, err
		}
		if limit+1 < -2147483648 || limit+1 > 2147483647 {
			return nil, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).CatalogErc20BalanceCandidates(ctx, dbgen.CatalogErc20BalanceCandidatesParams{ChainID: queryValue0, MaxBlockNumber: queryValue1, OwnerAddress: ownerAddress, HasCursor: hasBoundary, TokenAddress: boundaryAddress, Limit: int32(limit + 1)})
	}()
	if err != nil {
		return ERC20BalancePage{}, fmt.Errorf("query ERC-20 balances: %w", err)
	}

	candidateRows := make([][]byte, 0, limit+1)
	for _, storedRow := range rows {
		var address []byte
		{
			address = storedRow
		}
		if len(address) != 20 {
			return ERC20BalancePage{}, ErrCorruptData
		}
		candidateRows = append(candidateRows, address)
	}

	hasMore := len(candidateRows) > limit
	if hasMore {
		candidateRows = candidateRows[:limit]
	}

	type candidate struct {
		address  []byte
		contract TokenContract
	}
	candidates := make([]candidate, 0, len(candidateRows))
	stateCandidates := make([]ERC20BalanceCandidate, 0, len(candidateRows))
	for _, address := range candidateRows {
		contract, lookupErr := catalog.tokenContractAtSnapshot(ctx, tx, snapshot, address)
		if lookupErr != nil {
			if lookupErr == ErrNotFound {
				continue
			}
			return ERC20BalancePage{}, lookupErr
		}
		if contract.Standard != "erc20" {
			continue
		}
		checksummed, checksumErr := checksumAddressBytes(address)
		if checksumErr != nil {
			return ERC20BalancePage{}, checksumErr
		}
		candidates = append(candidates, candidate{address: address, contract: contract})
		stateCandidates = append(stateCandidates, ERC20BalanceCandidate{TokenAddress: checksummed})
	}
	if len(stateCandidates) > 0 && catalog.erc20State == nil {
		return ERC20BalancePage{}, tokenStateUnavailable(snapshot)
	}
	if err := commitRead(ctx, tx); err != nil {
		return ERC20BalancePage{}, err
	}

	observations := make([]ERC20BalanceObservation, len(stateCandidates))
	if len(stateCandidates) > 0 {
		observations, err = catalog.erc20State.ERC20Balances(ctx, snapshot, checksummedOwner, stateCandidates)
		if err != nil {
			return ERC20BalancePage{}, tokenStateUnavailable(snapshot)
		}
	}
	if len(observations) != len(candidates) {
		return ERC20BalancePage{}, ErrCorruptData
	}
	unverified := make([]UnverifiedAsset, 0)
	items := make([]ERC20Balance, 0, len(candidates))
	for index, observation := range observations {
		if observation.Confidence == BalanceUnverified {
			unverified = append(unverified, UnverifiedAsset{TokenAddress: stateCandidates[index].TokenAddress})
			continue
		}
		if !decimal.ValidUint256(observation.Balance) || observation.Confidence != NFTStateConfidenceRPCExact {
			return ERC20BalancePage{}, ErrCorruptData
		}
		if observation.Balance == "0" {
			continue
		}
		contract := candidates[index].contract
		items = append(items, ERC20Balance{
			ChainID: request.ChainID, Owner: checksummedOwner,
			TokenAddress: stateCandidates[index].TokenAddress,
			Balance:      observation.Balance, Confidence: observation.Confidence,
			Name: contract.Name, Symbol: contract.Symbol, Decimals: contract.Decimals,
		})
	}

	if len(stateCandidates) > 0 {
		if err := catalog.recheckTokenDirectory(ctx, snapshot, hasBoundary); err != nil {
			return ERC20BalancePage{}, err
		}
	}
	next := ""
	if hasMore && len(candidateRows) > 0 {
		last := candidateRows[len(candidateRows)-1]
		next, err = encodeCursor(erc20BalanceCursor{
			Version: cursorVersion, ChainID: request.ChainID, Owner: normalizedOwner,
			SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision,
			TokenAddress: "0x" + hex.EncodeToString(last),
		})
		if err != nil {
			return ERC20BalancePage{}, err
		}
	}
	return ERC20BalancePage{Items: items, Unverified: unverified, NextCursor: next, Snapshot: snapshot}, nil
}
