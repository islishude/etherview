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
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

var ErrExactNFTUpdateConflict = errors.New("exact NFT metadata update observation conflicts with persisted log fact")

func (repository *PostgresRepository) NextNFTUpdate(ctx context.Context) (NFTUpdateCandidate, bool, error) {
	row, err := dbgen.New(repository.db).MetadataNextNFTUpdateLog(ctx, dbgen.MetadataNextNFTUpdateLogParams{
		ChainID: repository.chainNumeric, Topic0: metadataUpdateTopic[:], Topic02: batchMetadataUpdateTopic[:], Topic03: erc1155URITopic[:],
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return NFTUpdateCandidate{}, false, nil
	}
	if err != nil {
		return NFTUpdateCandidate{}, false, fmt.Errorf("select NFT metadata update candidate: %w", err)
	}
	if row.LogIndex < 0 || len(row.BlockHash) != common.HashLength || len(row.TxHash) != common.HashLength ||
		len(row.Address) != common.AddressLength {
		return NFTUpdateCandidate{}, false, errors.New("decode NFT metadata update identity")
	}
	height, err := parseSourceBlockNumber(row.LogBlockNumber)
	if err != nil {
		return NFTUpdateCandidate{}, false, err
	}
	candidate := NFTUpdateCandidate{
		ChainID: repository.chainID, BlockNumber: height, BlockHash: common.BytesToHash(row.BlockHash),
		LogIndex: uint64(row.LogIndex), TransactionHash: common.BytesToHash(row.TxHash),
		Token: common.BytesToAddress(row.Address), Standard: NFTStandard(row.Standard), Raw: row.Raw,
	}
	if err := candidate.validate(); err != nil {
		return NFTUpdateCandidate{}, false, fmt.Errorf("decode NFT metadata update candidate: %w", err)
	}
	return candidate, true, nil
}

func (repository *PostgresRepository) RecordNFTUpdate(ctx context.Context, observation NFTUpdateObservation) (bool, error) {
	if err := observation.validate(); err != nil {
		return false, err
	}
	if observation.Candidate.ChainID != repository.chainID {
		return false, errors.New("NFT metadata update chain differs from repository chain")
	}
	candidate := observation.Candidate
	var from, to pgtype.Numeric
	if observation.State == NFTUpdateAccepted {
		if err := from.Scan(observation.FromTokenID); err != nil {
			return false, err
		}
		if err := to.Scan(observation.ToTokenID); err != nil {
			return false, err
		}
	}
	blockNumber := dbaccess.NumericFromUint64(candidate.BlockNumber)
	hash := candidate.BlockHash.Bytes()
	queries := dbgen.New(repository.db)
	_, err := queries.MetadataWriteInsertNFTUpdateObservation(ctx, dbgen.MetadataWriteInsertNFTUpdateObservationParams{
		ChainID: repository.chainNumeric, BlockNumber: blockNumber, BlockHash: hash, LogIndex: int64(candidate.LogIndex),
		TokenAddress: candidate.Token.Bytes(), Standard: string(candidate.Standard), EventKind: string(observation.Kind),
		State: string(observation.State), FromTokenID: from, ToTokenID: to, ErrorCode: nullableString(observation.ErrorCode),
	})
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("insert NFT metadata update observation: %w", err)
	}
	stored, err := queries.MetadataExistingNFTUpdateObservation(ctx, dbgen.MetadataExistingNFTUpdateObservationParams{
		ChainID: repository.chainNumeric, BlockNumber: blockNumber, BlockHash: hash, LogIndex: int64(candidate.LogIndex),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read existing NFT metadata update observation: %w", err)
	}
	if stored.BlockNumber != strconv.FormatUint(candidate.BlockNumber, 10) || !bytes.Equal(stored.BlockHash, hash) ||
		stored.LogIndex != int64(candidate.LogIndex) || !bytes.Equal(stored.TokenAddress, candidate.Token.Bytes()) ||
		stored.Standard != string(candidate.Standard) || stored.EventKind != string(observation.Kind) ||
		stored.State != string(observation.State) || stored.FromTokenID != observation.FromTokenID ||
		stored.ToTokenID != observation.ToTokenID || !matchesNullableString(stored.ErrorCode, observation.ErrorCode) {
		return false, ErrExactNFTUpdateConflict
	}
	canonical, err := queries.MetadataCanonicalObservation(ctx, repository.chainNumeric, blockNumber, hash)
	if err != nil {
		return false, fmt.Errorf("recheck existing NFT metadata update canonicality: %w", err)
	}
	return canonical, nil
}
