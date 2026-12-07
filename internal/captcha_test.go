package backend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestYesCaptchaHTTPUsesFixedSoftID(t *testing.T) {
	for _, endpoint := range []string{"international", "domestic"} {
		t.Run(endpoint, func(t *testing.T) {
			var creates, polls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&payload) != nil || payload["clientKey"] != "own-yescaptcha-key" {
					t.Error("invalid YesCaptcha request")
				}
				switch r.URL.Path {
				case "/createTask":
					creates.Add(1)
					if payload["softID"] != float64(62709) {
						t.Errorf("softID must be the JSON number 62709, got %v", payload["softID"])
					}
					want := map[string]any{"type": "TurnstileTaskProxyless", "websiteURL": "https://i.nosec.org/login?locale=zh-CN", "websiteKey": "site-key", "pageAction": "login"}
					if !reflect.DeepEqual(payload["task"], want) {
						t.Error("incorrect Turnstile task")
					}
					writeJSON(w, 200, map[string]any{"errorId": 0, "taskId": 123})
				case "/getTaskResult":
					polls.Add(1)
					if payload["taskId"] != float64(123) {
						t.Error("incorrect task polling request")
					}
					writeJSON(w, 200, map[string]any{"errorId": 0, "status": "ready", "solution": map[string]any{"token": "one-use-token"}})
				default:
					t.Error("unexpected YesCaptcha endpoint")
					http.NotFound(w, r)
				}
			}))
			defer provider.Close()
			client, err := NewClient(Config{YesCaptchaKey: "own-yescaptcha-key", YesCaptchaEndpoint: endpoint})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			client.captcha, client.pollInterval = provider.URL, time.Millisecond
			token, err := client.solveCaptcha(context.Background(), "https://i.nosec.org/login?locale=zh-CN", loginPage{SiteKey: "site-key", Action: "login"})
			if err != nil || token != "one-use-token" || creates.Load() != 1 || polls.Load() != 1 {
				t.Fatalf("YesCaptcha request failed: %v", err)
			}
		})
	}
}

func TestCustomCaptchaHTTPCompletesCASLogin(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		loginURL, err := url.Parse(r.URL.Query().Get("url"))
		if err != nil || loginURL.Host != "i.nosec.org" || loginURL.Path != "/login" || loginURL.Query().Get("service") != "https://fofa.info/f_login" {
			t.Error("login URL was not encoded correctly")
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer own-api-key" || r.Header.Get("X-Site-Key") != "site-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("configured method/headers were not applied")
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("FOFA login cookies leaked to custom captcha API")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["website"] != loginURL.String() || body["key"] != "site-key" || object(body["task"])["action"] != "login" {
			t.Error("request body variables were not expanded")
		}
		writeJSON(w, 200, map[string]any{"data": []any{map[string]any{"token": "one-use-token"}}})
	}))
	defer provider.Close()
	u := newUpstream(t)
	client, err := u.client(Config{
		CaptchaProvider: "custom",
		CaptchaAPI: CaptchaAPIConfig{
			URL: provider.URL + "/token?url={{website_url}}", Method: "POST", ResponseField: "$.data[0].token",
			Headers: map[string]string{"Authorization": "Bearer own-api-key", "X-Site-Key": "{{website_key}}"},
			Body:    `{"website":"{{website_url}}","key":"{{website_key}}","task":{"action":"{{page_action}}"}}`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	realTransport := http.DefaultTransport.(*http.Transport).Clone()
	defer realTransport.CloseIdleConnections()
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.String(), provider.URL+"/") {
			return realTransport.RoundTrip(r)
		}
		return u.handle(r)
	})
	providerURL, _ := url.Parse(provider.URL)
	client.http.Jar.SetCookies(providerURL, []*http.Cookie{{Name: "fofa_session", Value: "must-not-leak", Path: "/"}})
	session, err := client.Login(context.Background(), "test@example.com", "test-password", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if session.AccessToken != "test-access-token" || session.RefreshToken != "test-refresh-token" || calls.Load() != 1 || u.loginPosts != 1 || u.captchaCreates != 0 {
		t.Fatal("custom captcha login did not complete exactly once")
	}
	if _, err = client.Login(context.Background(), "test@example.com", "test-password", "one-use-token", nil); err != nil || calls.Load() != 1 || u.loginPosts != 2 {
		t.Fatal("manual token should skip the configured provider", err)
	}
}

func TestCustomCaptchaHTTPFormatsAndMethods(t *testing.T) {
	page := loginPage{SiteKey: `key"&中文`, Action: "login&form"}
	loginURL := "https://i.nosec.org/login?locale=zh-CN&service=https%3A%2F%2Ffofa.info"
	for _, scenario := range []struct {
		method, contentType, body, response, field string
	}{
		{"GET", "", "", "  plain-token\n", ""},
		{"POST", "application/json", `{"key":"{{website_key}}","nested":["{{page_action}}"]}`, `{"data":{"token":"json-token"}}`, "data.token"},
		{"PUT", "application/x-www-form-urlencoded", "url={{website_url}}&key={{website_key}}", `{"items":[{"value":"form-token"}]}`, "items[0].value"},
		{"PATCH", "text/plain", "{{page_action}}", `"json-string-token"`, "$"},
		{"DELETE", "", "", `{"token":"delete-token"}`, "token"},
	} {
		t.Run(scenario.method, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != scenario.method {
					t.Error("request method changed")
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				switch scenario.contentType {
				case "application/json":
					var body map[string]any
					if json.Unmarshal(raw, &body) != nil || body["key"] != page.SiteKey || !reflect.DeepEqual(body["nested"], []any{page.Action}) {
						t.Error("JSON variables were not escaped safely")
					}
				case "application/x-www-form-urlencoded":
					body, err := url.ParseQuery(string(raw))
					if err != nil || body.Get("key") != page.SiteKey || body.Get("url") != loginURL {
						t.Error("form variables were not escaped safely")
					}
				case "text/plain":
					if string(raw) != page.Action {
						t.Error("text body changed")
					}
				default:
					if len(raw) != 0 {
						t.Error("body was added to an empty request")
					}
				}
				io.WriteString(w, scenario.response)
			}))
			defer provider.Close()
			cfg := CaptchaAPIConfig{URL: provider.URL, Method: scenario.method, Body: scenario.body, ResponseField: scenario.field, Headers: map[string]string{}}
			if scenario.contentType != "" {
				cfg.Headers["Content-Type"] = scenario.contentType
			}
			client, err := NewClient(Config{CaptchaProvider: "custom", CaptchaAPI: cfg})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			token, err := client.customCaptcha(context.Background(), loginURL, page)
			if err != nil || !strings.HasSuffix(token, "-token") {
				t.Fatal("failed to read provider token", err)
			}
		})
	}
}

func TestCustomCaptchaHTTPRejectsFailuresWithoutLoginOrRetry(t *testing.T) {
	for _, scenario := range []struct {
		name, body, code string
		status           int
	}{
		{"HTTP failure", `{"data":{"token":"unused"}}`, "captcha_api_http", 503},
		{"redirect", "", "captcha_api_http", 307},
		{"non-JSON", "not-json", "captcha_api_response", 200},
		{"missing field", `{"other":"token"}`, "captcha_api_token", 200},
		{"wrong type", `{"data":{"token":42}}`, "captcha_api_token", 200},
		{"oversized response", strings.Repeat("x", (1<<20)+1), "captcha_api_response", 200},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/must-not-follow")
				w.WriteHeader(scenario.status)
				io.WriteString(w, scenario.body)
			}))
			defer provider.Close()
			u := newUpstream(t)
			client, err := u.client(Config{CaptchaProvider: "custom", CaptchaAPI: CaptchaAPIConfig{URL: provider.URL, ResponseField: "data.token"}})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			realTransport := http.DefaultTransport.(*http.Transport).Clone()
			defer realTransport.CloseIdleConnections()
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme == "http" {
					return realTransport.RoundTrip(r)
				}
				return u.handle(r)
			})
			_, err = client.Login(context.Background(), "test@example.com", "test-password", "", nil)
			if err == nil || publicError(err).Code != scenario.code || calls.Load() != 1 || u.loginPosts != 0 || u.captchaCreates != 0 {
				t.Fatal("provider error should stop login without retry", err)
			}
		})
	}
}

func TestCustomCaptchaHTTPTimeout(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer provider.Close()
	client, err := NewClient(Config{CaptchaProvider: "custom", CaptchaAPI: CaptchaAPIConfig{URL: provider.URL, TimeoutSeconds: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	started := time.Now()
	_, err = client.customCaptcha(context.Background(), "https://i.nosec.org/login", loginPage{})
	if err == nil || publicError(err).Code != "captcha_api_network" || time.Since(started) > 3*time.Second {
		t.Fatal("configured provider timeout was not applied", err)
	}
}

func TestCaptchaSettingsHTTPValidationAndPersistence(t *testing.T) {
	s, _ := testServer(t)
	initial := responseObject(t, callTest(t, s, "GET", "/api/admin/settings", nil))
	if initial["captcha_provider"] != "yescaptcha" || initial["captcha_configured"] != false {
		t.Fatal("incorrect provider defaults")
	}
	for _, cfg := range []map[string]any{
		{"url": ""}, {"url": "file:///token"}, {"url": "https://user:pass@example.com"},
		{"url": "http://localhost", "method": "CONNECT"},
		{"url": "http://localhost", "headers": map[string]string{"X-Key": "x\r\ny"}},
		{"url": "http://localhost", "headers": map[string]any{"X-Key": 123}},
		{"url": "http://localhost", "response_field": "data[].token"},
		{"url": "http://localhost", "body": "invalid JSON"},
		{"url": "http://localhost", "timeout_seconds": 121},
	} {
		response := callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"captcha_provider": "custom", "captcha_api": cfg})
		if response.Code != 400 || s.store.Snapshot().Settings.CaptchaProvider != "yescaptcha" {
			t.Fatal("invalid captcha settings were saved", response.Body.String())
		}
	}
	cfg := CaptchaAPIConfig{URL: "http://127.0.0.1:9123/token", Method: "POST", ResponseField: "data.token", Headers: map[string]string{"Authorization": "Bearer own-provider-secret"}, Body: `{"url":"{{website_url}}"}`, TimeoutSeconds: 25}
	response := callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"captcha_provider": "custom", "captcha_api": cfg, "yescaptcha_key": "retained-key"})
	if response.Code != 200 || responseObject(t, response)["captcha_configured"] != true {
		t.Fatal(response.Body.String())
	}
	var provider, raw string
	if err := s.store.db.QueryRow("SELECT provider,api FROM captcha_settings WHERE id=1").Scan(&provider, &raw); err != nil {
		t.Fatal(err)
	}
	var stored CaptchaAPIConfig
	if provider != "custom" || json.Unmarshal([]byte(raw), &stored) != nil || !reflect.DeepEqual(stored, cfg) {
		t.Fatal("provider settings were not persisted completely")
	}
	response = callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"captcha_provider": "yescaptcha"})
	if response.Code != 200 || !reflect.DeepEqual(s.store.Snapshot().Settings.CaptchaAPI, cfg) || responseObject(t, response)["yescaptcha_key"] != "retained-key" {
		t.Fatal("switching provider lost saved configuration")
	}
}
