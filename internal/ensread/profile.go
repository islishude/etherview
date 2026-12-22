package ensread

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	dbaccess "github.com/islishude/etherview/internal/db"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/enscontract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ReadKnownDetail composes the newest profile and resolution independently.
// The caller checks canonical directory membership in the same snapshot.
func ReadKnownDetail(ctx context.Context, q *dbgen.Queries, chain pgtype.Numeric, policy common.Hash, name string) (enscontract.NameDetail, error) {
	result := enscontract.NameDetail{Name: name, State: "indexed", RegistrationProfile: enscontract.PendingProfile(), ResolvedAddress: enscontract.Field{State: "pending"}}
	rows, e := q.ReadENSProfilePublications(ctx, chain, policy.Bytes(), name)
	if e != nil {
		return result, e
	}
	for _, row := range rows {
		number := numberText(row.Number)
		if number == nil {
			return result, errors.New("invalid name observation")
		}
		observation := &enscontract.Observation{Publication: strconv.FormatInt(row.ID, 10), BlockNumber: *number, BlockHash: common.BytesToHash(row.BlockHash).Hex(), ValidUntil: row.ValidUntil.Time.UTC().Format(time.RFC3339Nano)}
		if row.Direction == "profile" {
			if e = json.Unmarshal(row.ProfileData, &result.RegistrationProfile); e != nil {
				return result, e
			}
			result.ProfileObservation = observation
			// Crossing registration expiry cannot leave current ownership on screen
			// while waiting for the next half-window refresh.
			if expiry, e := strconv.ParseUint(result.ExpirationTime.Value, 10, 64); e == nil && expiry > 0 && expiry <= uint64(time.Now().Unix()) && result.RegistrationState == "registered" {
				result.RegistrationState = "expired"
				result.Registrant = enscontract.Field{State: "pending"}
				result.Controller = enscontract.Field{State: "pending"}
			}
		} else {
			result.ResolutionObservation = observation
			if len(row.Resolver) == common.AddressLength {
				result.Resolver = common.BytesToAddress(row.Resolver).Hex()
			}
			if row.State == "not_found" {
				result.ResolvedAddress = enscontract.Field{State: "not_set"}
			} else if len(row.Address) == 20 {
				result.ResolvedAddress = enscontract.Field{State: "value", Value: common.BytesToAddress(row.Address).Hex()}
			}
		}
	}
	return result, nil
}

func (r *Reader) NameDetail(ctx context.Context, name string) (enscontract.NameDetail, error) {
	normalized, e := normalize(name)
	if e != nil {
		return enscontract.NameDetail{}, e
	}
	var result enscontract.NameDetail
	e = dbaccess.WithTransactionOptions(ctx, r.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(q *dbgen.Queries) error {
		known, err := q.ReadENSKnownName(ctx, normalized, r.chain, r.options.Policy.Bytes())
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !known {
			result = enscontract.NameDetail{Name: normalized, State: "not_indexed", RegistrationProfile: enscontract.PendingProfile(), ResolvedAddress: enscontract.Field{State: "pending"}}
			return nil
		}
		result, err = ReadKnownDetail(ctx, q, r.chain, r.options.Policy, normalized)
		return err
	})
	return result, e
}
