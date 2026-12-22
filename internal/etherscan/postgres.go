package etherscan

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	dbaccess "github.com/islishude/etherview/internal/db"
)

var ErrInvalidParameter = errors.New("invalid parameter")

type PostgresOptions struct {
	ChainID uint64

	Verification              VerificationService
	VerificationMaxInputBytes int
}

// PostgresBackend serves the Etherscan-compatible subset that can be proven
// from canonical core rows and verified-contract records.
type PostgresBackend struct {
	db      dbaccess.Database
	chainID uint64
	chain   string

	verification              VerificationService
	maxVerificationInputBytes int
}

var _ Backend = (*PostgresBackend)(nil)

func NewPostgresBackend(db dbaccess.Database, options PostgresOptions) (*PostgresBackend, error) {
	if db == nil {
		return nil, errors.New("etherscan database is nil")
	}
	if options.ChainID == 0 {
		return nil, errors.New("etherscan chain ID must be greater than zero")
	}
	maximum := options.VerificationMaxInputBytes
	if maximum <= 0 {
		maximum = defaultVerificationInputBytes
	}
	return &PostgresBackend{
		db: db, chainID: options.ChainID, chain: strconv.FormatUint(options.ChainID, 10),
		verification:              options.Verification,
		maxVerificationInputBytes: maximum,
	}, nil
}

func (b *PostgresBackend) Execute(ctx context.Context, request Request) (any, error) {
	if request.Module != "contract" {
		return nil, invalidParameter("unsupported module")
	}
	switch request.Action {
	case getABI:
		return b.contractABI(ctx, request.Values)
	case getSource:
		return b.contractSource(ctx, request.Values)
	case submitSource:
		return b.submitSourceVerification(ctx, request.Values)
	case checkSource:
		return b.sourceVerificationStatus(ctx, request.Values)
	default:
		return nil, invalidParameter("unsupported action")
	}
}

func invalidParameter(format string, arguments ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidParameter, fmt.Sprintf(format, arguments...))
}
