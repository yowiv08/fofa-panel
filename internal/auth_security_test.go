package backend

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthSameOriginProtectsPublicAndAuthenticatedWrites(t *testing.T) {
	s := uiTestServer(t, nil)
	credentials := map[string]string{"username": testPanelUsername, "password": testPanelPassword}
	denied := []struct {
		name    string
		headers http.Header
	}{
		{"other origin", http.Header{"Origin": {"https://attacker.example"}}},
		{"same site subdomain", http.Header{"Origin": {"http://sub.example.com"}}},
		{"wrong port", http.Header{"Origin": {"http://example.com:8789"}}},
		{"wrong scheme", http.Header{"Origin": {"https://example.com"}}},
		{"null", http.Header{"Origin": {"null"}}},
		{"multiple origins", http.Header{"Origin": {"http://example.com", "http://example.com"}}},
		{"origin list", http.Header{"Origin": {"http://example.com http://attacker.example"}}},
		{"origin path", http.Header{"Origin": {"http://example.com/"}}},
		{"origin query", http.Header{"Origin": {"http://example.com?"}}},
		{"origin fragment", http.Header{"Origin": {"http://example.com#"}}},
		{"origin userinfo", http.Header{"Origin": {"http://user@example.com"}}},
		{"fetch cross-site", http.Header{"Sec-Fetch-Site": {"cross-site"}}},
		{"fetch same-site", http.Header{"Sec-Fetch-Site": {"same-site"}}},
		{"fetch multiple", http.Header{"Sec-Fetch-Site": {"same-origin", "cross-site"}}},
		{"conflicting metadata", http.Header{"Origin": {"http://example.com"}, "Sec-Fetch-Site": {"cross-site"}}},
		{"forwarded host spoof", http.Header{"Origin": {"https://attacker.example"}, "X-Forwarded-Host": {"attacker.example"}, "X-Forwarded-Proto": {"https"}, "Forwarded": {"proto=https;host=attacker.example"}}},
	}
	call := func(method, path string, body any, headers http.Header, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(jsonText(body)))
		req.Header = headers.Clone()
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		return res
	}
	for _, tc := range denied {
		t.Run("setup/"+tc.name, func(t *testing.T) {
			res := call("POST", "/api/admin/auth/setup", credentials, tc.headers, nil)
			requireAuthError(t, res, 403, "origin_denied")
			if len(res.Result().Cookies()) != 0 || res.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("cross-site setup issued a cookie or permitted CORS")
			}
		})
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, nil, ""), 200, false, false, "")
	cookie := setupTestSession(t, s)
	token, err := s.store.createAPIToken(cookie.Value, TokenCreate{Name: "unchanged by CSRF"})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/admin/auth/login", credentials},
		{"POST", "/api/admin/auth/logout", map[string]any{}},
		{"PATCH", "/api/admin/auth/credentials", map[string]string{"username": "must-not-change", "password": "must-not-change-secret", "current_password": testPanelPassword}},
		{"POST", "/api/admin/tokens", map[string]string{"name": "must-not-create"}},
		{"PATCH", "/api/admin/tokens/" + token.ID, map[string]bool{"enabled": false}},
		{"DELETE", "/api/admin/tokens/" + token.ID, map[string]any{}},
		{"PATCH", "/api/admin/settings", map[string]string{"yescaptcha_key": "must-not-change"}},
	} {
		for _, tc := range denied {
			t.Run(route.method+route.path+"/"+tc.name, func(t *testing.T) {
				res := call(route.method, route.path, route.body, tc.headers, cookie)
				requireAuthError(t, res, 403, "origin_denied")
				if len(res.Result().Cookies()) != 0 {
					t.Fatal("rejected cross-site request changed the browser cookie")
				}
			})
		}
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, cookie, ""), 200, true, true, testPanelUsername)
	tokens, err := s.store.listAPITokens(cookie.Value)
	if err != nil || len(tokens) != 1 || !tokens[0].Enabled || tokens[0].Token != token.Token || s.store.Snapshot().Settings.YesCaptchaKey != "" {
		t.Fatal("rejected requests changed persisted state", err)
	}
	for _, headers := range []http.Header{
		{},
		{"Origin": {"http://example.com"}},
		{"Origin": {"http://EXAMPLE.com:80"}, "Sec-Fetch-Site": {"same-origin"}},
		{"Sec-Fetch-Site": {"none"}},
	} {
		res := call("POST", "/api/admin/tokens", map[string]string{"name": "allowed origin"}, headers, cookie)
		if res.Code != 201 || res.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("same-origin or native client rejected: HTTP %d %s", res.Code, res.Body.String())
		}
	}
	requireAuthError(t, authCall(t, s, "PATCH", "/api/admin/settings", map[string]string{"yescaptcha_key": "native bearer"}, nil, token.Token), 403, "session_required")
}

func TestAuthTLSCookiesAndAmbiguousCredentials(t *testing.T) {
	s := uiTestServer(t, nil)
	req := httptest.NewRequest("POST", "https://example.com/api/admin/auth/setup", strings.NewReader(jsonText(map[string]string{"username": testPanelUsername, "password": testPanelPassword})))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Origin", "https://EXAMPLE.com:443")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res := httptest.NewRecorder()
	s.ServeHTTP(res, req)
	requireSession(t, res, 201, true, true, testPanelUsername)
	cookie := requireSessionCookie(t, res, true)
	token, err := s.store.createAPIToken(cookie.Value, TokenCreate{Name: "native client"})
	if err != nil {
		t.Fatal(err)
	}
	for _, duplicate := range []string{cookie.Value, "invalid-session"} {
		req = httptest.NewRequest("GET", "https://example.com/api/admin/settings", nil)
		req.AddCookie(cookie)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: duplicate})
		res = httptest.NewRecorder()
		s.ServeHTTP(res, req)
		requireAuthError(t, res, 401, "unauthorized")
	}
	for _, values := range [][]string{{"Bearer " + token.Token, "Bearer " + token.Token}, {"Bearer " + token.Token, "Bearer invalid-token"}} {
		req = httptest.NewRequest("GET", "https://example.com/api/admin/settings", nil)
		req.AddCookie(cookie)
		req.Header["Authorization"] = values
		res = httptest.NewRecorder()
		s.ServeHTTP(res, req)
		requireAuthError(t, res, 403, "session_required")
	}
	res = authCall(t, s, "POST", "https://example.com/api/admin/auth/logout", nil, cookie, "")
	if res.Code != 204 {
		t.Fatal(res.Body.String())
	}
	expired := res.Result().Cookies()
	if len(expired) != 1 || !expired[0].Secure || expired[0].MaxAge != -1 {
		t.Fatal("HTTPS logout did not securely expire the session cookie")
	}
}

func TestAuthStrictJSON(t *testing.T) {
	s := uiTestServer(t, nil)
	valid := jsonText(map[string]string{"username": testPanelUsername, "password": testPanelPassword})
	for _, tc := range []struct {
		name, body, media, code string
		status                  int
	}{
		{"empty", "", "application/json", "invalid_json", 400},
		{"null", "null", "application/json", "invalid_json", 400},
		{"array", "[]", "application/json", "invalid_json", 400},
		{"duplicate", `{"username":"first","username":"second","password":"valid-secret"}`, "application/json", "invalid_json", 400},
		{"escaped duplicate", `{"username":"first","\u0075sername":"second","password":"valid-secret"}`, "application/json", "invalid_json", 400},
		{"case variant", `{"Username":"admin","password":"valid-secret"}`, "application/json", "invalid_json", 400},
		{"unknown", `{"username":"admin","password":"valid-secret","extra":true}`, "application/json", "invalid_json", 400},
		{"wrong credential field", `{"username":"admin","credential":"valid-secret"}`, "application/json", "invalid_json", 400},
		{"null field", `{"username":"admin","password":null}`, "application/json", "invalid_json", 400},
		{"wrong type", `{"username":"admin","password":12345678}`, "application/json", "invalid_json", 400},
		{"second object", valid + " {}", "application/json", "invalid_json", 400},
		{"trailing garbage", valid + "x", "application/json", "invalid_json", 400},
		{"invalid utf8", "{\"username\":\"\xff\",\"password\":\"valid-secret\"}", "application/json", "invalid_json", 400},
		{"oversize", strings.Repeat(" ", 16<<10) + valid, "application/json", "invalid_json", 400},
		{"text", valid, "text/plain", "content_type", 415},
		{"form", "username=admin&password=valid-secret", "application/x-www-form-urlencoded", "content_type", 415},
		{"missing media type", valid, "", "content_type", 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/admin/auth/setup", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.media)
			res := httptest.NewRecorder()
			s.ServeHTTP(res, req)
			requireAuthError(t, res, tc.status, tc.code)
			if len(res.Result().Cookies()) != 0 {
				t.Fatal("invalid JSON created a session")
			}
		})
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, nil, ""), 200, false, false, "")
	cookie := setupTestSession(t, s)
	created, err := s.store.createAPIToken(cookie.Value, TokenCreate{Name: "unchanged"})
	if err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{{"enabled": nil}, {"enabled": "false"}, {"name": nil}, {"token": "caller-chosen-token"}, {"name": " "}} {
		res := authCall(t, s, "PATCH", "/api/admin/tokens/"+created.ID, patch, cookie, "")
		if res.Code != 400 {
			t.Fatalf("invalid token patch accepted: HTTP %d", res.Code)
		}
	}
	tokens, err := s.store.listAPITokens(cookie.Value)
	if err != nil || len(tokens) != 1 || jsonText(tokens[0]) != jsonText(created) {
		t.Fatal("rejected token patch partially updated the token", err)
	}
	requireAuthError(t, authCall(t, s, "POST", "/api/admin/auth/logout", map[string]any{"extra": true}, cookie, ""), 400, "invalid_json")
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, cookie, ""), 200, true, true, testPanelUsername)
}

func TestAuthCredentialCharacterLimitsAndWhitespace(t *testing.T) {
	for _, tc := range []struct {
		name, username, password, code string
	}{
		{"username empty", " ", testPanelPassword, "invalid_username"},
		{"username too long", strings.Repeat("用", 65), testPanelPassword, "invalid_username"},
		{"username control", "ad\x00min", testPanelPassword, "invalid_username"},
		{"password short", "admin", "1234567", "invalid_password"},
		{"password too long", "admin", strings.Repeat("密", 129), "invalid_password"},
		{"password blank", "admin", strings.Repeat(" ", 8), "invalid_password"},
		{"password control", "admin", "secret\nvalue", "invalid_password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := uiTestServer(t, nil)
			res := authCall(t, s, "POST", "/api/admin/auth/setup", map[string]string{"username": tc.username, "password": tc.password}, nil, "")
			requireAuthError(t, res, 400, tc.code)
			requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, nil, ""), 200, false, false, "")
		})
	}
	for _, credentials := range [][2]string{{"用", strings.Repeat("密", 8)}, {strings.Repeat("用", 64), strings.Repeat("密", 128)}, {" spaced-user ", " secret-with-spaces "}} {
		s := uiTestServer(t, nil)
		body := map[string]string{"username": credentials[0], "password": credentials[1]}
		requireSession(t, authCall(t, s, "POST", "/api/admin/auth/setup", body, nil, ""), 201, true, true, strings.TrimSpace(credentials[0]))
		requireSession(t, authCall(t, s, "POST", "/api/admin/auth/login", body, nil, ""), 200, true, true, strings.TrimSpace(credentials[0]))
		if credentials[1] != strings.TrimSpace(credentials[1]) {
			body["password"] = strings.TrimSpace(credentials[1])
			requireAuthError(t, authCall(t, s, "POST", "/api/admin/auth/login", body, nil, ""), 401, "invalid_credentials")
		}
	}
}

func TestFOFA401PreservesPanelAuthentication(t *testing.T) {
	s := uiTestServer(t, nil)
	cookie := setupTestSession(t, s)
	_, err := s.store.createAPIToken(cookie.Value, TokenCreate{Name: "business client"})
	if err != nil {
		t.Fatal(err)
	}
	account := testAccount()
	account.Session = Session{}
	if err = s.store.Update(func(state *State) error { state.Accounts[account.ID] = account; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, bearer := range []string{""} {
		res := authCall(t, s, "POST", "/api/admin/search", map[string]any{"account_id": account.ID, "query": `domain="example.invalid"`, "size": 1}, cookie, bearer)
		requireAuthError(t, res, 401, "not_logged_in")
		if res.Header().Get("WWW-Authenticate") != "" || len(res.Result().Cookies()) != 0 {
			t.Fatal("FOFA authentication failure challenged or cleared panel authentication")
		}
		requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, cookie, ""), 200, true, true, testPanelUsername)
		if res = authCall(t, s, "GET", "/api/admin/settings", nil, cookie, bearer); res.Code != 200 {
			t.Fatal("FOFA 401 invalidated a panel session or external API token")
		}
	}
}
