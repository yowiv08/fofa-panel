package backend

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

func matchesDownload(row map[string]any, record DownloadRecord) bool {
	if record.TaskID != "" && jsString(row["id"]) == record.TaskID {
		return true
	}
	name := text(row["file_name"])
	if name == "" {
		name = text(row["name"])
	}
	link := text(row["link_path"])
	return name == record.Name || name == record.Name+".json" || name == record.Name+".zip" || strings.Contains(link, "/"+record.Name+".")
}

func (c *Client) waitDownload(ctx context.Context, record *DownloadRecord, hooks Hooks) error {
	if record.State == "ready" && record.Link != "" {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	delay := c.pollInterval
	for {
		for page := 1; page <= 50; page++ {
			v, err := c.apiCall(waitCtx, http.MethodGet, "/m/downloads", map[string]any{"page": page, "size": 100})
			if err != nil {
				if e, ok := err.(*Error); ok && e.Code == "rate_limited" {
					delay = min(max(delay*2, time.Second), 24*time.Second)
					break
				}
				if waitCtx.Err() != nil {
					break
				}
				return err
			}
			data := object(v)
			rows, ok := data["downloads"].([]any)
			if !ok {
				return NewError(502, "download_list_invalid", "FOFA 下载记录缺少 downloads 数组")
			}
			for _, item := range rows {
				row := object(item)
				if !matchesDownload(row, *record) {
					continue
				}
				status := strings.ToLower(text(row["status"]))
				if slices.Contains([]string{"failed", "expired", "下载失败", "导出失败", "已过期"}, status) {
					record.State, record.Error = "failed", "FOFA 下载任务"+status
					if err := hooks.SaveDownload(*record); err != nil {
						return err
					}
					return NewError(502, "download_failed", record.Error)
				}
				if link := text(row["link_path"]); link != "" {
					record.Link, record.State = link, "ready"
					if amount := integer(row["amount"]); amount != nil && *amount >= 0 {
						record.Total = *amount
					}
					if id := jsString(row["id"]); id != "" {
						record.TaskID = id
					}
					return hooks.SaveDownload(*record)
				}
			}
			total := integer(object(data["page"])["total"])
			if len(rows) < 100 || (total != nil && int64(page*100) >= *total) {
				break
			}
		}
		if err := sleep(waitCtx, delay); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &Error{Status: 504, Code: "download_pending", Message: "下载仍在生成；按原查询参数重试会继续等待已有任务", Retryable: true}
		}
	}
}

func (c *Client) allowedFileURL(link, relativeTo string) (*url.URL, error) {
	base, _ := url.Parse(relativeTo)
	u, err := url.Parse(link)
	if err != nil || len(link) > 16384 || strings.ContainsAny(link, "\r\n\\") {
		return nil, NewError(502, "download_url_invalid", "下载链接无效")
	}
	u = base.ResolveReference(u)
	allowed := append([]string{c.home, "https://api.fofa.info", "https://static.fofa.info"}, c.cfg.DownloadOrigins...)
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	if u.User != nil || u.Fragment != "" || !slices.Contains(allowed, origin) || (u.Scheme != "https" && origin != c.home) {
		return nil, NewError(502, "download_origin_denied", "下载域名尚未配置，请在设置的 download_origins 中添加官网返回的 HTTPS origin")
	}
	return u, nil
}

func cookieEncode(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

func (c *Client) readDownload(ctx context.Context, record DownloadRecord, fields []string) ([][]any, error) {
	link, base := record.Link, c.home+"/"
	// A fresh jar-less client avoids sending login cookies to a CDN. Each redirect
	// revalidates the origin and regenerates headers instead of forwarding secrets.
	client := *c.http
	client.Jar = nil
	for hop := 0; hop < 5; hop++ {
		u, err := c.allowedFileURL(link, base)
		if err != nil {
			return nil, err
		}
		reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
		if err != nil {
			cancel()
			return nil, NewError(502, "download_url_invalid", "下载链接无效")
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Referer", c.home+"/")
		req.Header.Set("Accept", "application/json, application/zip, application/octet-stream")
		if u.Scheme+"://"+u.Host == c.home {
			if c.profile == nil {
				cancel()
				return nil, NewError(401, "profile_required", "下载缺少账号资料，请刷新额度后重试")
			}
			user, err := marshalJSON(c.profile)
			if err != nil {
				cancel()
				return nil, err
			}
			req.Header.Set("Cookie", "fofa_token="+cookieEncode(c.session.AccessToken)+"; user="+cookieEncode(string(user)))
		}
		resp, err := client.Do(req)
		if err != nil {
			result := networkError(reqCtx, err)
			cancel()
			return nil, result
		}
		if slices.Contains([]int{301, 302, 303, 307, 308}, resp.StatusCode) {
			link, base = resp.Header.Get("Location"), u.String()
			resp.Body.Close()
			cancel()
			if link == "" {
				return nil, NewError(502, "download_redirect", "下载重定向缺少地址")
			}
			continue
		}
		data, err := readBody(resp, MaxFileBytes)
		cancel()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			return nil, NewError(502, "download_http_error", fmt.Sprintf("下载文件返回 HTTP %d", resp.StatusCode))
		}
		return parseDownload(data, fields, record.Fields)
	}
	return nil, NewError(502, "download_redirect", "下载重定向次数过多")
}

func downloadBusinessError(v any) error {
	m := object(v)
	if m == nil {
		return nil
	}
	code := integerValue(m["code"])
	if m["error"] != true && !(code != nil && *code != 0 && text(m["message"]) != "") {
		return nil
	}
	if code != nil && (*code == -701 || *code == 401) {
		return NewError(401, "session_expired", "FOFA 下载返回账号未登录，请重新登录后按原参数重试")
	}
	// Download URLs and error payloads are untrusted; expose the code, not raw content.
	if code != nil {
		return NewError(502, "download_rejected", fmt.Sprintf("FOFA 下载返回业务错误 %d", *code))
	}
	return NewError(502, "download_rejected", "FOFA 未接受下载文件请求")
}

func unpackRows(v any, fallback []string) ([]any, []string, error) {
	if err := downloadBusinessError(v); err != nil {
		return nil, nil, err
	}
	if rows, ok := v.([]any); ok {
		return rows, fallback, nil
	}
	m := object(v)
	if m == nil {
		return nil, nil, NewError(502, "download_invalid", "下载数据不是有效资产数组")
	}
	fields := fallback
	if f, ok := m["fields"].([]any); ok {
		fields = make([]string, len(f))
		for i, value := range f {
			fields[i] = text(value)
		}
	} else if f := text(m["fields"]); f != "" {
		fields = strings.Split(f, ",")
	}
	for _, key := range []string{"results", "assets", "data"} {
		if value, exists := m[key]; exists {
			if rows, ok := value.([]any); ok {
				return rows, fields, nil
			}
			if object(value) != nil {
				return unpackRows(value, fields)
			}
		}
	}
	if _, ok := m["host"]; ok {
		return []any{m}, fields, nil
	}
	if _, ok := m["ip"]; ok {
		return []any{m}, fields, nil
	}
	return nil, nil, NewError(502, "download_invalid", "下载文件缺少资产数据")
}

func parsePayload(raw []byte, fields, sourceFields []string) ([][]any, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if len(raw) == 0 {
		return [][]any{}, nil
	}
	var value any
	if decodeJSON(raw, &value) == nil {
		rows, source, err := unpackRows(value, sourceFields)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err := downloadBusinessError(row); err != nil {
				return nil, err
			}
		}
		return resultRows(rows, fields, source)
	}
	if raw[0] == '{' || raw[0] == '[' {
		var out [][]any
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		scanner.Buffer(make([]byte, 64<<10), MaxFileBytes)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if decodeJSON(line, &value) != nil {
				return nil, NewError(502, "download_invalid", "下载文件不是有效 JSON/JSONL")
			}
			rows, source, err := unpackRows(value, sourceFields)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if err := downloadBusinessError(row); err != nil {
					return nil, err
				}
			}
			mapped, err := resultRows(rows, fields, source)
			if err != nil {
				return nil, err
			}
			out = append(out, mapped...)
		}
		if scanner.Err() != nil {
			return nil, NewError(502, "download_invalid", "JSONL 文件读取失败")
		}
		return out, nil
	}
	// Some older export records contain CSV despite the requested JSON format.
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil || (!slices.Contains(header, "host") && !slices.Contains(header, "ip")) {
		return nil, NewError(502, "download_invalid", "下载文件不是 JSON、JSONL 或 FOFA CSV")
	}
	var assets []any
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(row) != len(header) {
			return nil, NewError(502, "download_invalid", "下载 CSV 列数不一致")
		}
		values := make([]any, len(row))
		for i, v := range row {
			values[i] = v
		}
		assets = append(assets, values)
	}
	return resultRows(assets, fields, header)
}

func parseDownload(raw []byte, fields, sourceFields []string) ([][]any, error) {
	if len(raw) > MaxFileBytes {
		return nil, NewError(502, "response_too_large", "下载文件超过 32 MiB")
	}
	if !bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return parsePayload(raw, fields, sourceFields)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(archive.File) > 64 {
		return nil, NewError(502, "zip_invalid", "下载 ZIP 无效或条目过多")
	}
	var out [][]any
	total := int64(0)
	found := false
	for _, file := range archive.File {
		if file.FileInfo().IsDir() {
			continue
		}
		if file.UncompressedSize64 > uint64(MaxFileBytes)-uint64(total) {
			return nil, NewError(502, "response_too_large", "ZIP 解压后超过 32 MiB")
		}
		total += int64(file.UncompressedSize64)
		ext := strings.ToLower(path.Ext(file.Name))
		if !slices.Contains([]string{".json", ".jsonl", ".ndjson", ".csv"}, ext) || strings.HasPrefix(file.Name, "__MACOSX/") {
			continue
		}
		stream, err := file.Open()
		if err != nil {
			return nil, NewError(502, "zip_invalid", "无法读取下载 ZIP 条目")
		}
		payload, err := io.ReadAll(io.LimitReader(stream, int64(file.UncompressedSize64)+1))
		stream.Close()
		if err != nil || uint64(len(payload)) != file.UncompressedSize64 {
			return nil, NewError(502, "zip_invalid", "ZIP 数据长度或校验不匹配")
		}
		rows, err := parsePayload(payload, fields, sourceFields)
		if err != nil {
			return nil, err
		}
		out, found = append(out, rows...), true
	}
	if !found {
		return nil, NewError(502, "zip_invalid", "下载 ZIP 中没有数据文件")
	}
	return out, nil
}
