package metadata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"

	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/chaininput"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

var ErrExactNFTSourceConflict = errors.New("exact NFT metadata source observation conflicts with persisted block fact")

func (repository *PostgresRepository) NextNFTSource(ctx context.Context) (NFTSourceCandidate, bool, error) {
	row, err := dbgen.New(repository.db).MetadataNextNFTSource(ctx, repository.chainNumeric)
	if errors.Is(err, pgx.ErrNoRows) {
		return NFTSourceCandidate{}, false, nil
	}
	if err != nil {
		return NFTSourceCandidate{}, false, fmt.Errorf("select NFT metadata source candidate: %w", err)
	}
	if len(row.TokenAddress) != common.AddressLength {
		return NFTSourceCandidate{}, false, errors.New("decode NFT metadata source address")
	}
	address := common.BytesToAddress(row.TokenAddress)
	if len(row.BlockHash) != common.HashLength {
		return NFTSourceCandidate{}, false, errors.New("decode NFT metadata source block hash")
	}
	hash := common.BytesToHash(row.BlockHash)
	height, err := parseSourceBlockNumber(row.PendingBlockNumber)
	if err != nil {
		return NFTSourceCandidate{}, false, err
	}
	candidate := NFTSourceCandidate{
		ChainID: repository.chainID, Token: address, TokenID: row.PendingTokenID,
		BlockNumber: height, BlockHash: hash, Standard: NFTStandard(row.Standard),
	}
	if err := candidate.validate(); err != nil {
		return NFTSourceCandidate{}, false, fmt.Errorf("decode NFT metadata source candidate: %w", err)
	}
	return candidate, true, nil
}

func (repository *PostgresRepository) NFTSourceCanonical(ctx context.Context, candidate NFTSourceCandidate) (bool, error) {
	if err := candidate.validate(); err != nil {
		return false, err
	}
	if candidate.ChainID != repository.chainID {
		return false, errors.New("NFT metadata source chain differs from repository chain")
	}
	canonical, err := dbgen.New(repository.db).MetadataCanonicalObservation(ctx, repository.chainNumeric, dbaccess.NumericFromUint64(candidate.BlockNumber), candidate.BlockHash.Bytes())
	if err != nil {
		return false, fmt.Errorf("check NFT metadata source canonicality: %w", err)
	}
	return canonical, nil
}

func (repository *PostgresRepository) RecordNFTSource(ctx context.Context, observation NFTSourceObservation) error {
	if err := observation.validate(); err != nil {
		return err
	}
	if observation.Candidate.ChainID != repository.chainID {
		return errors.New("NFT metadata source chain differs from repository chain")
	}
	candidate := observation.Candidate
	address, hash := candidate.Token.Bytes(), candidate.BlockHash.Bytes()
	var tokenID pgtype.Numeric
	if err := tokenID.Scan(candidate.TokenID); err != nil {
		return err
	}
	queries := dbgen.New(repository.db)
	_, err := queries.MetadataWriteInsertNFTSource(ctx, dbgen.MetadataWriteInsertNFTSourceParams{
		ChainID: repository.chainNumeric, TokenAddress: address, TokenID: tokenID,
		BlockNumber: dbaccess.NumericFromUint64(candidate.BlockNumber), BlockHash: hash,
		Standard: string(candidate.Standard), State: string(observation.State),
		SourceUri: nullableString(observation.SourceURI), ErrorCode: nullableString(observation.ErrorCode),
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("insert NFT metadata source observation: %w", err)
	}
	stored, err := queries.MetadataExistingNFTSource(ctx, dbgen.MetadataExistingNFTSourceParams{
		ChainID: repository.chainNumeric, TokenAddress: address, TokenID: tokenID, BlockHash: hash,
	})
	if err != nil {
		return fmt.Errorf("read existing NFT metadata source observation: %w", err)
	}
	if !bytes.Equal(stored.TokenAddress, address) || stored.TokenID != candidate.TokenID ||
		stored.BlockNumber != strconv.FormatUint(candidate.BlockNumber, 10) || !bytes.Equal(stored.BlockHash, hash) ||
		stored.Standard != string(candidate.Standard) || stored.State != string(observation.State) ||
		!matchesNullableString(stored.SourceUri, observation.SourceURI) || !matchesNullableString(stored.ErrorCode, observation.ErrorCode) {
		return ErrExactNFTSourceConflict
	}
	return nil
}

func matchesNullableString(stored *string, value string) bool {
	if stored == nil {
		return value == ""
	}
	return value != "" && *stored == value
}

func nullableString(value string) *string {
	if value == "" {
		return nil
	}
	return new(value)
}

func (repository *PostgresRepository) WithSourceDiscovery(ctx context.Context, work func(NFTSourceRepository) error) (bool, error) {
	return dbaccess.WithSessionLock(ctx, repository.db, "etherview:nft-source:"+repository.chainID, func(db dbaccess.Database) error {
		scoped := *repository
		scoped.db = db
		return work(&scoped)
	})
}

func (repository *PostgresRepository) OpenSourceInputs(ctx context.Context, candidate NFTSourceCandidate) (*chaininput.Session, error) {
	var chain, height pgtype.Numeric
	if err := chain.Scan(candidate.ChainID); err != nil {
		return nil, err
	}
	height = dbaccess.NumericFromUint64(candidate.BlockNumber)
	return chaininput.Open(ctx, repository.db, chain, height, candidate.BlockHash, "nft-source@1")
}
