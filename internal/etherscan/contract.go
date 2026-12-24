package etherscan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"

	"github.com/islishude/etherview/internal/contractartifact"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/jsonstrict"
)

type sourceCodeResult struct {
	SourceCode           string `json:"SourceCode"`
	ABI                  string `json:"ABI"`
	ContractName         string `json:"ContractName"`
	CompilerVersion      string `json:"CompilerVersion"`
	CompilerType         string `json:"CompilerType"`
	OptimizationUsed     string `json:"OptimizationUsed"`
	Runs                 string `json:"Runs"`
	ConstructorArguments string `json:"ConstructorArguments"`
	EVMVersion           string `json:"EVMVersion"`
	Library              string `json:"Library"`
	ContractFileName     string `json:"ContractFileName"`
	LicenseType          string `json:"LicenseType"`
	Proxy                string `json:"Proxy"`
	Implementation       string `json:"Implementation"`
	SwarmSource          string `json:"SwarmSource"`
	SimilarMatch         string `json:"SimilarMatch"`
	MatchKind            string `json:"MatchKind"`
}

type verifiedContractRecord struct {
	contractartifact.Source
	Implementation string
}

func (b *PostgresBackend) verifiedContract(ctx context.Context, values url.Values, includeBinding bool) (verifiedContractRecord, error) {
	account, err := parseAddressParameter(values.Get("address"), "address")
	if err != nil {
		return verifiedContractRecord{}, err
	}

	address := account.Bytes()
	var record verifiedContractRecord
	err = dbaccess.WithTransactionOptions(ctx, b.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(queries *dbgen.Queries) error {
		resolved, found, err := contractartifact.ResolveCurrentInSnapshot(ctx, queries, b.chain, address)
		if err != nil {
			return fmt.Errorf("resolve verified contract: %w", err)
		}
		if len(resolved.Target.CodeHash) == 0 {
			return ErrStateUnavailable
		}
		// Both tools skip submission after a successful preflight. Neither
		// borrowed code nor an implementation verifies this deployment.
		if !found || resolved.Resolution != contractartifact.ResolutionExactAddress {
			return ErrContractUnverified
		}
		record.Source = resolved.Source
		if !includeBinding {
			return nil
		}
		implementation, err := contractartifact.VerifiedProxyImplementation(ctx, queries, dbaccess.NumericFromUint64(b.chainID), address, resolved.Target.CodeHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("query verified proxy binding: %w", err)
		}
		if len(implementation) != common.AddressLength {
			return errors.New("stored verified proxy implementation is invalid")
		}
		record.Implementation = common.BytesToAddress(implementation).Hex()
		return nil
	})
	if err != nil {
		return verifiedContractRecord{}, err
	}
	if err := validateVerifiedSource(record.Source); err != nil {
		return verifiedContractRecord{}, err
	}
	return record, nil
}

func validateVerifiedSource(record contractartifact.Source) error {
	if record.Language != "solidity" && record.Language != "yul" && record.Language != "geas" && record.Language != "vyper" {
		return fmt.Errorf("stored verified contract has unsupported language %q", record.Language)
	}
	if record.MatchType != "full" && record.MatchType != "partial" {
		return fmt.Errorf("stored verified contract has unsupported match kind %q", record.MatchType)
	}
	if strings.TrimSpace(record.CompilerVersion) == "" || strings.TrimSpace(record.ContractName) == "" {
		return errors.New("stored verified contract identity is incomplete")
	}
	if _, err := compactJSON(record.Sources); err != nil {
		return fmt.Errorf("decode verified contract sources: %w", err)
	}
	if _, err := compactJSON(record.Settings); err != nil {
		return fmt.Errorf("decode verified contract settings: %w", err)
	}
	return nil
}

func (b *PostgresBackend) contractABI(ctx context.Context, values url.Values) (string, error) {
	record, err := b.verifiedContract(ctx, values, false)
	if err != nil {
		return "", err
	}
	if len(record.ABI) == 0 || string(record.ABI) == "null" {
		return "", ErrContractUnverified
	}
	abi, err := compactJSON(record.ABI)
	if err != nil {
		return "", fmt.Errorf("decode verified contract ABI: %w", err)
	}
	return abi, nil
}

func (b *PostgresBackend) contractSource(ctx context.Context, values url.Values) ([]sourceCodeResult, error) {
	record, err := b.verifiedContract(ctx, values, true)
	if err != nil {
		return nil, err
	}
	sources, err := compactJSON(record.Sources)
	if err != nil {
		return nil, fmt.Errorf("decode verified contract sources: %w", err)
	}
	abi := ""
	if len(record.ABI) != 0 && string(record.ABI) != "null" {
		abi, err = compactJSON(record.ABI)
		if err != nil {
			return nil, fmt.Errorf("decode verified contract ABI: %w", err)
		}
	}
	settings, err := sourceSettings(record.Settings)
	if err != nil {
		return nil, err
	}
	proxy := "0"
	if record.Implementation != "" {
		proxy = "1"
	}
	compilerType := "solc"
	contractFileName := ""
	if record.Language == "vyper" {
		compilerType = "vyper"
		contractFileName = record.FileName
		record.CompilerVersion = "vyper:" + record.CompilerVersion
	}
	if record.Language == "geas" {
		compilerType = "geas"
		contractFileName = record.FileName
	}
	return []sourceCodeResult{{
		SourceCode: sources, ABI: abi, ContractName: record.ContractName,
		CompilerVersion: record.CompilerVersion, CompilerType: compilerType,
		OptimizationUsed: settings.optimized,
		Runs:             settings.runs, ConstructorArguments: settings.constructorArguments,
		EVMVersion: settings.evmVersion, Library: settings.libraries,
		ContractFileName: contractFileName, LicenseType: settings.licenseType,
		Proxy: proxy, Implementation: record.Implementation,
		MatchKind: record.MatchType,
	}}, nil
}

type contractSettings struct {
	optimized            string
	runs                 string
	evmVersion           string
	libraries            string
	constructorArguments string
	licenseType          string
}

func sourceSettings(raw []byte) (contractSettings, error) {
	var object map[string]json.RawMessage
	if err := jsonstrict.DecodeSingle(raw, &object); err != nil {
		return contractSettings{}, fmt.Errorf("decode verified contract settings: %w", err)
	}
	result := contractSettings{optimized: "0", runs: "0"}
	if mode := object["optimize"]; len(mode) > 0 {
		var value string
		if json.Unmarshal(mode, &value) != nil || (value != "gas" && value != "codesize" && value != "none") {
			return contractSettings{}, errors.New("invalid Vyper optimization mode")
		}
		if value != "none" {
			result.optimized = "1"
		}
	}
	if optimizerRaw := object["optimizer"]; len(optimizerRaw) != 0 {
		var optimizer struct {
			Enabled bool            `json:"enabled"`
			Runs    json.RawMessage `json:"runs"`
		}
		if err := jsonstrict.DecodeSingle(optimizerRaw, &optimizer); err != nil {
			return contractSettings{}, fmt.Errorf("decode optimizer settings: %w", err)
		}
		if optimizer.Enabled {
			result.optimized = "1"
		}
		if len(optimizer.Runs) != 0 {
			runs, err := jsonDecimal(optimizer.Runs)
			if err != nil {
				return contractSettings{}, fmt.Errorf("decode optimizer runs: %w", err)
			}
			result.runs = runs
		}
	}
	if value := object["evmVersion"]; len(value) != 0 {
		if err := json.Unmarshal(value, &result.evmVersion); err != nil {
			return contractSettings{}, fmt.Errorf("decode EVM version: %w", err)
		}
	}
	if value := object["libraries"]; len(value) != 0 {
		var err error
		result.libraries, err = compactJSON(value)
		if err != nil {
			return contractSettings{}, fmt.Errorf("decode libraries: %w", err)
		}
	}
	for key, destination := range map[string]*string{
		"constructorArguments": &result.constructorArguments,
		"licenseType":          &result.licenseType,
	} {
		if value := object[key]; len(value) != 0 {
			if err := json.Unmarshal(value, destination); err != nil {
				return contractSettings{}, fmt.Errorf("decode %s: %w", key, err)
			}
		}
	}
	return result, nil
}

func jsonDecimal(raw json.RawMessage) (string, error) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
	}
	if !decimal.ValidUint256(text) {
		return "", errors.New("not a canonical uint256 decimal")
	}
	return text, nil
}
