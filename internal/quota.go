package backend

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

func (c *Client) Quota(ctx context.Context) (Quota, error) {
	paths := []string{"/m/downloads/fields", "/m/data_usage/month", "/m/profile"}
	type response struct {
		index int
		value any
		err   error
	}
	ch := make(chan response, len(paths))
	for i, path := range paths {
		go func() { v, err := c.apiCall(ctx, http.MethodGet, path, nil); ch <- response{i, v, err} }()
	}
	values := make([]map[string]any, len(paths))
	var firstErr error
	for range paths {
		r := <-ch
		if r.err != nil && firstErr == nil {
			firstErr = r.err
		}
		values[r.index] = object(r.value)
	}
	if firstErr != nil {
		return Quota{}, firstErr
	}
	downloads, usage, profile := values[0], values[1], object(values[2]["info"])
	free := integer(downloads["free_num"])
	limits := object(profile["data_limit"])
	if free == nil || *free < 0 || usage == nil || profile == nil || limits == nil {
		return Quota{}, NewError(502, "quota_invalid", "FOFA 未返回有效的剩余额度、月度使用量或套餐上限")
	}
	q := Quota{FreeNum: *free, Available: *free, Usage: map[string]*int64{}, Limits: map[string]*int64{}, Remaining: map[string]*int64{}, CheckedAt: time.Now().UTC()}
	for _, name := range []string{"web_query", "web_data", "api_query", "api_data", "query", "data"} {
		u, l := integer(usage[name]), integer(limits[name])
		q.Usage[name], q.Limits[name], q.Remaining[name] = u, l, nil
		if u != nil && l != nil && *u >= 0 && *l >= 0 {
			n := max(int64(0), *l-*u)
			q.Remaining[name] = &n
		}
	}
	for _, name := range []string{"web_data", "data"} {
		if n := q.Remaining[name]; n != nil {
			q.Available = min(q.Available, *n)
		}
	}
	b, _ := json.Marshal(downloads["fields"])
	if string(b) != "null" && json.Unmarshal(b, &q.Fields) != nil {
		return Quota{}, NewError(502, "quota_invalid", "FOFA 下载字段权限格式无效")
	}
	if q.Fields == nil {
		q.Fields = []DownloadField{}
	}
	c.profile = profile
	return q, nil
}
