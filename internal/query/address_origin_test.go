package query

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
)

func TestAddressOriginUnavailableWhenIndexStartsAfterGenesis(t *testing.T) {
	t.Parallel()
	reader, err := NewPostgresReader(testDatabase(t), Options{ChainID: 1, StartBlock: 5})
	if err != nil {
		t.Fatal(err)
	}
	origin, err := reader.AddressOrigin(t.Context(),
		"0x2222222222222222222222222222222222222222",
		gen.AddressSummaryTypeEoa, 12, common.HexToHash("0x01"),
	)
	if err != nil || origin.State != gen.AddressOriginStateUnavailable {
		t.Fatalf("origin=%+v error=%v", origin, err)
	}
}
