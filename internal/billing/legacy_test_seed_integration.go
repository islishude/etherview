//go:build integration

package billing

import (
	"context"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	dbgen "github.com/islishude/etherview/internal/db/gen"
)

// ReserveLegacyForIntegrationTest seeds superseded request-payment history for
// migration and operator-audit tests. It is absent from production builds.
func (ledger *PostgresLedger) ReserveLegacyForIntegrationTest(
	ctx context.Context,
	input ReserveInput,
) (Reservation, error) {
	return ledger.reservePayment(ctx, input)
}

// Build historical request-payment states through the original fenced
// transitions. Production can inspect and reconcile those payments.
func (ledger *PostgresLedger) StartHandler(
	ctx context.Context,
	paymentID string,
	owner string,
	observedAt time.Time,
) (Payment, error) {
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.StartBillingPaymentHandler(
			ctx, postgresTime(observedAt), id, fence,
		)
		return queryErr
	})
}

func (ledger *PostgresLedger) BeginSettlement(
	ctx context.Context,
	paymentID string,
	owner string,
	observedAt time.Time,
) (Payment, error) {
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.MarkBillingPaymentSettling(
			ctx, postgresTime(observedAt), id, fence,
		)
		return queryErr
	})
}

func (ledger *PostgresLedger) MarkSettlementUnknown(
	ctx context.Context,
	paymentID string,
	owner string,
	observedAt time.Time,
) (Payment, error) {
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.MarkBillingPaymentSettlementUnknown(
			ctx, postgresTime(observedAt), id, fence,
		)
		return queryErr
	})
}

func (ledger *PostgresLedger) MarkSettlementPending(
	ctx context.Context,
	paymentID string,
	owner string,
	transactionHash common.Hash,
	observedAt time.Time,
) (Payment, error) {
	if zeroTransactionHash(transactionHash) {
		return Payment{}, ErrInvalidInput
	}
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.MarkBillingPaymentSettlementPending(
			ctx,
			dbgen.MarkBillingPaymentSettlementPendingParams{
				TransactionHash: transactionHash[:], TransitionedAt: postgresTime(observedAt),
				ID: id, ReservationOwner: fence,
			},
		)
		return queryErr
	})
}

func (ledger *PostgresLedger) MarkSettled(
	ctx context.Context,
	paymentID string,
	owner string,
	transactionHash common.Hash,
	observedAt time.Time,
) (Payment, error) {
	if zeroTransactionHash(transactionHash) {
		return Payment{}, ErrInvalidInput
	}
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.MarkBillingPaymentSettled(
			ctx,
			dbgen.MarkBillingPaymentSettledParams{
				TransactionHash: transactionHash[:],
				TransitionedAt:  postgresTime(observedAt),
				ID:              id, ReservationOwner: fence,
			},
		)
		return queryErr
	})
}

func (ledger *PostgresLedger) MarkFailed(
	ctx context.Context,
	paymentID string,
	owner string,
	code string,
	observedAt time.Time,
) (Payment, error) {
	if !validFailureCode(code) || code == "settlement_unknown" ||
		code == "reservation_expired" || strings.HasPrefix(code, "operator_") {
		return Payment{}, ErrInvalidInput
	}
	id, fence, err := transitionIDs(paymentID, owner)
	if err != nil || observedAt.IsZero() {
		return Payment{}, ErrInvalidInput
	}
	return ledger.transition(ctx, id, func(queries *dbgen.Queries) error {
		_, queryErr := queries.MarkBillingPaymentFailed(
			ctx,
			dbgen.MarkBillingPaymentFailedParams{
				FailureCode:    &code,
				TransitionedAt: postgresTime(observedAt),
				ID:             id, ReservationOwner: fence,
			},
		)
		return queryErr
	})
}
