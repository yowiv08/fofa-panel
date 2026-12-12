package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
)

const Version = "0.1.0"

type ServerOptions struct {
	// UIFS is optional and must be rooted at the built UI, never the project or data directory.
	UIFS fs.FS
}

type Server struct {
	store     *Store
	jobs      *jobRunner
	opts      ServerOptions
	mux       *http.ServeMux
	newClient func(Config) (*Client, error)
	dispatch  atomic.Uint64
}

func NewServer(store *Store, opts ServerOptions) (*Server, error) {
	if store == nil {
		return nil, errors.New("store is required")
	}
	s := &Server{store: store, jobs: newJobRunner(store), opts: opts, mux: http.NewServeMux(), newClient: NewClient}
	s.routes()
	return s, nil
}

func (s *Server) Close(ctx context.Context) error { return s.jobs.close(ctx) }

func (s *Server) routes() {
	s.authRoutes()
	s.mux.HandleFunc("GET /api/admin/pool", s.getPool)
	s.mux.HandleFunc("GET /api/admin/settings", s.getSettings)
	s.mux.HandleFunc("PATCH /api/admin/settings", s.patchSettings)
	s.mux.HandleFunc("GET /api/admin/database/migration", s.getDatabaseMigration)
	s.mux.HandleFunc("POST /api/admin/database/migrate", s.migrateDatabase)
	s.mux.HandleFunc("GET /api/admin/accounts", s.listAccounts)
	s.mux.HandleFunc("POST /api/admin/accounts", s.createAccount)
	s.mux.HandleFunc("POST /api/admin/accounts/import", s.importAccounts)
	s.mux.HandleFunc("POST /api/admin/accounts/batch-login", s.batchLoginAccounts)
	s.mux.HandleFunc("GET /api/admin/accounts/{id}", s.getAccount)
	s.mux.HandleFunc("PATCH /api/admin/accounts/{id}", s.patchAccount)
	s.mux.HandleFunc("DELETE /api/admin/accounts/{id}", s.deleteAccount)
	s.mux.HandleFunc("DELETE /api/admin/accounts/{id}/session", s.clearSession)
	s.mux.HandleFunc("POST /api/admin/accounts/{id}/login", s.loginAccount)
	s.mux.HandleFunc("POST /api/admin/accounts/{id}/quota", s.refreshQuota)
	s.mux.HandleFunc("GET /api/admin/accounts/{id}/downloads", s.listAccountDownloads)
	s.mux.HandleFunc("POST /api/admin/search", s.startSearch)
	s.mux.HandleFunc("GET /api/admin/jobs", s.listJobs)
	s.mux.HandleFunc("POST /api/admin/jobs/cancel", s.cancelJobs)
	s.mux.HandleFunc("GET /api/admin/jobs/{id}", s.getJob)
	s.mux.HandleFunc("POST /api/admin/jobs/{id}/cancel", s.cancelJob)
	s.mux.HandleFunc("DELETE /api/admin/jobs/{id}", s.deleteJob)
	s.mux.HandleFunc("GET /api/admin/jobs/{id}/result", s.getResult)
	s.mux.HandleFunc("GET /api/admin/jobs/{id}/export", s.exportResult)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	publicAPI := r.URL.Path == "/api/v1" || strings.HasPrefix(r.URL.Path, "/api/v1/")
	requestID := NewID()
	w.Header().Set("X-Request-ID", requestID)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	defer func() {
		if recover() != nil {
			slog.Error("request panic", "request_id", requestID)
			if publicAPI {
				writePublicError(w, NewError(500, "internal_error", "请求处理失败"))
			} else {
				writeError(w, NewError(500, "internal_error", "请求处理失败"))
			}
		}
	}()
	sameOriginOnly := s.store.sameOriginOnly()
	if sameOriginOnly && !sameOriginRequest(r) {
		err := NewError(http.StatusForbidden, "origin_denied", "已启用同源访问限制，请从面板同源页面访问或在设置中关闭")
		if publicAPI {
			writePublicError(w, err)
		} else {
			writeError(w, err)
		}
		return
	}
	if removedPublicRoute(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	api := r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/")
	if !api {
		if s.opts.UIFS != nil {
			s.serveUI(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if !sameOriginOnly && s.allowCrossOrigin(w, r, publicAPI) {
		return
	}
	if publicAPI {
		s.servePublic(w, r)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/admin/") || !validUIPath(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	if !isPublicAuthPath(r.URL.Path) {
		var err error
		r, err = s.authenticate(r)
		if err != nil {
			writeError(w, err)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	e := publicError(err)
	status := e.Status
	if status < 400 || status > 599 {
		status = 500
	}
	writeJSON(w, status, map[string]any{"error": e, "request_id": w.Header().Get("X-Request-ID")})
}

func readJSON(w http.ResponseWriter, r *http.Request, value any, optional bool) error {
	if r.ContentLength == 0 && optional {
		return nil
	}
	if content := r.Header.Get("Content-Type"); content != "" {
		media, _, err := mime.ParseMediaType(content)
		if err != nil || media != "application/json" {
			return NewError(415, "content_type", "请求须使用 application/json")
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	dec.UseNumber()
	err := dec.Decode(value)
	if err == io.EOF && optional {
		return nil
	}
	if err != nil {
		return NewError(400, "invalid_json", "请求 JSON 无效、字段未知或超过 1 MiB")
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return NewError(400, "invalid_json", "请求只能包含一个 JSON 对象")
	}
	return nil
}

func (s *Server) account(id string) (Account, State, error) {
	state := s.store.Snapshot()
	a, ok := state.Accounts[id]
	if !ok {
		return Account{}, state, NewError(404, "account_not_found", "账号不存在")
	}
	return a, state, nil
}

func (s *Server) taskAccount(id string, requireSession bool) (Account, State, error) {
	a, state, err := s.account(id)
	if err != nil {
		return a, state, err
	}
	if !a.sessionAllowed() {
		return a, state, NewError(409, "account_disabled", "账号已停用")
	}
	if requireSession && a.Session.AccessToken == "" {
		return a, state, NewError(401, "not_logged_in", "请先登录该 FOFA 账号")
	}
	return a, state, nil
}

func (s *Server) startJob(w http.ResponseWriter, r *http.Request, kind string, a Account, state State, args any, work jobWork) {
	idempotency := r.Header.Get("Idempotency-Key")
	if len(idempotency) > 128 || strings.ContainsAny(idempotency, "\r\n") {
		writeError(w, NewError(400, "invalid_idempotency_key", "Idempotency-Key 最多 128 字节"))
		return
	}
	hash := Fingerprint([]any{kind, a.ID, a.Revision, state.SettingsRevision, args})
	job, reused, err := s.jobs.start(kind, a.ID, hash, idempotency, work)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Location", "/api/admin/jobs/"+job.ID)
	writeJSON(w, http.StatusAccepted, map[string]any{"job": publicJob(job), "reused": reused, "poll_after_ms": 1000})
}
