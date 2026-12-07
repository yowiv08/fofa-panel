package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func limitedToken(t *testing.T, s *Server, input TokenCreate) APIToken {
	t.Helper()
	res := callTest(t, s, "POST", "/api/admin/tokens", input)
	var token APIToken
	if res.Code != 201 || json.Unmarshal(res.Body.Bytes(), &token) != nil {
		t.Fatal("token creation failed", res.Code, res.Body.String())
	}
	return token
}

func currentToken(t *testing.T, s *Server, id string) APIToken {
	t.Helper()
	tokens, err := s.store.listAPITokens(testSessionCookie(t, s).Value)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if token.ID == id {
			return token
		}
	}
	t.Fatal("token missing")
	return APIToken{}
}

func requirePublicFailure(t *testing.T, res *httptest.ResponseRecorder, message string) {
	t.Helper()
	body := responseObject(t, res)
	if res.Code != 200 || body["error"] != true || len(body) != 2 || !strings.Contains(text(body["errmsg"]), message) {
		t.Fatal("incorrect public error", res.Code, res.Body.String())
	}
}

func TestTokenExpiryAndLimitsManagement(t *testing.T) {
	s, u := testServer(t)
	for _, body := range []map[string]any{
		{"name": "bad", "request_limit": -1}, {"name": "bad", "data_limit": -1},
		{"name": "bad", "request_limit": 1.5}, {"name": "bad", "data_limit": "10"},
		{"name": "bad", "data_limit": maxTokenLimit + 1},
		{"name": "bad", "expires_at": "2026-12-07 16:00:00"},
		{"name": "bad", "expires_at": nil}, {"name": "bad", "used_requests": 0},
	} {
		res := callTest(t, s, "POST", "/api/admin/tokens", body)
		if res.Code != 400 {
			t.Fatal("invalid policy accepted", res.Code, res.Body.String())
		}
	}
	expiry := time.Now().Add(time.Hour).In(time.FixedZone("local", 8*3600)).Format(time.RFC3339)
	token := limitedToken(t, s, TokenCreate{Name: "limited", ExpiresAt: expiry, RequestLimit: 3, DataLimit: 100})
	if token.Status != "active" || token.ExpiresAt == nil || token.RequestLimit != 3 || token.DataLimit != 100 || *token.RemainingRequests != 3 || *token.RemainingData != 100 {
		t.Fatal("policy not exposed correctly")
	}
	for _, patch := range []map[string]any{
		{"name": "must-rollback", "request_limit": -1}, {"enabled": false, "data_limit": 0.5},
		{"data_limit": maxTokenLimit + 1}, {"expires_at": "invalid"}, {"used_data": 0},
	} {
		if res := callTest(t, s, "PATCH", "/api/admin/tokens/"+token.ID, patch); res.Code != 400 {
			t.Fatal("invalid token patch accepted", res.Body.String())
		}
		if jsonText(currentToken(t, s, token.ID)) != jsonText(token) {
			t.Fatal("invalid token patch partially applied")
		}
	}
	res := callTest(t, s, "PATCH", "/api/admin/tokens/"+token.ID, map[string]any{"expires_at": time.Now().Add(-time.Minute).Format(time.RFC3339)})
	if res.Code != 200 || currentToken(t, s, token.ID).Status != "expired" {
		t.Fatal("expiry update did not apply")
	}
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, url.Values{"qbase64": {"eA=="}, "size": {"50"}}), "已过期")
	if currentToken(t, s, token.ID).UsedRequests != 0 || u.searches != 0 || u.creates != 0 {
		t.Fatal("expired token reached upstream or consumed quota")
	}
	res = callTest(t, s, "PATCH", "/api/admin/tokens/"+token.ID, map[string]any{"expires_at": "", "request_limit": 0, "data_limit": 0})
	token = currentToken(t, s, token.ID)
	if res.Code != 200 || token.ExpiresAt != nil || token.RemainingRequests != nil || token.RemainingData != nil || token.Status != "active" {
		t.Fatal("unlimited policy not restored")
	}
}

func TestTokenCountsActualRowsAndCapsInfo(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	u.total = 17
	if err := s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil }); err != nil {
		t.Fatal(err)
	}
	token := limitedToken(t, s, TokenCreate{Name: "small budget", RequestLimit: 3, DataLimit: 60})
	query := url.Values{"qbase64": {"eA=="}, "size": {"50"}}
	body := responseObject(t, publicCall(t, s, "/api/v1/search/all", token.Token, query))
	if body["error"] != false || len(body["results"].([]any)) != 17 {
		t.Fatal(body)
	}
	usage := currentToken(t, s, token.ID)
	if usage.UsedRequests != 1 || usage.UsedData != 17 || usage.ReservedData != 0 || usage.PendingRequests != 0 || *usage.RemainingData != 43 {
		t.Fatal("partial result did not release unused reserved data", usage)
	}
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, query), "剩余查询量 43")
	if currentToken(t, s, token.ID).UsedRequests != 1 || u.searches != 1 {
		t.Fatal("data-limit rejection was charged or reached FOFA")
	}
	query.Set("size", "20")
	if responseObject(t, publicCall(t, s, "/api/v1/search/all", token.Token, query))["error"] != false {
		t.Fatal("query within remaining quota rejected")
	}
	info := responseObject(t, publicCall(t, s, "/api/v1/info/my", token.Token, nil))
	if info["error"] != false || jsString(info["remain_api_query"]) != "0" || jsString(info["remain_api_data"]) != "26" {
		t.Fatal("info did not apply the token quota", info)
	}
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, query), "请求次数已用完")
	usage = currentToken(t, s, token.ID)
	if usage.UsedRequests != 3 || usage.UsedData != 34 || u.searches != 2 {
		t.Fatal("request-limit rejection changed usage", usage)
	}
	reset := callTest(t, s, "POST", "/api/admin/tokens/"+token.ID+"/reset-usage", map[string]any{})
	usage = currentToken(t, s, token.ID)
	if reset.Code != 200 || usage.Token != token.Token || usage.UsedRequests != 0 || usage.UsedData != 0 || usage.DataLimit != 60 || usage.Status != "active" {
		t.Fatal("reset changed the policy or token", reset.Body.String())
	}
	query.Set("size", "1")
	publicCall(t, s, "/api/v1/search/all", token.Token, query)
	if usage = currentToken(t, s, token.ID); usage.UsedData != 1 || u.lastSize != 2 {
		t.Fatal("website minimum size should not overcharge returned-data quota")
	}
}

func TestTokenChargesReusedDownloadsPerResponse(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	_ = s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	token := limitedToken(t, s, TokenCreate{Name: "download client", DataLimit: 102})
	query := url.Values{"qbase64": {"eA=="}, "size": {"51"}}
	for range 2 {
		body := responseObject(t, publicCall(t, s, "/api/v1/search/all", token.Token, query))
		if body["error"] != false || len(body["results"].([]any)) != 51 {
			t.Fatal(body)
		}
	}
	usage := currentToken(t, s, token.ID)
	if usage.UsedRequests != 2 || usage.UsedData != 102 || usage.ReservedData != 0 || usage.Status != "data_exhausted" || u.creates != 1 || u.searches != 0 {
		t.Fatal("cached rows were not counted independently of FOFA quota", usage)
	}
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, query), "剩余查询量 0")
	info := responseObject(t, publicCall(t, s, "/api/v1/info/my", token.Token, nil))
	if info["error"] != false || jsString(info["remain_api_data"]) != "0" {
		t.Fatal("data-exhausted token cannot inspect info", info)
	}
}

func TestTokenInvalidRequestsAndFailedSearches(t *testing.T) {
	s, u := testServer(t)
	token := limitedToken(t, s, TokenCreate{Name: "failures", DataLimit: 50})
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, url.Values{"qbase64": {"invalid"}}), "Base64")
	if currentToken(t, s, token.ID).UsedRequests != 0 {
		t.Fatal("invalid parameters consumed requests")
	}
	query := url.Values{"qbase64": {"eA=="}, "size": {"50"}}
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, query), "账号池")
	usage := currentToken(t, s, token.ID)
	if usage.UsedRequests != 1 || usage.UsedData != 0 || usage.ReservedData != 0 || usage.PendingRequests != 0 {
		t.Fatal("admission failure stranded data quota")
	}
	a := testAccount()
	_ = s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	u.searchRateLimit = true
	requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", token.Token, query), "频率过高")
	usage = currentToken(t, s, token.ID)
	if usage.UsedRequests != 2 || usage.UsedData != 0 || usage.ReservedData != 0 || usage.PendingRequests != 0 {
		t.Fatal("failed search did not release its row reservation", usage)
	}
}

func TestTokenConcurrentRequestLimit(t *testing.T) {
	s, _ := testServer(t)
	token := limitedToken(t, s, TokenCreate{Name: "parallel", RequestLimit: 3})
	const attempts = 20
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Go(func() {
			<-start
			responses <- publicCall(t, s, "/api/v1/info/my", token.Token, nil)
		})
	}
	close(start)
	workers.Wait()
	close(responses)
	denied := 0
	for response := range responses {
		if text(responseObject(t, response)["errmsg"]) == "API Token 请求次数已用完" {
			denied++
		}
	}
	if denied != 17 || currentToken(t, s, token.ID).UsedRequests != 3 {
		t.Fatal("concurrent calls exceeded the request limit", denied)
	}
}

func TestTokenDeletedBeforeJobStarts(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	if err := s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil }); err != nil {
		t.Fatal(err)
	}
	token := limitedToken(t, s, TokenCreate{Name: "deleted during admission", DataLimit: 50})
	reservation, err := s.store.beginTokenRequest(token.Token, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res := callTest(t, s, "DELETE", "/api/admin/tokens/"+token.ID, nil); res.Code != 204 {
		t.Fatal("token deletion failed", res.Code)
	}
	_, _, err = s.submitTokenSearch(SearchRequest{Query: "x", Page: 1, Size: 50, Fields: []string{"host"}}, "", reservation.ID)
	if err == nil || publicError(err).Code != "invalid_key" {
		t.Fatal("deletion during admission should retain its authentication error", err)
	}
	if len(s.store.Snapshot().Jobs) != 0 || u.searches != 0 || u.creates != 0 {
		t.Fatal("deleted token started upstream work")
	}
}

func TestTokenReservationsSurviveDisconnectAndChargeSharedJob(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	u.total = 17
	_ = s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	first := limitedToken(t, s, TokenCreate{Name: "first", DataLimit: 50})
	second := limitedToken(t, s, TokenCreate{Name: "second", DataLimit: 50})
	entered, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	defer released.Do(func() { close(release) })
	s.newClient = func(cfg Config) (*Client, error) {
		client, err := u.client(cfg)
		if err != nil {
			return nil, err
		}
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/search" {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return u.handle(r)
		})
		return client, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		req := httptest.NewRequest("GET", "/api/v1/search/all?key="+first.Token+"&qbase64=eA==&size=50", nil).WithContext(ctx)
		s.ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("search did not start")
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("HTTP request did not stop on disconnect")
	}
	usage := currentToken(t, s, first.ID)
	if usage.ReservedData != 50 || usage.PendingRequests != 1 || usage.UsedData != 0 {
		t.Fatal("disconnect released the running query reservation")
	}
	if res := callTest(t, s, "POST", "/api/admin/tokens/"+first.ID+"/reset-usage", map[string]any{}); res.Code != 409 {
		t.Fatal("reset bypassed an in-flight query")
	}
	query := url.Values{"qbase64": {"eA=="}, "size": {"50"}}
	for range 3 {
		requirePublicFailure(t, publicCall(t, s, "/api/v1/search/all", first.Token, query), "剩余查询量 0")
	}
	secondResponse := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondResponse <- publicCall(t, s, "/api/v1/search/all", second.Token, query) }()
	deadline := time.Now().Add(3 * time.Second)
	for currentToken(t, s, second.ID).PendingRequests != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(s.store.Snapshot().Jobs) != 1 || currentToken(t, s, second.ID).PendingRequests != 1 {
		t.Fatal("shared query did not hold an independent token reservation")
	}
	released.Do(func() { close(release) })
	select {
	case res := <-secondResponse:
		if responseObject(t, res)["error"] != false {
			t.Fatal(res.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shared query did not complete")
	}
	for _, token := range []APIToken{first, second} {
		usage = currentToken(t, s, token.ID)
		if usage.UsedRequests != 1 || usage.UsedData != 17 || usage.ReservedData != 0 || usage.PendingRequests != 0 || *usage.RemainingData != 33 {
			t.Fatal("shared job did not settle each caller", usage)
		}
	}
	if u.searches != 1 {
		t.Fatal("shared calls repeated upstream search")
	}
}

func TestTokenUsageRestartRecovery(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	_, cookie, _, err := store.initializeAdmin(testPanelUsername, testPanelPassword, true)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.createAPIToken(cookie, TokenCreate{Name: "recover", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339), RequestLimit: 5, DataLimit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for index := range 3 {
		reservation, err := store.beginTokenRequest(token.Token, 50)
		if err != nil {
			t.Fatal(err)
		}
		if index == 2 {
			continue // Admitted, but no job was ever started.
		}
		job := Job{ID: NewID(), Kind: "search", Status: "running"}
		if err = store.saveNewJob(job, reservation.ID); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			result := &SearchResult{Returned: 17, Results: make([][]any, 17)}
			if err = store.SaveResult(job.ID, result); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
		store, err = OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := store.listAPITokens(cookie)
		if err != nil || len(listed) != 1 {
			t.Fatal(err)
		}
		usage := listed[0]
		if usage.Token != token.Token || usage.UsedRequests != 3 || usage.UsedData != 17 || usage.ReservedData != 0 || usage.PendingRequests != 0 || *usage.RemainingRequests != 2 || *usage.RemainingData != 183 || !usage.ExpiresAt.Equal(*token.ExpiresAt) {
			t.Fatal("restart lost, stranded or double-counted usage", usage)
		}
	}
}

func TestExistingTokenStartsWithUnlimitedPolicy(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "fofa.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + authSchema + "PRAGMA user_version=3;"); err != nil {
		t.Fatal(err)
	}
	id, key, now := NewID(), newAuthSecret("fpat_"), timeText(time.Now())
	if _, err = db.Exec("INSERT INTO api_tokens(id,name,token,enabled,created_at,updated_at) VALUES(?,?,?,1,?,?)", id, "existing", key, now, now); err != nil {
		t.Fatal(err)
	}
	db.Close()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token, err := activeAPIToken(store.db, key)
	if err != nil || token.ID != id || token.Token != key || token.ExpiresAt != nil || token.RequestLimit != 0 || token.DataLimit != 0 || token.UsedRequests != 0 || token.UsedData != 0 || token.Status != "active" {
		t.Fatal("existing token was changed during policy initialization", err)
	}
}
