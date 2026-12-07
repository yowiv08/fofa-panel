package backend

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type upstream struct {
	t                                                           *testing.T
	mu                                                          sync.Mutex
	key                                                         *rsa.PrivateKey
	cipher                                                      string
	total, remaining, queries, queryLimit                       int
	searches, creates, loginPosts, captchaCreates, captchaPolls int
	fieldCalls, rateFields                                      int
	searchRateLimit, ambiguous, cdn, badCallback                bool
	lastSize, lastPage, lastLimit                               int
	lastName                                                    string
	lastFields                                                  []string
	profile                                                     map[string]any
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	key, fixture := capturedKey(t)
	return &upstream{t: t, key: key, cipher: fixture.Cipher, total: 123, remaining: 3000, queryLimit: 300, profile: map[string]any{"id": 42, "email": "test@example.com", "key": "account-api-key", "data_limit": map[string]any{"web_query": 300, "web_data": 3000, "api_query": 0, "api_data": 0, "query": -1, "data": -1}}}
}

func (u *upstream) client(cfg Config) (*Client, error) {
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	c.http.Transport = roundTripFunc(u.handle)
	c.pollInterval = time.Millisecond
	c.apiInterval = 0
	c.rateRetryBase = 0
	return c, nil
}

func (u *upstream) open(t *testing.T) *Client {
	t.Helper()
	c, err := u.client(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Open(context.Background(), Session{AccessToken: "test-access-token", RefreshToken: "test-refresh-token"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func mockResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
func mockJSON(v any) *http.Response { b, _ := json.Marshal(v); return mockResponse(200, string(b)) }
func mockData(v any) *http.Response {
	return mockJSON(map[string]any{"code": 0, "message": "success", "data": v})
}

func (u *upstream) handle(req *http.Request) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	path := req.URL.Path
	if req.URL.Host == "fofa.info" && path == "/" {
		return mockResponse(200, `<script>window.config={apiKey:"`+u.cipher+`"}</script>`), nil
	}
	if req.URL.Host == "i.nosec.org" && path == "/login" {
		if req.Method == "GET" {
			r := mockResponse(200, `<input value="csrf&amp;test" name="authenticity_token"><input name="lt" value="lt-1"><div data-sitekey="site-key" class="cf-turnstile" data-action="login"></div>`)
			r.Header.Add("Set-Cookie", "cas_session=test; Path=/; Secure")
			return r, nil
		}
		u.loginPosts++
		req.ParseForm()
		if req.Form.Get("username") != "test@example.com" || req.Form.Get("password") != "test-password" || req.Form.Get("authenticity_token") != "csrf&test" || req.Form.Get("cf-turnstile-response") != "one-use-token" {
			u.t.Error("login form differs from expected CAS fields")
		}
		if cookie, err := req.Cookie("cas_session"); err != nil || cookie.Value != "test" {
			u.t.Error("CAS cookie lost")
		}
		callback := "https://fofa.info/f_login?ticket=ticket-1"
		if u.badCallback {
			callback = "https://untrusted.example/f_login?ticket=ticket-1"
		}
		r := mockResponse(303, "")
		r.Header.Set("Location", callback)
		r.Body = &headerOnlyBody{t: u.t}
		return r, nil
	}
	if path == "/createTask" {
		u.captchaCreates++
		return mockJSON(map[string]any{"errorId": 0, "taskId": 123}), nil
	}
	if path == "/getTaskResult" {
		u.captchaPolls++
		if u.captchaPolls == 1 {
			return mockJSON(map[string]any{"errorId": 0, "status": "processing"}), nil
		}
		return mockJSON(map[string]any{"errorId": 0, "status": "ready", "solution": map[string]any{"token": "one-use-token"}}), nil
	}
	if path == "/f_login" {
		return mockResponse(302, ""), nil
	}
	if path == "/v1/users/login" {
		if req.URL.Query().Get("ticket") != "ticket-1" {
			u.t.Error("ticket was not exchanged")
		}
		return mockData(map[string]any{"access_token": "test-access-token", "refresh_token": "test-refresh-token", "user_info": u.profile}), nil
	}
	if strings.HasPrefix(path, "/export/") {
		if req.Header.Get("Authorization") != "" {
			u.t.Error("file request leaked Authorization")
		}
		if req.URL.Host == "fofa.info" {
			token, err := req.Cookie("fofa_token")
			if err != nil || token.Value != "test-access-token" {
				u.t.Error("file request missing fofa_token")
			}
			user, err := req.Cookie("user")
			if err != nil {
				u.t.Error("file request missing user cookie")
			} else {
				decoded, _ := url.QueryUnescape(user.Value)
				var profile map[string]any
				if decodeJSON([]byte(decoded), &profile) != nil || profile["email"] != "test@example.com" {
					u.t.Error("file request user cookie invalid")
				}
			}
			if u.cdn {
				r := mockResponse(302, "")
				r.Header.Set("Location", "https://static.fofa.info"+path)
				return r, nil
			}
		} else if req.Header.Get("Cookie") != "" {
			u.t.Error("account cookies leaked to CDN")
		}
		var data bytes.Buffer
		for i := 0; i < min(u.lastLimit, u.total); i++ {
			json.NewEncoder(&data).Encode(u.asset(i))
		}
		return mockResponse(200, data.String()), nil
	}
	if strings.HasPrefix(path, "/v1/") {
		if req.Header.Get("Authorization") != "test-access-token" {
			u.t.Error("web API requires raw access token")
		}
		params := map[string]any{}
		if req.Method == "GET" {
			for k, v := range req.URL.Query() {
				params[k] = v[0]
			}
		} else {
			body, _ := io.ReadAll(req.Body)
			if decodeJSON(body, &params) != nil {
				u.t.Error("invalid signed POST")
			}
		}
		sig, _ := base64.StdEncoding.DecodeString(text(params["sign"]))
		sum := sha256.Sum256([]byte(signString(params)))
		if err := rsa.VerifyPKCS1v15(&u.key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
			u.t.Error("RSA signature verification failed")
		}
		if params["app_id"] != appID {
			u.t.Error("missing app_id")
		}
		switch path {
		case "/v1/m/downloads/fields":
			u.fieldCalls++
			if u.fieldCalls <= u.rateFields {
				return mockJSON(map[string]any{"code": 45012, "message": "请求频率过高"}), nil
			}
			return mockData(map[string]any{"free_num": u.remaining, "fields": []any{map[string]any{"field": "host", "have_perm": true}}}), nil
		case "/v1/m/data_usage/month":
			return mockData(map[string]any{"web_query": u.queries, "web_data": 3000 - u.remaining, "api_query": 0, "api_data": 0, "query": -1, "data": -1}), nil
		case "/v1/m/profile":
			profile := map[string]any{}
			for k, v := range u.profile {
				profile[k] = v
			}
			profile["data_limit"] = map[string]any{"web_query": u.queryLimit, "web_data": 3000, "api_query": 0, "api_data": 0, "query": -1, "data": -1}
			return mockData(map[string]any{"info": profile}), nil
		case "/v1/search":
			u.searches++
			if u.searchRateLimit {
				return mockJSON(map[string]any{"code": 45012, "message": "请求频率过高"}), nil
			}
			size, _ := strconv.Atoi(jsString(params["size"]))
			page, _ := strconv.Atoi(jsString(params["page"]))
			u.lastSize, u.lastPage = size, page
			if size < 2 {
				u.t.Error("website search minimum is two rows")
			}
			offset := (page - 1) * size
			end := min(offset+size, u.total)
			assets := []any{}
			for i := offset; i < end; i++ {
				assets = append(assets, u.asset(i))
			}
			u.queries++
			u.remaining -= len(assets)
			return mockData(map[string]any{"assets": assets, "page": map[string]any{"total": u.total}, "actual_filter_type": params["filter_type"]}), nil
		case "/v1/m/search/download":
			u.creates++
			u.queries++
			limit := integer(params["limit"])
			if limit == nil {
				u.t.Fatal("missing limit")
			}
			u.lastLimit = int(*limit)
			u.remaining -= min(u.lastLimit, u.total)
			u.lastName = text(params["file_name"])
			if text(params["format"]) != "json" {
				u.t.Error("expected JSON export")
			}
			for _, f := range params["fields"].([]any) {
				u.lastFields = append(u.lastFields, text(f))
			}
			if u.ambiguous {
				u.ambiguous = false
				return mockResponse(200, "{incomplete"), nil
			}
			return mockData(42), nil
		case "/v1/m/downloads":
			return mockData(map[string]any{"downloads": []any{map[string]any{"id": 42, "amount": min(u.lastLimit, u.total), "file_name": u.lastName, "status": "已导出", "link_path": "https://fofa.info/export/" + u.lastName + ".json"}}, "page": map[string]any{"total": 1}}), nil
		}
	}
	u.t.Errorf("unexpected upstream request %s %s", req.Method, req.URL.Path)
	return mockResponse(404, ""), nil
}

func (u *upstream) asset(i int) map[string]any {
	return map[string]any{"host": fmt.Sprintf("https://host-%d.example.com", i), "ip": fmt.Sprintf("192.0.2.%d", i+1), "port": 443, "title": "中文标题"}
}

type headerOnlyBody struct{ t *testing.T }

func (b *headerOnlyBody) Read([]byte) (int, error) {
	b.t.Error("successful CAS response body must not be read")
	return 0, io.EOF
}
func (b *headerOnlyBody) Close() error { return nil }

func recordHooks(records *[]DownloadRecord) Hooks {
	return Hooks{SaveDownload: func(d DownloadRecord) error {
		for i, old := range *records {
			if old.Name == d.Name {
				(*records)[i] = d
				return nil
			}
		}
		*records = append(*records, d)
		return nil
	}}
}

func TestFullCASLoginAndProvider(t *testing.T) {
	for _, manual := range []bool{true, false} {
		t.Run(fmt.Sprint("manual=", manual), func(t *testing.T) {
			u := newUpstream(t)
			c, err := u.client(Config{YesCaptchaKey: "test-captcha-key"})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			token := ""
			if manual {
				token = "one-use-token"
			}
			session, err := c.Login(context.Background(), "test@example.com", "test-password", token, nil)
			if err != nil {
				t.Fatal(err)
			}
			if session.AccessToken != "test-access-token" || session.RefreshToken != "test-refresh-token" || session.UserInfo["key"] != "account-api-key" {
				t.Fatal("incomplete session")
			}
			if u.loginPosts != 1 {
				t.Fatal("CAS token replayed")
			}
			if !manual && (u.captchaCreates != 1 || u.captchaPolls != 2) {
				t.Fatal("provider lifecycle incorrect")
			}
		})
	}
}

func TestLoginRejectsForeignCallback(t *testing.T) {
	u := newUpstream(t)
	u.badCallback = true
	c, _ := u.client(Config{})
	defer c.Close()
	_, err := c.Login(context.Background(), "test@example.com", "test-password", "one-use-token", nil)
	var e *Error
	if !errors.As(err, &e) || e.Code != "invalid_callback" {
		t.Fatal(err)
	}
}

func TestSearch50DirectAnd51DownloadPagination(t *testing.T) {
	for _, size := range []int{50, 51} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			u := newUpstream(t)
			c := u.open(t)
			records := []DownloadRecord{}
			r := SearchRequest{Query: `title="中文"`, Fields: []string{"port", "host"}, Page: 2, Size: size, Full: true}
			result, err := c.Search(context.Background(), r, records, recordHooks(&records))
			if err != nil {
				t.Fatal(err)
			}
			if result.Returned != size || result.Results[0][0] != "443" || result.Results[0][1] != fmt.Sprintf("https://host-%d.example.com", size) {
				t.Fatalf("bad result %+v", result)
			}
			if size == 50 {
				if result.Mode != "direct" || u.creates != 0 || u.searches != 1 {
					t.Fatal("50 must use query")
				}
			} else {
				if result.Mode != "download" || u.creates != 1 || u.searches != 0 || u.lastLimit != 102 {
					t.Fatal("51 must export required prefix")
				}
			}
		})
	}
}

func TestSizeOneUsesMinimumTwoAndCorrectOffset(t *testing.T) {
	u := newUpstream(t)
	c := u.open(t)
	result, err := c.Search(context.Background(), SearchRequest{Query: "x", Fields: []string{"host"}, Page: 2, Size: 1}, nil, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if u.lastSize != 2 || u.lastPage != 1 || result.Returned != 1 || result.Results[0][0] != "https://host-1.example.com" {
		t.Fatalf("%+v", result)
	}
}

func TestDownloadReuseAfterQuotaExhausted(t *testing.T) {
	u := newUpstream(t)
	c := u.open(t)
	records := []DownloadRecord{}
	r := SearchRequest{Query: "x", Fields: []string{"host"}, Size: 51}
	hooks := recordHooks(&records)
	first, err := c.Search(context.Background(), r, nil, hooks)
	if err != nil {
		t.Fatal(err)
	}
	u.mu.Lock()
	u.remaining = 0
	u.queryLimit = u.queries
	u.mu.Unlock()
	second, err := c.Search(context.Background(), r, records, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Reused || second.DownloadID != first.DownloadID || u.creates != 1 || u.searches != 0 {
		t.Fatal("existing download was recreated")
	}
}

func TestDownloadUsesOneQueryAndExactRequestedQuota(t *testing.T) {
	u := newUpstream(t)
	u.queryLimit = 1
	u.remaining = 51
	c := u.open(t)
	records := []DownloadRecord{}
	result, err := c.Search(context.Background(), SearchRequest{Query: "x", Size: 51}, nil, recordHooks(&records))
	if err != nil {
		t.Fatal(err)
	}
	if result.Returned != 51 || result.Total != 51 || u.creates != 1 || u.searches != 0 || u.lastLimit != 51 || u.remaining != 0 || u.queries != 1 {
		t.Fatalf("unexpected download: %+v creates=%d searches=%d remaining=%d queries=%d", result, u.creates, u.searches, u.remaining, u.queries)
	}
}

func TestDownloadReportsActualCountAndReusesExhaustedResults(t *testing.T) {
	for _, total := range []int{0, 17, 68} {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			u := newUpstream(t)
			u.total = total
			c := u.open(t)
			records := []DownloadRecord{}
			hooks := recordHooks(&records)
			request := SearchRequest{Query: "x", Fields: []string{"host"}, Page: 2, Size: 51}
			result, err := c.Search(context.Background(), request, nil, hooks)
			if err != nil {
				t.Fatal(err)
			}
			if result.Total != int64(total) || result.Returned != max(0, total-51) || u.lastLimit != 102 || u.searches != 0 || u.creates != 1 || u.remaining != 3000-total {
				t.Fatal("download count must reflect the exported file, without a probe")
			}
			u.remaining, u.queryLimit = 0, u.queries
			request.Page = 20
			reused, err := c.Search(context.Background(), request, records, hooks)
			if err != nil {
				t.Fatal(err)
			}
			if !reused.Reused || reused.Returned != 0 || reused.Results == nil || reused.Total != int64(total) || u.searches != 0 || u.creates != 1 {
				t.Fatal("exhausted result sets should return an empty page without another download")
			}
		})
	}
}

func TestIncompleteDownloadRetriesOriginalFile(t *testing.T) {
	u := newUpstream(t)
	c := u.open(t)
	incomplete := true
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/export/") && incomplete {
			return mockJSON([]any{u.asset(0)}), nil
		}
		return u.handle(r)
	})
	records := []DownloadRecord{}
	hooks := recordHooks(&records)
	r := SearchRequest{Query: "x", Size: 51}
	_, err := c.Search(context.Background(), r, nil, hooks)
	if err == nil || publicError(err).Code != "download_incomplete" || len(records) != 1 || records[0].Total != 51 {
		t.Fatal("truncated file was accepted", err)
	}
	incomplete = false
	result, err := c.Search(context.Background(), r, records, hooks)
	if err != nil || !result.Reused || result.Returned != 51 || u.creates != 1 || u.searches != 0 {
		t.Fatal("retry should reread the original download", err)
	}
}

func TestDownloadWithoutAmountUsesFileCount(t *testing.T) {
	u := newUpstream(t)
	u.total = 19
	c := u.open(t)
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/m/downloads" {
			return mockData(map[string]any{"downloads": []any{map[string]any{"id": 42, "status": "已导出", "link_path": "https://fofa.info/export/" + u.lastName + ".json"}}}), nil
		}
		return u.handle(r)
	})
	records := []DownloadRecord{}
	result, err := c.Search(context.Background(), SearchRequest{Query: "x", Size: 51}, nil, recordHooks(&records))
	if err != nil || result.Total != 19 || result.Returned != 19 || records[0].Total != 19 || u.creates != 1 || u.searches != 0 {
		t.Fatal("download without amount did not use parsed row count", err)
	}
}

func TestExportReservationStorageFailureStopsPOST(t *testing.T) {
	u := newUpstream(t)
	c := u.open(t)
	_, err := c.Search(context.Background(), SearchRequest{Query: "x", Size: 51}, nil, Hooks{SaveDownload: func(DownloadRecord) error { return errors.New("disk full") }})
	if err == nil || u.creates != 0 {
		t.Fatal("submitted without durable reservation")
	}
}

func TestAmbiguousSubmitResumesByFilenameWithoutNewPOST(t *testing.T) {
	u := newUpstream(t)
	u.ambiguous = true
	c := u.open(t)
	records := []DownloadRecord{}
	hooks := recordHooks(&records)
	r := SearchRequest{Query: "x", Size: 51}
	if _, err := c.Search(context.Background(), r, nil, hooks); err == nil {
		t.Fatal("expected uncertain response failure")
	}
	if len(records) != 1 || records[0].State != "submitting" {
		t.Fatal("reservation missing")
	}
	resumed := u.open(t)
	result, err := resumed.Search(context.Background(), r, records, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reused || result.Returned != 51 || u.creates != 1 || u.searches != 0 {
		t.Fatal("uncertain export replayed")
	}
}

func TestRateLimitRetriesOnlyReadOnlyEndpoints(t *testing.T) {
	u := newUpstream(t)
	u.rateFields = 2
	c := u.open(t)
	if _, err := c.Quota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u.fieldCalls != 3 {
		t.Fatal("read endpoint did not back off")
	}
	u.searchRateLimit = true
	_, err := c.Search(context.Background(), SearchRequest{Query: "x", Size: 2}, nil, Hooks{})
	var e *Error
	if !errors.As(err, &e) || e.Code != "rate_limited" || u.searches != 1 {
		t.Fatalf("charged endpoint replayed: %v %d", err, u.searches)
	}
}

func TestDownloadCDNReceivesNoLoginCredentials(t *testing.T) {
	u := newUpstream(t)
	u.cdn = true
	c := u.open(t)
	records := []DownloadRecord{}
	if _, err := c.Search(context.Background(), SearchRequest{Query: "x", Size: 51}, nil, recordHooks(&records)); err != nil {
		t.Fatal(err)
	}
}
