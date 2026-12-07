package backend

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	tagPattern  = regexp.MustCompile(`(?is)<(?:input|meta|div)\b[^>]*>`)
	attrPattern = regexp.MustCompile(`([\w:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

type loginPage struct{ CSRF, LT, SiteKey, Action string }

func parseLoginPage(source string) loginPage {
	var page loginPage
	for _, tag := range tagPattern.FindAllString(source, -1) {
		attrs := map[string]string{}
		for _, a := range attrPattern.FindAllStringSubmatch(tag, -1) {
			value := a[2]
			if value == "" {
				value = a[3]
			}
			attrs[strings.ToLower(a[1])] = html.UnescapeString(value)
		}
		switch attrs["name"] {
		case "authenticity_token":
			page.CSRF = attrs["value"]
		case "csrf-token":
			if page.CSRF == "" {
				page.CSRF = attrs["content"]
			}
		case "lt":
			page.LT = attrs["value"]
		}
		if attrs["data-sitekey"] != "" {
			page.SiteKey, page.Action = attrs["data-sitekey"], attrs["data-action"]
		}
	}
	return page
}

// Login submits each Turnstile token exactly once. A failed login requires a new
// call (and a new challenge); passwords, tickets and tokens never enter errors.
func (c *Client) Login(ctx context.Context, email, password, token string, progress func(string, string)) (Session, error) {
	var empty Session
	if email == "" || password == "" {
		return empty, NewError(400, "credentials_required", "账号和密码必填")
	}
	if token == "" && !c.cfg.captchaConfigured() {
		return empty, NewError(400, "captcha_required", "请配置验证码服务，或为本次登录提供验证码 Token")
	}
	notify := func(stage, text string) {
		if progress != nil {
			progress(stage, text)
		}
	}
	callback := c.home + "/f_login"
	loginURL := c.nosec + "/login?" + url.Values{"locale": {"zh-CN"}, "service": {callback}}.Encode()
	nosecURL, _ := url.Parse(c.nosec)
	c.http.Jar.SetCookies(nosecURL, []*http.Cookie{{Name: "fofa_service", Value: "1", Path: "/"}})
	notify("login_page", "正在读取 FOFA 登录页")
	pageCtx, cancelPage := context.WithTimeout(ctx, 30*time.Second)
	resp, err := c.request(pageCtx, http.MethodGet, loginURL, nil, http.Header{"Referer": {c.home + "/"}})
	if err != nil {
		cancelPage()
		return empty, err
	}
	raw, err := readBody(resp, 2<<20)
	cancelPage()
	if err != nil {
		return empty, err
	}
	if resp.StatusCode != 200 {
		return empty, NewError(502, "login_page_unavailable", "FOFA 登录页不可用")
	}
	page := parseLoginPage(string(raw))
	if page.CSRF == "" || page.LT == "" || page.SiteKey == "" {
		return empty, NewError(502, "login_page_changed", "登录页缺少 CSRF、lt 或 Turnstile 配置")
	}
	if token == "" {
		notify("captcha", "正在等待登录验证码")
		if c.cfg.CaptchaProvider == "custom" {
			token, err = c.customCaptcha(ctx, loginURL, page)
		} else {
			token, err = c.solveCaptcha(ctx, loginURL, page)
		}
		if err != nil {
			return empty, err
		}
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	notify("cas", "正在提交账号登录")
	form := url.Values{
		"utf8": {"✓"}, "authenticity_token": {page.CSRF}, "lt": {page.LT}, "service": {callback},
		"locale": {"zh-CN"}, "username": {email}, "password": {password},
		"cf-turnstile-response": {token}, "rememberMe": {"1"}, "button": {""}, "fofa_service": {"1"},
	}
	casCtx, cancelCAS := context.WithTimeout(ctx, 60*time.Second)
	resp, err = c.request(casCtx, http.MethodPost, c.nosec+"/login", []byte(form.Encode()), http.Header{
		"Content-Type": {"application/x-www-form-urlencoded"}, "Origin": {c.nosec}, "Referer": {loginURL},
	})
	if err != nil {
		cancelCAS()
		return empty, err
	}
	if resp.StatusCode != 302 && resp.StatusCode != 303 {
		// Read only failure pages. A successful CAS response may never finish its body.
		body, _ := readBody(resp, 1<<20)
		cancelCAS()
		if strings.Contains(string(body), "验证码错误") || strings.Contains(string(body), "验证码已过期") {
			return empty, NewError(401, "captcha_rejected", "验证码已过期或未被接受，请使用新验证码重新登录")
		}
		return empty, NewError(401, "login_rejected", "FOFA 未接受登录，请检查账号、密码、激活状态或验证码")
	}
	location := resp.Header.Get("Location")
	resp.Body.Close()
	cancelCAS()
	base, _ := url.Parse(c.nosec)
	parsed, err := url.Parse(location)
	if err != nil {
		return empty, NewError(502, "invalid_callback", "FOFA 登录回调无效")
	}
	target := base.ResolveReference(parsed)
	expected, _ := url.Parse(callback)
	tickets := target.Query()["ticket"]
	if target.Scheme != expected.Scheme || target.Host != expected.Host || target.Path != expected.Path || target.User != nil || target.Fragment != "" || len(tickets) != 1 || tickets[0] == "" || len(tickets[0]) > 4096 || strings.ContainsAny(tickets[0], "\r\n\x00 ") {
		return empty, NewError(502, "invalid_callback", "FOFA 返回了非预期的登录回调或 ticket")
	}
	notify("callback", "正在完成登录回调")
	cbCtx, cancelCallback := context.WithTimeout(ctx, 30*time.Second)
	resp, err = c.request(cbCtx, http.MethodGet, target.String(), nil, http.Header{"Referer": {c.nosec + "/"}})
	if err != nil {
		cancelCallback()
		return empty, err
	}
	resp.Body.Close()
	cancelCallback()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return empty, NewError(502, "callback_failed", "FOFA 登录回调失败")
	}
	notify("token", "正在获取 FOFA Web 登录态")
	tokenURL := c.api + "/users/login?" + url.Values{"logurl": {callback}, "ticket": {tickets[0]}}.Encode()
	tokenCtx, cancelToken := context.WithTimeout(ctx, 30*time.Second)
	defer cancelToken()
	resp, err = c.request(tokenCtx, http.MethodGet, tokenURL, nil, http.Header{"Origin": {c.home}, "Referer": {c.home + "/"}, "Accept": {"application/json"}})
	if err != nil {
		return empty, err
	}
	raw, err = readBody(resp, 1<<20)
	if err != nil {
		return empty, err
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			AccessToken  string         `json:"access_token"`
			RefreshToken string         `json:"refresh_token"`
			UserInfo     map[string]any `json:"user_info"`
		} `json:"data"`
	}
	if decodeJSON(raw, &body) != nil || resp.StatusCode != 200 || body.Code != 0 || body.Data.AccessToken == "" || body.Data.RefreshToken == "" {
		return empty, NewError(401, "token_exchange_failed", "登录未能换取有效的 Web token，请重新登录")
	}
	return Session{AccessToken: body.Data.AccessToken, RefreshToken: body.Data.RefreshToken, UserInfo: body.Data.UserInfo, LoginAt: time.Now().UTC()}, nil
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func text(v any) string           { s, _ := v.(string); return s }

func (c *Client) captchaCall(ctx context.Context, path string, payload map[string]any) (map[string]any, error) {
	payload["clientKey"] = c.cfg.YesCaptchaKey
	b, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.request(ctx, http.MethodPost, c.captcha+path, b, http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}})
	if err != nil {
		return nil, err
	}
	raw, err := readBody(resp, 1<<20)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if decodeJSON(raw, &result) != nil {
		return nil, NewError(502, "captcha_response_invalid", "验证码服务未返回有效 JSON")
	}
	code := integerValue(result["errorId"])
	if resp.StatusCode != 200 || (code != nil && *code != 0) {
		detail := text(result["errorDescription"])
		if detail == "" {
			detail = "验证码服务请求失败"
		}
		return nil, NewError(502, "captcha_failed", responseMessage(detail))
	}
	return result, nil
}

func (c *Client) solveCaptcha(ctx context.Context, loginURL string, page loginPage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	task := map[string]any{"type": "TurnstileTaskProxyless", "websiteURL": loginURL, "websiteKey": page.SiteKey}
	if page.Action != "" {
		task["pageAction"] = page.Action
	}
	created, err := c.captchaCall(ctx, "/createTask", map[string]any{"softID": 62709, "task": task})
	if err != nil {
		return "", err
	}
	id := created["taskId"]
	if id == nil {
		id = created["task_id"]
	}
	if id == nil {
		id = object(created["data"])["taskId"]
	}
	if id == nil || jsString(id) == "" {
		return "", NewError(502, "captcha_task_missing", "验证码服务未返回任务编号")
	}
	for {
		if err := sleep(ctx, c.pollInterval); err != nil {
			return "", err
		}
		result, err := c.captchaCall(ctx, "/getTaskResult", map[string]any{"taskId": id})
		if err != nil {
			return "", err
		}
		r := object(result["result"])
		response := object(r["response"])
		for _, value := range []any{object(result["solution"])["token"], object(result["solution"])["gRecaptchaResponse"], response["token"], response["value"], r["token"], r["response"], result["token"], object(object(result["data"])["solution"])["token"]} {
			if token := strings.TrimSpace(text(value)); token != "" {
				return token, nil
			}
		}
		status := strings.ToLower(text(result["status"]))
		if status == "ready" || status == "failed" || status == "error" || status == "failure" {
			return "", NewError(502, "captcha_failed", "验证码任务结束但未返回有效 token")
		}
	}
}
