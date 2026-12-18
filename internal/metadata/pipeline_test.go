package metadata

import (
	"bytes"
	"crypto/sha256"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/ethrpc"
)

var maximumUint256 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

func TestNFTRequestValidationAndIdempotency(t *testing.T) {
	t.Parallel()
	request := validNFTRequest(t)
	changed := request
	changed.SourceURI += "?v=2"
	if changed.idempotencyKey() == request.idempotencyKey() {
		t.Fatal("changing the source URI did not change the job key")
	}
	maximum := request
	maximum.TokenID = maximumUint256.String()
	if err := maximum.Validate(); err != nil {
		t.Fatalf("maximum uint256 token ID rejected: %v", err)
	}

	for name, mutate := range map[string]func(*NFTRequest){
		"chain":          func(r *NFTRequest) { r.ChainID = "01" },
		"negative token": func(r *NFTRequest) { r.TokenID = "-1" },
		"token overflow": func(r *NFTRequest) { r.TokenID = new(big.Int).Add(maximumUint256, big.NewInt(1)).String() },
		"credentials":    func(r *NFTRequest) { r.SourceURI = "https://user:secret@example.invalid" },
		"URI size":       func(r *NFTRequest) { r.SourceURI = strings.Repeat("x", MaxSourceURIBytes+1) },
		"attempts":       func(r *NFTRequest) { r.MaxAttempts = MaximumMaxAttempts + 1 },
	} {
		value := request
		mutate(&value)
		if value.Validate() == nil {
			t.Errorf("accepted invalid %s", name)
		}
	}
}

func TestPayloadRoundTripRejectsCrossIdentityMutation(t *testing.T) {
	t.Parallel()
	request := validNFTRequest(t)
	request.MaxAttempts = 7
	payload, err := encodePayload(request)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodePayload(payload, 7)
	if err != nil || !sameRequest(decoded, request) {
		t.Fatalf("decoded=%+v err=%v request=%+v", decoded, err, request)
	}
	mutated := bytes.Replace(payload, []byte(request.resourceKey()), []byte("0x0000000000000000000000000000000000000002:42"), 1)
	if _, err := decodePayload(mutated, 7); err == nil || !strings.Contains(err.Error(), "resource key") {
		t.Fatalf("mutated payload error = %v", err)
	}
}

func TestOutcomeAndLeaseBoundaries(t *testing.T) {
	t.Parallel()
	request := validNFTRequest(t)
	lease := Lease{JobID: 1, Token: "lease", Request: request, Attempt: 1, MaxAttempts: 2}
	if err := lease.Validate(); err != nil {
		t.Fatal(err)
	}
	lease.Attempt = 3
	if err := lease.Validate(); err == nil {
		t.Fatal("accepted attempt beyond max")
	}

	document := []byte(`{"name":"NFT"}`)
	available := Outcome{
		State: StateAvailable, ResolvedURI: "https://example.invalid/42.json",
		MediaType: "application/json", Document: document, ContentSize: int64(len(document)), ContentHash: sha256.Sum256(document),
	}
	if err := available.validate(); err != nil {
		t.Fatal(err)
	}
	available.ContentSize++
	if err := available.validate(); err == nil {
		t.Fatal("accepted inconsistent content size")
	}
	if err := terminalOutcome(StateUnsafe, "unsafe_url", "blocked").validate(); err != nil {
		t.Fatal(err)
	}
	if delay, err := durationMicroseconds(500*time.Nanosecond, false); err != nil || delay != 1 {
		t.Fatalf("sub-microsecond delay rounded to %d microseconds, err=%v", delay, err)
	}
}

func validNFTRequest(t *testing.T) NFTRequest {
	t.Helper()
	address, err := ethrpc.ParseAddress("0x0000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := ethrpc.ParseHash("0x000000000000000000000000000000000000000000000000000000000000002a")
	if err != nil {
		t.Fatal(err)
	}
	return NFTRequest{
		ChainID: "1", Token: address, TokenID: "42", BlockNumber: 42,
		BlockHash: hash, SourceURI: "https://metadata.example.invalid/42.json",
	}
}
