package backend

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"

type Client struct {
	http                      *http.Client
	cfg                       Config
	home, api, nosec, captcha string
	key                       *rsa.PrivateKey
	session                   Session
	profile                   map[string]any
	pollInterval              time.Duration
	rateMu                    sync.Mutex
	lastAPI                   time.Time
	apiInterval               time.Duration
	rateRetryBase             time.Duration
}

func NewClient(cfg Config) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout: 60 * time.Second, MaxIdleConns: 8, MaxIdleConnsPerHost: 4,
		ForceAttemptHTTP2: true,
	}
	if cfg.ProxyURL != "" {
		u, _ := url.Parse(cfg.ProxyURL)
		transport.Proxy = http.ProxyURL(u)
	}
	jar, _ := cookiejar.New(nil)
	captcha := "https://api.yescaptcha.com"
	if cfg.YesCaptchaEndpoint == "domestic" {
		captcha = "https://cn.yescaptcha.com"
	}
	return &Client{
		http: &http.Client{Transport: transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cfg:  cfg, home: "https://fofa.info", api: "https://api.fofa.info/v1", nosec: "https://i.nosec.org", captcha: captcha,
		pollInterval: 3 * time.Second, apiInterval: time.Second, rateRetryBase: 3 * time.Second,
	}, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) request(ctx context.Context, method, target string, body []byte, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, NewError(500, "invalid_request", "无法构造上游请求")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	for name, values := range headers {
		req.Header[name] = values
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, networkError(ctx, err)
	}
	return resp, nil
}

func networkError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Status: 504, Code: "upstream_timeout", Message: "FOFA 上游请求超时；下载请求可按原参数恢复", Retryable: true}
	}
	return &Error{Status: 502, Code: "upstream_network", Message: "无法连接上游服务，请检查网络或代理设置", Retryable: true}
}

func readBody(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, &Error{Status: 502, Code: "upstream_body", Message: "上游响应未完整读取", Retryable: true}
	}
	if int64(len(body)) > limit {
		return nil, NewError(502, "response_too_large", "上游响应超过大小限制，请缩小 size 或减少 fields")
	}
	return body, nil
}

func decodeJSON(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("extra JSON data")
	}
	return nil
}

func responseMessage(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")
	runes := []rune(text)
	if len(runes) > 300 {
		text = string(runes[:300])
	}
	return text
}

func (c *Client) businessError(status int, body map[string]any) error {
	code := integerValue(body["code"])
	message, _ := body["message"].(string)
	if message == "" {
		message, _ = body["errmsg"].(string)
	}
	message = responseMessage(message)
	if status == 401 || (code != nil && (*code == 401 || *code == -701)) || strings.Contains(message, "账号未登录") || strings.Contains(message, "登录已失效") {
		return NewError(401, "session_expired", "FOFA 登录态已失效，请重新登录")
	}
	if status == 429 || (code != nil && *code == 45012) {
		return &Error{Status: 429, Code: "rate_limited", Message: "FOFA 请求频率过高，请稍后重试", Retryable: true}
	}
	if status >= 400 || code == nil || *code != 0 || body["error"] == true {
		if message == "" {
			message = fmt.Sprintf("上游返回 HTTP %d 或无效的业务响应", status)
		}
		return NewError(502, "upstream_rejected", message)
	}
	return nil
}

func (c *Client) apiCall(ctx context.Context, method, path string, params map[string]any) (any, error) {
	readOnly := method == http.MethodGet && (path == "/m/downloads/fields" || path == "/m/data_usage/month" || path == "/m/profile" || path == "/m/downloads")
	for attempt := 0; ; attempt++ {
		value, err := c.apiCallOnce(ctx, method, path, params)
		var upstream *Error
		if !readOnly || !errors.As(err, &upstream) || upstream.Code != "rate_limited" || attempt >= 3 {
			return value, err
		}
		if err := sleep(ctx, c.rateRetryBase*time.Duration(1<<attempt)); err != nil {
			return nil, err
		}
	}
}

func (c *Client) paceAPI(ctx context.Context) error {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if delay := c.apiInterval - time.Since(c.lastAPI); delay > 0 {
		if err := sleep(ctx, delay); err != nil {
			return err
		}
	}
	c.lastAPI = time.Now()
	return ctx.Err()
}

func (c *Client) apiCallOnce(ctx context.Context, method, path string, params map[string]any) (any, error) {
	if c.key == nil || c.session.AccessToken == "" {
		return nil, NewError(401, "not_logged_in", "请先登录 FOFA 账号")
	}
	if err := c.paceAPI(ctx); err != nil {
		return nil, err
	}
	values := make(map[string]any, len(params)+2)
	for k, v := range params {
		values[k] = v
	}
	values["ts"], values["lang"] = time.Now().UnixMilli(), "zh-CN"
	s, err := signed(values, c.key)
	if err != nil {
		return nil, err
	}
	target := c.api + path
	var payload []byte
	if method == http.MethodGet {
		q := url.Values{}
		for k, v := range s {
			q.Set(k, jsString(v))
		}
		target += "?" + q.Encode()
	} else {
		payload, err = json.Marshal(s)
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.request(ctx, method, target, payload, http.Header{
		"Authorization": {c.session.AccessToken}, "Origin": {c.home}, "Referer": {c.home + "/"},
		"Accept": {"application/json"}, "Content-Type": {"application/json"},
	})
	if err != nil {
		return nil, err
	}
	raw, err := readBody(resp, MaxFileBytes)
	if err != nil {
		return nil, err
	}
	var envelope map[string]any
	if decodeJSON(raw, &envelope) != nil {
		return nil, NewError(502, "upstream_not_json", "FOFA 未返回 JSON，请检查网络或上游验证页面")
	}
	if err := c.businessError(resp.StatusCode, envelope); err != nil {
		return nil, err
	}
	return envelope["data"], nil
}

func (c *Client) Open(ctx context.Context, session Session) error {
	if session.AccessToken == "" {
		return NewError(401, "not_logged_in", "请先登录 FOFA 账号")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, c.home+"/", nil, http.Header{"Referer": {c.home + "/"}})
	if err != nil {
		return err
	}
	body, err := readBody(resp, 8<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return NewError(502, "homepage_unavailable", fmt.Sprintf("FOFA 首页返回 HTTP %d", resp.StatusCode))
	}
	c.key, err = deriveKey(string(body))
	if err != nil {
		return err
	}
	c.session = session
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
