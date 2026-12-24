package query

import (
	"context"
	"errors"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/contractartifact"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/publicquery"
)

func (r *PostgresReader) ContractArtifact(ctx context.Context, address common.Address, source bool) (gen.DeveloperSource, error) {
	var result gen.DeveloperSource
	err := dbaccess.WithTransactionOptions(ctx, r.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(q *dbgen.Queries) error {
		resolved, found, err := contractartifact.ResolveCurrentInSnapshot(ctx, q, r.chainID, address.Bytes())
		if err != nil {
			return err
		}
		target, artifact := resolved.Target, resolved.Source
		if len(target.CodeHash) == 0 {
			return publicquery.ErrUnavailable
		}
		if !found || resolved.Resolution != contractartifact.ResolutionExactAddress {
			return publicquery.ErrNotFound
		}
		origin, err := q.DeveloperVerifiedOrigin(ctx, artifact.VerificationJobID)
		if err != nil {
			return err
		}
		deployment := gen.DeveloperDeployment{
			Target: gen.ContractArtifactTarget{Address: address.Hex(),
				ChainId:     r.chainID,
				BlockHash:   common.BytesToHash(target.BlockHash).Hex(),
				BlockNumber: target.BlockNumber,
				CodeHash:    common.BytesToHash(target.CodeHash).Hex()},
			VerifiedFrom: artifact.ValidFromBlock,
			MatchType:    gen.DeveloperDeploymentMatchType(artifact.MatchType),
		}
		if origin.CreationHash != "" {
			deployment.CreationBlockHash = &origin.CreationHash
			if origin.CreationIndex != "-1" {
				deployment.TransactionIndex = &origin.CreationIndex
			}
			if origin.TracePath != "" {
				deployment.TracePath = &origin.TracePath
			}
		}
		result.Deployment = deployment
		if len(artifact.ABI) > 0 && string(artifact.ABI) != "null" {
			result.Abi = new(string(artifact.ABI))
		}
		if !source {
			if result.Abi == nil {
				return publicquery.ErrNotFound
			}
			return nil
		}
		result.ContractName, result.FileName, result.CompilerVersion = artifact.ContractName, artifact.FileName, artifact.CompilerVersion
		result.Language = gen.VerifierLanguage(artifact.Language)
		result.Sources, result.Settings = string(artifact.Sources), string(artifact.Settings)
		implementation, err := contractartifact.VerifiedProxyImplementation(ctx, q, r.chainNumeric, address.Bytes(), target.CodeHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		result.Deployment.Implementation = new(common.BytesToAddress(implementation).Hex())
		return nil
	})
	return result, err
}

func (r *PostgresReader) ContractCreations(ctx context.Context, addresses []common.Address) (gen.DeveloperCreations, error) {
	var batch gen.DeveloperCreations
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return batch, err
	}
	defer dbaccess.Rollback(ctx, tx)
	tip, err := r.currentBlockCursor(ctx, tx)
	if err != nil {
		return batch, err
	}
	q := dbgen.New(tx)
	batch.BlockHash, batch.BlockNumber = tip.SnapshotHash, strconv.FormatUint(tip.SnapshotNumber, 10)
	batch.HistoryComplete, err = q.QueryAddressOriginCoverage(ctx, r.chainNumeric, dbaccess.NumericFromUint64(tip.SnapshotNumber))
	if err != nil {
		return batch, err
	}
	genesis, err := q.QueryOriginGenesis(ctx, r.chainNumeric)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return batch, err
	}
	batch.GenesisComplete = err == nil
	for _, address := range addresses {
		item := gen.DeveloperCreation{Address: address.Hex()}
		if batch.GenesisComplete {
			deployed, err := q.QueryGenesisAddressOrigin(ctx, r.chainNumeric, address.Bytes(), true)
			if err != nil {
				return gen.DeveloperCreations{}, err
			}
			if deployed {
				item.Status = "found"
				item.Kind = new(gen.DeveloperCreationKind("genesis"))
				item.BlockNumber, item.BlockHash = new("0"), new(common.BytesToHash(genesis.BlockHash).Hex())
				item.Timestamp = &genesis.BlockTime
				batch.Items = append(batch.Items, item)
				continue
			}
		}
		evidence, err := catalog.ReadCreation(ctx, q, r.chainNumeric, address)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			item.Status = "unavailable"
			if batch.HistoryComplete {
				item.Status = "not_found"
			}
		case err != nil:
			return gen.DeveloperCreations{}, err
		default:
			item.Status = "found"
			item.Kind = new(gen.DeveloperCreationKind(evidence.Kind))
			item.BlockHash, item.BlockNumber, item.Timestamp = &evidence.BlockHash, &evidence.BlockNumber, &evidence.Timestamp
			item.Creator, item.Factory, item.TracePath = &evidence.Creator, evidence.Factory, evidence.TracePath
			item.TransactionHash, item.TransactionIndex = &evidence.TransactionHash, new(strconv.FormatInt(evidence.TransactionIndex, 10))
			item.CreationBytecode = &evidence.Bytecode
		}
		batch.Items = append(batch.Items, item)
	}
	return batch, tx.Commit(ctx)
}
