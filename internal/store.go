package backend

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Account struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Email         string           `json:"email"`
	Password      string           `json:"password"`
	Enabled       bool             `json:"enabled"`
	QuotaDisabled bool             `json:"quota_disabled"`
	Revision      string           `json:"revision"`
	Session       Session          `json:"session"`
	Quota         *Quota           `json:"quota,omitempty"`
	Downloads     []DownloadRecord `json:"downloads"`
	LastError     string           `json:"last_error,omitempty"`
	CreatedAt     time.Time        `json:"created_at"`
	UpdatedAt     time.Time        `json:"updated_at"`
}

type Job struct {
	ID              string         `json:"id"`
	Kind            string         `json:"kind"`
	AccountID       string         `json:"account_id"`
	Status          string         `json:"status"`
	Stage           string         `json:"stage"`
	Message         string         `json:"message"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	FinishedAt      *time.Time     `json:"finished_at,omitempty"`
	Error           *Error         `json:"error,omitempty"`
	Result          map[string]any `json:"result,omitempty"`
	RequestHash     string         `json:"request_hash"`
	IdempotencyHash string         `json:"idempotency_hash,omitempty"`
}

func (j Job) Terminal() bool {
	return j.Status == "succeeded" || j.Status == "failed" || j.Status == "cancelled"
}

type State struct {
	Version          int                `json:"version"`
	Settings         Config             `json:"settings"`
	SettingsRevision string             `json:"settings_revision"`
	Accounts         map[string]Account `json:"accounts"`
	Jobs             map[string]Job     `json:"jobs"`
}

type Store struct {
	mu        sync.RWMutex
	dir       string
	db        *sql.DB
	dbVersion int
	tables    map[string]bool
	state     State
	lock      *os.File
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (
 id INTEGER PRIMARY KEY CHECK(id=1), yescaptcha_key TEXT NOT NULL,
 yescaptcha_endpoint TEXT NOT NULL, proxy_url TEXT NOT NULL,
 download_origins TEXT NOT NULL, revision TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS accounts (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, email TEXT NOT NULL COLLATE NOCASE,
 password TEXT NOT NULL, enabled INTEGER NOT NULL, revision TEXT NOT NULL,
 access_token TEXT NOT NULL, refresh_token TEXT NOT NULL, user_info TEXT NOT NULL,
 login_at TEXT NOT NULL, quota TEXT NOT NULL, last_error TEXT NOT NULL,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS accounts_email_unique ON accounts(email COLLATE NOCASE) WHERE email<>'';
CREATE TABLE IF NOT EXISTS downloads (
 account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
 name TEXT NOT NULL, signature TEXT NOT NULL, task_id TEXT NOT NULL,
 state TEXT NOT NULL, link TEXT NOT NULL, fields TEXT NOT NULL,
 limit_count INTEGER NOT NULL, total_count INTEGER NOT NULL,
 created_at TEXT NOT NULL, expires_at TEXT NOT NULL, error TEXT NOT NULL,
 PRIMARY KEY(account_id,name)
);
CREATE INDEX IF NOT EXISTS downloads_signature ON downloads(account_id,signature);
CREATE TABLE IF NOT EXISTS jobs (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, account_id TEXT NOT NULL,
 status TEXT NOT NULL, stage TEXT NOT NULL, message TEXT NOT NULL,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL, finished_at TEXT NOT NULL,
 error TEXT NOT NULL, result TEXT NOT NULL, request_hash TEXT NOT NULL,
 idempotency_hash TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS jobs_idempotency ON jobs(idempotency_hash) WHERE idempotency_hash<>'';
CREATE INDEX IF NOT EXISTS jobs_account_created ON jobs(account_id,created_at);
CREATE TABLE IF NOT EXISTS search_results (
 job_id TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
 result_json TEXT NOT NULL, created_at TEXT NOT NULL
);`

const migrateV3ToV4 = `
CREATE TABLE accounts_v4 (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, email TEXT NOT NULL COLLATE NOCASE,
 password TEXT NOT NULL, enabled INTEGER NOT NULL, revision TEXT NOT NULL,
 access_token TEXT NOT NULL, refresh_token TEXT NOT NULL, user_info TEXT NOT NULL,
 login_at TEXT NOT NULL, quota TEXT NOT NULL, last_error TEXT NOT NULL,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
INSERT INTO accounts_v4 SELECT id,name,email,password,enabled,revision,access_token,refresh_token,user_info,login_at,quota,last_error,created_at,updated_at FROM accounts;
DROP TABLE accounts;
ALTER TABLE accounts_v4 RENAME TO accounts;
CREATE UNIQUE INDEX IF NOT EXISTS accounts_email_unique ON accounts(email COLLATE NOCASE) WHERE email<>'';
PRAGMA user_version=4;`

const schemaVersion = 4

func initializeStore(db *sql.DB) (int, map[string]bool, error) {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, nil, err
	}
	switch version {
	case 0:
		tx, err := db.Begin()
		if err != nil {
			return 0, nil, err
		}
		defer tx.Rollback()
		if _, err = tx.Exec(schema + authSchema); err != nil {
			return 0, nil, fmt.Errorf("create SQLite schema: %w", err)
		}
		if err = ensureAuxTables(tx); err != nil {
			return 0, nil, fmt.Errorf("create SQLite extension schema: %w", err)
		}
		if _, err = tx.Exec("PRAGMA user_version=4"); err != nil {
			return 0, nil, err
		}
		if err = tx.Commit(); err != nil {
			return 0, nil, err
		}
		version = schemaVersion
	case 3, schemaVersion:
		// Existing databases are never auto-migrated on startup.
	default:
		return 0, nil, fmt.Errorf("database schema %d is not supported; remove the disposable development data directory and restart", version)
	}
	tables, err := readTableSet(db)
	if err != nil {
		return 0, nil, err
	}
	return version, tables, nil
}

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }
func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic("invalid in-memory JSON")
	}
	return string(b)
}
func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
func parseTime(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }

func OpenStore(dir string) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := lockDirectory(filepath.Join(dir, "backend.lock"))
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			unlockDirectory(lock)
		}
	}()
	db, err := sql.Open("sqlite", filepath.Join(dir, "fofa.db"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, query := range []string{"PRAGMA busy_timeout=5000", "PRAGMA foreign_keys=ON", "PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL"} {
		if _, err = db.Exec(query); err != nil {
			return nil, fmt.Errorf("initialize SQLite: %w", err)
		}
	}
	version, tables, err := initializeStore(db)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, db: db, dbVersion: version, tables: tables, lock: lock}
	if err = s.load(); err != nil {
		return nil, err
	}
	next := cloneState(s.state)
	for id, job := range next.Jobs {
		if job.Terminal() {
			continue
		}
		now := time.Now().UTC()
		job.Status, job.Stage, job.UpdatedAt, job.FinishedAt = "failed", "interrupted", now, &now
		job.Message = "服务重启中断了任务；下载可按原参数恢复"
		job.Error = &Error{Status: 503, Code: "interrupted", Message: job.Message, Retryable: true}
		if job.Kind == "search" {
			if result, e := s.ReadResult(id); e == nil {
				job.Status, job.Stage, job.Message, job.Error = "succeeded", "complete", "查询结果已从数据库恢复", nil
				job.Result = resultSummary(id, result)
			}
		}
		next.Jobs[id] = job
	}
	if s.hasTableLocked("quota_disabled_accounts") {
		applyAccountQuotaPolicy(&next)
	}
	if err = s.persist(next, nil); err != nil {
		return nil, err
	}
	s.state = next
	if err = s.recoverTokenRequests(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *Store) load() error {
	s.state = State{Version: s.dbVersion, Settings: Config{MaxConcurrentTasks: DefaultTaskConcurrency, QueryThreshold: DefaultQueryThreshold, MaxPageSize: DefaultMaxPageSize, SameOriginOnly: true, YesCaptchaEndpoint: "international", DownloadOrigins: []string{}}, SettingsRevision: NewID(), Accounts: map[string]Account{}, Jobs: map[string]Job{}}
	s.state.Settings.CaptchaProvider = "yescaptcha"
	s.state.Settings.CaptchaAPI = CaptchaAPIConfig{Method: "POST", Headers: map[string]string{}, TimeoutSeconds: 60}
	if s.hasTableLocked("task_settings") {
		limitErr := s.db.QueryRow("SELECT max_concurrent_tasks FROM task_settings WHERE id=1").Scan(&s.state.Settings.MaxConcurrentTasks)
		if limitErr != nil && !errors.Is(limitErr, sql.ErrNoRows) {
			return limitErr
		}
	}
	if s.hasTableLocked("query_settings") {
		queryErr := s.db.QueryRow("SELECT query_threshold,max_page_size FROM query_settings WHERE id=1").Scan(&s.state.Settings.QueryThreshold, &s.state.Settings.MaxPageSize)
		if queryErr != nil && !errors.Is(queryErr, sql.ErrNoRows) {
			return queryErr
		}
	}
	if s.hasTableLocked("access_settings") {
		accessErr := s.db.QueryRow("SELECT same_origin_only FROM access_settings WHERE id=1").Scan(&s.state.Settings.SameOriginOnly)
		if accessErr != nil && !errors.Is(accessErr, sql.ErrNoRows) {
			return accessErr
		}
	}
	var origins string
	err := s.db.QueryRow("SELECT yescaptcha_key,yescaptcha_endpoint,proxy_url,download_origins,revision FROM settings WHERE id=1").Scan(&s.state.Settings.YesCaptchaKey, &s.state.Settings.YesCaptchaEndpoint, &s.state.Settings.ProxyURL, &origins, &s.state.SettingsRevision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && decodeJSON([]byte(origins), &s.state.Settings.DownloadOrigins) != nil {
		return fmt.Errorf("invalid settings JSON")
	}
	if s.hasTableLocked("captcha_settings") {
		var captcha string
		err = s.db.QueryRow("SELECT provider,api FROM captcha_settings WHERE id=1").Scan(&s.state.Settings.CaptchaProvider, &captcha)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && decodeJSON([]byte(captcha), &s.state.Settings.CaptchaAPI) != nil {
			return fmt.Errorf("invalid captcha settings JSON")
		}
	}
	accountQuery := `SELECT id,name,email,password,enabled,revision,access_token,refresh_token,user_info,login_at,quota,last_error,created_at,updated_at,0 FROM accounts`
	if s.hasTableLocked("quota_disabled_accounts") {
		accountQuery = `SELECT a.id,a.name,a.email,a.password,a.enabled,a.revision,a.access_token,a.refresh_token,a.user_info,a.login_at,a.quota,a.last_error,a.created_at,a.updated_at,q.account_id IS NOT NULL FROM accounts a LEFT JOIN quota_disabled_accounts q ON q.account_id=a.id`
	}
	rows, err := s.db.Query(accountQuery)
	if err != nil {
		return err
	}
	for rows.Next() {
		var a Account
		var info, login, quota, created, updated string
		if err = rows.Scan(&a.ID, &a.Name, &a.Email, &a.Password, &a.Enabled, &a.Revision, &a.Session.AccessToken, &a.Session.RefreshToken, &info, &login, &quota, &a.LastError, &created, &updated, &a.QuotaDisabled); err != nil {
			rows.Close()
			return err
		}
		if decodeJSON([]byte(info), &a.Session.UserInfo) != nil || decodeJSON([]byte(quota), &a.Quota) != nil {
			rows.Close()
			return fmt.Errorf("invalid account JSON")
		}
		a.Session.LoginAt, a.CreatedAt, a.UpdatedAt = parseTime(login), parseTime(created), parseTime(updated)
		a.Downloads = []DownloadRecord{}
		s.state.Accounts[a.ID] = a
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = s.db.Query("SELECT account_id,name,signature,task_id,state,link,fields,limit_count,total_count,created_at,expires_at,error FROM downloads ORDER BY created_at DESC")
	if err != nil {
		return err
	}
	for rows.Next() {
		var d DownloadRecord
		var id, fields, created, expires string
		if err = rows.Scan(&id, &d.Name, &d.Signature, &d.TaskID, &d.State, &d.Link, &fields, &d.Limit, &d.Total, &created, &expires, &d.Error); err != nil {
			rows.Close()
			return err
		}
		if decodeJSON([]byte(fields), &d.Fields) != nil {
			rows.Close()
			return fmt.Errorf("invalid download fields JSON")
		}
		d.CreatedAt, d.ExpiresAt = parseTime(created), parseTime(expires)
		a := s.state.Accounts[id]
		a.Downloads = append(a.Downloads, d)
		s.state.Accounts[id] = a
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = s.db.Query("SELECT id,kind,account_id,status,stage,message,created_at,updated_at,finished_at,error,result,request_hash,idempotency_hash FROM jobs")
	if err != nil {
		return err
	}
	for rows.Next() {
		var j Job
		var created, updated, finished, jobErr, result string
		if err = rows.Scan(&j.ID, &j.Kind, &j.AccountID, &j.Status, &j.Stage, &j.Message, &created, &updated, &finished, &jobErr, &result, &j.RequestHash, &j.IdempotencyHash); err != nil {
			rows.Close()
			return err
		}
		if decodeJSON([]byte(jobErr), &j.Error) != nil || decodeJSON([]byte(result), &j.Result) != nil {
			rows.Close()
			return fmt.Errorf("invalid job JSON")
		}
		j.CreatedAt, j.UpdatedAt = parseTime(created), parseTime(updated)
		if finished != "" {
			t := parseTime(finished)
			j.FinishedAt = &t
		}
		s.state.Jobs[j.ID] = j
	}
	err = rows.Err()
	rows.Close()
	return err
}

func (s *Store) persist(next State, after func(*sql.Tx) error) error {
	if !s.hasTableLocked("captcha_settings") && (next.Settings.CaptchaProvider != s.state.Settings.CaptchaProvider || Fingerprint(next.Settings.CaptchaAPI) != Fingerprint(s.state.Settings.CaptchaAPI)) {
		return migrationRequiredError("当前数据库缺少验证码扩展配置表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	if !s.hasTableLocked("task_settings") && next.Settings.MaxConcurrentTasks != s.state.Settings.MaxConcurrentTasks {
		return migrationRequiredError("当前数据库缺少并发配置表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	if !s.hasTableLocked("query_settings") && (next.Settings.QueryThreshold != s.state.Settings.QueryThreshold || next.Settings.MaxPageSize != s.state.Settings.MaxPageSize) {
		return migrationRequiredError("当前数据库缺少查询规则配置表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	if !s.hasTableLocked("access_settings") && next.Settings.SameOriginOnly != s.state.Settings.SameOriginOnly {
		return migrationRequiredError("当前数据库缺少访问控制配置表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	if s.dbVersion < schemaVersion {
		for id, a := range next.Accounts {
			if a.Email != "" {
				continue
			}
			old, existed := s.state.Accounts[id]
			if !existed || old.Email != "" {
				return migrationRequiredError("当前数据库版本为 v3，保存无邮箱令牌账号需要先迁移到 v4；请先在“设置 → 数据库迁移”中执行迁移")
			}
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO settings VALUES(1,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET yescaptcha_key=excluded.yescaptcha_key,yescaptcha_endpoint=excluded.yescaptcha_endpoint,proxy_url=excluded.proxy_url,download_origins=excluded.download_origins,revision=excluded.revision`, next.Settings.YesCaptchaKey, next.Settings.YesCaptchaEndpoint, next.Settings.ProxyURL, jsonText(next.Settings.DownloadOrigins), next.SettingsRevision)
	if err != nil {
		return err
	}
	if s.hasTableLocked("captcha_settings") {
		_, err = tx.Exec(`INSERT INTO captcha_settings(id,provider,api) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET provider=excluded.provider,api=excluded.api`, next.Settings.CaptchaProvider, jsonText(next.Settings.CaptchaAPI))
		if err != nil {
			return err
		}
	}
	if s.hasTableLocked("task_settings") {
		if _, err = tx.Exec(`INSERT INTO task_settings(id,max_concurrent_tasks) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET max_concurrent_tasks=excluded.max_concurrent_tasks`, next.Settings.MaxConcurrentTasks); err != nil {
			return err
		}
	}
	if s.hasTableLocked("query_settings") {
		if _, err = tx.Exec(`INSERT INTO query_settings(id,query_threshold,max_page_size) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET query_threshold=excluded.query_threshold,max_page_size=excluded.max_page_size`, next.Settings.QueryThreshold, next.Settings.MaxPageSize); err != nil {
			return err
		}
	}
	if s.hasTableLocked("access_settings") {
		if _, err = tx.Exec(`INSERT INTO access_settings(id,same_origin_only) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET same_origin_only=excluded.same_origin_only`, next.Settings.SameOriginOnly); err != nil {
			return err
		}
	}
	for id := range s.state.Accounts {
		if _, ok := next.Accounts[id]; !ok {
			if _, err = tx.Exec("DELETE FROM accounts WHERE id=?", id); err != nil {
				return err
			}
		}
	}
	for id, a := range next.Accounts {
		if old, ok := s.state.Accounts[id]; ok && Fingerprint(old) == Fingerprint(a) {
			continue
		}
		_, err = tx.Exec(`INSERT INTO accounts VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,email=excluded.email,password=excluded.password,enabled=excluded.enabled,revision=excluded.revision,access_token=excluded.access_token,refresh_token=excluded.refresh_token,user_info=excluded.user_info,login_at=excluded.login_at,quota=excluded.quota,last_error=excluded.last_error,updated_at=excluded.updated_at`, a.ID, a.Name, a.Email, a.Password, a.Enabled, a.Revision, a.Session.AccessToken, a.Session.RefreshToken, jsonText(a.Session.UserInfo), timeText(a.Session.LoginAt), jsonText(a.Quota), a.LastError, timeText(a.CreatedAt), timeText(a.UpdatedAt))
		if err != nil {
			return err
		}
		if s.hasTableLocked("quota_disabled_accounts") {
			if a.QuotaDisabled {
				_, err = tx.Exec("INSERT OR IGNORE INTO quota_disabled_accounts(account_id) VALUES(?)", id)
			} else {
				_, err = tx.Exec("DELETE FROM quota_disabled_accounts WHERE account_id=?", id)
			}
			if err != nil {
				return err
			}
		}
		if _, err = tx.Exec("DELETE FROM downloads WHERE account_id=?", id); err != nil {
			return err
		}
		for _, d := range a.Downloads {
			_, err = tx.Exec("INSERT INTO downloads VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", id, d.Name, d.Signature, d.TaskID, d.State, d.Link, jsonText(d.Fields), d.Limit, d.Total, timeText(d.CreatedAt), timeText(d.ExpiresAt), d.Error)
			if err != nil {
				return err
			}
		}
	}
	for id := range s.state.Jobs {
		if _, ok := next.Jobs[id]; !ok {
			if _, err = tx.Exec("DELETE FROM jobs WHERE id=?", id); err != nil {
				return err
			}
		}
	}
	for id, j := range next.Jobs {
		if old, ok := s.state.Jobs[id]; ok && Fingerprint(old) == Fingerprint(j) {
			continue
		}
		finished := ""
		if j.FinishedAt != nil {
			finished = timeText(*j.FinishedAt)
		}
		_, err = tx.Exec(`INSERT INTO jobs VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET account_id=excluded.account_id,status=excluded.status,stage=excluded.stage,message=excluded.message,updated_at=excluded.updated_at,finished_at=excluded.finished_at,error=excluded.error,result=excluded.result`, j.ID, j.Kind, j.AccountID, j.Status, j.Stage, j.Message, timeText(j.CreatedAt), timeText(j.UpdatedAt), finished, jsonText(j.Error), jsonText(j.Result), j.RequestHash, j.IdempotencyHash)
		if err != nil {
			return err
		}
		if j.Terminal() && s.hasTableLocked("api_token_requests") && s.hasTableLocked("api_token_policies") {
			if err = settleJobTokenRequests(tx, j.ID); err != nil {
				return err
			}
		}
	}
	if after != nil {
		if err = after(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func cloneState(state State) State {
	b, err := json.Marshal(state)
	if err != nil {
		panic("invalid state")
	}
	var copy State
	if decodeJSON(b, &copy) != nil {
		panic("invalid state")
	}
	return copy
}
func (s *Store) Snapshot() State { s.mu.RLock(); defer s.mu.RUnlock(); return cloneState(s.state) }

func (s *Store) taskLimit() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Settings.MaxConcurrentTasks
}

func (s *Store) maxPageSize() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Settings.MaxPageSize
}

func (s *Store) sameOriginOnly() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Settings.SameOriginOnly
}

func (s *Store) Update(fn func(*State) error) error {
	return s.update(fn, nil)
}

func (s *Store) update(fn func(*State) error, after func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return NewError(503, "store_closed", "后端正在关闭")
	}
	next := cloneState(s.state)
	if err := fn(&next); err != nil {
		return err
	}
	if s.hasTableLocked("quota_disabled_accounts") {
		applyAccountQuotaPolicy(&next)
	}
	if err := s.persist(next, after); err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			return typed
		}
		return NewError(500, "storage_failed", "SQLite 保存失败，请检查数据目录空间和权限")
	}
	s.state = next
	return nil
}

func (s *Store) UpdateAccount(id, revision, settingsRevision string, fn func(*Account) error) error {
	return s.Update(func(state *State) error {
		a, ok := state.Accounts[id]
		if !ok {
			return NewError(404, "account_not_found", "账号不存在")
		}
		if a.Revision != revision || state.SettingsRevision != settingsRevision {
			return NewError(409, "configuration_changed", "账号或连接配置已变化，本次任务停止")
		}
		if err := fn(&a); err != nil {
			return err
		}
		a.UpdatedAt = time.Now().UTC()
		state.Accounts[id] = a
		return nil
	})
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.db.Close()
	lockErr := unlockDirectory(s.lock)
	s.lock = nil
	if err != nil {
		return err
	}
	return lockErr
}

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (s *Store) SaveResult(id string, result *SearchResult) error {
	if !idPattern.MatchString(id) {
		return NewError(400, "invalid_id", "任务编号无效")
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.Exec("INSERT INTO search_results VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET result_json=excluded.result_json,created_at=excluded.created_at", id, string(b), timeText(time.Now()))
	if err != nil {
		return NewError(500, "result_save_failed", "查询结果写入 SQLite 失败")
	}
	return nil
}

func (s *Store) ReadResult(id string) (*SearchResult, error) {
	if !idPattern.MatchString(id) {
		return nil, NewError(400, "invalid_id", "任务编号无效")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lock == nil {
		return nil, NewError(503, "store_closed", "后端正在关闭")
	}
	var raw string
	err := s.db.QueryRow("SELECT result_json FROM search_results WHERE job_id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NewError(404, "result_not_found", "查询结果不存在")
	}
	if err != nil {
		return nil, NewError(500, "result_read_failed", "无法读取查询结果")
	}
	var result SearchResult
	if decodeJSON([]byte(raw), &result) != nil {
		return nil, NewError(500, "result_read_failed", "查询结果格式损坏")
	}
	return &result, nil
}
