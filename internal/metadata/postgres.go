package metadata

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/islishude/etherview/internal/decimal"
	"github.com/jackc/pgx/v5/pgtype"

	dbaccess "github.com/islishude/etherview/internal/db"
	pgx "github.com/jackc/pgx/v5"

	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/ethrpc"
)

var (
	ErrLeaseLost                = errors.New("metadata job lease is no longer owned")
	ErrExactNFTMetadataConflict = errors.New("exact NFT metadata observation conflicts with persisted source")
)

type PostgresRepository struct {
	db           dbaccess.Database
	chainID      string
	chainNumeric pgtype.Numeric
	random       io.Reader
}

func NewPostgresRepository(db dbaccess.Database, chainID string) (*PostgresRepository, error) {
	if db == nil {
		return nil, errors.New("metadata repository requires a database")
	}
	if err := validateDecimal(chainID, "repository chain ID"); err != nil {
		return nil, err
	}
	var chain pgtype.Numeric
	if err := chain.Scan(chainID); err != nil {
		return nil, err
	}
	return &PostgresRepository{db: db, chainID: chainID, chainNumeric: chain, random: rand.Reader}, nil
}

type durablePayload struct {
	ChainID     string `json:"_chain_id"`
	ResourceKey string `json:"resource_key"`
	Token       string `json:"token_address"`
	TokenID     string `json:"token_id"`
	BlockNumber string `json:"block_number"`
	BlockHash   string `json:"block_hash"`
	SourceURI   string `json:"source_uri"`
}

func (repository *PostgresRepository) EnqueueNFT(ctx context.Context, request NFTRequest) (EnqueueResult, error) {
	if err := request.Validate(); err != nil {
		return EnqueueResult{}, err
	}
	if request.ChainID != repository.chainID {
		return EnqueueResult{}, errors.New("metadata request chain differs from repository chain")
	}
	if request.MaxAttempts == 0 {
		request.MaxAttempts = DefaultMaxAttempts
	}
	key := request.idempotencyKey()
	var tokenID pgtype.Numeric
	if err := tokenID.Scan(request.TokenID); err != nil {
		return EnqueueResult{}, err
	}
	blockNumber := dbaccess.NumericFromUint64(request.BlockNumber)
	payload, err := encodePayload(request)
	if err != nil {
		return EnqueueResult{}, err
	}
	address := request.Token.Bytes()
	blockHash := request.BlockHash.Bytes()

	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("begin metadata enqueue transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	// The chain lock serializes admission with canonical changes and concurrent
	// enqueue. READ COMMITTED observes the winner after waiting for this lock.
	queries := dbgen.New(tx)
	if err := queries.StoreLegacyLockChainStatement1(ctx, &repository.chainID); err != nil {
		return EnqueueResult{}, err
	}

	canonical, err := queries.MetadataCanonicalObservation(ctx, repository.chainNumeric, blockNumber, blockHash)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("check metadata source canonicality: %w", err)
	}
	if !canonical {
		return EnqueueResult{}, errors.New("metadata source block is not canonical")
	}
	nftContract, err := queries.MetadataCanonicalNFTContract(ctx, repository.chainNumeric, address)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("check metadata NFT contract: %w", err)
	}
	if !nftContract {
		return EnqueueResult{}, errors.New("metadata token address is not a canonical ERC-721 or ERC-1155 contract")
	}

	resourceKey := request.resourceKey()
	_, err = queries.MetadataWriteInsertMetadataResource(ctx, dbgen.MetadataWriteInsertMetadataResourceParams{
		ChainID: repository.chainNumeric, ResourceKey: resourceKey, SourceUri: request.SourceURI,
		TokenAddress: address, TokenID: tokenID, ObservedBlockNumber: blockNumber, ObservedBlockHash: blockHash,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		var stored dbgen.MetadataExistingMetadataResourceRow
		stored, err = queries.MetadataExistingMetadataResource(ctx, dbgen.MetadataExistingMetadataResourceParams{
			ChainID: repository.chainNumeric, TokenAddress: address, TokenID: tokenID, ObservedBlockHash: blockHash,
		})
		if err == nil && (stored.ResourceKey != resourceKey || stored.SourceUri != request.SourceURI ||
			!bytes.Equal(stored.TokenAddress, address) || stored.TokenID != request.TokenID ||
			stored.ObservedBlockNumber != strconv.FormatUint(request.BlockNumber, 10) || !bytes.Equal(stored.ObservedBlockHash, blockHash)) {
			return EnqueueResult{}, ErrExactNFTMetadataConflict
		}
	}
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("insert NFT metadata resource: %w", err)
	}
	jobID, err := queries.MetadataWriteEnqueueMetadataJob(ctx, dbgen.MetadataWriteEnqueueMetadataJobParams{
		ChainID: repository.chainNumeric, IdempotencyKey: key, Payload: payload,
		Priority: request.Priority, MaxAttempts: int32(request.MaxAttempts),
	})
	created := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		jobID, err = queries.MetadataExistingMetadataJob(ctx, repository.chainNumeric, key)
	}
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("enqueue NFT metadata job: %w", err)
	}
	if jobID <= 0 {
		return EnqueueResult{}, errors.New("metadata database returned an invalid job ID")
	}
	if err := tx.Commit(ctx); err != nil {
		return EnqueueResult{}, fmt.Errorf("commit metadata enqueue transaction: %w", err)
	}
	return EnqueueResult{JobID: jobID, Created: created}, nil
}

func (repository *PostgresRepository) Claim(ctx context.Context, workerID string, leaseFor time.Duration) (Lease, bool, error) {
	if strings.TrimSpace(workerID) == "" || len(workerID) > 128 {
		return Lease{}, false, errors.New("metadata worker ID must contain between 1 and 128 bytes")
	}
	leaseMicros, err := durationMicroseconds(leaseFor, false)
	if err != nil {
		return Lease{}, false, fmt.Errorf("metadata lease duration: %w", err)
	}
	token, err := randomToken(repository.random)
	if err != nil {
		return Lease{}, false, fmt.Errorf("generate metadata lease token: %w", err)
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Lease{}, false, fmt.Errorf("begin metadata claim transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	queries := dbgen.New(tx)
	if err := queries.MetadataExhaustMetadataJobs(ctx, repository.chainNumeric); err != nil {
		return Lease{}, false, fmt.Errorf("finalize exhausted metadata jobs: %w", err)
	}
	job, err := queries.MetadataClaimMetadataJob(ctx, dbgen.MetadataClaimMetadataJobParams{
		LeasedBy: new(workerID), LeaseToken: new(token), LeaseMicroseconds: leaseMicros, ChainID: repository.chainNumeric,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return Lease{}, false, fmt.Errorf("commit empty metadata claim: %w", err)
		}
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, fmt.Errorf("claim metadata job: %w", err)
	}
	request, err := decodePayload(job.Payload, int64(job.MaxAttempts))
	if err != nil {
		return Lease{}, false, fmt.Errorf("decode claimed metadata job %d: %w", job.ID, err)
	}
	if job.ID <= 0 || job.Attempts <= 0 || job.Attempts > job.MaxAttempts {
		return Lease{}, false, errors.New("claimed metadata job contains invalid counters")
	}
	if request.ChainID != job.JobChainID {
		return Lease{}, false, errors.New("claimed metadata payload chain differs from its durable job")
	}
	if err := tx.Commit(ctx); err != nil {
		return Lease{}, false, fmt.Errorf("commit metadata claim: %w", err)
	}
	return Lease{
		JobID: job.ID, Token: token, Request: request,
		Attempt: uint32(job.Attempts), MaxAttempts: request.MaxAttempts,
	}, true, nil
}

func (repository *PostgresRepository) validateLease(lease Lease) error {
	if err := lease.Validate(); err != nil {
		return err
	}
	if lease.Request.ChainID != repository.chainID {
		return ErrLeaseLost
	}
	return nil
}

func (repository *PostgresRepository) Renew(ctx context.Context, lease Lease, leaseFor time.Duration) error {
	if err := repository.validateLease(lease); err != nil {
		return err
	}
	leaseMicros, err := durationMicroseconds(leaseFor, false)
	if err != nil {
		return fmt.Errorf("metadata lease duration: %w", err)
	}
	result, err := dbgen.New(repository.db).MetadataWriteRenewMetadataJob(ctx, leaseMicros, lease.JobID, new(lease.Token))
	if err != nil {
		return fmt.Errorf("renew metadata job: %w", err)
	}
	return requireOne(result)
}

func (repository *PostgresRepository) Current(ctx context.Context, lease Lease) (Current, error) {
	if err := repository.validateLease(lease); err != nil {
		return Current{}, err
	}
	request := lease.Request
	var tokenID pgtype.Numeric
	if err := tokenID.Scan(request.TokenID); err != nil {
		return Current{}, err
	}
	row, err := dbgen.New(repository.db).MetadataCurrentMetadataResource(ctx, dbgen.MetadataCurrentMetadataResourceParams{
		ChainID: repository.chainNumeric, ResourceKey: request.resourceKey(), TokenAddress: request.Token.Bytes(),
		TokenID: tokenID, ObservedBlockNumber: dbaccess.NumericFromUint64(request.BlockNumber),
		IdentityHash: request.BlockHash.Bytes(), SourceUri: request.SourceURI,
	})
	if err != nil {
		return Current{}, err
	}
	return Current{Resource: row.Exists, Canonical: row.Exists_2}, nil
}

func (repository *PostgresRepository) Finish(ctx context.Context, lease Lease, outcome Outcome) error {
	if err := repository.validateLease(lease); err != nil {
		return err
	}
	if err := outcome.validate(); err != nil {
		return err
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin metadata finish transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := lockOwnedJob(ctx, tx, lease); err != nil {
		return err
	}
	current, err := repository.lockCurrent(ctx, tx, lease.Request)
	if err != nil {
		return fmt.Errorf("recheck metadata canonical identity: %w", err)
	}
	if stale, ok := current.staleOutcome(); ok {
		outcome = stale
	}
	if err := repository.finishLocked(ctx, tx, lease, outcome, current.Resource); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit metadata finish transaction: %w", err)
	}
	return nil
}

func (repository *PostgresRepository) Retry(ctx context.Context, lease Lease, code, message string, after time.Duration) error {
	if err := repository.validateLease(lease); err != nil {
		return err
	}
	if err := validateErrorCode(code); err != nil {
		return err
	}
	message = boundedText(message, MaxStoredErrorBytes)
	retryMicros, err := durationMicroseconds(after, true)
	if err != nil {
		return fmt.Errorf("metadata retry delay: %w", err)
	}
	tx, err := repository.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin metadata retry transaction: %w", err)
	}
	defer dbaccess.Rollback(ctx, tx)
	if err := lockOwnedJob(ctx, tx, lease); err != nil {
		return err
	}
	current, err := repository.lockCurrent(ctx, tx, lease.Request)
	if err != nil {
		return fmt.Errorf("recheck retried metadata identity: %w", err)
	}
	if stale, ok := current.staleOutcome(); ok {
		if err := repository.finishLocked(ctx, tx, lease, stale, current.Resource); err != nil {
			return err
		}
	} else if lease.Attempt >= lease.MaxAttempts {
		if err := repository.finishLocked(ctx, tx, lease, terminalOutcome(StateError, "attempts_exhausted", message), true); err != nil {
			return err
		}
	} else {
		queries := dbgen.New(tx)
		result, err := queries.MetadataWriteRecordMetadataRetry(ctx, dbgen.MetadataWriteRecordMetadataRetryParams{
			ChainID: repository.chainNumeric, ResourceKey: lease.Request.resourceKey(), SourceUri: lease.Request.SourceURI,
			ObservedBlockNumber: dbaccess.NumericFromUint64(lease.Request.BlockNumber), IdentityHash: lease.Request.BlockHash.Bytes(),
			AttemptCount: int32(lease.Attempt), LastErrorCode: new(code), LastError: new(message),
		})
		if err != nil {
			return fmt.Errorf("record pending metadata retry: %w", err)
		}
		if err := requireOne(result); err != nil {
			return fmt.Errorf("record pending metadata retry: %w", err)
		}
		if err := queries.MetadataWriteInsertMetadataAttempt(ctx, dbgen.MetadataWriteInsertMetadataAttemptParams{
			ChainID: repository.chainNumeric, ResourceKey: lease.Request.resourceKey(), DurableJobID: lease.JobID,
			Attempt: int32(lease.Attempt), State: string(StateError), SourceUri: lease.Request.SourceURI,
			ErrorCode: new(code), ErrorMessage: new(message),
		}); err != nil {
			return fmt.Errorf("audit metadata retry: %w", err)
		}
		result, err = queries.MetadataWriteRetryMetadataJob(ctx, dbgen.MetadataWriteRetryMetadataJobParams{ID: lease.JobID, LeaseToken: new(lease.Token), LastError: new(code + ": " + message), RetryMicroseconds: retryMicros})
		if err != nil {
			return fmt.Errorf("queue metadata retry: %w", err)
		}
		if err := requireOne(result); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit metadata retry transaction: %w", err)
	}
	return nil
}

func (current Current) staleOutcome() (Outcome, bool) {
	if !current.Resource {
		return terminalOutcome(StateUnavailable, "superseded", "metadata source was superseded by a newer canonical observation"), true
	}
	if !current.Canonical {
		return terminalOutcome(StateUnavailable, "source_block_noncanonical", "metadata source block is no longer canonical"), true
	}
	return Outcome{}, false
}

func (repository *PostgresRepository) lockCurrent(ctx context.Context, tx pgx.Tx, request NFTRequest) (Current, error) {
	var tokenID pgtype.Numeric
	if err := tokenID.Scan(request.TokenID); err != nil {
		return Current{}, err
	}
	queries := dbgen.New(tx)
	blockNumber := dbaccess.NumericFromUint64(request.BlockNumber)
	hash := request.BlockHash.Bytes()
	matches, err := queries.MetadataLockMetadataResource(ctx, dbgen.MetadataLockMetadataResourceParams{
		ChainID: repository.chainNumeric, ResourceKey: request.resourceKey(), TokenAddress: request.Token.Bytes(),
		TokenID: tokenID, ObservedBlockNumber: blockNumber, ObservedBlockHash: hash, SourceUri: request.SourceURI,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Current{}, nil
	}
	if err != nil {
		return Current{}, err
	}
	if matches == nil {
		return Current{}, errors.New("invalid stored query value")
	}
	canonical, err := queries.MetadataCanonicalObservation(ctx, repository.chainNumeric, blockNumber, hash)
	if err != nil {
		return Current{}, err
	}
	return Current{Resource: *matches, Canonical: canonical}, nil
}

func lockOwnedJob(ctx context.Context, tx pgx.Tx, lease Lease) error {
	job, err := dbgen.New(tx).MetadataLockOwnedMetadataJob(ctx, lease.JobID, new(lease.Token))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return fmt.Errorf("lock metadata job lease: %w", err)
	}
	stored, err := decodePayload(job.Payload, int64(job.MaxAttempts))
	if err != nil {
		return fmt.Errorf("decode owned metadata job: %w", err)
	}
	if job.ChainID != stored.ChainID || !sameRequest(stored, lease.Request) || stored.MaxAttempts != lease.MaxAttempts {
		return ErrLeaseLost
	}
	return nil
}

func (repository *PostgresRepository) finishLocked(ctx context.Context, tx pgx.Tx, lease Lease, outcome Outcome, updateResource bool) error {
	var resolvedURI *string
	var mediaType *string
	var contentHash []byte
	var document []byte
	var contentSize *int64
	var errorCode *string
	var errorText *string
	if outcome.State == StateAvailable {
		resolvedURI = new(outcome.ResolvedURI)
		mediaType = new(outcome.MediaType)
		contentHash = outcome.ContentHash[:]
		document = outcome.Document
		contentSize = new(outcome.ContentSize)
	} else {
		errorCode = new(outcome.Code)
		errorText = new(outcome.Message)
	}
	queries := dbgen.New(tx)
	if updateResource {
		result, err := queries.MetadataWriteFinishMetadataResource(ctx, dbgen.MetadataWriteFinishMetadataResourceParams{
			State: string(outcome.State), ResolvedUri: resolvedURI, MediaType: mediaType, ContentHash: contentHash,
			Document: document, ContentSize: contentSize, AttemptCount: int32(lease.Attempt),
			LastErrorCode: errorCode, LastError: errorText, ChainID: repository.chainNumeric,
			ResourceKey: lease.Request.resourceKey(), IdentityHash: lease.Request.BlockHash.Bytes(),
			SourceUri: lease.Request.SourceURI, ObservedBlockNumber: dbaccess.NumericFromUint64(lease.Request.BlockNumber),
		})
		if err != nil {
			return fmt.Errorf("persist metadata outcome: %w", err)
		}
		if err := requireOne(result); err != nil {
			return fmt.Errorf("persist metadata outcome: %w", err)
		}
	}
	if err := queries.MetadataWriteInsertMetadataAttempt(ctx, dbgen.MetadataWriteInsertMetadataAttemptParams{
		ChainID: repository.chainNumeric, ResourceKey: lease.Request.resourceKey(), DurableJobID: lease.JobID,
		Attempt: int32(lease.Attempt), State: string(outcome.State), SourceUri: lease.Request.SourceURI,
		ResolvedUri: resolvedURI, MediaType: mediaType, ContentHash: contentHash, ContentSize: contentSize,
		ErrorCode: errorCode, ErrorMessage: errorText,
	}); err != nil {
		return fmt.Errorf("audit metadata outcome: %w", err)
	}
	jobStatus := "succeeded"
	if outcome.State == StateError {
		jobStatus = "failed"
	}
	summary, err := json.Marshal(map[string]any{
		"state": outcome.State, "code": outcome.Code,
		"content_hash": hashString(outcome), "content_size": outcome.ContentSize,
	})
	if err != nil {
		return fmt.Errorf("encode metadata job outcome: %w", err)
	}
	result, err := queries.MetadataWriteFinishMetadataJob(ctx, dbgen.MetadataWriteFinishMetadataJobParams{Status: jobStatus, Result: summary, LastError: errorText, ID: lease.JobID, LeaseToken: new(lease.Token)})
	if err != nil {
		return fmt.Errorf("finish metadata durable job: %w", err)
	}
	return requireOne(result)
}

func encodePayload(request NFTRequest) ([]byte, error) {
	payload, err := json.Marshal(durablePayload{
		ChainID: request.ChainID, ResourceKey: request.resourceKey(), Token: strings.ToLower(request.Token.Hex()), TokenID: request.TokenID,
		BlockNumber: strconv.FormatUint(request.BlockNumber, 10), BlockHash: strings.ToLower(request.BlockHash.Hex()),
		SourceURI: request.SourceURI,
	})
	if err != nil {
		return nil, fmt.Errorf("encode metadata job payload: %w", err)
	}
	if len(payload) > 8192 {
		return nil, errors.New("metadata job payload exceeds 8192 bytes")
	}
	return payload, nil
}

func decodePayload(payload []byte, maxAttempts int64) (NFTRequest, error) {
	if len(payload) == 0 || len(payload) > 8192 || maxAttempts <= 0 || maxAttempts > int64(MaximumMaxAttempts) {
		return NFTRequest{}, errors.New("metadata job payload or max attempts is outside bounds")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var stored durablePayload
	if err := decoder.Decode(&stored); err != nil {
		return NFTRequest{}, err
	}
	blockNumber, err := decimal.ParseUint64(stored.BlockNumber)
	if err != nil {
		return NFTRequest{}, errors.New("metadata job block number is not a canonical uint64")
	}
	address, err := ethrpc.ParseAddress(stored.Token)
	if err != nil {
		return NFTRequest{}, err
	}
	hash, err := ethrpc.ParseHash(stored.BlockHash)
	if err != nil {
		return NFTRequest{}, err
	}
	request := NFTRequest{
		Token: address, TokenID: stored.TokenID, BlockNumber: blockNumber,
		BlockHash: hash, SourceURI: stored.SourceURI, MaxAttempts: uint32(maxAttempts),
	}
	request.ChainID = stored.ChainID
	if request.resourceKey() != stored.ResourceKey {
		return NFTRequest{}, errors.New("metadata job resource key is not canonical")
	}
	return request, nil
}

func sameRequest(left, right NFTRequest) bool {
	return left.ChainID == right.ChainID && left.Token == right.Token && left.TokenID == right.TokenID &&
		left.BlockNumber == right.BlockNumber && left.BlockHash == right.BlockHash && left.SourceURI == right.SourceURI
}

func randomToken(source io.Reader) (string, error) {
	if source == nil {
		return "", errors.New("metadata random source is nil")
	}
	value := make([]byte, 32)
	if _, err := io.ReadFull(source, value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func durationMicroseconds(value time.Duration, allowZero bool) (int64, error) {
	if value < 0 || value == 0 && !allowZero {
		return 0, errors.New("duration must be positive")
	}
	microseconds := value / time.Microsecond
	if value%time.Microsecond != 0 {
		microseconds++
	}
	return int64(microseconds), nil
}

func requireOne(affected int64) error {
	if affected != 1 {
		return ErrLeaseLost
	}
	return nil
}

func hashString(outcome Outcome) any {
	if outcome.State != StateAvailable {
		return nil
	}
	return fmt.Sprintf("0x%x", outcome.ContentHash[:])
}
