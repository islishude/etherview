package verify

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/jackc/pgx/v5"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

var (
	ErrProxyVerificationTargetUnavailable  = errors.New("proxy verification target unavailable")
	ErrProxySourceUnverified               = errors.New("proxy source code not verified")
	ErrProxyImplementationUnverified       = errors.New("proxy implementation source code not verified")
	ErrProxyExpectedImplementationMismatch = errors.New("expected implementation does not match canonical proxy implementation")
)

// ProxySubmission identifies an existing exact binding or the request that
// the worker must recheck before publishing a new one.
type ProxySubmission struct {
	BindingJobID string
	Request      SubmissionV2
}

// ResolveProxyVerificationTarget reads the writer once for both protocols.
// The expected implementation is a precondition. Only the observed address
// can become the target, including when reusing an existing job.
func (r TargetResolver) ResolveProxyVerificationTarget(ctx context.Context, address common.Address, expected *common.Address) (ProxySubmission, error) {
	row, err := dbgen.New(r.DB).CurrentVerifiedProxyTarget(ctx, dbgen.CurrentVerifiedProxyTargetParams{
		ChainID: dbaccess.NumericFromUint64(r.ChainID), ProxyAddress: address.Bytes(), Principal: new(admissionPrincipal(ctx)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ProxySubmission{}, ErrProxyVerificationTargetUnavailable
	}
	if err != nil {
		return ProxySubmission{}, fmt.Errorf("query proxy verification target: %w", err)
	}
	target := proxyTarget(row)
	request := SubmissionV2{
		Kind: JobProxy,
		Target: &VerificationTarget{
			ChainID: r.ChainID, Address: address.Hex(),
			CodeHash: hexutil.Encode(row.ProxyCodeHash), AtBlockHash: hexutil.Encode(row.BlockHash),
		},
		ProxyTarget: target,
	}
	if row.StandardVersionPresent != (row.StandardVersion != "") || validateProxyVerificationSubmission(&request) != nil {
		return ProxySubmission{}, ErrProxyVerificationTargetUnavailable
	}
	switch {
	case !row.ProxyVerified:
		return ProxySubmission{}, ErrProxySourceUnverified
	case !row.ImplementationVerified:
		return ProxySubmission{}, ErrProxyImplementationUnverified
	case !row.ManagementVerified:
		return ProxySubmission{}, ErrProxyVerificationTargetUnavailable
	case expected != nil && *expected != common.BytesToAddress(row.ImplementationAddress):
		return ProxySubmission{}, ErrProxyExpectedImplementationMismatch
	case row.BindingPresent:
		if !validUUID(row.BindingJobID) {
			return ProxySubmission{}, errors.New("stored proxy binding has an invalid verification job ID")
		}
		return ProxySubmission{BindingJobID: row.BindingJobID}, nil
	default:
		return ProxySubmission{Request: request}, nil
	}
}

func proxyTarget(row dbgen.CurrentVerifiedProxyTargetRow) *ProxyVerificationTarget {
	target := &ProxyVerificationTarget{
		Kind:                         row.ProxyKind,
		Pattern:                      row.ProxyPattern,
		StandardVersion:              row.StandardVersion,
		SubmissionContextBlockNumber: row.CurrentProxyContextNumber,
		SubmissionContextBlockHash:   hexutil.Encode(row.ContextHash),
		ImplementationAddress:        hexutil.Encode(row.ImplementationAddress),
		ImplementationCodeHash:       hexutil.Encode(row.ImplementationCodeHash),
		AdminAddress:                 optionalProxyHex(row.AdminAddress),
		AdminCodeHash:                optionalProxyHex(row.AdminCodeHash),
		BeaconAddress:                optionalProxyHex(row.BeaconAddress),
		BeaconCodeHash:               optionalProxyHex(row.BeaconCodeHash),
		ManagementKind:               row.ManagementKind,
		ManagementAddress:            optionalProxyHex(row.ManagementAddress),
		ManagementCodeHash:           optionalProxyHex(row.ManagementCodeHash),
		ObservationGenerationID:      strconv.FormatInt(row.ObservationGenerationID, 10),
		BeaconGenerationID:           optionalProxyGeneration(row.BeaconGenerationID),
		UUPSGenerationID:             optionalProxyGeneration(row.UupsGenerationID),
	}
	if row.ArtifactResolutionPresent {
		target.ArtifactResolutionID = strconv.FormatInt(row.ArtifactResolutionID, 10)
	}
	target.ExpectedImplementation = target.ImplementationAddress
	return target
}

func optionalProxyHex(value []byte) string {
	if len(value) == 0 {
		return ""
	}
	return hexutil.Encode(value)
}

func optionalProxyGeneration(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}
