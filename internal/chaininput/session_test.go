package chaininput

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/jackc/pgx/v5"
)

// A request that passes admission reaches the stored-input lookup.
type lookupProbe struct{ dbgen.DBTX }

func (lookupProbe) QueryRow(context.Context, string, ...any) pgx.Row { return lookupProbe{} }
func (lookupProbe) Scan(...any) error                                { return errLookupReached }

var errLookupReached = errors.New("lookup reached")

func TestSessionCallLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		gas  hexutil.Uint64
		want error
	}{
		{"short selector", 3, 0, ErrInvalid},
		{"selector only", 4, 0, errLookupReached},
		{"maximum input and gas", 128 * 1024, 30_000_000, errLookupReached},
		{"excess input", 128*1024 + 1, 0, ErrInvalid},
		{"excess gas", 4, 30_000_001, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &Session{q: dbgen.New(lookupProbe{})}
			call := map[string]any{"to": common.Address{}, "data": make(hexutil.Bytes, tc.size), "gas": tc.gas}
			selector := rpc.BlockNumberOrHashWithHash(session.hash, true)
			err := session.CallContext(t.Context(), nil, "eth_call", call, selector)
			if !errors.Is(err, tc.want) || !errors.Is(session.Err(), tc.want) {
				t.Fatalf("call error=%v session error=%v want=%v", err, session.Err(), tc.want)
			}
		})
	}
}
