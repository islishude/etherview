//go:build integration

package userauth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	testpgx "github.com/islishude/etherview/internal/testpgx"
	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common/hexutil"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	apiauth "github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/signinwithethereum/siwe-go"
)

const userAuthTestDatabaseEnvironment = "ETHERVIEW_TEST_DATABASE_URL"

func TestPostgresConcurrentChallengeConsumptionAndImmediateRevocation(t *testing.T) {
	db := newUserAuthPostgres(t)
	repository, err := NewPostgresRepository(db, 11155111)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, Options{
		ChainID: 11155111, PublicURL: "https://explorer.example",
		ChallengeTTL: 5 * time.Minute, SessionTTL: 7 * 24 * time.Hour,
		Pepper: bytes.Repeat([]byte{4}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := ethcrypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := service.CreateChallenge(
		t.Context(), ethcrypto.PubkeyToAddress(privateKey.PublicKey).Hex(),
	)
	if err != nil {
		t.Fatal(err)
	}
	signature := signUserAuthChallenge(t, challenge, privateKey)

	start := make(chan struct{})
	results := make(chan struct {
		login LoginResult
		err   error
	}, 2)
	var attempts sync.WaitGroup
	for range 2 {
		attempts.Go(func() {
			<-start
			login, verifyErr := service.VerifyChallenge(
				context.Background(), challenge.ID, signature,
			)
			results <- struct {
				login LoginResult
				err   error
			}{login: login, err: verifyErr}
		})
	}
	close(start)
	attempts.Wait()
	close(results)

	var login LoginResult
	successes, invalid := 0, 0
	for result := range results {
		switch {
		case result.err == nil:
			successes++
			login = result.login
		case errors.Is(result.err, ErrChallengeInvalid):
			invalid++
		default:
			t.Fatalf("concurrent verification error = %v", result.err)
		}
	}
	if successes != 1 || invalid != 1 {
		t.Fatalf("concurrent results: successes=%d invalid=%d", successes, invalid)
	}
	assertUserAuthCount(t, db, "users", 1)
	assertUserAuthCount(t, db, "user_sessions", 1)
	var consumed bool
	if err := db.QueryRow(t.Context(),
		`SELECT consumed_at IS NOT NULL FROM auth_challenges WHERE id = $1::uuid`,
		challenge.ID,
	).Scan(&consumed); err != nil || !consumed {
		t.Fatalf("challenge consumed=%t error=%v", consumed, err)
	}

	authentication, err := service.Authenticate(t.Context(), login.Credentials.Token)
	if err != nil {
		t.Fatal(err)
	}
	replicaRepository, err := NewPostgresRepository(db, 11155111)
	if err != nil {
		t.Fatal(err)
	}
	replicaService, err := NewService(replicaRepository, Options{
		ChainID: 11155111, PublicURL: "https://explorer.example",
		ChallengeTTL: 5 * time.Minute, SessionTTL: 7 * 24 * time.Hour,
		Pepper: bytes.Repeat([]byte{4}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replicaService.Authenticate(
		t.Context(), login.Credentials.Token,
	); err != nil {
		t.Fatalf("second API replica did not observe the writer session: %v", err)
	}
	admin := RoleAdmin
	roleUpdate, err := repository.UpdateUser(
		t.Context(), DatabaseOperator, authentication.Session.User.ID,
		AdminUserUpdate{Role: &admin}, time.Now().UTC(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if roleUpdate.User.Role != RoleAdmin || roleUpdate.RevokedSessions != 0 {
		t.Fatalf("role update result = %+v", roleUpdate)
	}
	replicaAuthentication, err := replicaService.Authenticate(
		t.Context(), login.Credentials.Token,
	)
	if err != nil || replicaAuthentication.Session.User.Role != RoleAdmin {
		t.Fatalf(
			"second API replica role=%q error=%v",
			replicaAuthentication.Session.User.Role, err,
		)
	}
	apiKeyRepository, err := apiauth.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	userKeys, err := apiauth.NewUserService(apiauth.Manager{
		Repository: apiKeyRepository,
		Pepper:     bytes.Repeat([]byte{8}, 32),
	}, apiauth.UserKeyPolicy{Rate: 20, Burst: 40, MaximumActive: 1})
	if err != nil {
		t.Fatal(err)
	}
	startKeys := make(chan struct{})
	keyResults := make(chan struct {
		issued apiauth.IssuedAPIKey
		err    error
	}, 2)
	var keyCreates sync.WaitGroup
	for range 2 {
		keyCreates.Go(func() {
			<-startKeys
			issued, createErr := userKeys.Create(
				context.Background(), authentication.Session.User.ID, "personal",
				[]apiauth.Scope{apiauth.ScopeRead},
			)
			keyResults <- struct {
				issued apiauth.IssuedAPIKey
				err    error
			}{issued: issued, err: createErr}
		})
	}
	close(startKeys)
	keyCreates.Wait()
	close(keyResults)
	var activeKey apiauth.IssuedAPIKey
	created, limited := 0, 0
	for result := range keyResults {
		switch {
		case result.err == nil:
			created++
			activeKey = result.issued
		case errors.Is(result.err, apiauth.ErrAPIKeyLimitReached):
			limited++
		default:
			t.Fatalf("concurrent personal API key create: %v", result.err)
		}
	}
	if created != 1 || limited != 1 {
		t.Fatalf("personal API key cap outcomes created=%d limited=%d", created, limited)
	}
	replacement, err := userKeys.Rotate(
		t.Context(), authentication.Session.User.ID, activeKey.Record.Prefix,
	)
	if err != nil {
		t.Fatalf("rotate at active-key cap: %v", err)
	}
	if _, err := apiKeyRepository.ByPrefix(
		t.Context(), activeKey.Record.Prefix,
	); err != nil {
		t.Fatal(err)
	}
	apiKeyManager := apiauth.Manager{
		Repository: apiKeyRepository, Pepper: bytes.Repeat([]byte{8}, 32),
	}
	if _, err := apiKeyManager.Authenticate(t.Context(), activeKey.Token); !errors.Is(err, apiauth.ErrRevokedAPIKey) {
		t.Fatalf("rotated token authentication error = %v", err)
	}
	if _, err := apiKeyManager.Authenticate(t.Context(), replacement.Token); err != nil {
		t.Fatalf("replacement token authentication: %v", err)
	}
	if err := userKeys.Revoke(
		t.Context(), "7ac05a11-b7b2-4c2c-b786-a614cc1e3670",
		replacement.Record.Prefix, time.Now().UTC(),
	); !errors.Is(err, apiauth.ErrAPIKeyNotFound) {
		t.Fatalf("cross-user revoke error = %v", err)
	}
	owner := authentication.Session.User.ID
	deletedAt := time.Now().UTC().Truncate(time.Microsecond)
	if err := userKeys.Delete(t.Context(), owner, replacement.Record.Prefix, deletedAt); !errors.Is(err, apiauth.ErrAPIKeyNotRevoked) {
		t.Fatalf("active delete: %v", err)
	}
	if _, err := db.Exec(t.Context(), `UPDATE api_keys SET deleted_at = now() WHERE prefix = $1`, replacement.Record.Prefix); err == nil {
		t.Fatal("database accepted deletion before revocation")
	}
	if err := userKeys.Delete(t.Context(), "7ac05a11-b7b2-4c2c-b786-a614cc1e3670", activeKey.Record.Prefix, deletedAt); !errors.Is(err, apiauth.ErrAPIKeyNotFound) {
		t.Fatalf("cross-owner delete: %v", err)
	}
	var deletes sync.WaitGroup
	deleteResults := make(chan error, 2)
	for range 2 {
		deletes.Go(func() { deleteResults <- userKeys.Delete(t.Context(), owner, activeKey.Record.Prefix, deletedAt) })
	}
	deletes.Wait()
	close(deleteResults)
	for err := range deleteResults {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := userKeys.Delete(t.Context(), owner, activeKey.Record.Prefix, deletedAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var storedDeletedAt time.Time
	if err := db.QueryRow(t.Context(), `SELECT deleted_at FROM api_keys WHERE prefix = $1`, activeKey.Record.Prefix).Scan(&storedDeletedAt); err != nil || !storedDeletedAt.Equal(deletedAt) {
		t.Fatalf("retained timestamp: %v, %v", storedDeletedAt, err)
	}
	page, err := userKeys.List(t.Context(), owner, nil, 25)
	if err != nil || len(page.Items) != 1 || page.Items[0].Prefix != replacement.Record.Prefix || page.ActiveCount != 1 {
		t.Fatalf("list after deletion: %+v, %v", page, err)
	}
	if _, err := userKeys.Rotate(t.Context(), owner, activeKey.Record.Prefix); !errors.Is(err, apiauth.ErrAPIKeyNotFound) {
		t.Fatalf("deleted rotate: %v", err)
	}
	if err := userKeys.Revoke(t.Context(), owner, activeKey.Record.Prefix, deletedAt); !errors.Is(err, apiauth.ErrAPIKeyNotFound) {
		t.Fatalf("deleted revoke: %v", err)
	}
	if _, err := apiKeyManager.Authenticate(t.Context(), activeKey.Token); !errors.Is(err, apiauth.ErrRevokedAPIKey) {
		t.Fatalf("deleted authentication: %v", err)
	}

	disabled := StatusDisabled
	update, err := replicaRepository.UpdateUser(t.Context(), AdminActor(authentication.Session.ID), authentication.Session.User.ID, AdminUserUpdate{
		Status: &disabled,
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if update.User.Status != StatusDisabled || update.RevokedSessions != 1 {
		t.Fatalf("disable result = %+v", update)
	}
	if _, err := service.Authenticate(t.Context(), login.Credentials.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("authentication after disable error = %v", err)
	}
	if _, err := replicaService.Authenticate(t.Context(), login.Credentials.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("second replica authentication after disable error = %v", err)
	}
	if _, err := apiKeyManager.Authenticate(t.Context(), replacement.Token); !errors.Is(err, apiauth.ErrRevokedAPIKey) {
		t.Fatalf("personal API key authentication after disable error = %v", err)
	}
}

func TestPostgresConcurrentFirstLoginsShareOneUser(t *testing.T) {
	db := newUserAuthPostgres(t)
	// pgx returns this chain identity with a positive decimal exponent.
	if _, err := db.Exec(t.Context(), "INSERT INTO chains (chain_id) VALUES (10000)"); err != nil {
		t.Fatal(err)
	}
	repository, err := NewPostgresRepository(db, 10000)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, Options{
		ChainID: 10000, PublicURL: "https://explorer.example",
		ChallengeTTL: 5 * time.Minute, SessionTTL: time.Hour,
		Pepper: bytes.Repeat([]byte{5}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := ethcrypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := ethcrypto.PubkeyToAddress(privateKey.PublicKey).Hex()
	challenges := make([]Challenge, 2)
	signatures := make([]string, 2)
	for index := range challenges {
		challenges[index], err = service.CreateChallenge(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		signatures[index] = signUserAuthChallenge(t, challenges[index], privateKey)
	}

	start := make(chan struct{})
	errorsByLogin := make(chan error, 2)
	var logins sync.WaitGroup
	for index := range challenges {
		logins.Add(1)
		go func(index int) {
			defer logins.Done()
			<-start
			_, verifyErr := service.VerifyChallenge(
				context.Background(), challenges[index].ID, signatures[index],
			)
			errorsByLogin <- verifyErr
		}(index)
	}
	close(start)
	logins.Wait()
	close(errorsByLogin)
	for err := range errorsByLogin {
		if err != nil {
			t.Fatalf("concurrent first login: %v", err)
		}
	}
	assertUserAuthCount(t, db, "users", 1)
	assertUserAuthCount(t, db, "user_sessions", 2)
}

func TestPostgresCleanupIsChainScoped(t *testing.T) {
	db := newUserAuthPostgres(t)
	if _, err := db.Exec(
		t.Context(),
		`INSERT INTO chains (chain_id) VALUES (84532)`,
	); err != nil {
		t.Fatal(err)
	}
	const firstChain uint64 = 11155111
	const secondChain uint64 = 84532
	firstRepository, err := NewPostgresRepository(db, firstChain)
	if err != nil {
		t.Fatal(err)
	}
	secondRepository, err := NewPostgresRepository(db, secondChain)
	if err != nil {
		t.Fatal(err)
	}
	newService := func(
		repository *PostgresRepository,
		chainID uint64,
		pepper byte,
	) *Service {
		service, serviceErr := NewService(repository, Options{
			ChainID: chainID, PublicURL: "https://explorer.example",
			ChallengeTTL: 5 * time.Minute, SessionTTL: time.Hour,
			Pepper: bytes.Repeat([]byte{pepper}, 32),
		})
		if serviceErr != nil {
			t.Fatal(serviceErr)
		}
		return service
	}
	firstService := newService(firstRepository, firstChain, 6)
	secondService := newService(secondRepository, secondChain, 7)
	login := func(service *Service) (Challenge, LoginResult) {
		privateKey, keyErr := ethcrypto.GenerateKey()
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		challenge, challengeErr := service.CreateChallenge(
			t.Context(),
			ethcrypto.PubkeyToAddress(privateKey.PublicKey).Hex(),
		)
		if challengeErr != nil {
			t.Fatal(challengeErr)
		}
		result, loginErr := service.VerifyChallenge(
			t.Context(),
			challenge.ID,
			signUserAuthChallenge(t, challenge, privateKey),
		)
		if loginErr != nil {
			t.Fatal(loginErr)
		}
		return challenge, result
	}
	firstChallenge, _ := login(firstService)
	secondChallenge, secondLogin := login(secondService)
	cutoff := time.Now().UTC().Add(2 * time.Hour)
	cleaned, err := firstRepository.Cleanup(t.Context(), cutoff, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Challenges != 1 || cleaned.Sessions != 1 {
		t.Fatalf("first-chain cleanup=%+v", cleaned)
	}
	if _, err := firstRepository.Challenge(
		t.Context(), firstChallenge.ID,
	); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("first-chain challenge survived cleanup: %v", err)
	}
	if _, err := secondRepository.Challenge(
		t.Context(), secondChallenge.ID,
	); err != nil {
		t.Fatalf("second-chain challenge was removed: %v", err)
	}
	if _, err := secondService.Authenticate(
		t.Context(), secondLogin.Credentials.Token,
	); err != nil {
		t.Fatalf("second-chain session was removed: %v", err)
	}
	cleaned, err = secondRepository.Cleanup(t.Context(), cutoff, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Challenges != 1 || cleaned.Sessions != 1 {
		t.Fatalf("second-chain cleanup=%+v", cleaned)
	}
}

func signUserAuthChallenge(
	t *testing.T,
	challenge Challenge,
	privateKey *ecdsa.PrivateKey,
) string {
	t.Helper()
	message, err := siwe.ParseMessage(challenge.Message)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := ethcrypto.Sign(message.EIP191Hash().Bytes(), privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return hexutil.Encode(signature)
}

func newUserAuthPostgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rawURL := strings.TrimSpace(os.Getenv(userAuthTestDatabaseEnvironment))
	if rawURL == "" {
		t.Skipf("%s is not set", userAuthTestDatabaseEnvironment)
	}
	adminConfig, err := pgx.ParseConfig(rawURL)
	if err != nil {
		t.Fatalf("parse %s: %v", userAuthTestDatabaseEnvironment, err)
	}
	adminConfig.RuntimeParams = cloneUserAuthRuntimeParams(adminConfig.RuntimeParams)
	adminConfig.RuntimeParams["application_name"] = "etherview-userauth-admin"
	adminDB := testpgx.Pool(t, adminConfig, int32(2))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := adminDB.Ping(ctx); err != nil {
		adminDB.Close()
		t.Fatalf("connect to %s: %v", userAuthTestDatabaseEnvironment, err)
	}
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	schema := "etherview_userauth_it_" + hex.EncodeToString(suffix)
	if _, err := adminDB.Exec(ctx, `CREATE SCHEMA `+quoteUserAuthIdentifier(schema)); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	testConfig := adminConfig.Copy()
	testConfig.RuntimeParams = cloneUserAuthRuntimeParams(testConfig.RuntimeParams)
	testConfig.RuntimeParams["application_name"] = "etherview-userauth-test"
	testConfig.RuntimeParams["search_path"] = schema
	db := testpgx.Pool(t, testConfig, int32(8))
	if err := db.Ping(ctx); err != nil {
		t.Fatalf("connect isolated schema: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = adminDB.Exec(
			cleanupCtx, `DROP SCHEMA `+quoteUserAuthIdentifier(schema)+` CASCADE`,
		)
		adminDB.Close()
	})
	if err := store.RunMigrations(ctx, db); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO chains (chain_id) VALUES (11155111)`,
	); err != nil {
		t.Fatalf("insert chain: %v", err)
	}
	return db
}

func cloneUserAuthRuntimeParams(source map[string]string) map[string]string {
	cloned := make(map[string]string, len(source)+2)
	maps.Copy(cloned, source)
	return cloned
}

func quoteUserAuthIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

func assertUserAuthCount(t *testing.T, db *pgxpool.Pool, table string, want int) {
	t.Helper()
	var count int
	query := fmt.Sprintf(`SELECT count(*) FROM %s`, quoteUserAuthIdentifier(table))
	if err := db.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	if count != want {
		t.Fatalf("%s count=%d want=%d", table, count, want)
	}
}

func TestPostgresUserSearchLiteralSubstringsAndPagination(t *testing.T) {
	db := newUserAuthPostgres(t)
	repository, err := NewPostgresRepository(db, 11155111)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, Options{ChainID: 11155111, PublicURL: "https://explorer.example", ChallengeTTL: 5 * time.Minute, SessionTTL: time.Hour, Pepper: bytes.Repeat([]byte{9}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	if count, err := repository.UserCount(t.Context()); err != nil || count != 0 {
		t.Fatalf("empty count=%d err=%v", count, err)
	}
	var created []User
	var sessions []AdminActor
	for range 3 {
		key, err := ethcrypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		challenge, err := service.CreateChallenge(t.Context(), ethcrypto.PubkeyToAddress(key.PublicKey).Hex())
		if err != nil {
			t.Fatal(err)
		}
		login, err := service.VerifyChallenge(t.Context(), challenge.ID, signUserAuthChallenge(t, challenge, key))
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, login.Session.User)
		sessions = append(sessions, AdminActor(login.Session.ID))
	}
	for _, tc := range []struct {
		query string
		count int
	}{{"alice", 0}, {"用户", 0}, {"%_\\", 0}, {"missing", 0}, {strings.ToLower(created[0].Address), 1}, {strings.ToLower(created[0].Address[2:14]), 1}, {"", 3}} {
		users, err := repository.Users(t.Context(), nil, 25, tc.query)
		if err != nil || len(users) != tc.count {
			t.Fatalf("search %q count=%d err=%v", tc.query, len(users), err)
		}
	}
	first, err := repository.Users(t.Context(), nil, 1, "0x")
	if err != nil || len(first) != 1 {
		t.Fatalf("first page: %v", err)
	}
	second, err := repository.Users(t.Context(), &UserPageAfter{ID: first[0].ID, CreatedAt: first[0].CreatedAt}, 1, "0x")
	if err != nil || len(second) != 1 || second[0].ID == first[0].ID {
		t.Fatalf("second page: %v", err)
	}
	other, err := NewPostgresRepository(db, 1)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.UpdateUser(t.Context(), DatabaseOperator, created[0].ID, AdminUserUpdate{Role: new(RoleAdmin)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.UpdateUser(t.Context(), sessions[0], created[1].ID, AdminUserUpdate{Status: new(StatusDisabled)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := repository.RevokeAllSessions(t.Context(), sessions[0], created[2].ID, time.Now()); err != nil || n != 1 {
		t.Fatalf("admin revoke count %d, err %v", n, err)
	}
	if _, err := repository.UpdateUser(t.Context(), sessions[2], created[2].ID, AdminUserUpdate{Role: new(RoleAdmin)}, time.Now()); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("revoked actor was accepted: %v", err)
	}
	var count, promoted, disabled, revoked int
	if err := db.QueryRow(t.Context(), `SELECT count(*),
	count(*) FILTER (WHERE admin_user_id IS NULL AND database_actor=session_user AND target_user_id=$1 AND requested_role='admin'),
	count(*) FILTER (WHERE admin_user_id=$1 AND target_user_id=$2 AND requested_status='disabled' AND revoke_sessions),
	count(*) FILTER (WHERE admin_user_id=$1 AND target_user_id=$3 AND requested_status IS NULL AND revoke_sessions)
	FROM user_admin_actions`, created[0].ID, created[1].ID, created[2].ID).Scan(&count, &promoted, &disabled, &revoked); err != nil || count != 3 || promoted != 1 || disabled != 1 || revoked != 1 {
		t.Fatalf("unexpected admin history %d %d %d %d, err %v", count, promoted, disabled, revoked, err)
	}
	if count, err := repository.UserCount(t.Context()); err != nil || count != 3 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	if count, err := other.UserCount(t.Context()); err != nil || count != 0 {
		t.Fatalf("other count=%d err=%v", count, err)
	}
	users, err := other.Users(t.Context(), nil, 25, "0x")
	if err != nil || len(users) != 0 {
		t.Fatalf("chain isolation: %v", err)
	}
}
