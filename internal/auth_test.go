package backend

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testPanelUsername = "panel-test"
const testPanelPassword = "test-admin-secret-for-go-tests"

func testSessionCookie(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	if _, err := s.store.InitAdmin(testPanelUsername, testPanelPassword); err != nil {
		t.Fatal(err)
	}
	_, token, err := s.store.loginAdmin(testPanelUsername, testPanelPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: SessionCookieName, Value: token}
}

func testAPIToken(t *testing.T, s *Server) APIToken {
	t.Helper()
	token, err := s.store.createAPIToken(testSessionCookie(t, s).Value, TokenCreate{Name: "Go test"})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func authCall(t *testing.T, s *Server, method, target string, body any, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func requireAuthError(t *testing.T, res *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if res.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", res.Code, status, res.Body.String())
	}
	if body := responseObject(t, res); text(object(body["error"])["code"]) != code || text(body["request_id"]) == "" {
		t.Fatalf("expected error %s with request ID: %s", code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), testPanelPassword) {
		t.Fatal("authentication error disclosed a password")
	}
}

func requireSession(t *testing.T, res *httptest.ResponseRecorder, status int, initialized, authenticated bool, username string) AuthSession {
	t.Helper()
	if res.Code != status {
		t.Fatalf("session HTTP %d, want %d: %s", res.Code, status, res.Body.String())
	}
	var state AuthSession
	if err := json.Unmarshal(res.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state.Initialized != initialized || state.Authenticated != authenticated {
		t.Fatalf("unexpected authentication state: %+v", state)
	}
	body := responseObject(t, res)
	if authenticated {
		if state.User == nil || state.User.Username != username || state.ExpiresAt == nil || !state.ExpiresAt.After(time.Now()) {
			t.Fatal("authenticated session is missing its username or valid expiration")
		}
		if _, err := time.Parse(time.RFC3339, text(body["expires_at"])); err != nil || len(body) != 4 || len(object(body["user"])) != 1 {
			t.Fatal("session response does not match the public contract")
		}
	} else if state.User != nil || state.ExpiresAt != nil || len(body) != 3 || body["user"] != nil {
		t.Fatal("unauthenticated response must contain user:null and no expires_at")
	}
	if res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), testPanelPassword) {
		t.Fatal("session response is cacheable or disclosed credentials")
	}
	return state
}

func requireSessionCookie(t *testing.T, res *httptest.ResponseRecorder, secure bool) *http.Cookie {
	t.Helper()
	cookies := res.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != SessionCookieName || cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure != secure || cookie.Path != "/" || cookie.Domain != "" || cookie.MaxAge != 7*24*60*60 {
		t.Fatal("session cookie is missing required security or lifetime attributes")
	}
	if remaining := time.Until(cookie.Expires); remaining < 7*24*time.Hour-time.Minute || remaining > 7*24*time.Hour+time.Minute {
		t.Fatal("session cookie does not expire in seven days")
	}
	return cookie
}

func setupTestSession(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	res := authCall(t, s, "POST", "/api/admin/auth/setup", map[string]string{"username": testPanelUsername, "password": testPanelPassword}, nil, "")
	requireSession(t, res, 201, true, true, testPanelUsername)
	return requireSessionCookie(t, res, false)
}

func TestAuthCompleteLifecycle(t *testing.T) {
	s := uiTestServer(t, nil)
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, nil, ""), 200, false, false, "")
	requireAuthError(t, authCall(t, s, "GET", "/api/admin/settings", nil, nil, ""), 401, "unauthorized")
	credentials := map[string]string{"username": testPanelUsername, "password": testPanelPassword}
	requireAuthError(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, nil, ""), 401, "invalid_credentials")
	first := setupTestSession(t, s)
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, first, ""), 200, true, true, testPanelUsername)
	requireAuthError(t, authCall(t, s, "POST", "/api/admin/auth/setup", credentials, nil, ""), 409, "already_initialized")
	for _, wrong := range []map[string]string{
		{"username": "unknown", "password": testPanelPassword},
		{"username": testPanelUsername, "password": "incorrect-secret"},
	} {
		res := authCall(t, s, "POST", "/api/admin/auth/login", wrong, first, "")
		requireAuthError(t, res, 401, "invalid_credentials")
		if len(res.Result().Cookies()) != 0 {
			t.Fatal("failed login changed the current session cookie")
		}
	}
	other := requireSessionCookie(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, nil, ""), false)
	current := requireSessionCookie(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, first, ""), false)
	if first.Value == current.Value || other.Value == current.Value {
		t.Fatal("login reused a session identifier")
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, first, ""), 200, true, false, "")
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, other, ""), 200, true, true, testPanelUsername)
	if res := authCall(t, s, "GET", "/api/admin/settings", nil, current, ""); res.Code != 200 {
		t.Fatal("cookie session cannot use a business endpoint")
	}
	apiToken, err := s.store.createAPIToken(current.Value, TokenCreate{Name: "retained across credential rotation"})
	if err != nil {
		t.Fatal(err)
	}
	patch := map[string]string{"username": "renamed-admin", "password": "replacement-admin-secret", "current_password": "wrong-current-secret"}
	requireAuthError(t, authCall(t, s, "PATCH", "/api/admin/auth/credentials", patch, current, ""), 401, "invalid_credentials")
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, current, ""), 200, true, true, testPanelUsername)
	patch["current_password"] = testPanelPassword
	res := authCall(t, s, "PATCH", "/api/admin/auth/credentials", patch, current, "")
	requireSession(t, res, 200, true, true, "renamed-admin")
	replacement := requireSessionCookie(t, res, false)
	if replacement.Value == current.Value {
		t.Fatal("credential change did not rotate the current cookie")
	}
	for _, old := range []*http.Cookie{first, other, current} {
		requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, old, ""), 200, true, false, "")
		requireAuthError(t, authCall(t, s, "GET", "/api/admin/settings", nil, old, ""), 401, "unauthorized")
	}
	requireAuthError(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, nil, ""), 401, "invalid_credentials")
	newCredentials := map[string]string{"username": "renamed-admin", "password": "replacement-admin-secret"}
	requireSession(t, authCall(t, s, "POST", "/api/admin/auth/login", newCredentials, nil, ""), 200, true, true, "renamed-admin")
	if valid, err := s.store.authenticateAPIToken(apiToken.Token); err != nil || !valid {
		t.Fatal("credential change revoked independent API tokens")
	}
	for _, cookie := range []*http.Cookie{replacement, replacement, nil} {
		res = authCall(t, s, "POST", "/api/admin/auth/logout", nil, cookie, "")
		if res.Code != 204 || res.Body.Len() != 0 {
			t.Fatalf("logout is not idempotent: HTTP %d", res.Code)
		}
		cookies := res.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != SessionCookieName || cookies[0].Value != "" || cookies[0].MaxAge != -1 || !cookies[0].Expires.Before(time.Now()) || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" {
			t.Fatal("logout did not expire the browser's session cookie")
		}
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, replacement, ""), 200, true, false, "")
}

func TestAPITokenLifecycleAndKeyIsolation(t *testing.T) {
	s := uiTestServer(t, nil)
	cookie := setupTestSession(t, s)
	account := testAccount()
	if err := s.store.Update(func(state *State) error { state.Accounts[account.ID] = account; return nil }); err != nil {
		t.Fatal(err)
	}
	created := authCall(t, s, "POST", "/api/admin/tokens", map[string]any{"name": "  automation  "}, cookie, "")
	if created.Code != 201 {
		t.Fatal(created.Body.String())
	}
	var token APIToken
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token.Token, "fpat_"))
	if err != nil || len(raw) != 32 || token.Name != "automation" || !token.Enabled {
		t.Fatal("invalid generated token")
	}
	useKey := func(value string) bool {
		res := authCall(t, s, "GET", "/api/v1/info/my?key="+value, nil, nil, "")
		if res.Code != 200 {
			t.Fatal(res.Body.String())
		}
		return responseObject(t, res)["error"] == false
	}
	if !useKey(token.Token) {
		t.Fatal("generated key rejected")
	}
	listed, err := s.store.listAPITokens(cookie.Value)
	if err != nil || len(listed) != 1 || listed[0].Token != token.Token || listed[0].LastUsedAt == nil {
		t.Fatal("token usage was not persisted")
	}
	requireAuthError(t, authCall(t, s, "GET", "/api/admin/settings?key="+token.Token, nil, nil, ""), 401, "unauthorized")
	for _, target := range []string{"/api/admin/settings", "/api/admin/accounts", "/api/admin/tokens", "/api/admin/jobs"} {
		for _, accompanying := range []*http.Cookie{nil, cookie} {
			requireAuthError(t, authCall(t, s, "GET", target, nil, accompanying, token.Token), 403, "session_required")
		}
	}
	if useKey(cookie.Value) {
		t.Fatal("panel session accepted as key")
	}
	for _, enabled := range []bool{false, true} {
		patched := authCall(t, s, "PATCH", "/api/admin/tokens/"+token.ID, map[string]any{"name": "renamed", "enabled": enabled}, cookie, "")
		if patched.Code != 200 || useKey(token.Token) != enabled {
			t.Fatal("token toggle did not take effect")
		}
	}
	for range 2 {
		if res := authCall(t, s, "DELETE", "/api/admin/tokens/"+token.ID, nil, cookie, ""); res.Code != 204 {
			t.Fatal(res.Body.String())
		}
	}
	if useKey(token.Token) {
		t.Fatal("deleted token accepted")
	}
	requireAuthError(t, authCall(t, s, "PATCH", "/api/admin/tokens/"+token.ID, map[string]any{"enabled": true}, cookie, ""), 404, "token_not_found")
}

func TestConcurrentSetupHasExactlyOneWinner(t *testing.T) {
	s := uiTestServer(t, nil)
	const attempts = 12
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Go(func() {
			<-start
			results <- authCall(t, s, "POST", "/api/admin/auth/setup", map[string]string{"username": fmt.Sprintf("admin-%d", i), "password": testPanelPassword}, nil, "")
		})
	}
	close(start)
	wg.Wait()
	close(results)
	winners := 0
	for res := range results {
		if res.Code == 201 {
			winners++
			cookie := requireSessionCookie(t, res, false)
			state, err := s.store.authSession(cookie.Value)
			if err != nil || !state.Authenticated || state.User.Username != text(object(responseObject(t, res)["user"])["username"]) {
				t.Fatal("winning setup credentials were overwritten")
			}
		} else {
			requireAuthError(t, res, 409, "already_initialized")
			if len(res.Result().Cookies()) != 0 {
				t.Fatal("losing setup issued a session")
			}
		}
	}
	var admins, sessions int
	s.store.db.QueryRow("SELECT count(*) FROM panel_admin").Scan(&admins)
	s.store.db.QueryRow("SELECT count(*) FROM panel_sessions").Scan(&sessions)
	if winners != 1 || admins != 1 || sessions != 1 {
		t.Fatalf("setup was not atomic: winners=%d admins=%d sessions=%d", winners, admins, sessions)
	}
}
