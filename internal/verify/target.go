package verify

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"github.com/islishude/etherview/internal/enrich"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
)

var ErrTargetUnavailable = errors.New("canonical verification target is unavailable")

// VerificationTarget is the exact canonical code and optional creation
// identity that a caller resolved from local PostgreSQL facts. External
// adapters may compare data against it, but they never get to select or replace
// these fields. GenesisPredeploy authorizes an absent creation identity only
// when the repository can revalidate the exact authenticated Genesis code.
type VerificationTarget struct {
	ChainID          uint64
	Address          string
	CodeHash         string
	AtBlockHash      string
	CreationBytecode string
	RuntimeBytecode  string
	GenesisPredeploy bool            `json:"genesis_predeploy,omitempty"`
	Attachment       int64           `json:"attachment,omitempty"`
	BundleRevision   int64           `json:"bundle_revision,omitempty"`
	Origin           *CreationOrigin `json:"origin,omitempty"`
}

// CreationOrigin identifies the precise receipt or nested creation frame.
// Genesis has no transaction and uses index -1. Only frames depend on trace.
type CreationOrigin struct {
	BlockHash        string `json:"block_hash"`
	Attachment       int64  `json:"attachment"`
	BundleRevision   int64  `json:"bundle_revision"`
	TransactionIndex int64  `json:"transaction_index"`
	TracePath        string `json:"trace_path,omitempty"`
	TraceJob         int64  `json:"trace_job,omitempty"`
	TraceGeneration  int64  `json:"trace_generation,omitempty"`
}

// TargetResolver pins native requests to the chain's writer.
type TargetResolver struct {
	TraceEnabled  bool
	DB            dbaccess.Database
	ChainID       uint64
	MaxInputBytes int
}

// ResolveVerificationTarget selects the current deployment from local facts.
// A supplied transaction must contain that creation at the exact selected
// position. It cannot direct the worker to an older deployment.
func (r TargetResolver) ResolveVerificationTarget(ctx context.Context, address string, creationTx *common.Hash) (VerificationTarget, error) {
	if r.DB == nil || r.ChainID == 0 || !common.IsHexAddress(address) {
		return VerificationTarget{}, ErrTargetUnavailable
	}
	maximum := r.MaxInputBytes
	if maximum <= 0 {
		maximum = defaultCompilerInputBytes
	}
	address = strings.ToLower(common.HexToAddress(address).Hex())
	params := dbgen.VerifyResolveTargetParams{
		ChainID: dbaccess.NumericFromUint64(r.ChainID), ContractAddressHex: address, Address: common.HexToAddress(address).Bytes(),
	}
	if creationTx != nil {
		params.CreationTxHash = creationTx.Bytes()
	}
	row, err := dbgen.New(r.DB).VerifyResolveTarget(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		if creationTx != nil && r.TraceEnabled {
			if err := r.requestCreationTrace(ctx, params); err != nil {
				return VerificationTarget{}, err
			}
		}
		return VerificationTarget{}, ErrTargetUnavailable
	}
	if err != nil {
		return VerificationTarget{}, err
	}
	if len(row.CodeHash) != 32 || len(row.BlockHash) != 32 || len(row.Code) == 0 || len(row.Code) > maximum || !bytes.Equal(crypto.Keccak256(row.Code), row.CodeHash) {
		return VerificationTarget{}, ErrTargetUnavailable
	}
	creation := ""
	if !row.GenesisPredeploy {
		code, decodeErr := decodeBytecode(row.CreationBytecode)
		if decodeErr != nil || len(code) == 0 || len(code) > maximum {
			return VerificationTarget{}, ErrTargetUnavailable
		}
		creation = "0x" + hex.EncodeToString(code)
	}
	return VerificationTarget{
		ChainID: r.ChainID, Address: address,
		CodeHash:         "0x" + hex.EncodeToString(row.CodeHash),
		AtBlockHash:      "0x" + hex.EncodeToString(row.BlockHash),
		CreationBytecode: creation, RuntimeBytecode: "0x" + hex.EncodeToString(row.Code),
		GenesisPredeploy: row.GenesisPredeploy, Attachment: row.Attachment,
		BundleRevision: row.BundleRevision,
		Origin: &CreationOrigin{
			BlockHash:  "0x" + hex.EncodeToString(row.CreationHash),
			Attachment: row.CreationAttachment, BundleRevision: row.CreationRevision,
			TransactionIndex: row.CreationIndex, TracePath: row.TracePath,
			TraceJob: row.TraceJob, TraceGeneration: row.TraceGeneration,
		},
	}, nil
}

// Request only the hinted block. Allow one retry per canonical attachment
// and bundle revision, independent of previous operator replays. A worker
// can never observe the new input without its corresponding stage request.
func (r TargetResolver) requestCreationTrace(ctx context.Context, params dbgen.VerifyResolveTargetParams) error {
	tx, err := r.DB.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer dbaccess.Rollback(ctx, tx)
	q := dbgen.New(tx)
	row, err := q.VerifyRequestCreationTrace(ctx, params.ChainID, params.CreationTxHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	number, err := strconv.ParseUint(row.Height, 10, 64)
	if err != nil {
		return err
	}
	queue, err := enrich.NewPostgresJobQueue(r.DB)
	if err != nil {
		return err
	}
	request := enrich.EnqueueRequest{Stage: enrich.TraceStage, ChainID: strconv.FormatUint(r.ChainID, 10), BlockHash: common.BytesToHash(row.BlockHash), BlockNumber: number}
	if row.Generation > 1 {
		request.Replay = enrich.ReplaySource{Kind: "verification-trace", Key: strconv.FormatInt(row.Attachment, 10) + "/" + strconv.FormatInt(row.BundleRevision, 10)}
	}
	result, err := queue.EnqueueTx(ctx, tx, request)
	if err != nil {
		return err
	}
	if row.Generation > 1 && !result.Created && !result.Replayed {
		return nil
	}
	// The canonical position can change while enqueue waits for publication.
	_, err = q.VerifyLockCreation(ctx, dbgen.VerifyLockCreationParams{
		ChainID: params.ChainID, BlockHash: row.BlockHash, Attachment: row.Attachment, BundleRevision: row.BundleRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := q.BlockInputSubmit(ctx, dbgen.BlockInputSubmitParams{ChainID: params.ChainID, BlockNumber: dbaccess.NumericFromUint64(number), BlockHash: row.BlockHash, Kind: enrich.TraceStage.String(), Generation: row.Generation}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
