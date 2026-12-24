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

func (catalog *Postgres) NFTOwner(ctx context.Context, chainID, tokenAddressText, tokenID string) (NFTOwnership, error) {
	if err := validateChainID(chainID); err != nil || !decimal.ValidUint256(tokenID) {
		return NFTOwnership{}, ErrInvalidInput
	}
	tokenAddress, checksummedToken, err := checksumInputAddress(tokenAddressText)
	if err != nil {
		return NFTOwnership{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return NFTOwnership{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	snapshot, err := readCompletedTokenSnapshot(ctx, tx, chainID)
	if err != nil {
		return NFTOwnership{}, err
	}
	if err := readTokenBrowsing(ctx, tx, &snapshot, false); err != nil {
		return NFTOwnership{}, err
	}
	contract, err := catalog.tokenContractAtSnapshot(ctx, tx, snapshot, tokenAddress)
	if err != nil {
		return NFTOwnership{}, err
	}
	if contract.Standard != "erc721" {
		return NFTOwnership{}, fmt.Errorf("%w: owner lookup requires an ERC-721 contract", ErrInvalidInput)
	}
	if catalog.nftState == nil {
		return NFTOwnership{}, tokenStateUnavailable(snapshot)
	}
	// Do not hold a repeatable-read PostgreSQL snapshot or pool connection while
	// waiting for an external state RPC. The reconciler binds the call to the
	// immutable block hash and rechecks canonicality before returning.
	if err := commitRead(ctx, tx); err != nil {
		return NFTOwnership{}, err
	}
	observation, err := catalog.nftState.Owner(ctx, snapshot, checksummedToken, tokenID)
	if err != nil {
		return NFTOwnership{}, tokenStateUnavailable(snapshot)
	}
	if err := catalog.recheckTokenDirectory(ctx, snapshot, false); err != nil {
		return NFTOwnership{}, err
	}
	if !observation.Exists {
		return NFTOwnership{}, ErrNotFound
	}
	if observation.Confidence != NFTStateConfidenceRPCExact {
		return NFTOwnership{}, ErrCorruptData
	}
	_, owner, err := checksumInputAddress(observation.Owner)
	if err != nil {
		return NFTOwnership{}, ErrCorruptData
	}
	result := NFTOwnership{
		ChainID: chainID, TokenAddress: checksummedToken, TokenID: tokenID,
		Owner: owner, Balance: "1", Confidence: observation.Confidence, Snapshot: snapshot,
	}
	return result, nil
}

func (catalog *Postgres) NFTBalances(ctx context.Context, request NFTBalanceRequest) (NFTBalancePage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return NFTBalancePage{}, err
	}
	ownerAddress, checksummedOwner, err := checksumInputAddress(request.Owner)
	if err != nil {
		return NFTBalancePage{}, err
	}
	normalizedOwner := "0x" + hex.EncodeToString(ownerAddress)
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return NFTBalancePage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return NFTBalancePage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)

	var snapshot Snapshot
	hasBoundary := false
	boundaryAddress := make([]byte, 20)
	boundaryTokenID := "0"
	if request.Cursor == "" {
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
	} else {
		var cursor nftBalanceCursor
		if decodeErr := decodeCursor(request.Cursor, &cursor); decodeErr != nil || cursor.Version != cursorVersion ||
			cursor.ChainID != request.ChainID || cursor.Owner != normalizedOwner || !decimal.ValidUint256(cursor.TokenID) {
			return NFTBalancePage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: cursor.ChainID, BlockNumber: cursor.SnapshotNumber, BlockHash: cursor.SnapshotHash, Revision: cursor.Revision}
		boundaryAddress, err = decodeFixedHex(cursor.TokenAddress, 20)
		if err != nil || cursor.TokenAddress != "0x"+hex.EncodeToString(boundaryAddress) {
			return NFTBalancePage{}, ErrInvalidCursor
		}
		boundaryTokenID = cursor.TokenID
		hasBoundary = true
		if err = validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return NFTBalancePage{}, err
		}
	}
	if err != nil {
		return NFTBalancePage{}, err
	}
	if err := readTokenBrowsing(ctx, tx, &snapshot, hasBoundary); err != nil {
		return NFTBalancePage{}, err
	}
	rows, err := func() ([]dbgen.CatalogNftBalanceCandidatesRow, error) {
		var queryValue0 pgtype.Numeric
		if err := queryValue0.Scan(request.ChainID); err != nil {
			return nil, err
		}
		var queryValue1 pgtype.Numeric
		if err := queryValue1.Scan(snapshot.BlockNumber); err != nil {
			return nil, err
		}
		var queryValue2 pgtype.Numeric
		if err := queryValue2.Scan(boundaryTokenID); err != nil {
			return nil, err
		}
		if limit+1 < -2147483648 || limit+1 > 2147483647 {
			return nil, errors.New("invalid stored query value")
		}
		return dbgen.New(tx).CatalogNftBalanceCandidates(ctx, dbgen.CatalogNftBalanceCandidatesParams{ChainID: queryValue0, MaxBlockNumber: queryValue1, OwnerAddress: ownerAddress, HasCursor: hasBoundary, TokenAddress: boundaryAddress, CursorTokenID: queryValue2, Limit: int32(limit + 1)})
	}()
	if err != nil {
		return NFTBalancePage{}, fmt.Errorf("query NFT balances: %w", err)
	}

	type candidateRow struct {
		address []byte
		tokenID string
	}
	candidateRows := make([]candidateRow, 0, limit+1)
	for _, storedRow := range rows {
		var candidate candidateRow
		{
			candidate.address = storedRow.TokenAddress
			candidate.tokenID = storedRow.DTokenID
		}
		if len(candidate.address) != 20 || !decimal.ValidUint256(candidate.tokenID) {
			return NFTBalancePage{}, ErrCorruptData
		}
		candidateRows = append(candidateRows, candidate)
	}

	hasMore := len(candidateRows) > limit
	if hasMore {
		candidateRows = candidateRows[:limit]
	}
	candidates := make([]NFTBalanceCandidate, 0, len(candidateRows))
	for _, candidate := range candidateRows {
		contract, lookupErr := catalog.tokenContractAtSnapshot(ctx, tx, snapshot, candidate.address)
		if lookupErr != nil {
			if lookupErr == ErrNotFound {
				continue
			}
			return NFTBalancePage{}, lookupErr
		}
		if contract.Standard != "erc721" && contract.Standard != "erc1155" {
			continue
		}
		checksummedToken, checksumErr := checksumAddressBytes(candidate.address)
		if checksumErr != nil {
			return NFTBalancePage{}, checksumErr
		}
		candidates = append(candidates, NFTBalanceCandidate{
			Standard: contract.Standard, TokenAddress: checksummedToken, TokenID: candidate.tokenID,
		})
	}
	if len(candidates) > 0 && catalog.nftState == nil {
		return NFTBalancePage{}, tokenStateUnavailable(snapshot)
	}
	// Candidate discovery is complete and copied into local bounded values.
	// Release the database snapshot before potentially slow state RPC calls;
	// NFTStateReconciler owns exact-block and post-call canonicality checks.
	if err := commitRead(ctx, tx); err != nil {
		return NFTBalancePage{}, err
	}
	observations := make([]NFTBalanceObservation, len(candidates))
	if len(candidates) > 0 {
		observations, err = catalog.nftState.Balances(ctx, snapshot, checksummedOwner, candidates)
		if err != nil {
			return NFTBalancePage{}, tokenStateUnavailable(snapshot)
		}
		if len(observations) != len(candidates) {
			return NFTBalancePage{}, ErrCorruptData
		}
	}
	unverified := make([]UnverifiedAsset, 0)
	items := make([]NFTBalance, 0, len(candidates))
	for index, candidate := range candidates {
		observation := observations[index]
		if observation.Confidence == BalanceUnverified {
			unverified = append(unverified, UnverifiedAsset{TokenAddress: candidate.TokenAddress, TokenID: candidate.TokenID})
			continue
		}
		if !decimal.ValidUint256(observation.Balance) || observation.Confidence != NFTStateConfidenceRPCExact {
			return NFTBalancePage{}, ErrCorruptData
		}
		if observation.Balance == "0" {
			continue
		}
		items = append(items, NFTBalance{
			ChainID: request.ChainID, Owner: checksummedOwner, TokenAddress: candidate.TokenAddress,
			TokenID: candidate.TokenID, Balance: observation.Balance, Confidence: observation.Confidence,
		})
	}
	if len(candidates) > 0 {
		if err := catalog.recheckTokenDirectory(ctx, snapshot, hasBoundary); err != nil {
			return NFTBalancePage{}, err
		}
	}
	next := ""
	if hasMore && len(candidateRows) > 0 {
		last := candidateRows[len(candidateRows)-1]
		next, err = encodeCursor(nftBalanceCursor{
			Version: cursorVersion, ChainID: request.ChainID, Owner: normalizedOwner,
			SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash, Revision: snapshot.Revision,
			TokenAddress: "0x" + hex.EncodeToString(last.address), TokenID: last.tokenID,
		})
		if err != nil {
			return NFTBalancePage{}, err
		}
	}
	return NFTBalancePage{Items: items, Unverified: unverified, NextCursor: next, Snapshot: snapshot}, nil
}
