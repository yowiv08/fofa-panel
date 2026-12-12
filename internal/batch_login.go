package backend

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

const batchLoginSchema = `
CREATE TABLE IF NOT EXISTS login_batches (
 id TEXT PRIMARY KEY, idempotency_hash TEXT NOT NULL UNIQUE,
 request_hash TEXT NOT NULL, job_ids TEXT NOT NULL, skipped TEXT NOT NULL,
 created_at TEXT NOT NULL
);`

type batchLoginInput struct {
	AccountIDs  []string `json:"account_ids"`
	OnlyMissing bool     `json:"only_missing"`
}

type batchLoginSkip struct {
	AccountID string `json:"account_id"`
	Reason    string `json:"reason"`
}

type loginBatch struct {
	ID              string
	IdempotencyHash string
	RequestHash     string
	JobIDs          []string
	Skipped         []batchLoginSkip
	CreatedAt       time.Time
}

func (s *Store) loginBatchByKey(key string) (*loginBatch, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lock == nil {
		return nil, NewError(503, "store_closed", "后端正在关闭")
	}
	if !s.hasTableLocked("login_batches") {
		return nil, migrationRequiredError("当前数据库缺少批量登录记录表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	batch := &loginBatch{IdempotencyHash: key}
	var jobs, skipped, created string
	err := s.db.QueryRow("SELECT id,request_hash,job_ids,skipped,created_at FROM login_batches WHERE idempotency_hash=?", key).Scan(&batch.ID, &batch.RequestHash, &jobs, &skipped, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, authStorageError(err)
	}
	if decodeJSON([]byte(jobs), &batch.JobIDs) != nil || decodeJSON([]byte(skipped), &batch.Skipped) != nil {
		return nil, NewError(500, "storage_failed", "无法读取批量登录记录")
	}
	batch.CreatedAt = parseTime(created)
	return batch, nil
}

func (s *Server) batchLoginAccounts(w http.ResponseWriter, r *http.Request) {
	var input batchLoginInput
	if err := readJSON(w, r, &input, false); err != nil {
		writeError(w, err)
		return
	}
	if len(input.AccountIDs) == 0 || len(input.AccountIDs) > 1000 {
		writeError(w, NewError(400, "invalid_accounts", "请选择 1–1000 个账号"))
		return
	}
	for _, id := range input.AccountIDs {
		if !idPattern.MatchString(id) {
			writeError(w, NewError(400, "invalid_accounts", "账号编号无效"))
			return
		}
	}
	input.AccountIDs = slices.Compact(slices.Sorted(slices.Values(input.AccountIDs)))
	idempotency := r.Header.Get("Idempotency-Key")
	if len(idempotency) > 128 || strings.ContainsAny(idempotency, "\r\n") {
		writeError(w, NewError(400, "invalid_idempotency_key", "Idempotency-Key 最多 128 字节"))
		return
	}
	if idempotency == "" {
		idempotency = NewID()
	}
	batch, reused, err := s.submitLoginBatch(input, idempotency)
	if err != nil {
		writeError(w, err)
		return
	}
	state := s.store.Snapshot()
	jobs := []map[string]any{}
	skipped := append([]batchLoginSkip{}, batch.Skipped...)
	for _, id := range batch.JobIDs {
		if job, ok := state.Jobs[id]; ok {
			jobs = append(jobs, publicJob(job))
		} else {
			skipped = append(skipped, batchLoginSkip{Reason: "原登录任务已删除"})
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": batch.ID, "jobs": jobs, "skipped": skipped, "reused": reused, "poll_after_ms": 1000})
}

// Admission and the idempotency receipt commit before any captcha request.
// Retrying a lost response, including after a restart, only reads existing jobs.
func (s *Server) submitLoginBatch(input batchLoginInput, idempotency string) (*loginBatch, bool, error) {
	r := s.jobs
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, false, NewError(503, "shutting_down", "后端正在关闭")
	}
	key, fingerprint := Fingerprint([]any{"batch-login", idempotency}), Fingerprint(input)
	existing, err := s.store.loginBatchByKey(key)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		if existing.RequestHash != fingerprint {
			return nil, false, NewError(409, "idempotency_conflict", "同一 Idempotency-Key 已用于其他批量登录请求")
		}
		return existing, true, nil
	}
	state := s.store.Snapshot()
	batch := &loginBatch{ID: NewID(), IdempotencyHash: key, RequestHash: fingerprint, JobIDs: []string{}, Skipped: []batchLoginSkip{}, CreatedAt: time.Now().UTC()}
	var created []Job
	for _, id := range input.AccountIDs {
		a, ok := state.Accounts[id]
		if !ok {
			return nil, false, NewError(404, "account_not_found", "所选账号已不存在，请刷新列表")
		}
		reason := ""
		switch {
		case !a.sessionAllowed():
			reason = "账号已停用"
		case input.OnlyMissing && a.Session.AccessToken != "" && a.Session.RefreshToken != "":
			reason = "账号已登录"
		case a.Email == "" || a.Password == "":
			reason = "账号未填写邮箱或密码"
		}
		if reason != "" {
			batch.Skipped = append(batch.Skipped, batchLoginSkip{AccountID: id, Reason: reason})
			continue
		}
		hash := Fingerprint([]any{"login", a.ID, a.Revision, state.SettingsRevision, Fingerprint("")})
		if running, ok := r.active[id]; ok {
			current := state.Jobs[running.id]
			if !current.Terminal() {
				if current.Kind == "login" && current.RequestHash == hash {
					batch.JobIDs = append(batch.JobIDs, current.ID)
				} else {
					batch.Skipped = append(batch.Skipped, batchLoginSkip{AccountID: id, Reason: "账号正在执行其他任务"})
				}
				continue
			}
		}
		now := time.Now().UTC()
		job := Job{ID: NewID(), Kind: "login", AccountID: id, Status: "queued", Stage: "queued", Message: "等待登录", CreatedAt: now, UpdatedAt: now, RequestHash: hash}
		created = append(created, job)
		batch.JobIDs = append(batch.JobIDs, job.ID)
	}
	if len(created) > 0 && !state.Settings.captchaConfigured() {
		return nil, false, NewError(400, "captcha_required", "请先在设置中配置验证码服务")
	}
	err = s.store.update(func(next *State) error {
		if next.SettingsRevision != state.SettingsRevision {
			return NewError(409, "configuration_changed", "验证码或连接设置已变化，请重新提交")
		}
		for _, job := range created {
			a, ok := next.Accounts[job.AccountID]
			if !ok || a.Revision != state.Accounts[job.AccountID].Revision || !a.sessionAllowed() {
				return NewError(409, "configuration_changed", "所选账号已变化，请刷新后重新提交")
			}
			next.Jobs[job.ID] = job
		}
		return nil
	}, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO login_batches(id,idempotency_hash,request_hash,job_ids,skipped,created_at) VALUES(?,?,?,?,?,?)", batch.ID, batch.IdempotencyHash, batch.RequestHash, jsonText(batch.JobIDs), jsonText(batch.Skipped), timeText(batch.CreatedAt))
		return err
	})
	if err != nil {
		return nil, false, err
	}
	for _, job := range created {
		r.enqueueLocked(job, s.loginWork(state.Accounts[job.AccountID], state, ""))
	}
	r.dispatchLocked()
	return batch, false, nil
}
