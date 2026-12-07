package backend

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func requireStoreAuthError(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil || publicError(err).Status != status || publicError(err).Code != code {
		t.Fatalf("expected %d %s, got %v", status, code, err)
	}
}

func TestInitAdminIsOptionalAtomicAndNeverOverwrites(t *testing.T) {
	store := testStore(t)
	state, err := store.authSession("")
	if err != nil || state.Initialized || state.Authenticated {
		t.Fatal("fresh store unexpectedly has an administrator")
	}
	if created, err := store.InitAdmin("", ""); created || err == nil {
		t.Fatal("empty bootstrap credentials initialized the administrator")
	}
	const attempts = 8
	type result struct {
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, attempts)
	var wg sync.WaitGroup
	for range attempts {
		wg.Go(func() {
			<-start
			created, err := store.InitAdmin(testPanelUsername, testPanelPassword)
			results <- result{created, err}
		})
	}
	close(start)
	wg.Wait()
	close(results)
	winners := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.created {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("InitAdmin created %d administrators, want one", winners)
	}
	for _, credentials := range [][2]string{{"replacement", "replacement-secret"}, {"", ""}, {strings.Repeat("x", 65), "short"}} {
		if created, err := store.InitAdmin(credentials[0], credentials[1]); err != nil || created {
			t.Fatalf("existing administrator must return false,nil: created=%v err=%v", created, err)
		}
	}
	var username, password string
	var sessions int
	if err = store.db.QueryRow("SELECT username,password FROM panel_admin WHERE id=1").Scan(&username, &password); err != nil {
		t.Fatal(err)
	}
	if err = store.db.QueryRow("SELECT count(*) FROM panel_sessions").Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if username != testPanelUsername || password != testPanelPassword || sessions != 0 {
		t.Fatal("bootstrap overwrote plaintext credentials or created a browser session")
	}
	state, _, err = store.loginAdmin(testPanelUsername, testPanelPassword, "")
	if err != nil || !state.Authenticated {
		t.Fatal("bootstrapped credentials cannot log in")
	}
}

func TestAuthenticationPersistenceExpiryAndRevocation(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	reopen := func() {
		t.Helper()
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store, err = OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	firstState, first, created, err := store.initializeAdmin(testPanelUsername, testPanelPassword, true)
	if err != nil || !created || !firstState.Authenticated {
		t.Fatal("setup failed", err)
	}
	login := func() string {
		t.Helper()
		_, token, err := store.loginAdmin(testPanelUsername, testPanelPassword, "")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	other, expired, loggedOut := login(), login(), login()
	if _, err = store.db.Exec("UPDATE panel_sessions SET expires_at=? WHERE token=?", time.Now().Add(-time.Second).Unix(), expired); err != nil {
		t.Fatal(err)
	}
	if err = store.logoutAdmin(loggedOut); err != nil {
		t.Fatal(err)
	}
	enabled, err := store.createAPIToken(first, TokenCreate{Name: "external automation"})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := store.createAPIToken(first, TokenCreate{Name: "disabled automation"})
	if err != nil {
		t.Fatal(err)
	}
	disabledValue := false
	if _, err = store.updateAPIToken(first, disabled.ID, TokenPatch{Enabled: &disabledValue}); err != nil {
		t.Fatal(err)
	}
	if valid, err := store.authenticateAPIToken(enabled.Token); err != nil || !valid {
		t.Fatal("enabled API token rejected before restart", err)
	}
	before, err := store.listAPITokens(first)
	if err != nil {
		t.Fatal(err)
	}
	reopen()
	state, err := store.authSession(first)
	if err != nil || !state.Authenticated || state.User.Username != testPanelUsername || !state.ExpiresAt.Equal(*firstState.ExpiresAt) {
		t.Fatal("session or fixed seven-day expiration did not survive restart", err)
	}
	for _, token := range []string{expired, loggedOut} {
		state, err := store.authSession(token)
		if err != nil || !state.Initialized || state.Authenticated {
			t.Fatal("expired or logged-out session became valid after restart", err)
		}
	}
	after, err := store.listAPITokens(first)
	if err != nil || jsonText(before) != jsonText(after) {
		t.Fatal("token values, enabled state or last_used_at did not persist", err)
	}
	if valid, err := store.authenticateAPIToken(disabled.Token); err != nil || valid {
		t.Fatal("disabled token became valid after restart", err)
	}
	_, replacement, err := store.changeAdminCredentials(first, "updated-admin", "updated-admin-secret", testPanelPassword)
	if err != nil {
		t.Fatal(err)
	}
	reopen()
	for _, token := range []string{first, other, expired, loggedOut} {
		state, err := store.authSession(token)
		if err != nil || state.Authenticated {
			t.Fatal("credential change left an old session valid after restart", err)
		}
		_, err = store.createAPIToken(token, TokenCreate{Name: "must not be created"})
		requireStoreAuthError(t, err, 401, "unauthorized")
	}
	state, err = store.authSession(replacement)
	if err != nil || !state.Authenticated || state.User.Username != "updated-admin" {
		t.Fatal("replacement session did not survive restart", err)
	}
	_, _, err = store.loginAdmin(testPanelUsername, testPanelPassword, "")
	requireStoreAuthError(t, err, 401, "invalid_credentials")
	if _, _, err = store.loginAdmin("updated-admin", "updated-admin-secret", ""); err != nil {
		t.Fatal("changed credentials did not survive restart", err)
	}
	if valid, err := store.authenticateAPIToken(enabled.Token); err != nil || !valid {
		t.Fatal("credential rotation revoked the independent external API token", err)
	}
	if err = store.deleteAPIToken(replacement, enabled.ID); err != nil {
		t.Fatal(err)
	}
	if err = store.logoutAdmin(replacement); err != nil {
		t.Fatal(err)
	}
	reopen()
	if valid, err := store.authenticateAPIToken(enabled.Token); err != nil || valid {
		t.Fatal("deleted token became valid after restart", err)
	}
	if state, err := store.authSession(replacement); err != nil || state.Authenticated {
		t.Fatal("logged-out replacement session became valid after restart", err)
	}
}

func TestFreshSchemaAndUnsupportedDevelopmentVersions(t *testing.T) {
	for _, version := range []int{1, 2, 4} {
		dir := t.TempDir()
		db, err := sql.Open("sqlite", filepath.Join(dir, "fofa.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if store, err := OpenStore(dir); err == nil {
			store.Close()
			t.Fatal("old/future schema was accepted")
		}
	}
	store := testStore(t)
	var version int
	if err := store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatal(version, err)
	}
	for _, table := range []string{"accounts", "settings", "jobs", "downloads", "search_results", "panel_admin", "panel_sessions", "api_tokens"} {
		var count int
		if err := store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(table, err)
		}
	}
}

func TestSetupAndCredentialChangesRollbackWithSessionFailure(t *testing.T) {
	s := uiTestServer(t, nil)
	const failSession = `CREATE TRIGGER reject_session BEFORE INSERT ON panel_sessions BEGIN SELECT RAISE(ABORT,'test session write failure'); END;`
	exec := func(query string) {
		t.Helper()
		if _, err := s.store.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(failSession)
	credentials := map[string]string{"username": testPanelUsername, "password": testPanelPassword}
	failed := authCall(t, s, "POST", "/api/admin/auth/setup", credentials, nil, "")
	requireAuthError(t, failed, 500, "storage_failed")
	if len(failed.Result().Cookies()) != 0 || strings.Contains(failed.Body.String(), "test session write failure") {
		t.Fatal("failed setup issued a cookie or exposed SQLite diagnostics")
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, nil, ""), 200, false, false, "")
	exec("DROP TRIGGER reject_session")
	cookie := setupTestSession(t, s)
	other := requireSessionCookie(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, nil, ""), false)
	exec(failSession)
	patch := map[string]string{"username": "must-rollback", "password": "must-rollback-secret", "current_password": testPanelPassword}
	failed = authCall(t, s, "PATCH", "/api/admin/auth/credentials", patch, cookie, "")
	requireAuthError(t, failed, 500, "storage_failed")
	if len(failed.Result().Cookies()) != 0 {
		t.Fatal("failed credential rotation replaced the browser cookie")
	}
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, cookie, ""), 200, true, true, testPanelUsername)
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, other, ""), 200, true, true, testPanelUsername)
	failed = authCall(t, s, "POST", "/api/admin/auth/login", credentials, cookie, "")
	requireAuthError(t, failed, 500, "storage_failed")
	requireSession(t, authCall(t, s, "GET", "/api/admin/auth/session", nil, cookie, ""), 200, true, true, testPanelUsername)
	exec("DROP TRIGGER reject_session")
	requireSession(t, authCall(t, s, "POST", "/api/admin/auth/login", credentials, nil, ""), 200, true, true, testPanelUsername)
}
