package backend

import (
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Policies and in-flight reservations live beside the existing token table.
// Existing tokens start unlimited; no account or authentication data is copied.
const tokenPolicySchema = `
CREATE TABLE IF NOT EXISTS api_token_policies (
 token_id TEXT PRIMARY KEY REFERENCES api_tokens(id) ON DELETE CASCADE,
 expires_at TEXT, request_limit INTEGER NOT NULL DEFAULT 0 CHECK(request_limit>=0),
 data_limit INTEGER NOT NULL DEFAULT 0 CHECK(data_limit>=0),
 used_requests INTEGER NOT NULL DEFAULT 0 CHECK(used_requests>=0),
 used_data INTEGER NOT NULL DEFAULT 0 CHECK(used_data>=0)
);
INSERT OR IGNORE INTO api_token_policies(token_id) SELECT id FROM api_tokens;
CREATE TABLE IF NOT EXISTS api_token_requests (
 id TEXT PRIMARY KEY, token_id TEXT NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
 job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
 reserved_data INTEGER NOT NULL CHECK(reserved_data>0), created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS token_requests_token ON api_token_requests(token_id);
CREATE INDEX IF NOT EXISTS token_requests_job ON api_token_requests(job_id);`

const maxTokenLimit int64 = 9007199254740991 // Exact in both Go and JavaScript.

type APIToken struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Token             string     `json:"token"`
	Enabled           bool       `json:"enabled"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	LastUsedAt        *time.Time `json:"last_used_at"`
	ExpiresAt         *time.Time `json:"expires_at"`
	RequestLimit      int64      `json:"request_limit"`
	DataLimit         int64      `json:"data_limit"`
	UsedRequests      int64      `json:"used_requests"`
	UsedData          int64      `json:"used_data"`
	ReservedData      int64      `json:"reserved_data"`
	PendingRequests   int64      `json:"pending_requests"`
	RemainingRequests *int64     `json:"remaining_requests"`
	RemainingData     *int64     `json:"remaining_data"`
	Status            string     `json:"status"`
}

type TokenCreate struct {
	Name         string `json:"name"`
	ExpiresAt    string `json:"expires_at"`
	RequestLimit int64  `json:"request_limit"`
	DataLimit    int64  `json:"data_limit"`
}

type TokenPatch struct {
	Name         *string `json:"name"`
	Enabled      *bool   `json:"enabled"`
	ExpiresAt    *string `json:"expires_at"`
	RequestLimit *int64  `json:"request_limit"`
	DataLimit    *int64  `json:"data_limit"`
}

const tokenSelect = `SELECT t.id,t.name,t.token,t.enabled,t.created_at,t.updated_at,t.last_used_at,
 p.expires_at,p.request_limit,p.data_limit,p.used_requests,p.used_data,
 COALESCE((SELECT SUM(r.reserved_data) FROM api_token_requests r WHERE r.token_id=t.id),0),
 (SELECT COUNT(*) FROM api_token_requests r WHERE r.token_id=t.id)
 FROM api_tokens t JOIN api_token_policies p ON p.token_id=t.id`

func tokenName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 128 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", NewError(400, "invalid_name", "Token 名称须为 1–128 个字符，不能包含控制字符")
	}
	return name, nil
}

func tokenExpiry(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || t.Year() < 1970 || t.Year() > 9999 {
		return nil, NewError(400, "invalid_expiry", "有效期须为带时区的日期时间，留空表示永久有效")
	}
	t = t.UTC()
	return &t, nil
}

func validateTokenLimits(requests, data int64) error {
	if requests < 0 || data < 0 || requests > maxTokenLimit || data > maxTokenLimit {
		return NewError(400, "invalid_token_limit", "请求次数和查询量上限须为 0–9007199254740991 的整数，0 表示不限")
	}
	return nil
}

func (t *APIToken) summarize() {
	t.RemainingRequests, t.RemainingData = nil, nil
	if t.RequestLimit > 0 {
		n := max(int64(0), t.RequestLimit-t.UsedRequests)
		t.RemainingRequests = &n
	}
	if t.DataLimit > 0 {
		n := max(int64(0), t.DataLimit-t.UsedData-t.ReservedData)
		t.RemainingData = &n
	}
	switch {
	case !t.Enabled:
		t.Status = "disabled"
	case t.ExpiresAt != nil && !t.ExpiresAt.After(time.Now()):
		t.Status = "expired"
	case t.RemainingRequests != nil && *t.RemainingRequests == 0:
		t.Status = "request_exhausted"
	case t.RemainingData != nil && *t.RemainingData == 0:
		t.Status = "data_exhausted"
	default:
		t.Status = "active"
	}
}

func scanAPIToken(row interface{ Scan(...any) error }) (APIToken, error) {
	var token APIToken
	var created, updated string
	var used, expires sql.NullString
	err := row.Scan(&token.ID, &token.Name, &token.Token, &token.Enabled, &created, &updated, &used,
		&expires, &token.RequestLimit, &token.DataLimit, &token.UsedRequests, &token.UsedData, &token.ReservedData, &token.PendingRequests)
	if err != nil {
		return token, err
	}
	token.CreatedAt, token.UpdatedAt = parseTime(created), parseTime(updated)
	if used.Valid {
		t := parseTime(used.String)
		token.LastUsedAt = &t
	}
	if expires.Valid {
		token.ExpiresAt, err = tokenExpiry(expires.String)
		if err != nil {
			return token, err
		}
	}
	token.summarize()
	return token, nil
}

func (s *Store) listAPITokens(session string) ([]APIToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lock == nil {
		return nil, NewError(503, "store_closed", "后端正在关闭")
	}
	if err := requirePanelSession(s.db, session); err != nil {
		return nil, authStorageError(err)
	}
	if !s.hasTableLocked("api_token_policies") || !s.hasTableLocked("api_token_requests") {
		return nil, migrationRequiredError("当前数据库缺少 API Token 策略表，请先在“设置 → 数据库迁移”中执行迁移")
	}
	rows, err := s.db.Query(tokenSelect + " ORDER BY t.created_at DESC,t.id")
	if err != nil {
		return nil, authStorageError(err)
	}
	defer rows.Close()
	tokens := []APIToken{}
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, authStorageError(err)
		}
		tokens = append(tokens, token)
	}
	return tokens, authStorageError(rows.Err())
}

func (s *Store) createAPIToken(session string, input TokenCreate) (APIToken, error) {
	var token APIToken
	err := s.authTransaction(func(tx *sql.Tx) error {
		if err := requirePanelSession(tx, session); err != nil {
			return err
		}
		if !s.hasTableLocked("api_token_policies") || !s.hasTableLocked("api_token_requests") {
			return migrationRequiredError("当前数据库缺少 API Token 策略表，请先在“设置 → 数据库迁移”中执行迁移")
		}
		name, err := tokenName(input.Name)
		if err != nil {
			return err
		}
		expires, err := tokenExpiry(input.ExpiresAt)
		if err != nil {
			return err
		}
		if err = validateTokenLimits(input.RequestLimit, input.DataLimit); err != nil {
			return err
		}
		now := time.Now().UTC()
		token = APIToken{ID: NewID(), Name: name, Token: newAuthSecret("fpat_"), Enabled: true, CreatedAt: now, UpdatedAt: now, ExpiresAt: expires, RequestLimit: input.RequestLimit, DataLimit: input.DataLimit}
		if _, err = tx.Exec("INSERT INTO api_tokens(id,name,token,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?)", token.ID, token.Name, token.Token, token.Enabled, timeText(now), timeText(now)); err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO api_token_policies(token_id,expires_at,request_limit,data_limit) VALUES(?,?,?,?)", token.ID, expiryValue(expires), token.RequestLimit, token.DataLimit)
		token.summarize()
		return err
	})
	return token, err
}

func expiryValue(expires *time.Time) any {
	if expires == nil {
		return nil
	}
	return timeText(*expires)
}

func (s *Store) updateAPIToken(session, id string, patch TokenPatch) (APIToken, error) {
	var token APIToken
	err := s.authTransaction(func(tx *sql.Tx) error {
		if err := requirePanelSession(tx, session); err != nil {
			return err
		}
		if !s.hasTableLocked("api_token_policies") || !s.hasTableLocked("api_token_requests") {
			return migrationRequiredError("当前数据库缺少 API Token 策略表，请先在“设置 → 数据库迁移”中执行迁移")
		}
		var err error
		token, err = scanAPIToken(tx.QueryRow(tokenSelect+" WHERE t.id=?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return NewError(404, "token_not_found", "API Token 不存在")
		}
		if err != nil {
			return err
		}
		if patch == (TokenPatch{}) {
			return nil
		}
		if patch.Name != nil {
			if token.Name, err = tokenName(*patch.Name); err != nil {
				return err
			}
		}
		if patch.Enabled != nil {
			token.Enabled = *patch.Enabled
		}
		if patch.ExpiresAt != nil {
			if token.ExpiresAt, err = tokenExpiry(*patch.ExpiresAt); err != nil {
				return err
			}
		}
		if patch.RequestLimit != nil {
			token.RequestLimit = *patch.RequestLimit
		}
		if patch.DataLimit != nil {
			token.DataLimit = *patch.DataLimit
		}
		if err = validateTokenLimits(token.RequestLimit, token.DataLimit); err != nil {
			return err
		}
		token.UpdatedAt = time.Now().UTC()
		if _, err = tx.Exec("UPDATE api_tokens SET name=?,enabled=?,updated_at=? WHERE id=?", token.Name, token.Enabled, timeText(token.UpdatedAt), id); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE api_token_policies SET expires_at=?,request_limit=?,data_limit=? WHERE token_id=?", expiryValue(token.ExpiresAt), token.RequestLimit, token.DataLimit, id)
		token.summarize()
		return err
	})
	return token, err
}

func (s *Store) resetAPITokenUsage(session, id string) (APIToken, error) {
	var token APIToken
	err := s.authTransaction(func(tx *sql.Tx) error {
		if err := requirePanelSession(tx, session); err != nil {
			return err
		}
		if !s.hasTableLocked("api_token_policies") || !s.hasTableLocked("api_token_requests") {
			return migrationRequiredError("当前数据库缺少 API Token 策略表，请先在“设置 → 数据库迁移”中执行迁移")
		}
		var err error
		token, err = scanAPIToken(tx.QueryRow(tokenSelect+" WHERE t.id=?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return NewError(404, "token_not_found", "API Token 不存在")
		}
		if err != nil {
			return err
		}
		if token.PendingRequests > 0 {
			return NewError(409, "token_busy", "Token 仍有未完成查询，请完成后再重置用量")
		}
		token.UsedRequests, token.UsedData, token.UpdatedAt = 0, 0, time.Now().UTC()
		if _, err = tx.Exec("UPDATE api_token_policies SET used_requests=0,used_data=0 WHERE token_id=?", id); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE api_tokens SET updated_at=? WHERE id=?", timeText(token.UpdatedAt), id)
		token.summarize()
		return err
	})
	return token, err
}

func (s *Store) deleteAPIToken(session, id string) error {
	return s.authTransaction(func(tx *sql.Tx) error {
		if err := requirePanelSession(tx, session); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM api_tokens WHERE id=?", id)
		return err
	})
}

func activeAPIToken(q authQuerier, key string) (APIToken, error) {
	invalid := func() (APIToken, error) { return APIToken{}, NewError(401, "invalid_key", "[-700] 账号无效") }
	if len(key) < 32 || len(key) > 256 || strings.ContainsAny(key, " \t\r\n") {
		return invalid()
	}
	token, err := scanAPIToken(q.QueryRow(tokenSelect+" WHERE t.token=?", key))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !token.Enabled) {
		return invalid()
	}
	if err != nil {
		return APIToken{}, err
	}
	if token.Status == "expired" {
		return APIToken{}, NewError(401, "token_expired", "API Token 已过期")
	}
	return token, nil
}

func (s *Store) authenticateAPIToken(key string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lock == nil {
		return false, NewError(503, "store_closed", "后端正在关闭")
	}
	_, err := activeAPIToken(s.db, key)
	if err != nil && publicError(err).Code == "invalid_key" {
		return false, nil
	}
	return err == nil, authStorageError(err)
}
