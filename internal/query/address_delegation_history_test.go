package query

import (
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestHasAddressDelegationHistoryFailsClosedOnQueryError(t *testing.T) {
	t.Parallel()
	failure := errors.New("database unavailable")
	db := testDatabase(t, queryExpectation{
		contains: "FROM eip7702_authorizations AS authz",
		err:      failure,
	})
	reader, err := NewPostgresReader(db, Options{ChainID: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = reader.HasAddressDelegationHistory(t.Context(),
		"0x1111111111111111111111111111111111111111", 12, common.HexToHash("0xaa"),
	)
	if !errors.Is(err, failure) {
		t.Fatalf("unexpected error: %v", err)
	}
}
