package backend

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func publicCall(t *testing.T, s *Server, route, key string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if values == nil {
		values = url.Values{}
	}
	values.Set("key", key)
	res := httptest.NewRecorder()
	s.ServeHTTP(res, httptest.NewRequest("GET", route+"?"+values.Encode(), nil))
	return res
}

func TestPublicSearchNativeContractAndThreshold(t *testing.T) {
	for _, size := range []int{1, 50, 51, 0} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			s, u := testServer(t)
			a := testAccount()
			if err := s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil }); err != nil {
				t.Fatal(err)
			}
			key := testAPIToken(t, s).Token
			query := `title="中文"`
			params := url.Values{"qbase64": {base64.StdEncoding.EncodeToString([]byte(query))}, "r_type": {"json"}}
			if size != 0 {
				params.Set("size", strconv.Itoa(size))
			}
			res := publicCall(t, s, "/api/v1/search/all", key, params)
			body := responseObject(t, res)
			if size == 0 {
				size = 100
			}
			wantTotal := 123
			if size > QueryThreshold {
				wantTotal = size
			}
			if res.Code != 200 || body["error"] != false || body["query"] != query || body["mode"] != "extended" || jsString(body["size"]) != strconv.Itoa(wantTotal) || jsString(body["page"]) != "1" {
				t.Fatal(res.Body.String())
			}
			keys := []string{}
			for name := range body {
				keys = append(keys, name)
			}
			slices.Sort(keys)
			want := []string{"consumed_fpoint", "error", "mode", "page", "query", "required_fpoints", "results", "size"}
			if !slices.Equal(keys, want) {
				t.Fatal("non-official response fields", keys)
			}
			rows := body["results"].([]any)
			if len(rows) != size || !slices.Equal(rows[0].([]any), []any{"https://host-0.example.com", "192.0.2.1", "443"}) {
				t.Fatal("wrong defaults, field order, row count or port type")
			}
			if (size > 50) != (u.creates == 1) || res.Header().Get("Location") != "" {
				t.Fatal("wrong search branch or leaked admin task location")
			}
			if size > 50 && (u.searches != 0 || u.lastLimit != size || u.queries != 1) {
				t.Fatal("download must request exactly the desired size without a query")
			}
			if size == 1 && u.lastSize != 2 {
				t.Fatal("minimum website page size was not respected")
			}
		})
	}
}

func TestPublicValidationAuthenticationAndRemovedPaths(t *testing.T) {
	s, u := testServer(t)
	key := testAPIToken(t, s).Token
	query := base64.StdEncoding.EncodeToString([]byte(`domain="example.com"`))
	for _, suffix := range []string{
		"qbase64=%%%", "qbase64=" + base64.StdEncoding.EncodeToString([]byte{0xff}),
		"qbase64=" + query + "&size=0", "qbase64=" + query + "&size=10001",
		"qbase64=" + query + "&page=-1", "qbase64=" + query + "&size=1.5",
		"qbase64=" + query + "&full=1", "qbase64=" + query + "&r_type=xml",
		"qbase64=" + query + "&fields=body&size=501", "qbase64=" + query + "&fields=host,host",
		"qbase64=" + query + "&size=50&size=51",
	} {
		res := authCall(t, s, "GET", "/api/v1/search/all?key="+key+"&"+suffix, nil, nil, "")
		body := responseObject(t, res)
		if res.Code != 200 || body["error"] != true || len(body) != 2 || text(body["errmsg"]) == "" {
			t.Fatal(suffix, res.Body.String())
		}
	}
	for _, bearer := range []string{"", key} {
		res := authCall(t, s, "GET", "/api/v1/info/my", nil, testSessionCookie(t, s), bearer)
		if body := responseObject(t, res); body["errmsg"] != "[-700] 账号无效" || res.Code != 200 {
			t.Fatal("Cookie/Bearer substituted for key", res.Body.String())
		}
	}
	for _, route := range []string{"/api/v1/search", "/api/v1/accounts", "/api/v1/auth/login", "/api/v1/search/stats", "/api/v1/search/next", "/api/v1/host/example.com"} {
		res := publicCall(t, s, route, key, nil)
		if res.Code != 404 || responseObject(t, res)["error"] != true {
			t.Fatal("unsupported route", route)
		}
	}
	res := authCall(t, s, "POST", "/api/v1/search/all?key="+key, nil, nil, "")
	if res.Code != 405 || res.Header().Get("Allow") != "GET" || responseObject(t, res)["error"] != true {
		t.Fatal("method contract", res.Body.String())
	}
	if u.searches != 0 || u.creates != 0 {
		t.Fatal("invalid requests reached FOFA")
	}
}

func TestPublicPaginationFieldsAndEmptyResults(t *testing.T) {
	s, _ := testServer(t)
	a := testAccount()
	_ = s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	key := testAPIToken(t, s).Token
	params := url.Values{"qbase64": {base64.StdEncoding.EncodeToString([]byte("x"))}, "size": {"1"}, "page": {"2"}, "fields": {"port,host,title"}, "full": {"true"}}
	body := responseObject(t, publicCall(t, s, "/api/v1/search/all", key, params))
	row := body["results"].([]any)[0].([]any)
	if !slices.Equal(row, []any{"443", "https://host-1.example.com", "中文标题"}) {
		t.Fatal("requested field order/pagination changed", row)
	}
	params.Set("page", "124")
	body = responseObject(t, publicCall(t, s, "/api/v1/search/all", key, params))
	if body["error"] != false || len(body["results"].([]any)) != 0 || jsString(body["size"]) != "123" {
		t.Fatal("empty page lost total or [] results", body)
	}
}

func TestPoolSummaryUsesWebLimitsAndPreservesUnknowns(t *testing.T) {
	s, _ := testServer(t)
	state := s.store.Snapshot()
	ptr := func(n int64) *int64 { return &n }
	for i := range 4 {
		a := testAccount()
		a.Email = strconv.Itoa(i) + "@example.com"
		a.Quota = &Quota{Available: 100, Remaining: map[string]*int64{"web_query": ptr(30), "query": ptr(20), "api_data": ptr(0)}, Limits: map[string]*int64{}, CheckedAt: time.Now().UTC()}
		a.Session.UserInfo = map[string]any{"coins": 3, "fofa_point": 40, "key": "must-stay-in-admin"}
		if i == 2 {
			a.Enabled = false
		}
		if i == 3 {
			a.Session.AccessToken = ""
		}
		state.Accounts[a.ID] = a
	}
	_ = s.store.Update(func(current *State) error { *current = state; return nil })
	key := testAPIToken(t, s).Token
	body := responseObject(t, publicCall(t, s, "/api/v1/info/my", key, nil))
	if body["error"] != false || jsString(body["remain_api_query"]) != "40" || jsString(body["remain_api_data"]) != "200" || jsString(body["fcoin"]) != "6" || jsString(body["fofa_point"]) != "80" || body["remain_free_point"] != nil || body["vip_level"] != nil || body["email"] != "" || body["username"] != testPanelUsername {
		t.Fatal(body)
	}
	pool := responseObject(t, callTest(t, s, "GET", "/api/admin/pool", nil))
	if jsString(pool["available_accounts"]) != "2" || jsString(pool["logged_in_accounts"]) != "2" {
		t.Fatal(pool)
	}
	_ = s.store.Update(func(state *State) error {
		for id, a := range state.Accounts {
			if a.Enabled && a.Session.AccessToken != "" {
				a.Quota = nil
				state.Accounts[id] = a
				break
			}
		}
		return nil
	})
	body = responseObject(t, publicCall(t, s, "/api/v1/info/my", key, nil))
	if body["remain_api_query"] != nil || body["remain_api_data"] != nil {
		t.Fatal("unknown values silently counted as zero")
	}
}

func TestPublicWaitDisconnectKeepsOneBackgroundSearch(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	_ = s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil })
	key := testAPIToken(t, s).Token
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	s.newClient = func(cfg Config) (*Client, error) {
		client, err := u.client(cfg)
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
		return client, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := "/api/v1/search/all?key=" + key + "&qbase64=eA==&size=50"
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil).WithContext(ctx))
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
		t.Fatal("disconnected HTTP waiter remained blocked")
	}
	request := SearchRequest{Query: "x", Fields: []string{"host", "ip", "port"}, Page: 1, Size: 50}
	job, reused, err := s.submitSearch(request, "")
	if err != nil || !reused || len(s.store.Snapshot().Jobs) != 1 || job.Terminal() {
		t.Fatal("reconnecting recreated/cancelled the running task", job, err)
	}
	// Release is deferred before server cleanup, so no failed assertion can
	// strand the owned worker. It is enough here to inspect the live reservation.
}

func TestPublicParameterURLRoundTrip(t *testing.T) {
	query := `body="中文?>" && title="A+B/C="`
	values := url.Values{"qbase64": {base64.StdEncoding.EncodeToString([]byte(query))}}
	decoded, err := url.ParseQuery(values.Encode())
	if err != nil {
		t.Fatal(err)
	}
	request, err := parsePublicSearch(decoded)
	if err != nil || request.Query != query || request.Size != 100 || request.Page != 1 || strings.Join(request.Fields, ",") != "host,ip,port" {
		t.Fatal(request, err)
	}
}
