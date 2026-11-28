package dbaccess

import (
	"errors"
	"math/big"

	"github.com/jackc/pgx/v5/pgtype"
)

// NumericFromUint64 binds an unsigned chain identifier, height or count without
// narrowing it through int64 or converting it to decimal text.
func NumericFromUint64(value uint64) pgtype.Numeric {
	return pgtype.Numeric{Int: new(big.Int).SetUint64(value), Valid: true}
}

// NumericText preserves a PostgreSQL NUMERIC's exact decimal value and NULL
// state. Domain readers still validate signs, canonical form and numeric range.
func NumericText(value pgtype.Numeric) (pgtype.Text, error) {
	if !value.Valid {
		return pgtype.Text{}, nil
	}
	if value.NaN || value.InfinityModifier != pgtype.Finite || value.Int == nil {
		return pgtype.Text{}, errors.New("stored numeric value is not finite")
	}
	codec := pgtype.NumericCodec{}
	encoded, err := codec.PlanEncode(nil, pgtype.NumericOID, pgtype.TextFormatCode, value).Encode(value, nil)
	if err != nil {
		return pgtype.Text{}, err
	}
	return pgtype.Text{String: string(encoded), Valid: true}, nil
}
