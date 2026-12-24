package catalog

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

type delegationCursor struct {
	Revision           string `json:"revision"`
	Version            int    `json:"v"`
	Kind               string `json:"kind"`
	ChainID            string `json:"chain_id"`
	Address            string `json:"address"`
	SnapshotNumber     string `json:"snapshot_number"`
	SnapshotHash       string `json:"snapshot_hash"`
	BlockNumber        string `json:"block_number"`
	TransactionIndex   string `json:"transaction_index"`
	AuthorizationIndex string `json:"authorization_index"`
}

func (catalog *Postgres) TransactionAuthorizations(
	ctx context.Context, request TransactionResourceRequest,
) (TransactionAuthorizationPage, error) {
	tx, resolution, err := catalog.beginTransactionResource(ctx, request, "authorizations", StageStateDiff)
	if err != nil {
		return TransactionAuthorizationPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	page := TransactionAuthorizationPage{Identity: resolution.identity, Items: []EIP7702Authorization{}}
	if resolution.identity.State == StageComplete {
		rows, queryErr := func() ([]dbgen.CatalogTransactionAuthorizationsRow, error) {
			var queryValue0 pgtype.Numeric
			if err := queryValue0.Scan(request.ChainID); err != nil {
				return nil, err
			}
			if resolution.limit+1 < -2147483648 || resolution.limit+1 > 2147483647 {
				return nil, errors.New("invalid stored query value")
			}
			if resolution.offset < -2147483648 || resolution.offset > 2147483647 {
				return nil, errors.New("invalid stored query value")
			}
			return dbgen.New(tx).CatalogTransactionAuthorizations(ctx, dbgen.CatalogTransactionAuthorizationsParams{ChainID: queryValue0, BlockHash: resolution.blockHash, TransactionHash: resolution.txHash, Limit: int32(resolution.limit + 1), Offset: int32(resolution.offset)})
		}()
		if queryErr != nil {
			return TransactionAuthorizationPage{}, fmt.Errorf("list transaction authorizations: %w", queryErr)
		}

		for _, storedRow := range rows {
			var item EIP7702Authorization
			var index int64
			var delegate, authority, r, s []byte
			var skipReason pgtype.Text
			{
				index = storedRow.AuthorizationIndex
				item.ChainID = storedRow.AuthorizationChainID
				item.Nonce = storedRow.AuthorizationNonce
				delegate = storedRow.DelegateAddress
				item.YParity = int(storedRow.YParity)
				r = storedRow.R
				s = storedRow.S
				authority = storedRow.Authority
				item.SignatureStatus = storedRow.SignatureStatus
				item.ApplicationStatus = storedRow.ApplicationStatus
				var queryValue10 pgtype.Text
				if storedRow.SkipReason != nil {
					queryValue10 = pgtype.Text{String: *storedRow.SkipReason, Valid: true}
				}
				skipReason = queryValue10
			}
			if index < 0 || len(delegate) != common.AddressLength || len(r) != common.HashLength ||
				len(s) != common.HashLength || (len(authority) != 0 && len(authority) != common.AddressLength) ||
				!decimal.ValidUint256(item.ChainID) || !decimal.ValidUint256(item.Nonce) ||
				(item.YParity != 0 && item.YParity != 1) {
				return TransactionAuthorizationPage{}, ErrCorruptData
			}
			item.Index = strconv.FormatInt(index, 10)
			item.Delegate = common.BytesToAddress(delegate).Hex()
			item.R = "0x" + hex.EncodeToString(r)
			item.S = "0x" + hex.EncodeToString(s)
			if len(authority) != 0 {
				value := common.BytesToAddress(authority).Hex()
				item.Authority = &value
			}
			if skipReason.Valid {
				item.SkipReason = &skipReason.String
			}
			page.Items = append(page.Items, item)
		}

		if len(page.Items) > resolution.limit {
			page.Items = page.Items[:resolution.limit]
			page.NextCursor, err = resolution.nextCursor("authorizations", resolution.offset+resolution.limit)
			if err != nil {
				return TransactionAuthorizationPage{}, err
			}
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return TransactionAuthorizationPage{}, err
	}
	return page, nil
}

func (catalog *Postgres) AddressDelegations(
	ctx context.Context, request AddressDelegationRequest,
) (DelegationHistoryPage, error) {
	if err := validateChainID(request.ChainID); err != nil {
		return DelegationHistoryPage{}, err
	}
	authority, normalized, err := checksumInputAddress(request.Address)
	if err != nil {
		return DelegationHistoryPage{}, err
	}
	limit, err := catalog.pageLimit(request.Limit)
	if err != nil {
		return DelegationHistoryPage{}, err
	}
	tx, err := beginCatalogRead(ctx, catalog.options.PositionDB)
	if err != nil {
		return DelegationHistoryPage{}, err
	}
	defer dbaccess.Rollback(ctx, tx)
	var snapshot Snapshot
	params := dbgen.CatalogAddressDelegationsParams{
		ChainID: request.ChainID, Authority: authority, Limit: int32(limit + 1),
		HasCursor: request.Cursor != "", CursorBlockNumber: "0",
	}
	if params.HasCursor {
		var boundary delegationCursor
		if decodeCursor(request.Cursor, &boundary) != nil || boundary.Version != cursorVersion ||
			boundary.Kind != "delegations" || boundary.ChainID != request.ChainID ||
			boundary.Address != normalized || !decimal.ValidUint256(boundary.BlockNumber) ||
			!decimal.ValidUint256(boundary.TransactionIndex) || !decimal.ValidUint256(boundary.AuthorizationIndex) {
			return DelegationHistoryPage{}, ErrInvalidCursor
		}
		snapshot = Snapshot{ChainID: boundary.ChainID, BlockNumber: boundary.SnapshotNumber,
			BlockHash: boundary.SnapshotHash, Revision: boundary.Revision}
		if err := validateCanonicalSnapshot(ctx, tx, snapshot); err != nil {
			return DelegationHistoryPage{}, err
		}
		params.CursorBlockNumber = boundary.BlockNumber
		txIndex, txErr := strconv.ParseInt(boundary.TransactionIndex, 10, 64)
		authIndex, authErr := strconv.ParseInt(boundary.AuthorizationIndex, 10, 64)
		if txErr != nil || authErr != nil || compareUnsignedDecimal(boundary.BlockNumber, snapshot.BlockNumber) > 0 {
			return DelegationHistoryPage{}, ErrInvalidCursor
		}
		params.CursorTransactionIndex, params.CursorAuthorizationIndex = txIndex, authIndex
	} else {
		snapshot, err = readCanonicalSnapshot(ctx, tx, request.ChainID)
		if err != nil {
			return DelegationHistoryPage{}, err
		}
	}
	if err := readPositionBrowsing(ctx, tx, &snapshot, StageStateDiff, params.CursorBlockNumber, params.HasCursor); err != nil {
		return DelegationHistoryPage{}, err
	}
	params.MinBlockNumber, params.MaxBlockNumber = snapshot.Browsing.FromBlock, snapshot.BlockNumber
	rows, err := dbgen.New(tx).CatalogAddressDelegations(ctx, params)
	if err != nil {
		return DelegationHistoryPage{}, fmt.Errorf("list address delegations: %w", err)
	}

	page := DelegationHistoryPage{Items: []DelegationHistoryItem{}, Snapshot: snapshot}
	for _, row := range rows {
		delegate := common.BytesToAddress(row.DelegateAddress)
		item := DelegationHistoryItem{
			Authority: normalized, Delegate: delegate.Hex(),
			BlockNumber: row.AuthzBlockNumber, BlockHash: common.BytesToHash(row.BlockHash).Hex(),
			TransactionHash:  common.BytesToHash(row.TransactionHash).Hex(),
			TransactionIndex: row.AuthzTransactionIndex, AuthorizationIndex: row.AuthzAuthorizationIndex,
		}
		switch {
		case delegate == (common.Address{}):
			item.Kind = "cleared"
		case row.PreviousDelegate != nil:
			item.Kind = "redelegated"
			item.PreviousDelegate = new(common.BytesToAddress(row.PreviousDelegate).Hex())
		default:
			item.Kind = "delegated"
		}
		page.Items = append(page.Items, item)
	}

	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor, err = encodeCursor(delegationCursor{
			Version: cursorVersion, Kind: "delegations", ChainID: request.ChainID,
			Address: normalized, Revision: snapshot.Revision, SnapshotNumber: snapshot.BlockNumber, SnapshotHash: snapshot.BlockHash,
			BlockNumber: last.BlockNumber, TransactionIndex: last.TransactionIndex,
			AuthorizationIndex: last.AuthorizationIndex,
		})
		if err != nil {
			return DelegationHistoryPage{}, err
		}
	}
	if err := commitRead(ctx, tx); err != nil {
		return DelegationHistoryPage{}, err
	}
	return page, nil
}
