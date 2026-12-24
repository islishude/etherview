package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/userauth"
)

const (
	testUserID      = "74e5f6a2-30ef-4d7f-93b8-e430f1fdfac4"
	testChallengeID = "4958525d-f31e-4fd8-adf7-ae2902f7ebda"
	testAddress     = "0x52908400098527886E0F7030069857D2E4169EE7"
	testAuthOrigin  = "https://explorer.example"
)

type fakeUserAuthenticator struct {
	challenge       userauth.Challenge
	login           userauth.LoginResult
	authentication  SessionAuthentication
	createErr       error
	verifyErr       error
	authenticateErr error
	logoutErr       error
	createCalls     int
	verifyCalls     int
	authCalls       int
	logoutCalls     int
}

func (fake *fakeUserAuthenticator) CreateChallenge(
	context.Context,
	string,
) (userauth.Challenge, error) {
	fake.createCalls++
	return fake.challenge, fake.createErr
}

func (fake *fakeUserAuthenticator) VerifyChallenge(
	context.Context,
	string,
	string,
) (userauth.LoginResult, error) {
	fake.verifyCalls++
	return fake.login, fake.verifyErr
}

func (fake *fakeUserAuthenticator) Authenticate(
	context.Context,
	string,
) (SessionAuthentication, error) {
	fake.authCalls++
	return fake.authentication, fake.authenticateErr
}

func (fake *fakeUserAuthenticator) Logout(context.Context, string) (bool, error) {
	fake.logoutCalls++
	return true, fake.logoutErr
}

type fakeUserAdministration struct {
	user         userauth.User
	users        []userauth.User
	updateResult userauth.AdminUserUpdateResult
	revoked      uint64
	err          error
	pageAfter    *userauth.UserPageAfter
	pageLimit    int
	search       string
	update       userauth.AdminUserUpdate
	updateUserID string
	revokeUserID string
}

type fakeUserAPIKeys struct {
	items        []auth.APIKey
	issued       auth.IssuedAPIKey
	active       int
	createdName  string
	createdScope []auth.Scope
	rotated      string
	revoked      string
	deleted      string
	deleteErr    error
}

func (fake *fakeUserAPIKeys) Policy() auth.UserKeyPolicy {
	return auth.UserKeyPolicy{Rate: 20, Burst: 40, MaximumActive: 5}
}

func (fake *fakeUserAPIKeys) Create(
	_ context.Context,
	_, name string,
	scopes []auth.Scope,
) (auth.IssuedAPIKey, error) {
	fake.createdName, fake.createdScope = name, scopes
	return fake.issued, nil
}

func (fake *fakeUserAPIKeys) Rotate(
	_ context.Context,
	_, prefix string,
) (auth.IssuedAPIKey, error) {
	fake.rotated = prefix
	return fake.issued, nil
}

func (fake *fakeUserAPIKeys) Revoke(
	_ context.Context,
	_, prefix string,
	_ time.Time,
) error {
	fake.revoked = prefix
	return nil
}

func (fake *fakeUserAPIKeys) List(
	context.Context,
	string,
	*auth.UserKeyPageAfter,
	int,
) (auth.UserKeyPage, error) {
	return auth.UserKeyPage{Items: fake.items, ActiveCount: fake.active}, nil
}

func (fake *fakeUserAdministration) UserByID(context.Context, string) (userauth.User, error) {
	return fake.user, fake.err
}

func (fake *fakeUserAdministration) UserByAddress(context.Context, string) (userauth.User, error) {
	return fake.user, fake.err
}

func (fake *fakeUserAdministration) UserCount(context.Context) (uint64, error) {
	return uint64(len(fake.users)), fake.err
}

func (fake *fakeUserAdministration) Users(
	_ context.Context,
	after *userauth.UserPageAfter,
	limit int,
	query string,
) ([]userauth.User, error) {
	fake.pageAfter, fake.pageLimit, fake.search = after, limit, query
	return fake.users, fake.err
}

func (fake *fakeUserAdministration) UpdateUser(
	_ context.Context,
	_ userauth.AdminActor,
	id string,
	update userauth.AdminUserUpdate,
	_ time.Time,
) (userauth.AdminUserUpdateResult, error) {
	fake.updateUserID, fake.update = id, update
	return fake.updateResult, fake.err
}

func (fake *fakeUserAdministration) RevokeAllSessions(
	_ context.Context,
	_ userauth.AdminActor,
	id string,
	_ time.Time,
) (uint64, error) {
	fake.revokeUserID = id
	return fake.revoked, fake.err
}

func TestUserAuthFeatureOffReturnsTypedUnavailable(t *testing.T) {
	t.Parallel()
	handler := testHandler(t, fakeReader{})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	handler.ServeHTTP(recorder, request)
	assertAuthError(t, recorder, http.StatusServiceUnavailable, "user_auth_unavailable")
}

func TestAuthChallengeRequiresExactOriginAndStrictJSON(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 26, 1, 2, 3, 0, time.UTC)
	authenticator := &fakeUserAuthenticator{challenge: userauth.Challenge{
		ID: testChallengeID, ChainID: 11155111, Address: testAddress,
		Message: "canonical SIWE message", IssuedAt: now,
		ExpiresAt: now.Add(5 * time.Minute),
	}}
	handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{})

	for _, test := range []struct {
		name   string
		origin []string
		body   string
		status int
		code   string
	}{
		{"missing origin", nil, `{"address":"` + testAddress + `"}`, http.StatusForbidden, "origin_invalid"},
		{"wrong origin", []string{"https://evil.example"}, `{"address":"` + testAddress + `"}`, http.StatusForbidden, "origin_invalid"},
		{"duplicate origin", []string{testAuthOrigin, testAuthOrigin}, `{"address":"` + testAddress + `"}`, http.StatusForbidden, "origin_invalid"},
		{"duplicate json key", []string{testAuthOrigin}, `{"address":"` + testAddress + `","address":"` + testAddress + `"}`, http.StatusBadRequest, "invalid_auth_request"},
		{"valid", []string{testAuthOrigin}, `{"address":"` + testAddress + `"}`, http.StatusCreated, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(
				http.MethodPost, "/api/v1/auth/challenge", strings.NewReader(test.body),
			)
			for _, origin := range test.origin {
				request.Header.Add("Origin", origin)
			}
			handler.ServeHTTP(recorder, request)
			if test.code != "" {
				assertAuthError(t, recorder, test.status, test.code)
				return
			}
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if recorder.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("cache-control=%q", recorder.Header().Get("Cache-Control"))
			}
			var response gen.AuthChallengeResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Data.ChallengeId.String() != testChallengeID ||
				response.Data.Message != "canonical SIWE message" ||
				!response.Data.ExpiresAt.Equal(now.Add(5*time.Minute)) {
				t.Fatalf("response=%+v", response)
			}
		})
	}
	if authenticator.createCalls != 1 {
		t.Fatalf("create calls=%d", authenticator.createCalls)
	}
}

func TestAuthVerifySetsBoundedSessionCookie(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 26, 2, 3, 4, 0, time.UTC)
	user := authTestUser(now, userauth.RoleUser)
	authenticator := &fakeUserAuthenticator{login: userauth.LoginResult{
		Session: userauth.Session{
			ID: "92564860-e50b-4162-91c0-f32179432da8", User: user,
			CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour),
		},
		Credentials: userauth.Credentials{
			Token: strings.Repeat("t", 43), CSRFToken: strings.Repeat("c", 43),
		},
	}}
	handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost, "/api/v1/auth/verify",
		strings.NewReader(`{"challenge_id":"`+testChallengeID+`","signature":"0x`+strings.Repeat("11", 65)+`"}`),
	)
	request.Header.Set("Origin", testAuthOrigin)
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%v", cookies)
	}
	cookie := cookies[0]
	if cookie.Name != userauth.SessionCookieName ||
		cookie.Value != strings.Repeat("t", 43) ||
		cookie.Path != "/api/v1" || !cookie.HttpOnly || !cookie.Secure ||
		cookie.SameSite != http.SameSiteLaxMode || cookie.Domain != "" ||
		!cookie.Expires.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("cookie=%+v", cookie)
	}
	var response gen.AuthSessionResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Data.Authenticated || response.Data.CsrfToken == nil ||
		*response.Data.CsrfToken != strings.Repeat("c", 43) ||
		response.Data.User == nil || response.Data.User.Id.String() != testUserID {
		t.Fatalf("response=%+v", response)
	}
}

func TestAuthSessionInvalidCookieIsAnonymousAndCleared(t *testing.T) {
	t.Parallel()
	authenticator := &fakeUserAuthenticator{authenticateErr: userauth.ErrSessionInvalid}
	handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "invalid"})
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK ||
		!strings.Contains(recorder.Body.String(), `"authenticated":false`) {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].MaxAge >= 0 ||
		cookies[0].Path != "/api/v1" || !cookies[0].Secure {
		t.Fatalf("clear cookies=%+v", cookies)
	}
}

func TestAPIKeyCannotAuthorizeUserOrAdministratorRoutes(t *testing.T) {
	t.Parallel()
	authenticator := &fakeUserAuthenticator{}
	administration := &fakeUserAdministration{}
	handler := enabledAuthHandler(t, authenticator, administration)

	for _, test := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name: "overview", method: http.MethodGet, path: "/api/v1/admin/overview",
		},
		{
			name: "administrator", method: http.MethodGet, path: "/api/v1/admin/users",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(
				test.method, test.path, strings.NewReader(test.body),
			)
			request.Header.Set("X-API-Key", "ev_valid-looking-but-not-authority")
			if test.method != http.MethodGet {
				request.Header.Set("Origin", testAuthOrigin)
				request.Header.Set("X-CSRF-Token", "not-session-bound")
			}
			handler.ServeHTTP(recorder, request)
			assertAuthError(
				t, recorder, http.StatusUnauthorized, "authentication_required",
			)
		})
	}
	if authenticator.authCalls != 0 || administration.pageLimit != 0 {
		t.Fatalf(
			"API key crossed user boundary: auth=%d page_limit=%d",
			authenticator.authCalls, administration.pageLimit,
		)
	}
}

func TestCurrentUserAPIKeyLifecycleRequiresSessionOriginAndCSRF(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 10, 1, 2, 3, 0, time.UTC)
	prefix := "abcdefghij"
	user := authTestUser(now, userauth.RoleUser)
	authenticator := &fakeUserAuthenticator{authentication: SessionAuthentication{
		Session:   userauth.Session{ID: testChallengeID, User: user, ExpiresAt: now.Add(time.Hour)},
		CSRFToken: "csrf",
		validate: func(value string) error {
			if value == "csrf" {
				return nil
			}
			return userauth.ErrCSRFInvalid
		},
	}}
	key := auth.APIKey{
		Prefix: prefix, Name: "indexer", Rate: 20, Burst: 40,
		Scopes: []auth.Scope{auth.ScopeRead}, CreatedAt: now,
	}
	keys := &fakeUserAPIKeys{
		items: []auth.APIKey{key}, active: 1,
		issued: auth.IssuedAPIKey{Token: "evk_" + prefix + "_" + strings.Repeat("a", 43), Record: key},
	}
	cfg := config.Default()
	cfg.Chain.ID = 11155111
	cfg.Server.PublicURL = testAuthOrigin
	cfg.Features.UserAuth = true
	cfg.Features.UserAPIKeys = true
	handler, err := New(Options{
		Config: cfg, Reader: fakeReader{}, UserAuth: authenticator,
		UserAdministration: &fakeUserAdministration{}, UserAPIKeys: keys,
		BillingReader: &fakeBillingReader{}, RequestID: func() string { return "key-request" },
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/users/me/api-keys", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session"})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), keys.issued.Token) ||
		recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list status=%d headers=%v body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}

	request = httptest.NewRequest(
		http.MethodPost, "/api/v1/users/me/api-keys",
		strings.NewReader(`{"name":" indexer ","scopes":["api:read"]}`),
	)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session"})
	request.Header.Set("Origin", testAuthOrigin)
	request.Header.Set("X-CSRF-Token", "csrf")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated || !strings.Contains(recorder.Body.String(), keys.issued.Token) ||
		keys.createdName != "indexer" || len(keys.createdScope) != 1 || keys.createdScope[0] != auth.ScopeRead {
		t.Fatalf("create status=%d body=%s name=%q scopes=%v", recorder.Code, recorder.Body.String(), keys.createdName, keys.createdScope)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/users/me/api-keys/"+prefix+"/revoke", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session"})
	request.Header.Set("Origin", testAuthOrigin)
	request.Header.Set("X-CSRF-Token", "csrf")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || keys.revoked != prefix {
		t.Fatalf("revoke status=%d prefix=%q body=%s", recorder.Code, keys.revoked, recorder.Body.String())
	}
	for _, tc := range []struct {
		name                 string
		cookie, origin, csrf string
		err                  error
		status               int
		code                 string
	}{
		{"delete", "session", testAuthOrigin, "csrf", nil, http.StatusNoContent, ""},
		{"active", "session", testAuthOrigin, "csrf", auth.ErrAPIKeyNotRevoked, http.StatusConflict, "api_key_not_revoked"},
		{"missing or other owner", "session", testAuthOrigin, "csrf", auth.ErrAPIKeyNotFound, http.StatusNotFound, "api_key_not_found"},
		{"session required", "", testAuthOrigin, "csrf", nil, http.StatusUnauthorized, ""},
		{"origin required", "session", "", "csrf", nil, http.StatusForbidden, ""},
		{"csrf required", "session", testAuthOrigin, "", nil, http.StatusForbidden, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys.deleted = ""
			keys.deleteErr = tc.err
			request := httptest.NewRequest(http.MethodDelete, "/api/v1/users/me/api-keys/"+prefix, nil)
			if tc.cookie != "" {
				request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: tc.cookie})
			}
			request.Header.Set("Origin", tc.origin)
			request.Header.Set("X-CSRF-Token", tc.csrf)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.code) {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if (tc.status == http.StatusForbidden || tc.status == http.StatusUnauthorized) && keys.deleted != "" {
				t.Fatal("unauthorized delete reached service")
			}
		})
	}

}

func TestVerificationWorkflowUsesVerificationScope(t *testing.T) {
	t.Parallel()
	verification := []string{
		"getVerifierJob", "getVerifiedContract", "submitAddressVerification",
		"verifySolidityMultipart", "verifySolidityStandardJson",
		"batchVerifySolidityMultipart", "batchVerifySolidityStandardJson",
		"listVerifierCompilers", "lookupVerifierMethods",
		"submitSourcifyVerification", "submitSourcifyFromEtherscan", "importSourcifyContract",
	}
	for _, operation := range verification {
		if scope := requiredAPIScope(operation); scope != auth.ScopeVerification {
			t.Fatalf("operation %s scope = %q", operation, scope)
		}
	}
	for _, operation := range []string{"listBlocks", "getNFTMedia", "search"} {
		if scope := requiredAPIScope(operation); scope != auth.ScopeRead {
			t.Fatalf("operation %s scope = %q", operation, scope)
		}
	}
	for _, operation := range []string{
		"getStatus", "getAuthSession", "listCurrentUserAPIKeys", "deleteCurrentUserAPIKey", "revokeCurrentUserAPIKey", "listAdminUsers",
		"listCurrentUserBillingPayments",
		"listCurrentUserPushSubscriptions", "saveCurrentUserPushSubscription", "deleteCurrentUserPushSubscription",
	} {
		if operationUsesAPIKeyScope(operation) {
			t.Fatalf("account operation %s accepts API-key scope authorization", operation)
		}
	}
}

func TestAuthenticatedLogoutRequiresCSRF(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 26, 3, 4, 5, 0, time.UTC)
	user := authTestUser(now, userauth.RoleUser)
	authenticator := &fakeUserAuthenticator{authentication: SessionAuthentication{
		Session:   userauth.Session{ID: testChallengeID, User: user, ExpiresAt: now.Add(time.Hour)},
		CSRFToken: "csrf",
		validate: func(value string) error {
			if value == "csrf" {
				return nil
			}
			return userauth.ErrCSRFInvalid
		},
	}}
	administration := &fakeUserAdministration{user: user}
	handler := enabledAuthHandler(t, authenticator, administration)

	for _, test := range []struct {
		name   string
		csrf   []string
		status int
		code   string
	}{
		{"missing", nil, http.StatusForbidden, "csrf_invalid"},
		{"duplicate", []string{"csrf", "csrf"}, http.StatusForbidden, "csrf_invalid"},
		{"wrong", []string{"wrong"}, http.StatusForbidden, "csrf_invalid"},
		{"valid", []string{"csrf"}, http.StatusNoContent, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(
				http.MethodPost, "/api/v1/auth/logout", nil,
			)
			request.Header.Set("Origin", testAuthOrigin)
			for _, token := range test.csrf {
				request.Header.Add("X-CSRF-Token", token)
			}
			request.AddCookie(&http.Cookie{
				Name: userauth.SessionCookieName, Value: "session-token",
			})
			handler.ServeHTTP(recorder, request)
			if test.code != "" {
				assertAuthError(t, recorder, test.status, test.code)
				return
			}
			if recorder.Code != test.status {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestAdminUserBoundaryAndCursor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 26, 4, 5, 6, 0, time.UTC)
	admin := authTestUser(now, userauth.RoleAdmin)
	second := authTestUser(now.Add(-time.Minute), userauth.RoleUser)
	second.ID = "91dd854b-455e-4aba-94c1-b034166a3f8d"
	authenticator := &fakeUserAuthenticator{authentication: SessionAuthentication{
		Session:  userauth.Session{User: admin, ExpiresAt: now.Add(time.Hour)},
		validate: func(string) error { return nil },
	}}
	administration := &fakeUserAdministration{users: []userauth.User{admin, second}}
	handler := enabledAuthHandler(t, authenticator, administration)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?limit=1", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || administration.pageLimit != 2 {
		t.Fatalf("status=%d limit=%d body=%s", recorder.Code, administration.pageLimit, recorder.Body.String())
	}
	var page gen.UserListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Meta.NextCursor == nil {
		t.Fatalf("page=%+v", page)
	}
	administration.users = nil
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(
		http.MethodGet, "/api/v1/admin/users?limit=1&cursor="+*page.Meta.NextCursor, nil,
	)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || administration.pageAfter == nil ||
		administration.pageAfter.ID != admin.ID ||
		!administration.pageAfter.CreatedAt.Equal(admin.CreatedAt) {
		t.Fatalf("status=%d after=%+v body=%s", recorder.Code, administration.pageAfter, recorder.Body.String())
	}

	nonAdmin := admin
	nonAdmin.Role = userauth.RoleUser
	authenticator.authentication.Session.User = nonAdmin
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
	handler.ServeHTTP(recorder, request)
	assertAuthError(t, recorder, http.StatusForbidden, "admin_required")
}

func TestChallengeErrorsHaveStableCodes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid", userauth.ErrChallengeInvalid, http.StatusBadRequest, "challenge_invalid"},
		{"expired", userauth.ErrChallengeExpired, http.StatusGone, "challenge_expired"},
		{"consumed", userauth.ErrChallengeConsumed, http.StatusConflict, "challenge_consumed"},
		{"signature", userauth.ErrSignatureInvalid, http.StatusUnauthorized, "signature_invalid"},
		{"disabled", userauth.ErrUserDisabled, http.StatusForbidden, "user_disabled"},
		{"unavailable", errors.New("database secret should not escape"), http.StatusServiceUnavailable, "user_auth_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			authenticator := &fakeUserAuthenticator{verifyErr: test.err}
			handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(
				http.MethodPost, "/api/v1/auth/verify",
				strings.NewReader(`{"challenge_id":"`+testChallengeID+`","signature":"0x`+strings.Repeat("11", 65)+`"}`),
			)
			request.Header.Set("Origin", testAuthOrigin)
			handler.ServeHTTP(recorder, request)
			assertAuthError(t, recorder, test.status, test.code)
			if strings.Contains(recorder.Body.String(), "database secret") {
				t.Fatalf("nested error escaped: %s", recorder.Body.String())
			}
		})
	}
}

func enabledAuthHandler(
	t *testing.T,
	authenticator UserAuthenticator,
	administration UserAdministration,
) *Handler {
	t.Helper()
	cfg := config.Default()
	cfg.Chain.ID = 11155111
	cfg.Server.PublicURL = testAuthOrigin
	cfg.Features.UserAuth = true
	handler, err := New(Options{
		Config: cfg, Reader: fakeReader{},
		UserAuth: authenticator, UserAdministration: administration,
		BillingReader: &fakeBillingReader{},
		RequestID:     func() string { return "auth-request" },
		Now: func() time.Time {
			return time.Date(2026, 7, 26, 5, 6, 7, 0, time.UTC)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func authTestUser(now time.Time, role userauth.Role) userauth.User {
	return userauth.User{
		ID: testUserID, ChainID: 11155111, Address: testAddress,
		Role: role, Status: userauth.StatusActive,
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		LastLoginAt: &now,
	}
}

func assertAuthError(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	status int,
	code string,
) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status=%d want=%d body=%s", recorder.Code, status, recorder.Body.String())
	}
	var response gen.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error.Code != code {
		t.Fatalf("error=%+v want code=%q", response.Error, code)
	}
}

func (fake *fakeUserAPIKeys) Delete(_ context.Context, _, prefix string, _ time.Time) error {
	fake.deleted = prefix
	return fake.deleteErr
}

func TestStatusRequiresActiveAdministratorSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		role     userauth.Role
		cookie   bool
		err      error
		disabled bool
		status   int
		code     string
	}{
		{name: "anonymous", status: 401, code: "authentication_required"},
		{name: "api key only", status: 401, code: "authentication_required"},
		{name: "ordinary user", cookie: true, role: userauth.RoleUser, status: 403, code: "admin_required"},
		{name: "administrator", cookie: true, role: userauth.RoleAdmin, status: 200},
		{name: "expired or revoked", cookie: true, err: userauth.ErrSessionInvalid, status: 401, code: "authentication_required"},
		{name: "disabled user", cookie: true, err: userauth.ErrUserDisabled, status: 403, code: "user_disabled"},
		{name: "auth disabled", disabled: true, status: 503, code: "user_auth_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authenticator := &fakeUserAuthenticator{authenticateErr: tc.err, authentication: SessionAuthentication{Session: userauth.Session{User: authTestUser(time.Now(), tc.role)}}}
			handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{})
			if tc.disabled {
				handler.cfg.Features.UserAuth = false
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
			if tc.cookie {
				request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
			}
			// API-key middleware identity cannot replace the Cookie authority.
			if tc.name == "api key only" {
				request.Header.Set("X-API-Key", "ev_valid-looking-but-not-authority")
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if tc.code != "" {
				assertAuthError(t, recorder, tc.status, tc.code)
			} else if recorder.Code != tc.status {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
			}
		})
	}
}

func TestAdminUserSearchBoundsAndCursorBinding(t *testing.T) {
	t.Parallel()
	admin := authTestUser(time.Now().UTC(), userauth.RoleAdmin)
	authenticator := &fakeUserAuthenticator{authentication: SessionAuthentication{Session: userauth.Session{User: admin}}}
	administration := &fakeUserAdministration{users: []userauth.User{admin, admin}}
	handler := enabledAuthHandler(t, authenticator, administration)
	for _, query := range []string{" ALICE ", "0X5290", "用户", "%_\\", "", strings.Repeat("a", 64)} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?limit=1&q="+url.QueryEscape(query), nil)
		request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != 200 {
			t.Fatalf("q=%q status=%d body=%s", query, recorder.Code, recorder.Body)
		}
		if administration.search != strings.ToLower(strings.TrimSpace(query)) {
			t.Fatalf("search=%q", administration.search)
		}
		var page gen.UserListResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?q=different&cursor="+url.QueryEscape(*page.Meta.NextCursor), nil)
		request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		assertAuthError(t, recorder, 400, "invalid_cursor")
	}
	for _, query := range []string{strings.Repeat("a", 65), "a\nb", "\tAlice", string([]byte{0xff})} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?q="+url.QueryEscape(query), nil)
		request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session-token"})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		assertAuthError(t, recorder, 400, "invalid_query")
	}
}

func TestAdminOverviewCountsAndAuthorization(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, tc := range []struct {
		name    string
		role    userauth.Role
		authErr error
		cookie  bool
		count   int
		status  int
	}{
		{"empty", userauth.RoleAdmin, nil, true, 0, http.StatusOK},
		{"users", userauth.RoleAdmin, nil, true, 3, http.StatusOK},
		{"ordinary", userauth.RoleUser, nil, true, 3, http.StatusForbidden},
		{"anonymous", userauth.RoleAdmin, nil, false, 3, http.StatusUnauthorized},
		{"disabled", userauth.RoleAdmin, userauth.ErrUserDisabled, true, 3, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authenticator := &fakeUserAuthenticator{authentication: SessionAuthentication{Session: userauth.Session{User: authTestUser(now, tc.role), ExpiresAt: now.Add(time.Hour)}}, authenticateErr: tc.authErr}
			handler := enabledAuthHandler(t, authenticator, &fakeUserAdministration{users: make([]userauth.User, tc.count)})
			request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/overview", nil)
			if tc.cookie {
				request.AddCookie(&http.Cookie{Name: userauth.SessionCookieName, Value: "session"})
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != tc.status {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if tc.status == http.StatusOK {
				var response gen.AdminOverviewResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Data.UserCount != fmt.Sprint(tc.count) {
					t.Fatalf("count=%s", response.Data.UserCount)
				}
				if recorder.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("overview must not be cached")
				}
			}
		})
	}
}

func TestUserProfileUpdateRouteRemoved(t *testing.T) {
	t.Parallel()
	handler := enabledAuthHandler(t, &fakeUserAuthenticator{}, &fakeUserAdministration{})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPatch, "/api/v1/users/me", strings.NewReader(`{"display_name":"removed"}`)))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
