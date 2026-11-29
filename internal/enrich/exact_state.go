package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/islishude/etherview/internal/ethrpc"
)

// exactStateRPCError classifies failures from a request that was deliberately
// pinned to an EIP-1898 block-hash selector. Capability gaps are terminal for
// that immutable block. Other failures keep their cause for retry decisions,
// but expose only a stable message so hostile RPC text cannot reach logs.
func exactStateRPCError(ctx context.Context, method string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, errInputPending) {
		return errInputPending
	}
	if ethrpc.IsMethodNotFound(err) {
		return Unavailable(fmt.Errorf("%s with an EIP-1898 block hash is unavailable", method))
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		if method == "eth_getCode" {
			return Permanent(errors.New("eth_getCode returned invalid bytecode"))
		}
		return Permanent(fmt.Errorf("%s returned malformed RPC data", method))
	}
	if ethrpc.IsExactStateUnavailable(err) {
		return Unavailable(fmt.Errorf("%s cannot serve the exact block-hash state", method))
	}
	return exactStateRetryableError{
		method: method,
		cause:  ethrpc.SanitizeError(err),
	}
}

type exactStateRetryableError struct {
	method string
	cause  error
}

func (err exactStateRetryableError) Error() string {
	return fmt.Sprintf("exact-state RPC %s failed", err.method)
}

func (err exactStateRetryableError) Unwrap() error { return err.cause }
