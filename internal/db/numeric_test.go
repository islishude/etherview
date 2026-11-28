package dbaccess

import (
	"math"
	"math/big"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestNumericFromUint64RoundTripsBothPostgresFormats(t *testing.T) {
	t.Parallel()
	for _, n := range []uint64{0, 10000, 100000000, 1<<53 + 1, 1 << 63, math.MaxUint64} {
		raw := strconv.FormatUint(n, 10)
		value := NumericFromUint64(n)
		codec := pgtype.NumericCodec{}
		for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
			plan := codec.PlanEncode(nil, pgtype.NumericOID, format, value)
			wire, err := plan.Encode(value, nil)
			if err != nil {
				t.Fatal(err)
			}
			var decoded pgtype.Numeric
			if err := codec.PlanScan(nil, pgtype.NumericOID, format, &decoded).Scan(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			text, err := NumericText(decoded)
			if err != nil || !text.Valid || text.String != raw {
				t.Fatalf("%s format %d: got %+v, %v", raw, format, text, err)
			}
		}
	}
}

func TestNumericTextPreservesPrecisionAndNull(t *testing.T) {
	t.Parallel()
	maximum := "115792089237316195423570985008687907853269984665640564039457584007913129639935"
	for _, raw := range []string{maximum, "9007199254740993", "-42", "0.0001", "100.0000"} {
		var value pgtype.Numeric
		if err := value.Scan(raw); err != nil {
			t.Fatal(err)
		}
		text, err := NumericText(value)
		if err != nil || !text.Valid || text.String != raw {
			t.Fatalf("numeric %s became %+v, %v", raw, text, err)
		}
	}
	text, err := NumericText(pgtype.Numeric{})
	if err != nil || text.Valid {
		t.Fatalf("NULL became %+v, %v", text, err)
	}
	for _, value := range []pgtype.Numeric{{Valid: true}, {Valid: true, NaN: true}, {Valid: true, Int: big.NewInt(1), InfinityModifier: pgtype.Infinity}} {
		if _, err := NumericText(value); err == nil {
			t.Fatalf("accepted nonfinite numeric %+v", value)
		}
	}
}
