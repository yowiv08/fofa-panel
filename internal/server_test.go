package backend

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) (*Server, *upstream) {
	t.Helper()
	store := testStore(t)
	u := newUpstream(t)
	s, err := NewServer(store, ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.newClient = u.client
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s, u
}

func callTest(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.AddCookie(testSessionCookie(t, s))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func responseObject(t *testing.T, r *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := decodeJSON(r.Body.Bytes(), &body); err != nil {
		t.Fatalf("HTTP %d: %s", r.Code, r.Body.String())
	}
	return body
}

func waitTestJob(t *testing.T, s *Server, id string) Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := s.job(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Terminal() {
			if j.Status != "succeeded" {
				t.Fatalf("job failed: %+v", j)
			}
			return j
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("background task did not finish")
	return Job{}
}

func TestHTTPAccountLoginSearchAndBothExports(t *testing.T) {
	s, u := testServer(t)
	created := callTest(t, s, "POST", "/api/admin/accounts", map[string]any{"email": "TEST@example.com", "password": "test-password"})
	if created.Code != 201 {
		t.Fatal(created.Body.String())
	}
	a := responseObject(t, created)
	id := text(a["id"])
	if a["password"] != "test-password" || a["email"] != "test@example.com" {
		t.Fatal("credentials were altered or hidden")
	}
	login := callTest(t, s, "POST", "/api/admin/accounts/"+id+"/login", map[string]any{"turnstile_token": "one-use-token"})
	if login.Code != 202 {
		t.Fatal(login.Body.String())
	}
	waitTestJob(t, s, text(object(responseObject(t, login)["job"])["id"]))
	account := responseObject(t, callTest(t, s, "GET", "/api/admin/accounts/"+id, nil))
	if account["access_token"] != "test-access-token" || account["refresh_token"] != "test-refresh-token" || object(account["user_info"])["key"] != "account-api-key" {
		t.Fatal("complete credentials were not returned")
	}
	request := map[string]any{"account_id": id, "query": `domain="example.com"`, "fields": []string{"host", "port", "title"}, "size": 51}
	started := callTest(t, s, "POST", "/api/admin/search", request)
	if started.Code != 202 {
		t.Fatal(started.Body.String())
	}
	jobID := text(object(responseObject(t, started)["job"])["id"])
	waitTestJob(t, s, jobID)
	result := responseObject(t, callTest(t, s, "GET", "/api/admin/jobs/"+jobID+"/result", nil))
	if result["mode"] != "download" || jsString(result["returned"]) != "51" {
		t.Fatal(result)
	}
	jsonExport := callTest(t, s, "GET", "/api/admin/jobs/"+jobID+"/export?format=json", nil)
	if jsonExport.Code != 200 || !strings.Contains(jsonExport.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("JSON export failed")
	}
	csvExport := callTest(t, s, "GET", "/api/admin/jobs/"+jobID+"/export?format=csv", nil)
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(csvExport.Body.String(), "\ufeff")))
	rows, err := reader.ReadAll()
	if err != nil || len(rows) != 52 || len(rows[0]) != 3 {
		t.Fatalf("CSV export: %v %d", err, len(rows))
	}
	replay := callTest(t, s, "POST", "/api/admin/search", request)
	replayID := text(object(responseObject(t, replay)["job"])["id"])
	waitTestJob(t, s, replayID)
	if u.creates != 1 || u.searches != 0 {
		t.Fatal("API retry recreated download")
	}
	deleted := callTest(t, s, "DELETE", "/api/admin/jobs/"+jobID, nil)
	if deleted.Code != 204 {
		t.Fatal(deleted.Body.String())
	}
	if callTest(t, s, "GET", "/api/admin/jobs/"+jobID+"/result", nil).Code != 404 {
		t.Fatal("deleted job result accessible")
	}
}

func TestHTTPAuthSameOriginInputAndSettingsContract(t *testing.T) {
	s, _ := testServer(t)
	for _, path := range []string{"/healthz", "/openapi.json"} {
		r := httptest.NewRecorder()
		s.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != 404 {
			t.Fatal(path)
		}
	}
	r := httptest.NewRecorder()
	s.ServeHTTP(r, httptest.NewRequest("GET", "/api/admin/accounts", nil))
	if r.Code != 401 {
		t.Fatal("missing session accepted")
	}
	req := httptest.NewRequest("GET", "/api/admin/accounts", nil)
	req.Header.Set("Origin", "https://untrusted.example")
	req.Header.Set("Authorization", "Bearer "+testAPIToken(t, s).Token)
	r = httptest.NewRecorder()
	s.ServeHTTP(r, req)
	if r.Code != 403 {
		t.Fatal("unexpected origin accepted")
	}
	req = httptest.NewRequest("OPTIONS", "/api/admin/search", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	r = httptest.NewRecorder()
	s.ServeHTTP(r, req)
	if r.Code != 403 || r.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("cross-origin preflight was accepted")
	}
	settings := map[string]any{"yescaptcha_key": "full-key", "proxy_url": "http://proxy-user:proxy-pass@127.0.0.1:8080", "download_origins": []string{"https://download.example.com"}}
	r = callTest(t, s, "PATCH", "/api/admin/settings", settings)
	if r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	body := responseObject(t, r)
	if body["yescaptcha_key"] != "full-key" || body["proxy_url"] != settings["proxy_url"] {
		t.Fatal("settings were masked")
	}
	if callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"download_origins": []string{"http://example.com"}}).Code != 400 {
		t.Fatal("invalid origin accepted")
	}
	if callTest(t, s, "POST", "/api/admin/search", map[string]any{"account_id": "x", "query": "x", "size": 1.5}).Code != 400 {
		t.Fatal("fractional size accepted")
	}
	if callTest(t, s, "POST", "/api/admin/accounts", map[string]any{"email": "test@example.com", "password": "x", "unknown": true}).Code != 400 {
		t.Fatal("unknown JSON field accepted")
	}
}

func TestAccountImportDedupAndCredentialInvalidation(t *testing.T) {
	s, _ := testServer(t)
	imported := callTest(t, s, "POST", "/api/admin/accounts/import", map[string]any{"text": "test@example.com\ttest-password\nTEST@example.com---duplicate\nsecond@example.com---pass---with---separator\n"})
	if imported.Code != 200 {
		t.Fatal(imported.Body.String())
	}
	body := responseObject(t, imported)
	if jsString(body["created"]) != "2" {
		t.Fatal(body)
	}
	state := s.store.Snapshot()
	var id string
	for _, a := range state.Accounts {
		if a.Email == "test@example.com" {
			id = a.ID
		} else if a.Password != "pass---with---separator" {
			t.Fatal("password separator lost")
		}
	}
	s.store.Update(func(state *State) error {
		a := state.Accounts[id]
		a.Session = Session{AccessToken: "old", RefreshToken: "refresh"}
		state.Accounts[id] = a
		return nil
	})
	patched := callTest(t, s, "PATCH", "/api/admin/accounts/"+id, map[string]any{"password": "new-password"})
	if patched.Code != 200 {
		t.Fatal(patched.Body.String())
	}
	if responseObject(t, patched)["logged_in"] != false {
		t.Fatal("old session survived credential update")
	}
	invalid := callTest(t, s, "POST", "/api/admin/accounts/import", map[string]any{"text": "third@example.com---password\ninvalid"})
	if invalid.Code != 400 || len(s.store.Snapshot().Accounts) != 2 {
		t.Fatal("invalid import partially committed")
	}
}
