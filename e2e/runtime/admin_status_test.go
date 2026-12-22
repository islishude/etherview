//go:build runtimee2e

package runtimee2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/islishude/etherview/internal/api/gen"
)

// Status probes use the same real SIWE and operator promotion in both topologies.
func (h *harness) statusAdminCookie(ctx context.Context) *http.Cookie {
	h.statusAdminMu.Lock()
	defer h.statusAdminMu.Unlock()
	if h.statusCookie != nil {
		return h.statusCookie
	}
	checkDenied := func(cookie *http.Cookie, expected int) {
		for _, path := range []string{"/api/v1/status", "/api/v1/admin/overview"} {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+path, nil)
			if err != nil {
				h.t.Fatal(err)
			}
			if cookie != nil {
				request.AddCookie(cookie)
			}
			response, err := h.http.Do(request)
			if err != nil {
				h.t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != expected {
				h.t.Fatalf("status access=%d want=%d", response.StatusCode, expected)
			}
		}
	}
	checkDenied(nil, http.StatusUnauthorized)
	key, err := crypto.GenerateKey()
	if err != nil {
		h.t.Fatal(err)
	}
	address := crypto.PubkeyToAddress(key.PublicKey).Hex()
	data, _ := h.watchRequest(ctx, runtimeWatchSession{}, "POST", "/auth/challenge", map[string]string{"address": address})
	var challenge gen.AuthChallengeResponse
	if err := json.Unmarshal(data, &challenge); err != nil {
		h.t.Fatal(err)
	}
	signature, err := crypto.Sign(accounts.TextHash([]byte(challenge.Data.Message)), key)
	if err != nil {
		h.t.Fatal(err)
	}
	signature[64] += 27
	_, response := h.watchRequest(ctx, runtimeWatchSession{}, "POST", "/auth/verify", map[string]string{"challenge_id": challenge.Data.ChallengeId.String(), "signature": hexutil.Encode(signature)})
	if len(response.Cookies()) != 1 {
		h.t.Fatal("status SIWE cookie missing")
	}
	cookie := response.Cookies()[0]
	checkDenied(cookie, http.StatusForbidden)
	if _, err := h.project.Run(ctx, "exec", "-T", h.apiService, "/etherview", "admin", "user", "set-role", "--config=/etc/etherview/config.yaml", "--address="+address, "--role=admin"); err != nil {
		h.t.Fatal(err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/api/v1/admin/overview", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	request.AddCookie(cookie)
	response, err = h.http.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	var overview gen.AdminOverviewResponse
	decodeErr := json.NewDecoder(response.Body).Decode(&overview)
	_ = response.Body.Close()
	if decodeErr != nil {
		h.t.Fatal(decodeErr)
	}
	count, err := strconv.ParseUint(overview.Data.UserCount, 10, 64)
	if response.StatusCode != http.StatusOK || err != nil || count < 1 {
		h.t.Fatalf("overview status=%d count=%q error=%v", response.StatusCode, overview.Data.UserCount, err)
	}
	h.statusCookie = cookie
	return cookie
}

func (h *harness) assertSessionRevocation(ctx context.Context, first runtimeWatchSession) {
	h.t.Helper()
	second := h.loginWallet(ctx, h.fixture.sponsorKey)
	admin := runtimeWatchSession{cookie: h.statusAdminCookie(ctx)}
	session := func(s runtimeWatchSession) gen.AuthSession {
		data, _ := h.watchRequest(ctx, s, "GET", "/auth/session", nil)
		var result gen.AuthSessionResponse
		if err := json.Unmarshal(data, &result); err != nil {
			h.t.Fatal(err)
		}
		return result.Data
	}
	admin.csrf = *session(admin).CsrfToken
	user := session(second).User
	if user == nil || user.Role != "user" || first.cookie.Value == second.cookie.Value {
		h.t.Fatal("missing two independent user sessions")
	}
	if os.Getenv("ETHERVIEW_BROWSER_SMOKE") == "1" {
		cmd := exec.CommandContext(ctx, "node", "scripts/runtime-smoke.mjs", h.baseURL, h.fixture.selfHash)
		cmd.Dir = filepath.Join(h.root, "web")
		payload, err := json.Marshal([]*http.Cookie{first.cookie, admin.cookie})
		if err != nil {
			h.t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(payload)
		if out, err := cmd.CombinedOutput(); err != nil {
			h.t.Fatalf("embedded browser smoke: %v %s", err, out)
		}
		h.t.Log("embedded client navigation, copy, appearance, wallet and role gates passed")
	}
	path := "/admin/users/" + user.Id.String()
	for _, role := range []gen.UserRole{"admin", "user"} {
		h.watchRequest(ctx, admin, "PATCH", path, gen.AdminUserUpdate{Role: &role})
		for _, s := range []runtimeWatchSession{first, second} {
			current := session(s)
			if current.User == nil || current.User.Id != user.Id || current.User.Role != role {
				h.t.Fatal("role did not propagate to live session")
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/api/v1/status", nil)
			if err != nil {
				h.t.Fatal(err)
			}
			req.AddCookie(s.cookie)
			res, err := h.http.Do(req)
			if err != nil {
				h.t.Fatal(err)
			}
			var status gen.StatusResponse
			err = json.NewDecoder(res.Body).Decode(&status)
			_ = res.Body.Close()
			if err != nil || (role == "admin" && (res.StatusCode != 200 || status.Data.IndexedBlock != "4" || !status.Data.CoreReady)) || (role == "user" && (res.StatusCode != 403 || status.Data.IndexedBlock != "")) {
				h.t.Fatalf("status disclosure for %s: %d %v", role, res.StatusCode, err)
			}
		}
	}
	for _, want := range []string{"2", "0"} {
		data, _ := h.watchRequest(ctx, admin, "POST", path+"/sessions/revoke", nil)
		var revoked gen.SessionRevocationResponse
		if err := json.Unmarshal(data, &revoked); err != nil || revoked.Data.RevokedSessions != want {
			h.t.Fatalf("session revoke=%s want %s", revoked.Data.RevokedSessions, want)
		}
	}
	if session(first).Authenticated || session(second).Authenticated || !session(admin).Authenticated {
		h.t.Fatal("session revocation crossed account boundary")
	}
}
