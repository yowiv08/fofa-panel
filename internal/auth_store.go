package backend

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const authSchema = `
CREATE TABLE panel_admin (
 id INTEGER PRIMARY KEY CHECK(id=1), username TEXT NOT NULL,
 password TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE panel_sessions (
 token TEXT PRIMARY KEY, admin_id INTEGER NOT NULL REFERENCES panel_admin(id) ON DELETE CASCADE,
 created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL
);
CREATE INDEX panel_sessions_expiry ON panel_sessions(expires_at);
CREATE TABLE api_tokens (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, token TEXT NOT NULL UNIQUE,
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL, last_used_at TEXT
);`

const sessionLifetime = 7 * 24 * time.Hour

type PanelUser struct {
	Username string `json:"username"`
}

type AuthSession struct {
	Initialized   bool       `json:"initialized"`
	Authenticated bool       `json:"authenticated"`
	User          *PanelUser `json:"user"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

type authQuerier interface {
	QueryRow(string, ...any) *sql.Row
}

func authStorageError(err error) error {
	if err == nil {
		return nil
	}
	var public *Error
	if errors.As(err, &public) {
		return public
	}
	return NewError(500, "storage_failed", "无法读取或保存认证数据，请检查 SQLite 数据目录")
}

func (s *Store) authTransaction(fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return NewError(503, "store_closed", "后端正在关闭")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return authStorageError(err)
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return authStorageError(err)
	}
	return authStorageError(tx.Commit())
}

func loadAuthSession(q authQuerier, token string, now time.Time) (AuthSession, error) {
	var username string
	var expires sql.NullInt64
	err := q.QueryRow(`SELECT a.username,s.expires_at FROM panel_admin a
 LEFT JOIN panel_sessions s ON s.admin_id=a.id AND s.token=? AND s.expires_at>?
 WHERE a.id=1`, token, now.Unix()).Scan(&username, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthSession{}, nil
	}
	if err != nil {
		return AuthSession{}, err
	}
	state := AuthSession{Initialized: true}
	if expires.Valid {
		until := time.Unix(expires.Int64, 0).UTC()
		state.Authenticated, state.User, state.ExpiresAt = true, &PanelUser{Username: username}, &until
	}
	return state, nil
}

func (s *Store) authSession(token string) (AuthSession, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lock == nil {
		return AuthSession{}, NewError(503, "store_closed", "后端正在关闭")
	}
	state, err := loadAuthSession(s.db, token, time.Now())
	return state, authStorageError(err)
}

func requirePanelSession(q authQuerier, token string) error {
	state, err := loadAuthSession(q, token, time.Now())
	if err != nil {
		return err
	}
	if !state.Authenticated {
		return panelUnauthorized()
	}
	return nil
}

func normalizeAdminCredentials(username, password string) (string, error) {
	username = strings.TrimSpace(username)
	if !utf8.ValidString(username) || utf8.RuneCountInString(username) < 1 || utf8.RuneCountInString(username) > 64 || strings.ContainsFunc(username, unicode.IsControl) {
		return "", NewError(400, "invalid_username", "用户名须为 1–64 个字符，不能包含控制字符")
	}
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < 8 || utf8.RuneCountInString(password) > 128 || strings.TrimSpace(password) == "" || strings.ContainsFunc(password, unicode.IsControl) {
		return "", NewError(400, "invalid_password", "密码须为 8–128 个字符，不能全为空白或包含控制字符")
	}
	return username, nil
}

func equalSecret(a, b string) bool {
	left, right := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(left[:], right[:]) == 1
}

func newAuthSecret(prefix string) string {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:])
}

func createPanelSession(tx *sql.Tx, username string, now time.Time) (AuthSession, string, error) {
	if _, err := tx.Exec("DELETE FROM panel_sessions WHERE expires_at<=?", now.Unix()); err != nil {
		return AuthSession{}, "", err
	}
	token := newAuthSecret("fps_")
	expires := now.UTC().Truncate(time.Second).Add(sessionLifetime)
	_, err := tx.Exec("INSERT INTO panel_sessions(token,admin_id,created_at,expires_at) VALUES(?,1,?,?)", token, now.Unix(), expires.Unix())
	if err != nil {
		return AuthSession{}, "", err
	}
	return AuthSession{Initialized: true, Authenticated: true, User: &PanelUser{Username: username}, ExpiresAt: &expires}, token, nil
}

// InitAdmin optionally bootstraps a fresh store. Existing credentials are never
// overwritten or revalidated against the supplied values. It creates no session.
func (s *Store) InitAdmin(username, password string) (bool, error) {
	_, _, created, err := s.initializeAdmin(username, password, false)
	return created, err
}

func (s *Store) initializeAdmin(username, password string, withSession bool) (AuthSession, string, bool, error) {
	var state AuthSession
	var token string
	created := false
	err := s.authTransaction(func(tx *sql.Tx) error {
		now := time.Now().UTC()
		var err error
		state, err = loadAuthSession(tx, "", now)
		if err != nil || state.Initialized {
			return err
		}
		username, err = normalizeAdminCredentials(username, password)
		if err != nil {
			return err
		}
		// The singleton primary key and transaction also serialize concurrent setup.
		if _, err = tx.Exec("INSERT INTO panel_admin(id,username,password,created_at,updated_at) VALUES(1,?,?,?,?)", username, password, timeText(now), timeText(now)); err != nil {
			return err
		}
		created, state.Initialized = true, true
		if withSession {
			state, token, err = createPanelSession(tx, username, now)
		}
		return err
	})
	if err != nil {
		return AuthSession{}, "", false, err
	}
	return state, token, created, nil
}

func (s *Store) loginAdmin(username, password, previousSession string) (AuthSession, string, error) {
	var state AuthSession
	var token string
	err := s.authTransaction(func(tx *sql.Tx) error {
		username, err := normalizeAdminCredentials(username, password)
		if err != nil {
			return invalidCredentials()
		}
		var storedUsername, storedPassword string
		err = tx.QueryRow("SELECT username,password FROM panel_admin WHERE id=1").Scan(&storedUsername, &storedPassword)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidCredentials()
		}
		if err != nil {
			return err
		}
		validUsername, validPassword := equalSecret(username, storedUsername), equalSecret(password, storedPassword)
		if !validUsername || !validPassword {
			return invalidCredentials()
		}
		if _, err = tx.Exec("DELETE FROM panel_sessions WHERE token=?", previousSession); err != nil {
			return err
		}
		state, token, err = createPanelSession(tx, storedUsername, time.Now().UTC())
		return err
	})
	return state, token, err
}

func (s *Store) logoutAdmin(token string) error {
	return s.authTransaction(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM panel_sessions WHERE token=?", token)
		return err
	})
}

func (s *Store) changeAdminCredentials(session, username, password, currentPassword string) (AuthSession, string, error) {
	var state AuthSession
	var token string
	err := s.authTransaction(func(tx *sql.Tx) error {
		if err := requirePanelSession(tx, session); err != nil {
			return err
		}
		var storedPassword string
		if err := tx.QueryRow("SELECT password FROM panel_admin WHERE id=1").Scan(&storedPassword); err != nil {
			return err
		}
		if !equalSecret(currentPassword, storedPassword) {
			return invalidCredentials()
		}
		username, err := normalizeAdminCredentials(username, password)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if _, err = tx.Exec("UPDATE panel_admin SET username=?,password=?,updated_at=? WHERE id=1", username, password, timeText(now)); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM panel_sessions"); err != nil {
			return err
		}
		state, token, err = createPanelSession(tx, username, now)
		return err
	})
	return state, token, err
}

func (s *Store) adminUsername() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var username string
	err := s.db.QueryRow("SELECT username FROM panel_admin WHERE id=1").Scan(&username)
	return username, authStorageError(err)
}
