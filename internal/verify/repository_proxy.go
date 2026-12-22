package verify

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ethereum/go-ethereum/common/hexutil"

	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

// CompleteProxyV2 publishes a proxy binding only while the exact submitted
// observation remains the current canonical mapping, every participating code
// identity is current, and each required interaction target retains a verified
// source publication.
func (repository *PostgresRepository) CompleteProxyV2(
	ctx context.Context,
	lease VerificationLease,
) error {
	if err := validateVerificationLease(lease); err != nil {
		return err
	}
	if lease.Job.RequestV2 == nil || lease.Job.RequestV2.Kind != JobProxy ||
		lease.Job.RequestV2.Target == nil || lease.Job.RequestV2.ProxyTarget == nil {
		return errors.New("proxy verification lease is invalid")
	}
	tx, err := repository.beginCapacityTx(ctx)
	if err != nil {
		return err
	}
	defer dbaccess.Rollback(ctx, tx)

	job, err := func() (VerificationJob, error) {
		var queryValue0 pgtype.UUID
		if err := queryValue0.Scan(lease.Job.ID); err != nil {
			return VerificationJob{}, err
		}
		row, err := dbgen.New(tx).VerifyV2LockRunningJob(ctx, queryValue0, new(lease.Token))
		if err != nil {
			return VerificationJob{}, err
		}
		return repository.decodeV2Job(dbgen.VerifyV2GetJobRow(row))
	}()
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return err
	}
	request := job.RequestV2
	if request == nil || request.Kind != JobProxy || request.Target == nil ||
		request.ProxyTarget == nil {
		return errors.New("stored proxy verification request is invalid")
	}
	if err := validateProxyVerificationSubmission(request); err != nil {
		return errors.New("stored proxy verification request is invalid")
	}
	chainID := dbaccess.NumericFromUint64(request.Target.ChainID)
	// Serialize the entire current-state read and immutable publication with
	// every proxy interaction coverage refresh. Taking this fence only in the
	// binding INSERT trigger leaves a window where a canonical-tip advance or a
	// same-block proxy/state-diff replay can replace the facts selected below.
	if err := dbgen.New(tx).VerifyInlineCompleteProxyV2Statement1(ctx, chainID); err != nil {
		return err
	}
	proxyAddress, _ := decodeFixedHex(request.Target.Address, 20)
	var submitted pgtype.Numeric
	if err := submitted.Scan(request.ProxyTarget.SubmissionContextBlockNumber); err != nil {
		return err
	}
	submissionHash, _ := decodeFixedHex(request.ProxyTarget.SubmissionContextBlockHash, 32)
	current, err := dbgen.New(tx).CurrentVerifiedProxyTarget(ctx, dbgen.CurrentVerifiedProxyTargetParams{
		ChainID: chainID, ProxyAddress: proxyAddress, SubmissionBlockNumber: submitted, SubmissionBlockHash: submissionHash,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTargetNotCanonical
	}
	if err != nil {
		return err
	}
	// The tip may have advanced without changing the submitted binding.
	// SQL checks ancestry and intervening changes from the submitted context.
	target := proxyTarget(current)
	target.SubmissionContextBlockNumber = request.ProxyTarget.SubmissionContextBlockNumber
	target.SubmissionContextBlockHash = request.ProxyTarget.SubmissionContextBlockHash
	if !current.ProxyVerified || !current.ImplementationVerified || !current.ManagementVerified ||
		request.Target.CodeHash != hexutil.Encode(current.ProxyCodeHash) ||
		request.Target.AtBlockHash != hexutil.Encode(current.BlockHash) ||
		*target != *request.ProxyTarget {
		return ErrTargetNotCanonical
	}
	var standardVersion *string
	if current.StandardVersionPresent {
		standardVersion = &current.StandardVersion
	}
	var resolution *int64
	if current.ArtifactResolutionPresent {
		resolution = &current.ArtifactResolutionID
	}
	outcome, err := json.Marshal(map[string]any{
		"kind":                            "proxy_verification_success",
		"proxy_address":                   request.Target.Address,
		"proxy_code_hash":                 request.Target.CodeHash,
		"observation_block_hash":          request.Target.AtBlockHash,
		"observation_stage_version":       2,
		"proxy_kind":                      request.ProxyTarget.Kind,
		"proxy_pattern":                   request.ProxyTarget.Pattern,
		"standard_version":                proxyOutcomeValue(request.ProxyTarget.StandardVersion),
		"implementation_address":          request.ProxyTarget.ImplementationAddress,
		"implementation_code_hash":        request.ProxyTarget.ImplementationCodeHash,
		"admin_address":                   proxyOutcomeValue(request.ProxyTarget.AdminAddress),
		"admin_code_hash":                 proxyOutcomeValue(request.ProxyTarget.AdminCodeHash),
		"beacon_address":                  proxyOutcomeValue(request.ProxyTarget.BeaconAddress),
		"beacon_code_hash":                proxyOutcomeValue(request.ProxyTarget.BeaconCodeHash),
		"management_kind":                 request.ProxyTarget.ManagementKind,
		"management_address":              proxyOutcomeValue(request.ProxyTarget.ManagementAddress),
		"management_code_hash":            proxyOutcomeValue(request.ProxyTarget.ManagementCodeHash),
		"observation_generation_id":       current.ObservationGenerationID,
		"artifact_resolution_id":          resolution,
		"beacon_generation_id":            current.BeaconGenerationID,
		"uups_generation_id":              current.UupsGenerationID,
		"submission_context_block_number": request.ProxyTarget.SubmissionContextBlockNumber,
		"submission_context_block_hash":   request.ProxyTarget.SubmissionContextBlockHash,
		"context_block_number":            current.CurrentProxyContextNumber,
		"context_block_hash":              hexutil.Encode(current.ContextHash),
	})
	if err != nil {
		return err
	}
	var id pgtype.UUID
	if err := id.Scan(job.ID); err != nil {
		return err
	}
	deadline, err := dbgen.New(tx).VerifyLeaseDeadline(ctx, id)
	if err != nil {
		return err
	}
	q := dbgen.New(tx)
	affected, err := q.VerifyInlineCompleteProxyV2Statement2(ctx, outcome, id, new(lease.Token))
	if err != nil {
		return err
	}
	if err := requireVerificationLease(affected); err != nil {
		return err
	}
	if err := q.VerifyInlineCompleteProxyV2Statement3(ctx, id, job.RequestDigest[:], outcome); err != nil {
		return err
	}
	var observationBlock, contextBlock pgtype.Numeric
	if err := observationBlock.Scan(current.CurrentProxyBlockNumber); err != nil {
		return err
	}
	if err := contextBlock.Scan(current.CurrentProxyContextNumber); err != nil {
		return err
	}
	if err := q.VerifyInlineCompleteProxyV2Statement4(ctx, dbgen.VerifyInlineCompleteProxyV2Statement4Params{
		ChainID: chainID, ProxyAddress: proxyAddress, ProxyCodeHash: current.ProxyCodeHash,
		ObservationBlockNumber: observationBlock, ObservationBlockHash: current.BlockHash,
		ProxyKind: current.ProxyKind, ProxyPattern: current.ProxyPattern, StandardVersion: standardVersion,
		ImplementationAddress: current.ImplementationAddress, ImplementationCodeHash: current.ImplementationCodeHash,
		AdminAddress: current.AdminAddress, AdminCodeHash: current.AdminCodeHash,
		BeaconAddress: current.BeaconAddress, BeaconCodeHash: current.BeaconCodeHash,
		ManagementKind: current.ManagementKind, ManagementAddress: current.ManagementAddress,
		ManagementCodeHash: current.ManagementCodeHash, ObservationGenerationID: current.ObservationGenerationID,
		ArtifactResolutionID: resolution, BeaconGenerationID: current.BeaconGenerationID, UupsGenerationID: current.UupsGenerationID,
		ContextBlockNumber: contextBlock, ContextBlockHash: current.ContextHash, VerificationJobID: id, RequestDigest: job.RequestDigest[:],
	}); err != nil {
		return err
	}
	return commitVerification(ctx, tx, deadline)
}

func proxyOutcomeValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}
