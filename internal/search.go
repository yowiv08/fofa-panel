package backend

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (c *Client) query(ctx context.Context, r SearchRequest) ([][]any, int64, error) {
	page, size := r.Page, r.Size
	if size == 1 {
		page, size = (r.Page-1)/2+1, 2
	}
	v, err := c.apiCall(ctx, http.MethodGet, "/search", map[string]any{
		"qbase64": base64.StdEncoding.EncodeToString([]byte(r.Query)), "fields": strings.Join(r.Fields, ","),
		"page": page, "size": size, "filter_type": r.Filter(),
	})
	if err != nil {
		return nil, 0, err
	}
	data := object(v)
	if actual := text(data["actual_filter_type"]); actual != "" && actual != r.Filter() {
		return nil, 0, NewError(403, "scope_downgraded", "FOFA 返回的数据范围与 full 参数不一致")
	}
	assets, ok := data["assets"].([]any)
	if !ok {
		return nil, 0, NewError(502, "search_invalid", "FOFA 搜索响应缺少 assets 数组")
	}
	total := integer(object(data["page"])["total"])
	if total == nil {
		total = integer(data["size"])
	}
	if total == nil || *total < 0 {
		return nil, 0, NewError(502, "search_invalid", "FOFA 搜索响应缺少结果总数")
	}
	rows, err := resultRows(assets, r.Fields, r.Fields)
	if err != nil {
		return nil, 0, err
	}
	if r.Size == 1 {
		offset := (r.Page - 1) % 2
		if offset >= len(rows) {
			rows = [][]any{}
		} else {
			rows = rows[offset : offset+1]
		}
	} else if len(rows) > r.Size {
		rows = rows[:r.Size]
	}
	return rows, *total, nil
}

func resultRows(assets []any, fields, sourceFields []string) ([][]any, error) {
	rows := make([][]any, 0, len(assets))
	for _, value := range assets {
		obj, isObj := value.(map[string]any)
		arr, isArr := value.([]any)
		if !isObj && !isArr {
			return nil, NewError(502, "invalid_asset", "FOFA 结果中包含无效数据行")
		}
		row := make([]any, len(fields))
		for i, field := range fields {
			var v any
			if isObj {
				v = assetField(obj, field)
			} else if index := slices.Index(sourceFields, field); index >= 0 && index < len(arr) {
				v = arr[index]
			}
			if v == nil {
				v = ""
			}
			if field == "port" {
				v = jsString(v)
			}
			row[i] = v
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Website fields can be returned as flat keys or nested JSON objects.
// Prefer an exact key when both representations are present.
func assetField(asset map[string]any, field string) any {
	if value, ok := asset[field]; ok {
		return value
	}
	var value any = asset
	for _, part := range strings.Split(field, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = object[part]
	}
	return value
}

// Search compares the requested page size with the configured threshold. The caller supplies
// account-scoped persisted download records and holds an account operation lock.
func (c *Client) Search(ctx context.Context, r SearchRequest, records []DownloadRecord, hooks Hooks) (result *SearchResult, err error) {
	if err = r.Validate(c.cfg.MaxPageSize); err != nil {
		return nil, err
	}
	hooks.progress("quota", "正在读取账号额度")
	q, err := c.Quota(ctx)
	if err != nil {
		return nil, err
	}
	if hooks.SaveQuota != nil {
		if err = hooks.SaveQuota(q, c.profile); err != nil {
			return nil, err
		}
	}
	result = &SearchResult{AccountID: r.AccountID, Query: r.Query, Fields: r.Fields, Page: r.Page, Size: r.Size, Full: r.Full, Mode: r.Mode(c.cfg.QueryThreshold), Results: [][]any{}, CreatedAt: time.Now().UTC(), Quota: &q}
	charged := false
	defer func() {
		if !charged || ctx.Err() != nil {
			return
		}
		updated, refreshErr := c.Quota(ctx)
		if refreshErr == nil && hooks.SaveQuota != nil {
			refreshErr = hooks.SaveQuota(updated, c.profile)
		}
		if result != nil {
			if refreshErr != nil {
				result.Warnings = append(result.Warnings, "查询已完成，但最新额度刷新失败；下次查询前会重新检查")
			} else {
				result.Quota = &updated
			}
		}
	}()
	if result.Mode == "direct" {
		if err = q.RequireThreshold(c.cfg.QueryThreshold); err != nil {
			return nil, err
		}
		if err = q.RequireQueries(); err != nil {
			return nil, err
		}
		if q.Available < int64(max(r.Size, 2)) {
			return nil, NewError(402, "quota_exhausted", fmt.Sprintf("账号剩余 %d 条数据额度，本次请求最多需要 %d 条", q.Available, max(r.Size, 2)))
		}
		hooks.progress("search", "正在直接查询 FOFA")
		charged = true
		hooks.billable()
		result.Results, result.Total, err = c.query(ctx, r)
		if err != nil {
			return nil, err
		}
		result.Returned = len(result.Results)
		return result, nil
	}
	if hooks.SaveDownload == nil {
		return nil, NewError(500, "storage_required", "下载任务必须配置持久化存储")
	}
	sig := Fingerprint([]any{r.Query, r.Fields, r.Full})
	var record *DownloadRecord
	for _, existing := range records {
		if existing.Signature == sig && existing.State != "failed" && existing.ExpiresAt.After(time.Now()) && existing.Covers(r) {
			record = &existing
			result.Reused = true
			break
		}
	}
	if record == nil {
		if err = q.RequireThreshold(c.cfg.QueryThreshold); err != nil {
			return nil, err
		}
		if err = q.RequireQueries(); err != nil {
			return nil, err
		}
		limit := int64(r.Page) * int64(r.Size)
		if q.Available < limit {
			return nil, NewError(402, "quota_exhausted", fmt.Sprintf("下载到第 %d 页需要 %d 条额度，账号剩余 %d 条", r.Page, limit, q.Available))
		}
		for _, field := range r.Fields {
			for _, perm := range q.Fields {
				if perm.Field == field && perm.HavePerm != nil && !*perm.HavePerm {
					return nil, NewError(403, "field_forbidden", "账号没有下载字段 "+field+" 的权限")
				}
			}
		}
		fields := []string{"host"}
		for _, f := range r.Fields {
			if f != "host" {
				fields = append(fields, f)
			}
		}
		now := time.Now().UTC()
		record = &DownloadRecord{Name: "fofa_go_" + NewID(), Signature: sig, State: "submitting", Fields: fields, Limit: limit, Total: -1, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
		if err = hooks.SaveDownload(*record); err != nil {
			return nil, err
		}
		hooks.progress("submit_download", "正在创建 FOFA 下载任务")
		charged = true
		hooks.billable()
		v, submitErr := c.apiCall(ctx, http.MethodPost, "/m/search/download", map[string]any{
			"query": r.Query, "qbase64": base64.StdEncoding.EncodeToString([]byte(r.Query)), "limit": limit,
			"format": "json", "fields": fields, "file_name": record.Name, "filter_type": r.Filter(),
		})
		if submitErr != nil {
			// A timeout or response parse failure has an uncertain outcome. Keep the
			// reservation and reconcile by unique filename on the next request.
			return nil, submitErr
		}
		id := v
		if m := object(v); m != nil {
			id = m["id"]
			if id == nil {
				id = m["download_id"]
			}
		}
		record.TaskID, record.State = jsString(id), "submitted"
		if err = hooks.SaveDownload(*record); err != nil {
			return nil, err
		}
	}
	hooks.progress("wait_download", "正在等待 FOFA 生成下载文件")
	if err = c.waitDownload(ctx, record, hooks); err != nil {
		return nil, err
	}
	hooks.progress("read_download", "正在读取并解析下载文件")
	rows, err := c.readDownload(ctx, *record, r.Fields)
	if err != nil {
		return nil, err
	}
	if record.Total >= 0 && int64(len(rows)) < min(record.Limit, record.Total) {
		return nil, NewError(502, "download_incomplete", "下载文件未包含请求页的完整数据，可重试读取原任务")
	}
	// The export endpoint exposes exported row count, not global match count.
	// Preserve this actual count without issuing an additional search query.
	record.Total = int64(len(rows))
	if err = hooks.SaveDownload(*record); err != nil {
		return nil, err
	}
	offset := int64(r.Page-1) * int64(r.Size)
	end := min(offset+int64(r.Size), record.Total)
	if offset < end {
		result.Results = rows[offset:end]
	}
	result.Total, result.Returned, result.DownloadID = record.Total, len(result.Results), record.TaskID
	return result, nil
}
