package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type CaptchaAPIConfig struct {
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	ResponseField  string            `json:"response_field"`
	Headers        map[string]string `json:"headers"`
	Body           string            `json:"body"`
	TimeoutSeconds int               `json:"timeout_seconds"`
}

var headerNamePattern = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
var arrayIndexPattern = regexp.MustCompile(`\[([0-9]+)\]`)

func (cfg Config) captchaConfigured() bool {
	if cfg.CaptchaProvider == "custom" {
		return cfg.CaptchaAPI.URL != ""
	}
	return cfg.YesCaptchaKey != ""
}

func (cfg *CaptchaAPIConfig) validate(required bool) error {
	cfg.URL, cfg.Method, cfg.ResponseField = strings.TrimSpace(cfg.URL), strings.ToUpper(strings.TrimSpace(cfg.Method)), strings.TrimSpace(cfg.ResponseField)
	if cfg.Method == "" {
		cfg.Method = "POST"
	}
	if cfg.TimeoutSeconds == 0 {
		cfg.TimeoutSeconds = 60
	}
	if cfg.Headers == nil {
		cfg.Headers = map[string]string{}
	}
	invalid := func(message string) error { return NewError(400, "invalid_settings", message) }
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, cfg.Method) {
		return invalid("验证码 API 请求方法不受支持")
	}
	if cfg.TimeoutSeconds < 1 || cfg.TimeoutSeconds > 120 {
		return invalid("验证码 API 超时须为 1–120 秒")
	}
	if len(cfg.Body) > 64<<10 || len(cfg.Headers) > 32 || len(cfg.ResponseField) > 256 {
		return invalid("验证码 API 配置过长")
	}
	for name, value := range cfg.Headers {
		if !headerNamePattern.MatchString(name) || len(value) > 8192 || strings.ContainsAny(value, "\r\n\x00") {
			return invalid("验证码 API 请求头无效")
		}
	}
	if cfg.URL == "" && !required {
		return nil
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || !slices.Contains([]string{"http", "https"}, u.Scheme) || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(u.Host, "{}") || len(cfg.URL) > 8192 {
		return invalid("验证码 API 地址须为有效的 HTTP 或 HTTPS URL")
	}
	if _, err = responsePath(cfg.ResponseField); err != nil {
		return invalid("验证码响应字段格式无效，可使用 data.token 或 data[0].token")
	}
	contentType := "application/json"
	for name, value := range cfg.Headers {
		if strings.EqualFold(name, "Content-Type") {
			contentType = value
		}
	}
	if cfg.Body != "" && strings.Contains(strings.ToLower(contentType), "json") && !json.Valid([]byte(cfg.Body)) {
		return invalid("验证码 API 请求体必须是有效 JSON，其他格式请设置相应 Content-Type")
	}
	return nil
}

func responsePath(field string) ([]string, error) {
	if field == "" || field == "$" {
		return nil, nil
	}
	field = strings.TrimPrefix(field, "$.")
	field = arrayIndexPattern.ReplaceAllString(field, ".$1")
	parts := strings.Split(field, ".")
	if len(parts) > 32 {
		return nil, fmt.Errorf("response path is too deep")
	}
	for _, part := range parts {
		if part == "" || strings.ContainsAny(part, "[]\r\n") {
			return nil, fmt.Errorf("invalid response path")
		}
	}
	return parts, nil
}

func captchaResponseToken(raw []byte, field string) (string, error) {
	parts, err := responsePath(field)
	if err != nil {
		return "", NewError(400, "invalid_settings", "验证码响应字段格式无效")
	}
	var value any
	if err = decodeJSON(raw, &value); err != nil {
		if len(parts) != 0 {
			return "", NewError(502, "captcha_api_response", "验证码 API 未返回 JSON")
		}
		value = string(raw)
	}
	for _, part := range parts {
		switch node := value.(type) {
		case map[string]any:
			value = node[part]
		case []any:
			index, parseErr := strconv.Atoi(part)
			if parseErr != nil || index < 0 || index >= len(node) {
				value = nil
			} else {
				value = node[index]
			}
		default:
			value = nil
		}
	}
	token, ok := value.(string)
	token = strings.TrimSpace(token)
	if !ok || token == "" || len(token) > 16384 || strings.ContainsAny(token, "\r\n\x00 \t") {
		return "", NewError(502, "captcha_api_token", "验证码 API 响应中没有有效 Token，请检查响应字段")
	}
	return token, nil
}

func (c *Client) customCaptcha(ctx context.Context, loginURL string, page loginPage) (string, error) {
	cfg := c.cfg.CaptchaAPI
	values := map[string]string{"website_url": loginURL, "website_key": page.SiteKey, "page_action": page.Action}
	replace := func(value string, encode func(string) string) string {
		for key, replacement := range values {
			value = strings.ReplaceAll(value, "{{"+key+"}}", encode(replacement))
		}
		return value
	}
	plain := func(value string) string { return value }
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	headers := http.Header{}
	for key, value := range cfg.Headers {
		headers.Set(key, replace(value, plain))
	}
	if headers.Get("Content-Type") == "" && cfg.Body != "" {
		headers.Set("Content-Type", "application/json")
	}
	body := []byte(cfg.Body)
	if len(body) > 0 && strings.Contains(strings.ToLower(headers.Get("Content-Type")), "json") {
		var parsed any
		if decodeJSON(body, &parsed) != nil {
			return "", NewError(400, "invalid_settings", "验证码 API 请求体不是有效 JSON")
		}
		var expand func(any) any
		expand = func(v any) any {
			switch item := v.(type) {
			case string:
				return replace(item, plain)
			case map[string]any:
				for key, value := range item {
					item[key] = expand(value)
				}
			case []any:
				for index, value := range item {
					item[index] = expand(value)
				}
			}
			return v
		}
		body, _ = json.Marshal(expand(parsed))
	} else {
		encode := plain
		if strings.Contains(strings.ToLower(headers.Get("Content-Type")), "application/x-www-form-urlencoded") {
			encode = url.QueryEscape
		}
		body = []byte(replace(cfg.Body, encode))
	}
	req, err := http.NewRequestWithContext(ctx, cfg.Method, replace(cfg.URL, url.QueryEscape), bytes.NewReader(body))
	if err != nil {
		return "", NewError(400, "invalid_settings", "无法构造验证码 API 请求")
	}
	req.Header = headers
	if host := headers.Get("Host"); host != "" {
		req.Host = host
		req.Header.Del("Host")
	}
	client := *c.http
	client.Jar = nil
	resp, err := client.Do(req)
	if err != nil {
		return "", NewError(502, "captcha_api_network", "验证码 API 请求失败或超时")
	}
	raw, err := readBody(resp, 1<<20)
	if err != nil {
		return "", NewError(502, "captcha_api_response", "验证码 API 响应读取失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", NewError(502, "captcha_api_http", fmt.Sprintf("验证码 API 返回 HTTP %d", resp.StatusCode))
	}
	return captchaResponseToken(raw, cfg.ResponseField)
}
