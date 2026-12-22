package query

import (
	"context"
	"errors"
	"fmt"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
	"github.com/islishude/etherview/internal/publicquery"
)

// AddressOrigin resolves the first genesis- or transaction-backed origin for an
// account at one already-observed canonical state reference. Genesis
// allocations are authenticated independently by the canonical block-zero
// import; transaction-backed candidates still require genesis-through-
// reference Core and Trace proof before being called "first".
func (r *PostgresReader) AddressOrigin(
	ctx context.Context,
	rawAddress string,
	accountType gen.AddressSummaryType,
	referenceNumber uint64,
	referenceHash common.Hash,
) (gen.AddressOrigin, error) {
	address, err := ethrpc.ParseAddress(rawAddress)
	if err != nil {
		return gen.AddressOrigin{}, fmt.Errorf("invalid origin address: %w", err)
	}
	kind := gen.Funding
	if accountType == gen.AddressSummaryTypeContract {
		kind = gen.ContractCreation
	}
	result := gen.AddressOrigin{Kind: kind, State: gen.AddressOriginStateUnavailable}
	if accountType != gen.AddressSummaryTypeContract &&
		accountType != gen.AddressSummaryTypeEoa &&
		accountType != gen.AddressSummaryTypeDelegatedEoa {
		return result, nil
	}
	if r.startBlock != 0 {
		return result, nil
	}

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return gen.AddressOrigin{}, fmt.Errorf("begin address origin snapshot: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)

	queries := dbgen.New(tx)
	reference := dbaccess.NumericFromUint64(referenceNumber)
	canonical, err := queries.QueryAddressOriginReference(ctx, r.chainNumeric, reference, referenceHash.Bytes())
	if err != nil {
		return gen.AddressOrigin{}, fmt.Errorf("validate address origin reference: %w", err)
	}
	if !canonical {
		return gen.AddressOrigin{}, fmt.Errorf("%w: address state reference is no longer canonical", publicquery.ErrNotReady)
	}

	genesis, err := queries.QueryGenesisAddressOrigin(ctx, r.chainNumeric, address.Bytes(), kind == gen.ContractCreation)
	if err != nil {
		return gen.AddressOrigin{}, fmt.Errorf("check genesis address origin: %w", err)
	}
	if genesis {
		result.State = gen.AddressOriginStateGenesis
		if kind == gen.ContractCreation {
			return result, nil
		}
	}
	// A positive creation needs no evidence after that block. Prove
	// the prefix through the creation (including earlier frames in the
	// same block), or through the reference for a negative or funding.
	through := reference
	var source, hash []byte
	if kind == gen.ContractCreation {
		row, queryErr := queries.QueryFirstContractOrigin(ctx, r.chainNumeric, reference, address.Bytes())
		source, hash, err = row.SourceAddress, row.TransactionHash, queryErr
		if err == nil {
			if scanErr := through.Scan(row.BlockNumber); scanErr != nil {
				return gen.AddressOrigin{}, scanErr
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return gen.AddressOrigin{}, fmt.Errorf("query contract creation: %w", err)
		}
	}
	complete, coverageErr := queries.QueryAddressOriginCoverage(ctx, r.chainNumeric, through)
	if coverageErr != nil {
		return gen.AddressOrigin{}, fmt.Errorf("check address origin coverage: %w", coverageErr)
	}
	if !complete {
		return result, nil
	}
	if kind != gen.ContractCreation {
		row, queryErr := queries.QueryFirstFunding(ctx, r.chainNumeric, reference, address.Bytes())
		source, hash, err = row.SourceAddress, row.TransactionHash, queryErr
	}
	switch {
	case err == nil:
		if len(source) != common.AddressLength || len(hash) != common.HashLength {
			return gen.AddressOrigin{}, errors.New("stored address origin identity is malformed")
		}
		result.State = gen.AddressOriginStateFound
		result.SourceAddress = new(common.BytesToAddress(source).Hex())
		result.TransactionHash = new(common.BytesToHash(hash).Hex())
		return result, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return gen.AddressOrigin{}, fmt.Errorf("query address origin: %w", err)
	case genesis:
		return result, nil
	case kind == gen.ContractCreation:
		// The allocation import must also rule out a genesis deployment.
		_, err := queries.QueryOriginGenesis(ctx, r.chainNumeric)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return gen.AddressOrigin{}, fmt.Errorf("check genesis coverage: %w", err)
		}
		if err == nil {
			result.State = gen.AddressOriginStateNotFound
		}
		return result, nil
	}

	protocol, err := queries.QueryProtocolOrigin(ctx, r.chainNumeric, reference, address.Bytes())
	if errors.Is(err, pgx.ErrNoRows) {
		result.State = gen.AddressOriginStateNotFound
		return result, nil
	}
	if err != nil {
		return gen.AddressOrigin{}, fmt.Errorf("query protocol origin: %w", err)
	}
	result.State = gen.AddressOriginStateFound
	result.Kind = gen.AddressOriginKind(protocol.OriginKind)
	result.BlockHash = new(common.BytesToHash(protocol.BlockHash).Hex())
	result.BlockNumber = new(gen.Quantity(protocol.BlockNumber))
	if protocol.WithdrawalIndex != "" {
		result.WithdrawalIndex = new(gen.Quantity(protocol.WithdrawalIndex))
	}
	return result, nil
}
