// Package backend implements the FOFA panel and authenticated website protocol.
// It does not use the paid official API or contact hosts returned by searches.
package backend

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	DefaultTaskConcurrency = 5
	DefaultQuerySize       = 50
	DefaultQueryThreshold  = 50
	DefaultMaxPageSize     = 3000
	MaxFileBytes           = 32 << 20
	appID                  = "9e9fb94330d97833acfbc041ee1a76793f1bc691"
	aesPassphrase          = "fofa-v5-secure-2025"
)

var DefaultFields = []string{"host", "ip", "port", "title", "domain", "country", "city", "protocol"}

// Error separates a safe, actionable message from potentially secret request URLs.
type Error struct {
	Status    int    `json:"http_status"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (e *Error) Error() string { return e.Message }

func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

type Config struct {
	MaxConcurrentTasks int              `json:"max_concurrent_tasks"`
	QueryThreshold     int              `json:"query_threshold"`
	MaxPageSize        int              `json:"max_page_size"`
	SameOriginOnly     bool             `json:"same_origin_only"`
	CaptchaProvider    string           `json:"captcha_provider"`
	CaptchaAPI         CaptchaAPIConfig `json:"captcha_api"`
	YesCaptchaKey      string           `json:"yescaptcha_key"`
	YesCaptchaEndpoint string           `json:"yescaptcha_endpoint"`
	ProxyURL           string           `json:"proxy_url"`
	DownloadOrigins    []string         `json:"download_origins"`
}

func (c *Config) Validate() error {
	if c.QueryThreshold == 0 {
		c.QueryThreshold = DefaultQueryThreshold
	}
	if c.MaxPageSize == 0 {
		c.MaxPageSize = DefaultMaxPageSize
	}
	if c.QueryThreshold < 1 || c.MaxPageSize < 1 {
		return NewError(400, "invalid_settings", "直接查询阈值和每页条数上限须为正整数")
	}
	if c.MaxConcurrentTasks < 0 || int64(c.MaxConcurrentTasks) > maxTokenLimit {
		return NewError(400, "invalid_settings", "并发任务上限须为非负整数，0 表示不限制")
	}
	if c.CaptchaProvider == "" {
		c.CaptchaProvider = "yescaptcha"
	}
	if c.CaptchaProvider != "yescaptcha" && c.CaptchaProvider != "custom" {
		return NewError(400, "invalid_settings", "请选择 YesCaptcha 或自定义验证码 API")
	}
	if err := c.CaptchaAPI.validate(c.CaptchaProvider == "custom"); err != nil {
		return err
	}
	if c.YesCaptchaEndpoint == "" {
		c.YesCaptchaEndpoint = "international"
	}
	if c.YesCaptchaEndpoint != "international" && c.YesCaptchaEndpoint != "domestic" {
		return NewError(400, "invalid_settings", "yescaptcha_endpoint 必须是 international 或 domestic")
	}
	if c.ProxyURL != "" {
		u, err := url.Parse(c.ProxyURL)
		if err != nil || u.Hostname() == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return NewError(400, "invalid_settings", "proxy_url 必须是有效的 HTTP、HTTPS 或 SOCKS5 代理地址")
		}
	}
	if len(c.DownloadOrigins) > 16 {
		return NewError(400, "invalid_settings", "最多配置 16 个下载 origin")
	}
	for i, origin := range c.DownloadOrigins {
		u, err := url.Parse(strings.TrimRight(strings.TrimSpace(origin), "/"))
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
			return NewError(400, "invalid_settings", "下载 origin 必须是完整 HTTPS origin，例如 https://static.fofa.info")
		}
		c.DownloadOrigins[i] = strings.ToLower(u.Scheme + "://" + u.Host)
	}
	return nil
}

type Session struct {
	AccessToken  string         `json:"access_token"`
	RefreshToken string         `json:"refresh_token"`
	UserInfo     map[string]any `json:"user_info"`
	LoginAt      time.Time      `json:"login_at"`
}

type DownloadField struct {
	Field    string `json:"field"`
	HavePerm *bool  `json:"have_perm"`
}

type Quota struct {
	FreeNum   int64             `json:"free_num"`
	Available int64             `json:"available"`
	Usage     map[string]*int64 `json:"usage"`
	Limits    map[string]*int64 `json:"limits"`
	Remaining map[string]*int64 `json:"remaining"`
	Fields    []DownloadField   `json:"fields"`
	CheckedAt time.Time         `json:"checked_at"`
}

func (q Quota) RequireQueries() error {
	for _, name := range []string{"web_query", "query"} {
		if n := q.Remaining[name]; n != nil && *n == 0 {
			return NewError(402, "quota_exhausted", "账号本月 Web 查询次数已用完")
		}
	}
	return nil
}

func (q Quota) RequireThreshold(threshold int) error {
	if q.Available < int64(threshold) {
		return NewError(402, "quota_exhausted", fmt.Sprintf("账号剩余 %d 条数据额度，低于查询阈值 %d 条", q.Available, threshold))
	}
	return nil
}

type SearchRequest struct {
	AccountID string   `json:"account_id"`
	Query     string   `json:"query"`
	Fields    []string `json:"fields"`
	Page      int      `json:"page"`
	Size      int      `json:"size"`
	Full      bool     `json:"full"`
}

var fieldPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)*$`)

func (r *SearchRequest) Validate(maxPageSize int) error {
	r.Query = strings.TrimSpace(r.Query)
	if r.Query == "" || len(r.Query) > 8192 {
		return NewError(400, "invalid_query", "query 必填，且不得超过 8192 字节")
	}
	if r.Page == 0 {
		r.Page = 1
	}
	if r.Size == 0 {
		r.Size = min(DefaultQuerySize, maxPageSize)
	}
	if r.Page < 1 || r.Page > 1000000 || r.Size < 1 || r.Size > maxPageSize {
		return NewError(400, "invalid_pagination", fmt.Sprintf("page 须在 1–1000000 之间，size 须在 1–%d 之间", maxPageSize))
	}
	if int64(r.Page) > math.MaxInt64/int64(r.Size) {
		return NewError(400, "invalid_pagination", "page × size 超出可表示的整数范围")
	}
	if len(r.Fields) == 0 {
		r.Fields = slices.Clone(DefaultFields)
	}
	if len(r.Fields) > 64 {
		return NewError(400, "invalid_fields", "最多指定 64 个字段")
	}
	seen := make(map[string]bool)
	for i, f := range r.Fields {
		f = strings.TrimSpace(f)
		if !fieldPattern.MatchString(f) || len(f) > 64 || seen[f] {
			return NewError(400, "invalid_fields", "fields 须为不重复的 FOFA 字段名")
		}
		seen[f], r.Fields[i] = true, f
		if (f == "body" && r.Size > 500) || ((f == "cert" || f == "banner") && r.Size > 2000) {
			return NewError(400, "field_size_limit", "body 每页最多 500 条，cert/banner 每页最多 2000 条")
		}
	}
	return nil
}

func (r SearchRequest) Filter() string {
	if r.Full {
		return "all"
	}
	return "last_year"
}

func (r SearchRequest) Mode(queryThreshold int) string {
	if r.Size > queryThreshold {
		return "download"
	}
	return "direct"
}

type SearchResult struct {
	AccountID  string    `json:"account_id"`
	Query      string    `json:"query"`
	Fields     []string  `json:"fields"`
	Page       int       `json:"page"`
	Size       int       `json:"size"`
	Total      int64     `json:"total"`
	Returned   int       `json:"returned"`
	Mode       string    `json:"mode"`
	Full       bool      `json:"full"`
	Results    [][]any   `json:"results"`
	Reused     bool      `json:"reused_download"`
	DownloadID string    `json:"download_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	Quota      *Quota    `json:"quota,omitempty"`
	Warnings   []string  `json:"warnings,omitempty"`
}

type DownloadRecord struct {
	Name      string    `json:"name"`
	Signature string    `json:"signature"`
	TaskID    string    `json:"task_id"`
	State     string    `json:"state"`
	Link      string    `json:"link"`
	Fields    []string  `json:"fields"`
	Limit     int64     `json:"limit"`
	Total     int64     `json:"total"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Error     string    `json:"error,omitempty"`
}

func (d DownloadRecord) Covers(r SearchRequest) bool {
	return d.Limit >= int64(r.Page)*int64(r.Size) || (d.State == "ready" && d.Total >= 0 && d.Total < d.Limit)
}

// Hooks persist the reservation BEFORE a possibly billable export POST.
// A storage failure must abort the operation, never silently continue.
type Hooks struct {
	Progress     func(stage, message string)
	SaveDownload func(DownloadRecord) error
	SaveQuota    func(Quota, map[string]any) error
	// Called before a query/export can consume quota. Pool failover stops here,
	// including when the upstream response is subsequently lost.
	BeforeBillable func()
}

func (h Hooks) billable() {
	if h.BeforeBillable != nil {
		h.BeforeBillable()
	}
}

func (h Hooks) progress(stage, message string) {
	if h.Progress != nil {
		h.Progress(stage, message)
	}
}

func integer(v any) *int64 {
	n := integerValue(v)
	if n != nil && *n < -1 {
		return nil
	}
	return n
}

func integerValue(v any) *int64 {
	var s string
	switch n := v.(type) {
	case json.Number:
		s = n.String()
	case string:
		s = n
	case float64:
		if n < -9007199254740991 || n > 9007199254740991 || n != float64(int64(n)) {
			return nil
		}
		i := int64(n)
		return &i
	case int:
		i := int64(n)
		return &i
	case int64:
		return &n
	default:
		return nil
	}
	var n int64
	if s == "" {
		return nil
	}
	if _, err := fmt.Sscan(s, &n); err != nil || fmt.Sprint(n) != s {
		return nil
	}
	return &n
}
