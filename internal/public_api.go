package backend

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// These are the native external contracts. The admin HTTP handlers and their
// task envelopes are never used as a forwarding/compatibility layer.
type PublicSearchResult struct {
	Error           bool    `json:"error"`
	ConsumedFpoint  int64   `json:"consumed_fpoint"`
	RequiredFpoints int64   `json:"required_fpoints"`
	Size            int64   `json:"size"`
	Page            int     `json:"page"`
	Mode            string  `json:"mode"`
	Query           string  `json:"query"`
	Results         [][]any `json:"results"`
}

func publicSearchResult(result *SearchResult) PublicSearchResult {
	rows := result.Results
	if rows == nil {
		rows = [][]any{}
	}
	// The Web service checks free/shared data quota before each submission. It
	// never requests an F-point purchase or falls back to the paid official API.
	return PublicSearchResult{Size: result.Total, Page: result.Page, Mode: "extended", Query: result.Query, Results: rows}
}

func writePublicError(w http.ResponseWriter, err error) {
	e := publicError(err)
	status := http.StatusOK
	if e.Status >= 500 || e.Code == "route_not_found" || e.Code == "method_not_allowed" || e.Code == "origin_denied" {
		status = e.Status
	}
	writeJSON(w, status, map[string]any{"error": true, "errmsg": e.Message})
}

func parsePublicSearch(values url.Values, maxPageSize int) (SearchRequest, error) {
	request := SearchRequest{Page: 1, Fields: []string{"host", "ip", "port"}}
	encoded := values.Get("qbase64")
	if len(encoded) > 12000 || strings.ContainsAny(encoded, "\r\n \t") {
		return request, NewError(400, "invalid_query", "qbase64 必须是经过 URL 编码的 UTF-8 Base64 查询")
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		decoded, err = base64.RawStdEncoding.Strict().DecodeString(encoded)
	}
	if err != nil || !utf8.Valid(decoded) || strings.TrimSpace(string(decoded)) == "" {
		return request, NewError(400, "invalid_query", "qbase64 缺失或不是有效的 UTF-8 Base64 查询")
	}
	request.Query = string(decoded)
	if fields := values.Get("fields"); fields != "" {
		request.Fields = strings.Split(fields, ",")
	}
	for name, target := range map[string]*int{"page": &request.Page, "size": &request.Size} {
		if values.Has(name) {
			n, parseErr := strconv.Atoi(values.Get(name))
			if parseErr != nil || n < 1 {
				return request, NewError(400, "invalid_pagination", name+" 必须是正整数")
			}
			*target = n
		}
	}
	if values.Has("full") {
		switch values.Get("full") {
		case "true":
			request.Full = true
		case "false":
		default:
			return request, NewError(400, "invalid_full", "full 必须是 true 或 false")
		}
	}
	if values.Has("r_type") && values.Get("r_type") != "json" {
		return request, NewError(400, "invalid_format", "r_type 仅支持 json")
	}
	err = request.Validate(maxPageSize)
	return request, err
}

func (s *Server) servePublic(w http.ResponseWriter, r *http.Request) {
	if !validUIPath(r.URL.Path) || (r.URL.Path != "/api/v1/search/all" && r.URL.Path != "/api/v1/info/my") {
		writePublicError(w, NewError(404, "route_not_found", "接口不存在"))
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writePublicError(w, NewError(405, "method_not_allowed", "接口仅支持 GET"))
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writePublicError(w, NewError(400, "invalid_query", "URL 查询参数无效"))
		return
	}
	for _, items := range values {
		if len(items) != 1 {
			writePublicError(w, NewError(400, "invalid_query", "每个查询参数只能出现一次"))
			return
		}
	}
	valid, err := s.store.authenticateAPIToken(values.Get("key"))
	if err != nil {
		writePublicError(w, err)
		return
	}
	if !valid {
		writePublicError(w, NewError(401, "invalid_key", "[-700] 账号无效"))
		return
	}
	if r.URL.Path == "/api/v1/info/my" {
		admitted, err := s.store.beginTokenRequest(values.Get("key"), 0)
		if err != nil {
			writePublicError(w, err)
			return
		}
		info, err := s.poolInfo()
		if err != nil {
			writePublicError(w, err)
			return
		}
		applyTokenQuota(info, admitted.Token)
		writeJSON(w, http.StatusOK, info)
		return
	}
	request, err := parsePublicSearch(values, s.store.maxPageSize())
	if err != nil {
		writePublicError(w, err)
		return
	}
	admitted, err := s.store.beginTokenRequest(values.Get("key"), int64(request.Size))
	if err != nil {
		writePublicError(w, err)
		return
	}
	attached := false
	defer func() {
		if !attached {
			if err := s.store.releaseUnattachedTokenRequest(admitted.ID); err != nil {
				slog.Error("release token reservation", "request_id", admitted.ID, "error", err)
			}
		}
	}()
	// Downloads routinely exceed the short admin response deadline. Keep the
	// deadline local to this route rather than weakening every HTTP endpoint.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(searchTimeout + 15*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout+5*time.Second)
	defer cancel()
	job, _, err := s.submitTokenSearch(request, "", admitted.ID)
	if err == nil {
		attached = true
		_, err = s.jobs.wait(ctx, job.ID)
	}
	if err != nil {
		writePublicError(w, err)
		return
	}
	result, err := s.completedResult(job.ID)
	if err != nil {
		writePublicError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, publicSearchResult(result))
}
