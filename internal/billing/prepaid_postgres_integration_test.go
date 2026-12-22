//go:build integration

package billing

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	apiauth "github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/billing/paymentoption"
	"github.com/islishude/etherview/internal/billing/x402wire"
	"github.com/islishude/etherview/internal/x402settlement"
	x402 "github.com/x402-foundation/x402/go/v2"
)

func TestPrepaidTopupCreditsOnceAndPendingReusesKnownHash(t *testing.T) {
	db := newBillingPostgres(t)
	userID := uuid.NewString()
	var payer common.Address
	payer[19] = 0xa1
	insertBillingUser(t, db, userID, payer)
	prepaid := newTestPrepaidLedger(t, db)
	payments, err := NewPostgresLedger(db, 11155111, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := testReserveInput().ObservedAt

	firstIntent, firstReservation := createReservedTopup(
		t, prepaid, payments, userID, payer, "50", base, 1,
	)
	verifiedAt := base.Add(time.Second)
	if _, err := payments.MarkVerified(t.Context(), VerifiedInput{
		PaymentID: firstReservation.Payment.ID, Owner: firstReservation.Owner,
		Payer: payer, UserID: &userID, ObservedAt: verifiedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := prepaid.BeginTopupSettlement(
		t.Context(), firstReservation.Payment.ID, firstReservation.Owner,
		firstIntent.ID, verifiedAt.Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	var firstHash common.Hash
	firstHash[31] = 1
	start := make(chan struct{})
	results := make(chan error, 2)
	var attempts sync.WaitGroup
	for range 2 {
		attempts.Go(func() {
			<-start
			_, creditErr := creditTestResult(
				context.Background(), prepaid, firstReservation, firstIntent, firstHash, verifiedAt.Add(2*time.Second),
			)
			results <- creditErr
		})
	}
	close(start)
	attempts.Wait()
	close(results)
	for creditErr := range results {
		if creditErr != nil {
			t.Fatalf("concurrent replay: %v", creditErr)
		}
	}
	assertBillingAccountAmounts(t, prepaid, userID, "50", "0", "50")
	assertBillingEntryCount(t, db, "topup", firstReservation.Payment.ID, 1)

	secondBase := base.Add(10 * time.Minute)
	secondIntent, secondReservation := createReservedTopup(
		t, prepaid, payments, userID, payer, "50", secondBase, 2,
	)
	secondVerifiedAt := secondBase.Add(time.Second)
	if _, err := payments.MarkVerified(t.Context(), VerifiedInput{
		PaymentID: secondReservation.Payment.ID, Owner: secondReservation.Owner,
		Payer: payer, UserID: &userID, ObservedAt: secondVerifiedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := prepaid.BeginTopupSettlement(
		t.Context(), secondReservation.Payment.ID, secondReservation.Owner,
		secondIntent.ID, secondVerifiedAt.Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	var pendingHash, wrongHash common.Hash
	pendingHash[31], wrongHash[31] = 2, 3
	if err := prepaid.MarkTopupSettlementPending(
		t.Context(), secondReservation.Payment.ID, secondReservation.Owner,
		secondIntent.ID, pendingHash, secondVerifiedAt.Add(2*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := prepaid.ReconcileTopupSettled(
		t.Context(), secondReservation.Payment.ID, wrongHash,
		secondVerifiedAt.Add(3*time.Second),
	); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("pending top-up accepted replacement hash: %v", err)
	}
	account, err := prepaid.ReconcileTopupSettled(
		t.Context(), secondReservation.Payment.ID, pendingHash,
		secondVerifiedAt.Add(3*time.Second),
	)
	if err != nil || account.TotalCreditAtomic != "100" {
		t.Fatalf("pending reconciliation account=%+v error=%v", account, err)
	}
	payment, err := payments.Get(t.Context(), secondReservation.Payment.ID)
	if err != nil || payment.TransactionHash == nil || *payment.TransactionHash != pendingHash {
		t.Fatalf("pending reconciliation payment=%+v error=%v", payment, err)
	}
	assertBillingEntryCount(t, db, "topup", secondReservation.Payment.ID, 1)

	thirdBase := base.Add(20 * time.Minute)
	thirdIntent, thirdReservation := createReservedTopup(
		t, prepaid, payments, userID, payer, "25", thirdBase, 3,
	)
	thirdVerifiedAt := thirdBase.Add(time.Second)
	if _, err := payments.MarkVerified(t.Context(), VerifiedInput{
		PaymentID: thirdReservation.Payment.ID, Owner: thirdReservation.Owner,
		Payer: payer, UserID: &userID, ObservedAt: thirdVerifiedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := prepaid.BeginTopupSettlement(
		t.Context(), thirdReservation.Payment.ID, thirdReservation.Owner,
		thirdIntent.ID, thirdVerifiedAt.Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	var failedHash common.Hash
	failedHash[31] = 4
	if err := prepaid.MarkTopupSettlementPending(
		t.Context(), thirdReservation.Payment.ID, thirdReservation.Owner,
		thirdIntent.ID, failedHash, thirdVerifiedAt.Add(2*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		t.Context(),
		`UPDATE billing_topup_intents SET transaction_hash = $2 WHERE id = $1::uuid`,
		thirdIntent.ID, wrongHash[:],
	); err == nil {
		t.Fatal("known top-up settlement hash was replaceable")
	}
	if err := prepaid.ReconcileTopupFailed(
		t.Context(), thirdReservation.Payment.ID, thirdVerifiedAt.Add(3*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	failedIntent, err := prepaid.TopupIntent(t.Context(), userID, thirdIntent.ID)
	if err != nil || failedIntent.State != TopupIntentFailed ||
		failedIntent.TransactionHash == nil || *failedIntent.TransactionHash != failedHash {
		t.Fatalf("failed top-up intent=%+v error=%v", failedIntent, err)
	}
	assertBillingAccountAmounts(t, prepaid, userID, "100", "0", "100")
	assertBillingEntryCount(t, db, "topup", thirdReservation.Payment.ID, 0)
}

func TestPrepaidUsageSharesBalanceAndExpiresReservations(t *testing.T) {
	db := newBillingPostgres(t)
	userID := uuid.NewString()
	var payer common.Address
	payer[19] = 0xa2
	admin := billingAdmin(t, db)
	insertBillingUser(t, db, userID, payer)
	prepaid := newTestPrepaidLedger(t, db)
	base := testReserveInput().ObservedAt
	if _, err := prepaid.EnsureAccount(t.Context(), userID, base); err != nil {
		t.Fatal(err)
	}
	if _, err := prepaid.Adjust(t.Context(), AdjustmentInput{ActorID: admin, RequestID: uuid.NewString(),
		UserID: userID, Direction: "credit", AmountAtomic: "100",
		Reason: "integration fixture", ObservedAt: base.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	insertPrepaidAPIKey(t, db, "aaaaaaaaaa", userID, base)
	insertPrepaidAPIKey(t, db, "bbbbbbbbbb", userID, base)

	reserve := func(prefix, amount string, identity byte, observedAt time.Time) (UsageReservation, error) {
		var resource Digest
		resource[31] = identity
		return prepaid.ReserveUsage(context.Background(), ReserveUsageInput{PriceWeight: 2, RequestID: uuid.NewString(),
			UserID: userID, APIKeyPrefix: prefix, Method: http.MethodGet,
			Operation: "etherview.account.balance", Resource: resource,
			AmountAtomic: amount, ObservedAt: observedAt,
		})
	}
	start := make(chan struct{})
	reservations := make(chan UsageReservation, 2)
	errorsByReserve := make(chan error, 2)
	var attempts sync.WaitGroup
	for identity := byte(1); identity <= 2; identity++ {
		attempts.Go(func() {
			<-start
			reservation, reserveErr := reserve("aaaaaaaaaa", "80", identity, base.Add(2*time.Second))
			reservations <- reservation
			errorsByReserve <- reserveErr
		})
	}
	close(start)
	attempts.Wait()
	close(reservations)
	close(errorsByReserve)
	successes, insufficient := 0, 0
	var owned UsageReservation
	for reserveErr := range errorsByReserve {
		switch {
		case reserveErr == nil:
			successes++
		case errors.Is(reserveErr, ErrInsufficientCredit):
			insufficient++
		default:
			t.Fatalf("concurrent usage reserve: %v", reserveErr)
		}
	}
	for reservation := range reservations {
		if reservation.Owner != "" {
			owned = reservation
		}
	}
	if successes != 1 || insufficient != 1 {
		t.Fatalf("usage reserve successes=%d insufficient=%d", successes, insufficient)
	}
	if _, err := prepaid.ReleaseUsage(
		t.Context(), owned.Charge.ID, owned.Owner, "logical_failure", base.Add(3*time.Second),
	); err != nil {
		t.Fatal(err)
	}

	committedReservation, err := reserve("aaaaaaaaaa", "30", 3, base.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	releasedReservation, err := reserve("bbbbbbbbbb", "40", 4, base.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var response Digest
	response[31] = 9
	if _, err := prepaid.CommitUsage(t.Context(), CommitUsageInput{
		ChargeID: committedReservation.Charge.ID, Owner: committedReservation.Owner,
		Response: response, ResponseBytes: 123, ObservedAt: base.Add(5 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := prepaid.ReleaseUsage(
		t.Context(), releasedReservation.Charge.ID, releasedReservation.Owner,
		"logical_failure", base.Add(5*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	assertBillingAccountAmounts(t, prepaid, userID, "100", "30", "70")

	expiring, err := reserve("bbbbbbbbbb", "60", 5, base.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	expiry, err := prepaid.Expire(t.Context(), expiring.Charge.ReservationExpiresAt, 100)
	if err != nil || expiry.UsageReservations != 1 {
		t.Fatalf("usage expiry=%+v error=%v", expiry, err)
	}
	assertBillingAccountAmounts(t, prepaid, userID, "100", "30", "70")
	assertBillingEntryCount(t, db, "usage", committedReservation.Charge.ID, 1)

	keyRepository, err := apiauth.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keyRepository.RevokeForUser(t.Context(), userID, "aaaaaaaaaa", base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := keyRepository.DeleteForUser(t.Context(), userID, "aaaaaaaaaa", base.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var historicalPrefix, historicalState string
	if err := db.QueryRow(t.Context(), `SELECT api_key_prefix, state FROM billing_usage_charges WHERE id = $1`, committedReservation.Charge.ID).Scan(&historicalPrefix, &historicalState); err != nil || historicalPrefix != "aaaaaaaaaa" || historicalState != "committed" {
		t.Fatalf("deleted key billing history: prefix=%s state=%s error=%v", historicalPrefix, historicalState, err)
	}
	assertBillingAccountAmounts(t, prepaid, userID, "100", "30", "70")
	assertBillingEntryCount(t, db, "usage", committedReservation.Charge.ID, 1)

	// Historical P66 payments remain audit facts and never create account credit.
	legacy, err := NewPostgresLedger(db, 11155111, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := testReserveInput()
	input.ObservedAt = base.Add(20 * time.Minute)
	reservation, settlingAt := createSettlingPaymentFromInput(t, legacy, input, nil)
	var transactionHash common.Hash
	transactionHash[31] = 0xef
	if _, err := legacy.MarkSettled(
		t.Context(), reservation.Payment.ID, reservation.Owner,
		transactionHash, settlingAt.Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	assertBillingAccountAmounts(t, prepaid, userID, "100", "30", "70")
}

func newTestPrepaidLedger(
	t *testing.T,
	database *pgxpool.Pool,
) *PrepaidLedger {
	t.Helper()
	ledger, err := NewPrepaidLedger(database, PrepaidOptions{
		ChainID:  11155111,
		TopupTTL: 10 * time.Minute, UsageTTL: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func createReservedTopup(
	t *testing.T,
	prepaid *PrepaidLedger,
	payments *PostgresLedger,
	userID string,
	payer common.Address,
	amount string,
	observedAt time.Time,
	identity byte,
	options ...paymentoption.Option,
) (TopupIntent, Reservation) {
	t.Helper()
	option := testPaymentOption("eip155:11155111", testReserveInput().Asset, testReserveInput().Recipient)
	if len(options) > 0 {
		option = options[0]
	}
	intent, err := prepaid.CreateTopupIntent(t.Context(), CreateTopupIntentInput{
		UserID: userID, Payer: payer, AmountAtomic: amount, ObservedAt: observedAt,
		PaymentOption: option,
	})
	if err != nil {
		t.Fatal(err)
	}
	input := testReserveInput()
	input.Fingerprint[0] ^= identity
	input.ResourceDigest[0] ^= identity
	input.ObservedAt = observedAt
	input.Operation = "createBillingTopup"
	input.Method = http.MethodPost
	input.Purpose = "account_topup"
	input.AssetTransferMethod = "eip3009"
	input.PaymentFlow = "authorization"
	input.FingerprintVersion = 2
	input.TopupIntentID = &intent.ID
	input.UserID = &userID
	input.ExpectedPayer = payer
	input.Network = intent.Network
	input.Asset = intent.Asset
	input.AmountAtomic = intent.AmountAtomic
	input.Recipient = intent.Recipient
	input.Reference = &x402settlement.Reference{AuthorizationID: intent.ID, RequestDigest: hex.EncodeToString(input.Fingerprint[:])}
	reservation, err := payments.ReserveTopup(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	return intent, reservation
}

func creditTestResult(ctx context.Context, prepaid *PrepaidLedger, r Reservation, intent TopupIntent, hash common.Hash, at time.Time) (Account, error) {
	ref := x402settlement.Reference{AuthorizationID: intent.ID, RequestDigest: hex.EncodeToString(r.Payment.fingerprint[:])}
	result := &x402settlement.Result{
		Reference: ref,
		State:     "succeeded", OriginalTransaction: hash.Hex(), TransactionConfirmed: true,
		Evidence: &x402settlement.Evidence{
			Source: "original", Transaction: hash.Hex(), BlockHash: common.Hash{0: 1}.Hex(), BlockNumber: "1", LogIndex: "0",
			Network: intent.Network, Payer: intent.Payer.Hex(), Recipient: intent.Recipient.Hex(), Asset: intent.Asset.Hex(), Amount: intent.AmountAtomic,
		},
		Response: &x402.SettleResponse{Success: true, Transaction: hash.Hex(), Payer: intent.Payer.Hex(), Network: x402.Network(intent.Network), Amount: intent.AmountAtomic},
	}
	return prepaid.CreditTopupResult(ctx, r.Payment.ID, r.Owner, result, r.Payment.facilitatorDigest, at)
}

func insertPrepaidAPIKey(
	t *testing.T,
	db *pgxpool.Pool,
	prefix, userID string,
	createdAt time.Time,
) {
	t.Helper()
	var digest Digest
	digest[0] = prefix[0]
	if _, err := db.Exec(t.Context(), `
		INSERT INTO api_keys (
			prefix, digest, name, rate_per_second, burst, created_at,
			owner_user_id, scopes
		) VALUES ($1, $2, $1, 10, 20, $3, $4::uuid, ARRAY['api:read']::text[])
	`, prefix, digest[:], createdAt, userID); err != nil {
		t.Fatalf("insert prepaid API key: %v", err)
	}
}

func assertBillingAccountAmounts(
	t *testing.T,
	ledger *PrepaidLedger,
	userID, credit, debit, available string,
) {
	t.Helper()
	account, err := ledger.Account(t.Context(), userID)
	if err != nil || account.TotalCreditAtomic != credit ||
		account.TotalDebitAtomic != debit || account.ReservedAtomic != "0" ||
		account.AvailableAtomic != available {
		t.Fatalf("billing account=%+v error=%v", account, err)
	}
}

func assertBillingEntryCount(
	t *testing.T,
	db *pgxpool.Pool,
	kind, sourceID string,
	want int,
) {
	t.Helper()
	var count int
	if err := db.QueryRow(t.Context(), `
		SELECT count(*) FROM billing_account_entries
		WHERE kind = $1 AND source_id = $2::uuid
	`, kind, sourceID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("billing entry kind=%s source=%s count=%d want=%d", kind, sourceID, count, want)
	}
}

func TestMultiPaymentCreditsShareAccountAndFreezePolicy(t *testing.T) {
	db := newBillingPostgres(t)
	userID := uuid.NewString()
	input := testReserveInput()
	payer := common.HexToAddress("0x3333333333333333333333333333333333333333")
	insertBillingUser(t, db, userID, payer)
	prepaid := newTestPrepaidLedger(t, db)
	payments, err := NewPostgresLedger(db, 11155111, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for i, network := range []string{"eip155:48815", "eip155:31337"} {
		for j, decimals := range []uint8{6, 18} {
			option := testPaymentOption(network, input.Asset, input.Recipient)
			option.AssetDecimals = &decimals
			amount := "100"
			option.CreditRateNumerator = "3"
			if j == 1 {
				option.Asset = "0x4444444444444444444444444444444444444444"
				amount = "100000000000000"
				option.CreditRateDenominator = "1000000000000"
			}
			now := input.ObservedAt.Add(time.Duration(i*2+j) * time.Minute)
			intent, reservation := createReservedTopup(t, prepaid, payments, userID, payer, amount, now, byte(20+i*2+j), option)
			if _, err := db.Exec(t.Context(), `UPDATE billing_topup_intents SET payment_option=jsonb_set(payment_option,'{credit_rate_numerator}','"99"'::jsonb) WHERE id=$1::uuid`, intent.ID); err == nil {
				t.Fatal("snapshot mutation was accepted")
			}
			option.CreditRateNumerator = "99"
			if intent.CreditAmountAtomic != "300" || intent.PaymentOption.CreditRateNumerator != "3" {
				t.Fatal("snapshot changed")
			}
			if _, err := payments.MarkVerified(t.Context(), VerifiedInput{PaymentID: reservation.Payment.ID, Owner: reservation.Owner, Payer: payer, UserID: &userID, ObservedAt: now.Add(time.Second)}); err != nil {
				t.Fatal(err)
			}
			if err := prepaid.BeginTopupSettlement(t.Context(), reservation.Payment.ID, reservation.Owner, intent.ID, now.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
			if j == 1 {
				if _, err := creditTestResult(t.Context(), prepaid, reservation, intent, common.Hash{31: 20}, now.Add(3*time.Second)); err == nil {
					t.Fatal("one network transaction credited two intents")
				}
			}
			hash := common.Hash{31: byte(20 + j)}
			if _, err := creditTestResult(t.Context(), prepaid, reservation, intent, hash, now.Add(3*time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := creditTestResult(t.Context(), prepaid, reservation, intent, hash, now.Add(4*time.Second)); err != nil {
				t.Fatalf("replay: %v", err)
			}
			if reservation.Payment.AmountAtomic != amount {
				t.Fatal("payment amount converted")
			}
		}
	}
	assertBillingAccountAmounts(t, prepaid, userID, "1200", "0", "1200")
}

func TestTopupProgressIsFencedAndDoesNotCredit(t *testing.T) {
	db := newBillingPostgres(t)
	userID := uuid.NewString()
	payer := common.HexToAddress("0x1111111111111111111111111111111111111111")
	insertBillingUser(t, db, userID, payer)
	prepaid := newTestPrepaidLedger(t, db)
	payments, err := NewPostgresLedger(db, 11155111, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := testReserveInput().ObservedAt
	intent, reservation := createReservedTopup(t, prepaid, payments, userID, payer, "50", base, 71)
	_, err = payments.MarkVerified(t.Context(), VerifiedInput{PaymentID: reservation.Payment.ID, Owner: reservation.Owner, Payer: payer, UserID: &userID, ObservedAt: base.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err = prepaid.BeginTopupSettlement(t.Context(), reservation.Payment.ID, reservation.Owner, intent.ID, base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	hash := common.HexToHash("0x1234")
	progress := x402wire.SettlementProgress{Stage: "confirming", Transaction: hash.Hex()}
	observe := func(owner string, p x402wire.SettlementProgress, at time.Time) error {
		return prepaid.ObserveTopupProgress(t.Context(), reservation.Payment.ID, owner, intent.ID, p, at)
	}
	if err = observe(uuid.NewString(), progress, base.Add(3*time.Second)); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("stale owner: %v", err)
	}
	if err = observe(reservation.Owner, progress, base.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := prepaid.TopupIntent(t.Context(), userID, intent.ID)
	if err != nil || got.State != TopupIntentSettling || got.TransactionHash == nil || *got.TransactionHash != hash || got.SubmissionProgress != "confirming" {
		t.Fatalf("progress: %+v %v", got, err)
	}
	if err = observe(reservation.Owner, x402wire.SettlementProgress{Stage: "submitting"}, base.Add(4*time.Second)); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("regression: %v", err)
	}
	if err = observe(reservation.Owner, progress, base.Add(time.Second)); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("old observation: %v", err)
	}
	if _, err = creditTestResult(t.Context(), prepaid, reservation, intent, common.HexToHash("0x5678"), base.Add(4*time.Second)); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("different hash: %v", err)
	}
	account, err := creditTestResult(t.Context(), prepaid, reservation, intent, hash, base.Add(4*time.Second))
	if err != nil || account.AvailableAtomic != "50" {
		t.Fatalf("credit: %+v %v", account, err)
	}
	if err = observe(reservation.Owner, progress, base.Add(5*time.Second)); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("terminal overwrite: %v", err)
	}
}

func TestDefinitiveCapacityRefusalReopensTopupIntent(t *testing.T) {
	db := newBillingPostgres(t)
	userID := uuid.NewString()
	var payer common.Address
	payer[19] = 0xa1
	insertBillingUser(t, db, userID, payer)
	prepaid := newTestPrepaidLedger(t, db)
	payments, err := NewPostgresLedger(db, 11155111, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base := testReserveInput().ObservedAt
	intent, reservation := createReservedTopup(t, prepaid, payments, userID, payer, "50", base, 1)
	if _, err = payments.MarkVerified(t.Context(), VerifiedInput{PaymentID: reservation.Payment.ID, Owner: reservation.Owner, Payer: payer, UserID: &userID, ObservedAt: base.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err = prepaid.BeginTopupSettlement(t.Context(), reservation.Payment.ID, reservation.Owner, intent.ID, base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = prepaid.FailTopupSettlement(t.Context(), reservation.Payment.ID, reservation.Owner, intent.ID, x402wire.CodeFacilitatorRejected, base.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	reopened, err := prepaid.TopupIntent(t.Context(), userID, intent.ID)
	if err != nil || reopened.State != TopupIntentOpen {
		t.Fatalf("refusal left intent stuck: %+v %v", reopened, err)
	}
	payment, err := payments.Get(t.Context(), reservation.Payment.ID)
	if err != nil || payment.State != StateFailed || payment.TransactionHash != nil {
		t.Fatalf("refusal left payment uncertain: %+v %v", payment, err)
	}
}

func billingAdmin(t *testing.T, db *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := db.Exec(t.Context(), `INSERT INTO users(id,chain_id,address,role,status,created_at,updated_at)
      VALUES($1,11155111,decode(repeat('aa',20),'hex'),'admin','active',now(),now())`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPrepaidRequestRecovery(t *testing.T) {
	db := newBillingPostgres(t)
	ctx := t.Context()
	user := uuid.NewString()
	insertBillingUser(t, db, user, common.Address{19: 5})
	ledger := newTestPrepaidLedger(t, db)
	at := time.Now().UTC()
	if _, err := ledger.EnsureAccount(ctx, user, at); err != nil {
		t.Fatal(err)
	}
	admin := billingAdmin(t, db)
	adjustment := AdjustmentInput{ActorID: admin, UserID: user, RequestID: "receipt-1", Direction: "credit", AmountAtomic: "10", Reason: "correction", ObservedAt: at}
	for range 2 {
		if a, err := ledger.Adjust(ctx, adjustment); err != nil || a.TotalCreditAtomic != "10" {
			t.Fatalf("adjustment = %+v %v", a, err)
		}
	}
	adjustment.Reason = "different"
	if _, err := ledger.Adjust(ctx, adjustment); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("conflicting adjustment: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE users SET role='user' WHERE id=$1`, admin); err != nil {
		t.Fatal(err)
	}
	adjustment.RequestID = "receipt-2"
	if _, err := ledger.Adjust(ctx, adjustment); err == nil {
		t.Fatal("demoted administrator credited account")
	}
	insertPrepaidAPIKey(t, db, "aaaaaaaaaa", user, at)
	in := ReserveUsageInput{UserID: user, APIKeyPrefix: "aaaaaaaaaa", RequestID: "job-1", PriceWeight: 2, Method: http.MethodGet, Operation: "etherview.account.balance", Resource: Digest{1}, AmountAtomic: "10", ObservedAt: at}
	var wg sync.WaitGroup
	results := make(chan UsageReservation, 2)
	for range 2 {
		wg.Go(func() {
			r, e := ledger.ReserveUsage(ctx, in)
			if e != nil {
				t.Error(e)
			}
			results <- r
		})
	}
	wg.Wait()
	one, two := <-results, <-results
	if one.Replayed {
		one, two = two, one
	}
	if one.Owner == "" || !two.Replayed || two.Owner != "" || two.Charge.ID != one.Charge.ID || two.Charge.State != UsageReserved {
		t.Fatalf("conflicting reservations: %+v %+v", one, two)
	}
	if _, err := ledger.CommitUsage(ctx, CommitUsageInput{ChargeID: one.Charge.ID, Owner: one.Owner, Response: Digest{2}, ResponseBytes: 1, ObservedAt: at.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	keys, err := apiauth.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	manager := apiauth.Manager{Repository: keys, Pepper: bytes.Repeat([]byte{8}, 32)}
	next, err := manager.RotateForUser(ctx, user, in.APIKeyPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.ReserveUsage(ctx, in); err == nil {
		t.Fatal("revoked API key recovered a prior receipt")
	}
	in.APIKeyPrefix = next.Record.Prefix
	in.AmountAtomic = "20"
	in.PriceWeight = 4
	r, err := ledger.ReserveUsage(ctx, in)
	if err != nil || !r.Replayed || r.Charge.ID != one.Charge.ID || r.Charge.State != UsageCommitted || r.Charge.AmountAtomic != "10" || r.Charge.PriceWeight != 2 || r.Charge.APIKeyPrefix != "aaaaaaaaaa" {
		t.Fatalf("lost receipt: %+v %v", r, err)
	}
	in.Resource[0]++
	if _, err = ledger.ReserveUsage(ctx, in); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("changed resource: %v", err)
	}
	assertBillingAccountAmounts(t, ledger, user, "10", "10", "0")
	assertBillingEntryCount(t, db, "usage", one.Charge.ID, 1)
}
