package backend

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in integration check. Normal go test never reads real accounts.
func TestLiveDownloadChanges(t *testing.T) {
	mode := os.Getenv("FOFA_LIVE_CHANGES")
	if mode == "" {
		t.Skip("set FOFA_LIVE_CHANGES=inspect or download")
	}
	root, _ := filepath.Abs("..")
	reportFile := filepath.Join(root, ".tmp", "download-changes-live.json")
	var state struct {
		Directory    string           `json:"directory"`
		Metadata     []map[string]any `json:"metadata"`
		Before       *Quota           `json:"before,omitempty"`
		After        *Quota           `json:"after,omitempty"`
		Result       *SearchResult    `json:"result,omitempty"`
		HTTPVerified bool             `json:"http_verified"`
		Passed       bool             `json:"passed"`
	}
	var auth struct {
		Config    Config
		Session   Session
		Downloads []DownloadRecord
	}
	write := func(path string, value any) {
		t.Helper()
		b, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(reportFile); err == nil {
		if err = json.Unmarshal(b, &state); err != nil {
			t.Fatal(err)
		}
	}
	if state.Passed {
		t.Log("already verified; no upstream requests repeated")
		return
	}
	if state.Directory == "" {
		var err error
		state.Directory, err = os.MkdirTemp("", "fofa-panel-live-changes-")
		if err != nil {
			t.Fatal(err)
		}
		write(reportFile, state)
	}
	credentialFile := filepath.Join(state.Directory, "session.json")
	if b, err := os.ReadFile(credentialFile); err == nil {
		if err = json.Unmarshal(b, &auth); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if auth.Session.AccessToken == "" {
		source, err := os.ReadFile(filepath.Join(root, "../src/fofa/turnstile.js"))
		if err != nil {
			t.Fatal(err)
		}
		match := regexp.MustCompile(`const\s+YESCAPTCHA_CLIENT_KEY\s*=\s*['"]([^'"]+)['"]`).FindSubmatch(source)
		if len(match) != 2 {
			t.Fatal("missing configured captcha key")
		}
		auth.Config = Config{YesCaptchaKey: string(match[1]), YesCaptchaEndpoint: "international"}
		accountFile, err := os.ReadFile(filepath.Join(root, "../fofa_mail.txt"))
		if err != nil {
			t.Fatal(err)
		}
		var email, password string
		for _, line := range strings.Split(string(accountFile), "\n") {
			if pair := strings.SplitN(strings.TrimSpace(line), "\t", 2); len(pair) == 2 {
				email, password = strings.TrimSpace(pair[0]), strings.TrimSpace(pair[1])
				break
			}
		}
		client, err := NewClient(auth.Config)
		if err != nil {
			t.Fatal(err)
		}
		auth.Session, err = client.Login(ctx, email, password, "", func(stage, _ string) { t.Log("login", stage) })
		client.Close()
		if err != nil {
			t.Fatal(err)
		}
		write(credentialFile, auth)
	}
	client, err := NewClient(auth.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err = client.Open(ctx, auth.Session); err != nil {
		t.Fatal(err)
	}
	if mode == "inspect" {
		state.Metadata = nil
		value, err := client.apiCall(ctx, http.MethodGet, "/m/downloads", map[string]any{"page": 1, "size": 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range object(value)["downloads"].([]any) {
			row := object(item)
			keys := []string{}
			for key := range row {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			sample := map[string]any{"keys": keys}
			for _, key := range []string{"id", "amount", "rule_info", "total", "total_count", "count", "limit", "size", "query_size", "download_size", "number", "status"} {
				if v, exists := row[key]; exists {
					sample[key] = v
				}
			}
			state.Metadata = append(state.Metadata, sample)
			if len(state.Metadata) == 2 {
				break
			}
		}
		write(reportFile, state)
		t.Log("metadata saved", reportFile)
		return
	}
	if mode != "download" {
		t.Fatal("unsupported live mode")
	}
	quota, err := client.Quota(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Before == nil {
		before := quota
		state.Before = &before
		write(reportFile, state)
	}
	hooks := Hooks{SaveDownload: func(record DownloadRecord) error {
		auth.Downloads = []DownloadRecord{record}
		write(credentialFile, auth)
		return nil
	}, Progress: func(stage, _ string) { t.Log("download", stage) }}
	request := SearchRequest{Query: `domain="example.com"`, Fields: []string{"host", "ip", "port", "title"}, Size: 51}
	if state.Result == nil {
		state.Result, err = client.Search(ctx, request, auth.Downloads, hooks)
		if err != nil {
			t.Fatal(err)
		}
		write(reportFile, state)
	}
	if state.Result.Returned != 51 || state.Result.Mode != "download" {
		t.Fatal("unexpected download result")
	}
	replayed, err := client.Search(ctx, request, auth.Downloads, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Reused || replayed.DownloadID != state.Result.DownloadID || Fingerprint(replayed.Results) != Fingerprint(state.Result.Results) {
		t.Fatal("download reuse mismatch")
	}
	if !state.HTTPVerified {
		verifyLiveDownloadHTTP(t, ctx, auth.Config, auth.Session, auth.Downloads, state.Result)
		state.HTTPVerified = true
		write(reportFile, state)
	}
	quota, err = client.Quota(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.After = &quota
	write(reportFile, state)
	if state.Before.Usage["web_query"] == nil || quota.Usage["web_query"] == nil {
		t.Fatal("upstream did not return query usage")
	}
	if state.Before.FreeNum-quota.FreeNum != 51 || *quota.Usage["web_query"]-*state.Before.Usage["web_query"] != 1 {
		t.Fatalf("unexpected quota change: data=%d queries=%d", state.Before.FreeNum-quota.FreeNum, *quota.Usage["web_query"]-*state.Before.Usage["web_query"])
	}
	state.Passed = true
	write(reportFile, state)
	t.Log("PASS: 51 rows, one Web download, zero probe queries, reused without extra quota")
}

func verifyLiveDownloadHTTP(t *testing.T, ctx context.Context, cfg Config, session Session, downloads []DownloadRecord, expected *SearchResult) {
	t.Helper()
	store := testStore(t)
	account := testAccount()
	account.Session, account.Downloads = session, downloads
	if err := store.Update(func(state *State) error {
		state.Settings = cfg
		state.Accounts[account.ID] = account
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	app, err := NewServer(store, ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())
	server := httptest.NewServer(app)
	defer server.Close()
	cookie := testSessionCookie(t, app)
	key, err := store.createAPIToken(cookie.Value, TokenCreate{Name: "live download verification"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(route string, admin bool) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+route, nil)
		if err != nil {
			t.Fatal(err)
		}
		if admin {
			req.AddCookie(cookie)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := readBody(res, MaxFileBytes)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("HTTP verification failed: status=%d error=%v", res.StatusCode, err)
		}
		return body
	}
	params := url.Values{"key": {key.Token}, "qbase64": {base64.StdEncoding.EncodeToString([]byte(expected.Query))}, "fields": {strings.Join(expected.Fields, ",")}, "size": {"51"}}
	var response map[string]any
	if decodeJSON(get("/api/v1/search/all?"+params.Encode(), false), &response) != nil || response["error"] != false || jsString(response["size"]) != "51" || Fingerprint(response["results"]) != Fingerprint(expected.Results) {
		t.Fatal("public HTTP response differs from downloaded rows")
	}
	state := store.Snapshot()
	if len(state.Jobs) != 1 {
		t.Fatal("HTTP request should create a single local job")
	}
	for id := range state.Jobs {
		var result SearchResult
		if decodeJSON(get("/api/admin/jobs/"+id+"/result", true), &result) != nil || !result.Reused || result.DownloadID != expected.DownloadID {
			t.Fatal("public HTTP request did not reuse the original FOFA download")
		}
		var exported SearchResult
		if decodeJSON(get("/api/admin/jobs/"+id+"/export?format=json", true), &exported) != nil || Fingerprint(exported) != Fingerprint(result) {
			t.Fatal("JSON HTTP export differs from the saved result")
		}
		csvBody := get("/api/admin/jobs/"+id+"/export?format=csv", true)
		reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(csvBody), "\ufeff")))
		rows, err := reader.ReadAll()
		if err != nil || len(rows) != len(result.Results)+1 || !slices.Equal(rows[0], result.Fields) {
			t.Fatal("CSV HTTP export has incorrect rows or fields", err)
		}
		for i, row := range result.Results {
			for j, value := range row {
				if rows[i+1][j] != jsString(value) {
					t.Fatal("CSV HTTP export cell differs from saved data")
				}
			}
		}
	}
	t.Log("PASS: real public HTTP request reused download; CSV and JSON exports match every row")
}
