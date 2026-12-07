package backend

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func (s *Server) startSearch(w http.ResponseWriter, r *http.Request) {
	var body SearchRequest
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	job, reused, err := s.submitSearch(body, r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Location", "/api/admin/jobs/"+job.ID)
	writeJSON(w, http.StatusAccepted, map[string]any{"job": publicJob(job), "reused": reused, "poll_after_ms": 1000})
}

func resultSummary(id string, result *SearchResult) map[string]any {
	return map[string]any{"mode": result.Mode, "total": result.Total, "returned": result.Returned, "page": result.Page, "size": result.Size, "reused_download": result.Reused, "result_url": "/api/admin/jobs/" + id + "/result", "csv_url": "/api/admin/jobs/" + id + "/export?format=csv", "json_url": "/api/admin/jobs/" + id + "/export?format=json"}
}

func publicJob(j Job) map[string]any {
	return map[string]any{"id": j.ID, "kind": j.Kind, "account_id": j.AccountID, "status": j.Status, "stage": j.Stage, "message": j.Message, "created_at": j.CreatedAt, "updated_at": j.UpdatedAt, "finished_at": j.FinishedAt, "error": j.Error, "result": j.Result}
}

func (s *Server) job(id string) (Job, error) {
	j, ok := s.store.Snapshot().Jobs[id]
	if !ok {
		return Job{}, NewError(404, "job_not_found", "任务不存在")
	}
	return j, nil
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, publicJob(j))
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := 50, 0
	var err error
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			writeError(w, NewError(400, "invalid_pagination", "limit 须在 1–200 之间"))
			return
		}
	}
	if q.Has("offset") {
		offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || offset < 0 {
			writeError(w, NewError(400, "invalid_pagination", "offset 须为非负整数"))
			return
		}
	}
	var ids map[string]bool
	if q.Has("ids") {
		values := strings.Split(q.Get("ids"), ",")
		if len(values) > 200 {
			writeError(w, NewError(400, "invalid_ids", "每次最多读取 200 个任务"))
			return
		}
		ids = make(map[string]bool, len(values))
		for _, id := range values {
			if !idPattern.MatchString(id) {
				writeError(w, NewError(400, "invalid_ids", "任务编号无效"))
				return
			}
			ids[id] = true
		}
	}
	jobs := []Job{}
	for _, j := range s.store.Snapshot().Jobs {
		if ids != nil && !ids[j.ID] {
			continue
		}
		if q.Get("account_id") != "" && j.AccountID != q.Get("account_id") {
			continue
		}
		if q.Get("status") != "" && j.Status != q.Get("status") {
			continue
		}
		jobs = append(jobs, j)
	}
	slices.SortFunc(jobs, func(a, b Job) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(b.ID, a.ID)
	})
	total := len(jobs)
	offset = min(offset, total)
	items := []map[string]any{}
	for _, j := range jobs[offset:min(offset+limit, total)] {
		items = append(items, publicJob(j))
	}
	writeJSON(w, 200, map[string]any{"jobs": items, "total": total, "limit": limit, "offset": offset})
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	if !j.Terminal() {
		s.jobs.cancelJob(j.ID)
	}
	writeJSON(w, 200, map[string]any{"job": publicJob(j), "cancel_requested": !j.Terminal()})
}

func (s *Server) cancelJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	if len(body.IDs) == 0 || len(body.IDs) > 1000 {
		writeError(w, NewError(400, "invalid_ids", "请选择 1–1000 个任务"))
		return
	}
	ids := make(map[string]bool, len(body.IDs))
	for _, id := range body.IDs {
		if !idPattern.MatchString(id) {
			writeError(w, NewError(400, "invalid_ids", "任务编号无效"))
			return
		}
		ids[id] = true
	}
	s.jobs.cancelJobs(ids)
	state := s.store.Snapshot()
	jobs := []map[string]any{}
	for id := range ids {
		if job, ok := state.Jobs[id]; ok {
			jobs = append(jobs, publicJob(job))
		}
	}
	writeJSON(w, 200, map[string]any{"jobs": jobs})
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.store.Update(func(state *State) error {
		j, ok := state.Jobs[id]
		if !ok {
			return NewError(404, "job_not_found", "任务不存在")
		}
		if !j.Terminal() {
			return NewError(409, "job_running", "请先取消正在执行的任务")
		}
		delete(state.Jobs, id)
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) completedResult(id string) (*SearchResult, error) {
	j, err := s.job(id)
	if err != nil {
		return nil, err
	}
	if j.Kind != "search" {
		return nil, NewError(400, "not_search_job", "此任务没有查询结果")
	}
	if j.Status != "succeeded" {
		return nil, NewError(409, "result_not_ready", "任务尚未成功完成，请查看任务状态")
	}
	return s.store.ReadResult(id)
}

func (s *Server) getResult(w http.ResponseWriter, r *http.Request) {
	result, err := s.completedResult(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) exportResult(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "json" {
		writeError(w, NewError(400, "invalid_format", "format 仅支持 csv 或 json"))
		return
	}
	result, err := s.completedResult(id)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="fofa_%s.%s"`, id, format))
	if format == "json" {
		writeJSON(w, 200, result)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	_ = writeCSV(w, result)
}

func writeCSV(w io.Writer, result *SearchResult) error {
	if _, err := io.WriteString(w, "\ufeff"); err != nil {
		return err
	}
	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	if err := writer.Write(result.Fields); err != nil {
		return err
	}
	for _, row := range result.Results {
		cells := make([]string, len(result.Fields))
		for i := range cells {
			if i >= len(row) || row[i] == nil {
				continue
			}
			switch value := row[i].(type) {
			case string:
				cells[i] = value
			case json.Number:
				cells[i] = value.String()
			default:
				b, err := json.Marshal(value)
				if err != nil {
					return err
				}
				cells[i] = string(b)
			}
		}
		if err := writer.Write(cells); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}
