package backend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func testAccount() Account {
	now := time.Now().UTC()
	return Account{ID: NewID(), Name: "test", Email: "test@example.com", Password: "test-password", Enabled: true, Revision: NewID(), Session: Session{AccessToken: "test-access-token", RefreshToken: "test-refresh-token", UserInfo: map[string]any{"key": "account-api-key"}, LoginAt: now}, CreatedAt: now, UpdatedAt: now, Downloads: []DownloadRecord{}}
}

func TestSQLitePlaintextCredentialsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := testAccount()
	j := Job{ID: NewID(), Kind: "search", AccountID: a.ID, Status: "succeeded", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	captcha := CaptchaAPIConfig{URL: "http://127.0.0.1:9123/token", Method: "POST", ResponseField: "data.token", Headers: map[string]string{"Authorization": "Bearer own-api-key"}, Body: `{"site":"{{website_key}}"}`, TimeoutSeconds: 25}
	if err = store.Update(func(state *State) error {
		state.Accounts[a.ID] = a
		state.Jobs[j.ID] = j
		state.Settings.YesCaptchaKey = "plain-captcha-key"
		state.Settings.CaptchaProvider = "custom"
		state.Settings.CaptchaAPI = captcha
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result := &SearchResult{Fields: []string{"id"}, Results: [][]any{{json.Number("9007199254740993")}}, Returned: 1}
	if err = store.SaveResult(j.ID, result); err != nil {
		t.Fatal(err)
	}
	var password, token string
	if err = store.db.QueryRow("SELECT password,access_token FROM accounts WHERE id=?", a.ID).Scan(&password, &token); err != nil {
		t.Fatal(err)
	}
	if password != a.Password || token != a.Session.AccessToken {
		t.Fatal("credentials must be stored as requested, without encryption")
	}
	var integrity string
	if err = store.db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("%s %v", integrity, err)
	}
	store.Close()
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got := reopened.Snapshot()
	if got.Accounts[a.ID].Password != a.Password || got.Settings.YesCaptchaKey != "plain-captcha-key" {
		t.Fatal("state did not survive reopen")
	}
	if got.Settings.CaptchaProvider != "custom" || !reflect.DeepEqual(got.Settings.CaptchaAPI, captcha) {
		t.Fatal("custom provider settings did not survive reopen")
	}
	loaded, err := reopened.ReadResult(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Results[0][0].(json.Number).String() != "9007199254740993" {
		t.Fatal("large integer lost precision")
	}
	for _, name := range []string{"master.key", "state.enc", "state.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected storage file %s", name)
		}
	}
}

func TestSQLiteRollbackKeepsMemoryAndDatabaseConsistent(t *testing.T) {
	s := testStore(t)
	a := testAccount()
	if err := s.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil }); err != nil {
		t.Fatal(err)
	}
	duplicate := a
	duplicate.ID = NewID()
	if err := s.Update(func(state *State) error {
		state.Accounts[duplicate.ID] = duplicate
		state.Settings.YesCaptchaKey = "must-rollback"
		return nil
	}); err == nil {
		t.Fatal("expected duplicate email constraint")
	}
	if len(s.Snapshot().Accounts) != 1 || s.Snapshot().Settings.YesCaptchaKey != "" {
		t.Fatal("failed transaction modified memory")
	}
	var count int
	s.db.QueryRow("SELECT count(*) FROM accounts").Scan(&count)
	if count != 1 {
		t.Fatal("failed transaction modified database")
	}
	var key string
	s.db.QueryRow("SELECT yescaptcha_key FROM settings WHERE id=1").Scan(&key)
	if key != "" {
		t.Fatal("settings escaped rollback")
	}
}

func TestRestartRecoveryAndDatabaseLock(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := OpenStore(dir); err == nil {
		second.Close()
		t.Fatal("same directory opened twice")
	}
	interrupted := Job{ID: NewID(), Kind: "login", Status: "running"}
	complete := Job{ID: NewID(), Kind: "search", Status: "running"}
	if err = s.Update(func(state *State) error {
		state.Jobs[interrupted.ID] = interrupted
		state.Jobs[complete.ID] = complete
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveResult(complete.ID, &SearchResult{Results: [][]any{}, Mode: "direct"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	state := s.Snapshot()
	if j := state.Jobs[interrupted.ID]; j.Status != "failed" || j.Error.Code != "interrupted" || j.Error.Status != 503 {
		t.Fatalf("%+v", j)
	}
	if state.Jobs[complete.ID].Status != "succeeded" {
		t.Fatal("persisted result was not recovered")
	}
	if err = s.Update(func(state *State) error { delete(state.Jobs, complete.ID); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadResult(complete.ID); err == nil {
		t.Fatal("result did not cascade with job deletion")
	}
}

func TestJobsDeduplicateCancelAndRejectStaleCredentials(t *testing.T) {
	s := testStore(t)
	a := testAccount()
	s.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	before := s.Snapshot()
	runner := newJobRunner(s)
	defer runner.close(context.Background())
	entered := make(chan struct{})
	work := func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
		close(entered)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	first, reused, err := runner.start("login", a.ID, "hash", "idempotency", work)
	if err != nil || reused {
		t.Fatal(err)
	}
	<-entered
	second, reused, err := runner.start("login", a.ID, "hash", "idempotency", work)
	if err != nil || !reused || second.ID != first.ID {
		t.Fatal("duplicate job started")
	}
	if _, _, err = runner.start("search", a.ID, "different", "", work); err == nil {
		t.Fatal("concurrent task accepted for same account")
	}
	if !runner.cancelJob(first.ID) {
		t.Fatal("cancel failed")
	}
	deadline := time.Now().Add(3 * time.Second)
	for !s.Snapshot().Jobs[first.ID].Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.Snapshot().Jobs[first.ID].Status != "cancelled" {
		t.Fatal("cancellation did not reach terminal state")
	}
	s.Update(func(state *State) error {
		changed := state.Accounts[a.ID]
		changed.Revision = NewID()
		changed.Password = "updated"
		state.Accounts[a.ID] = changed
		return nil
	})
	err = s.UpdateAccount(a.ID, a.Revision, before.SettingsRevision, func(current *Account) error { current.Session.AccessToken = "old-task-token"; return nil })
	if err == nil || s.Snapshot().Accounts[a.ID].Session.AccessToken == "old-task-token" {
		t.Fatal("stale login overwrote updated account")
	}
}
