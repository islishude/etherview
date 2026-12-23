package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abicontract"
	"github.com/islishude/etherview/internal/abidecode"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
)

const maxReadTimeLogABICandidates = 16

type logABICandidate struct {
	fixedImplementation bool
	abi                 []byte
	source              abicontract.Source
	sourceKind          string
	address             common.Address
	codeHash            common.Hash
	selectorScope       common.Hash
	validFrom           uint64
	validTo             pgtype.Text
}

// The cache belongs to a single page and database snapshot. A trace may
// distinguish different executions at one address within the same block.
type logDecoderKey struct {
	block, code common.Hash
	address     common.Address
	exact       bool
}
type logDecoder struct {
	identity            abidecode.Identity
	registry            *abidecode.Registry
	provenance          map[abicontract.Source]ABISource
	fixedImplementation bool
}
type logReadBudget struct {
	bytes, candidates int
	decoders          map[logDecoderKey]logDecoder
}

func resolveTransactionLogDecodingBudget(
	ctx context.Context,
	tx pgx.Tx,
	chainID string,
	blockNumber uint64,
	blockHash []byte,
	address common.Address,
	topics []common.Hash,
	data []byte,
	row dbgen.CatalogTransactionLogsRow,
	budget *logReadBudget,
) (TransactionLogDecoding, error) {
	stored, hasStored, err := publicPersistedLogDecoding(row)
	if err != nil {
		return TransactionLogDecoding{}, err
	}
	// A published signature indexes the event, not its values. Reuse the
	// bounded, page-local decoder for both newly bound and indexed logs.
	if stored.Status == "decoded" && len(stored.Arguments) == 0 {
		hasStored = false
	}
	if hasStored && (!bytes.Equal(row.TargetAddress, address[:]) ||
		row.Source != nil && *row.Source == string(abicontract.SourceProxyImplementation)) {
		hasStored = false
	}
	var executionHash *common.Hash
	if row.ExecutionCodeHash != nil {
		executionHash = new(common.BytesToHash(row.ExecutionCodeHash))
		hasStored = hasStored && bytes.Equal(row.TargetCodeHash, row.ExecutionCodeHash)
	}
	if hasStored && (stored.Confidence == "verified" || stored.Confidence == "high") {
		return stored, nil
	}

	key := logDecoderKey{block: common.BytesToHash(blockHash), address: address, exact: executionHash != nil}
	if executionHash != nil {
		key.code = *executionHash
	}
	decoder, ok := budget.decoders[key]
	if !ok {
		var failure TransactionLogDecoding
		decoder, failure, err = budget.prepare(ctx, tx, chainID, blockNumber, blockHash, address, executionHash)
		if err != nil || failure.Status != "" {
			return failure, err
		}
		if budget.decoders == nil {
			budget.decoders = make(map[logDecoderKey]logDecoder)
		}
		budget.decoders[key] = decoder
	}
	if decoder.registry == nil {
		if hasStored {
			return stored, nil
		}
		return emptyLogDecoding("unavailable", "no ABI is available for the log address at this block"), nil
	}
	result := decoder.registry.DecodeLog(decoder.identity, topics, data)
	if result.Source == abicontract.SourceProxyImplementation && !decoder.fixedImplementation {
		return emptyLogDecoding("ambiguous", "no execution frame identifies the implementation for this log"), nil
	}
	if result.Status == abidecode.DecodeUnknown && hasStored {
		return stored, nil
	}
	return publicDecodeResult(result, decoder.provenance), nil
}

func (budget *logReadBudget) prepare(ctx context.Context, tx pgx.Tx, chainID string, blockNumber uint64, blockHash []byte, address common.Address, executionHash *common.Hash) (logDecoder, TransactionLogDecoding, error) {
	identity, candidates, err := loadLogABICandidatesForCodeHash(ctx, tx, chainID, blockNumber, blockHash, address, executionHash)
	if err != nil {
		return logDecoder{}, TransactionLogDecoding{}, err
	}
	if len(candidates) == 0 {
		return logDecoder{}, TransactionLogDecoding{}, nil
	}
	if len(candidates) > maxReadTimeLogABICandidates {
		return logDecoder{}, emptyLogDecoding("malformed", "ABI candidate limit exceeded"), nil
	}

	registry := abidecode.NewRegistry()
	provenance := make(map[abicontract.Source]ABISource, len(candidates))
	for _, candidate := range candidates {

		if budget.candidates <= 0 || len(candidate.abi) > budget.bytes {
			return logDecoder{}, emptyLogDecoding("unavailable", "page ABI decoding budget exhausted"), nil
		}
		budget.candidates--
		budget.bytes -= len(candidate.abi)
		var validTo *uint64
		if candidate.validTo.Valid {
			value, err := strconv.ParseUint(candidate.validTo.String, 10, 64)
			if err != nil {
				return logDecoder{}, TransactionLogDecoding{}, ErrCorruptData
			}
			validTo = &value
		}
		binding := abidecode.Binding{
			Identity: identity, Source: candidate.source,
			SourceAddress: candidate.address, SourceCodeHash: candidate.codeHash,
			SelectorScope:  candidate.selectorScope,
			ValidFromBlock: candidate.validFrom, ValidToBlock: validTo,
		}
		if err := registry.RegisterJSON(binding, candidate.abi); err != nil {
			return logDecoder{}, emptyLogDecoding("malformed", "stored ABI document is invalid or exceeds decoding limits"), nil
		}
		provenance[candidate.source] = ABISource{
			Kind: candidate.sourceKind, Address: candidate.address.Hex(), CodeHash: candidate.codeHash.Hex(),
		}
	}
	return logDecoder{identity, registry, provenance, candidates[0].fixedImplementation}, TransactionLogDecoding{}, nil
}

func loadLogABICandidates(
	ctx context.Context,
	tx pgx.Tx,
	chainID string,
	blockNumber uint64,
	blockHash []byte,
	address common.Address,
) (abidecode.Identity, []logABICandidate, error) {
	return loadLogABICandidatesForCodeHash(
		ctx, tx, chainID, blockNumber, blockHash, address, nil,
	)
}

func loadLogABICandidatesForCodeHash(
	ctx context.Context,
	tx pgx.Tx,
	chainID string,
	blockNumber uint64,
	blockHash []byte,
	address common.Address,
	codeHash *common.Hash,
) (abidecode.Identity, []logABICandidate, error) {
	identity := abidecode.Identity{
		ChainID: chainID, Address: address, BlockNumber: blockNumber,
		BlockHash: common.BytesToHash(blockHash),
	}
	var expectedCodeHash []byte
	if codeHash != nil {
		identity.CodeHash = *codeHash
		expectedCodeHash = codeHash[:]
	}
	var chain pgtype.Numeric
	if err := chain.Scan(chainID); err != nil {
		return identity, nil, fmt.Errorf("load log ABI candidates: %w", err)
	}
	rows, err := dbgen.New(tx).CatalogTransactionLogABICandidates(ctx, dbgen.CatalogTransactionLogABICandidatesParams{
		ChainID: chain, Address: address[:], MaxBlockNumber: dbaccess.NumericFromUint64(blockNumber),
		Limit: maxReadTimeLogABICandidates + 1, CodeHash: expectedCodeHash,
	})
	if err != nil {
		return identity, nil, fmt.Errorf("load log ABI candidates: %w", err)
	}

	var candidates []logABICandidate
	for _, row := range rows {
		if len(row.TargetCodeHash) != common.HashLength || len(row.SourceAddress) != common.AddressLength ||
			len(row.SourceCodeHash) != common.HashLength || len(row.SelectorScope) != common.HashLength {
			return identity, nil, ErrCorruptData
		}
		validFrom, err := strconv.ParseUint(row.ValidFromBlock, 10, 64)
		if err != nil {
			return identity, nil, ErrCorruptData
		}
		validTo, err := dbaccess.NumericText(row.ValidToBlock)
		if err != nil {
			return identity, nil, fmt.Errorf("scan log ABI candidate: %w", err)
		}
		identity.CodeHash = common.BytesToHash(row.TargetCodeHash)
		candidates = append(candidates, logABICandidate{
			fixedImplementation: row.FixedImplementation,
			abi:                 row.Abi, source: abicontract.Source(row.RegistrySource), sourceKind: row.SourceKind,
			address: common.BytesToAddress(row.SourceAddress), codeHash: common.BytesToHash(row.SourceCodeHash),
			selectorScope: common.BytesToHash(row.SelectorScope), validFrom: validFrom, validTo: validTo,
		})
	}

	return identity, candidates, nil
}

func publicPersistedLogDecoding(row dbgen.CatalogTransactionLogsRow) (TransactionLogDecoding, bool, error) {
	if row.Status == nil {
		return TransactionLogDecoding{}, false, nil
	}
	result := emptyLogDecoding(*row.Status, "")
	if row.Warning != nil {
		result.Warning = *row.Warning
	}
	if row.Signature != nil {
		result.Signature = *row.Signature
	}
	if row.Confidence != nil {
		result.Confidence = *row.Confidence
	}
	if result.Signature != "" {
		if open := len(result.Signature) - 1; open > 0 {
			for open >= 0 && result.Signature[open] != '(' {
				open--
			}
			if open > 0 {
				result.EventName = result.Signature[:open]
			}
		}
	}
	if len(row.Arguments) > 0 && !json.Valid(row.Arguments) {
		return TransactionLogDecoding{}, false, ErrCorruptData
	}
	if len(row.Candidates) > 0 && !json.Valid(row.Candidates) {
		return TransactionLogDecoding{}, false, ErrCorruptData
	}
	if len(row.Arguments) > 0 {
		if err := json.Unmarshal(row.Arguments, &result.Arguments); err != nil {
			return TransactionLogDecoding{}, false, ErrCorruptData
		}
	}
	if len(row.Candidates) > 0 {
		if err := json.Unmarshal(row.Candidates, &result.Candidates); err != nil {
			return TransactionLogDecoding{}, false, ErrCorruptData
		}
	}
	if row.Source != nil {
		kind := mapStoredABISource(*row.Source)
		if kind == "" {
			return TransactionLogDecoding{}, false, ErrCorruptData
		}
		result.ABISource = &ABISource{Kind: kind}
		sourceAddress, sourceCodeHash := row.SourceAddress, row.SourceCodeHash
		if len(sourceAddress) == 0 && kind != "proxy_implementation" {
			sourceAddress, sourceCodeHash = row.TargetAddress, row.TargetCodeHash
		}
		if len(sourceAddress) != common.AddressLength || len(sourceCodeHash) != common.HashLength {
			return TransactionLogDecoding{}, false, ErrCorruptData
		}
		result.ABISource.Address = common.BytesToAddress(sourceAddress).Hex()
		result.ABISource.CodeHash = common.BytesToHash(sourceCodeHash).Hex()
	}
	if result.Status == "ambiguous" {
		result.EventName, result.Signature = "", ""
		result.Arguments = []TransactionLogArgument{}
		result.ABISource = nil
	}
	return result, true, nil
}

func publicDecodeResult(
	result abidecode.DecodeResult,
	provenance map[abicontract.Source]ABISource,
) TransactionLogDecoding {
	decoded := emptyLogDecoding(string(result.Status), result.Warning)
	decoded.EventName = result.Name
	decoded.Signature = result.Signature
	decoded.Confidence = string(result.Confidence)
	decoded.Candidates = append(decoded.Candidates, result.Candidates...)
	decoded.Arguments = make([]TransactionLogArgument, len(result.Arguments))
	for index, argument := range result.Arguments {
		decoded.Arguments[index] = TransactionLogArgument{
			Name: argument.Name, Type: argument.Type, Indexed: argument.Indexed,
			Hashed: argument.Hashed, Value: argument.Value,
		}
	}
	if source, ok := provenance[result.Source]; ok {
		copy := source
		decoded.ABISource = &copy
	}
	if result.SourceAddress != (common.Address{}) && result.SourceCodeHash != (common.Hash{}) {
		decoded.ABISource = &ABISource{
			Kind: mapDecodeABISource(result.Source), Address: result.SourceAddress.Hex(), CodeHash: result.SourceCodeHash.Hex(),
		}
	}
	if result.Status == abidecode.DecodeAmbiguous {
		decoded.EventName, decoded.Signature = "", ""
		decoded.Arguments = []TransactionLogArgument{}
		decoded.ABISource = nil
	}
	return decoded
}

func mapDecodeABISource(source abicontract.Source) string {
	switch source {
	case abicontract.SourceVerified:
		return "exact_address"
	case abicontract.SourceCodeHash:
		return "code_hash"
	case abicontract.SourceProxyImplementation:
		return "proxy_implementation"
	case abicontract.SourceDiamondFacet:
		return "diamond_facet"
	case abicontract.SourceSignatureDatabase:
		return "signature_database"
	default:
		return ""
	}
}

func emptyLogDecoding(status, warning string) TransactionLogDecoding {
	return TransactionLogDecoding{
		Status: status, Arguments: []TransactionLogArgument{}, Candidates: []string{}, Warning: warning,
	}
}

func mapStoredABISource(source string) string {
	switch source {
	case "verified":
		return "exact_address"
	case "proxy_implementation":
		return "proxy_implementation"
	case "diamond_facet":
		return "diamond_facet"
	case "code_hash":
		return "code_hash"
	case "builtin":
		return "builtin"
	case "signature_database":
		return "signature_database"
	default:
		return ""
	}
}
