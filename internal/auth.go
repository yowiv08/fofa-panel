package backend

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const SessionCookieName = "fofa_panel_session"

type panelIdentity struct {
	session string
}

type panelIdentityKey struct{}

func panelUnauthorized() *Error {
	return NewError(http.StatusUnauthorized, "unauthorized", "请先登录面板")
}

func invalidCredentials() *Error {
	return NewError(http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
}

func requestSessionToken(r *http.Request) string {
	cookies := r.CookiesNamed(SessionCookieName)
	if len(cookies) != 1 || len(cookies[0].Value) > 256 {
		return ""
	}
	return cookies[0].Value
}

func sessionIdentity(r *http.Request) string {
	identity, _ := r.Context().Value(panelIdentityKey{}).(panelIdentity)
	return identity.session
}

func isPublicAuthPath(path string) bool {
	switch path {
	case "/api/admin/auth/session", "/api/admin/auth/setup", "/api/admin/auth/login", "/api/admin/auth/logout":
		return true
	}
	return false
}

func (s *Server) authenticate(r *http.Request) (*http.Request, error) {
	// Management endpoints have one authentication mechanism: the panel cookie.
	if len(r.Header.Values("Authorization")) != 0 {
		return nil, NewError(http.StatusForbidden, "session_required", "管理接口只接受面板登录会话")
	}
	token := requestSessionToken(r)
	state, err := s.store.authSession(token)
	if err != nil {
		return nil, err
	}
	if !state.Authenticated {
		return nil, panelUnauthorized()
	}
	return r.WithContext(context.WithValue(r.Context(), panelIdentityKey{}, panelIdentity{session: token})), nil
}

// When enabled, the origin restriction also covers setup, login and logout.
// External clients authenticate separately through key.
func sameOriginRequest(r *http.Request) bool {
	if values := r.Header.Values("Sec-Fetch-Site"); len(values) != 0 {
		if len(values) != 1 || (values[0] != "same-origin" && values[0] != "none") {
			return false
		}
	}
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	origin, err := url.Parse(values[0])
	if err != nil || origin.Scheme != scheme || origin.Hostname() == "" || origin.User != nil || origin.Opaque != "" || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || strings.Contains(values[0], "#") {
		return false
	}
	target, err := url.Parse(scheme + "://" + r.Host)
	if err != nil || !strings.EqualFold(origin.Hostname(), target.Hostname()) {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return port(origin) == port(target)
}

func (s *Server) sessionCookiePolicy(r *http.Request) (http.SameSite, bool) {
	sameSite, secure := http.SameSiteStrictMode, r.TLS != nil
	if !s.store.sameOriginOnly() {
		// HTTPS may terminate at a reverse proxy. This header can only make the
		// cookie Secure; it never relaxes origin checks or authenticates a caller.
		if forwarded := r.Header.Values("X-Forwarded-Proto"); len(forwarded) == 1 && forwarded[0] == "https" {
			secure = true
		}
		// Browsers only accept SameSite=None cookies over HTTPS.
		if secure {
			sameSite = http.SameSiteNoneMode
		}
	}
	return sameSite, secure
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	sameSite, secure := s.sessionCookiePolicy(r)
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: token, Path: "/", HttpOnly: true,
		SameSite: sameSite, Secure: secure,
		Expires: expires, MaxAge: int(sessionLifetime.Seconds()),
	})
}

func (s *Server) expireSessionCookie(w http.ResponseWriter, r *http.Request) {
	sameSite, secure := s.sessionCookiePolicy(r)
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: "/", HttpOnly: true,
		SameSite: sameSite, Secure: secure,
		Expires: time.Unix(1, 0).UTC(), MaxAge: -1,
	})
}

func (s *Server) authRoutes() {
	s.mux.HandleFunc("GET /api/admin/auth/session", s.getAuthSession)
	s.mux.HandleFunc("POST /api/admin/auth/setup", s.setupAuth)
	s.mux.HandleFunc("POST /api/admin/auth/login", s.loginAuth)
	s.mux.HandleFunc("POST /api/admin/auth/logout", s.logoutAuth)
	s.mux.HandleFunc("PATCH /api/admin/auth/credentials", s.patchAuthCredentials)
	s.mux.HandleFunc("GET /api/admin/tokens", s.getTokens)
	s.mux.HandleFunc("POST /api/admin/tokens", s.postToken)
	s.mux.HandleFunc("PATCH /api/admin/tokens/{id}", s.patchToken)
	s.mux.HandleFunc("POST /api/admin/tokens/{id}/reset-usage", s.resetTokenUsage)
	s.mux.HandleFunc("DELETE /api/admin/tokens/{id}", s.deleteToken)
}

type authCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) getAuthSession(w http.ResponseWriter, r *http.Request) {
	// This public endpoint describes the browser session, never a Bearer token.
	state, err := s.store.authSession(requestSessionToken(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) setupAuth(w http.ResponseWriter, r *http.Request) {
	var body authCredentials
	if err := readAuthJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	state, token, created, err := s.store.initializeAdmin(body.Username, body.Password, true)
	if err != nil {
		writeError(w, err)
		return
	}
	if !created {
		writeError(w, NewError(http.StatusConflict, "already_initialized", "面板管理员已初始化，请登录"))
		return
	}
	s.setSessionCookie(w, r, token, *state.ExpiresAt)
	writeJSON(w, http.StatusCreated, state)
}

func (s *Server) loginAuth(w http.ResponseWriter, r *http.Request) {
	var body authCredentials
	if err := readAuthJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	state, token, err := s.store.loginAdmin(body.Username, body.Password, requestSessionToken(r))
	if err != nil {
		writeError(w, err)
		return
	}
	s.setSessionCookie(w, r, token, *state.ExpiresAt)
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) logoutAuth(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := readAuthJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	if err := s.store.logoutAdmin(requestSessionToken(r)); err != nil {
		writeError(w, err)
		return
	}
	s.expireSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) patchAuthCredentials(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username        string `json:"username"`
		Password        string `json:"password"`
		CurrentPassword string `json:"current_password"`
	}
	if err := readAuthJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	state, token, err := s.store.changeAdminCredentials(sessionIdentity(r), body.Username, body.Password, body.CurrentPassword)
	if err != nil {
		writeError(w, err)
		return
	}
	s.setSessionCookie(w, r, token, *state.ExpiresAt)
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) getTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.listAPITokens(sessionIdentity(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens, "total": len(tokens)})
}

func (s *Server) postToken(w http.ResponseWriter, r *http.Request) {
	var body TokenCreate
	if err := readAuthJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	token, err := s.store.createAPIToken(sessionIdentity(r), body)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, token)
}

func (s *Server) patchToken(w http.ResponseWriter, r *http.Request) {
	var body TokenPatch
	if err := readAuthJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	token, err := s.store.updateAPIToken(sessionIdentity(r), r.PathValue("id"), body)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, token)
}

func (s *Server) resetTokenUsage(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := readAuthJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	token, err := s.store.resetAPITokenUsage(sessionIdentity(r), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, token)
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	if err := s.store.deleteAPIToken(sessionIdentity(r), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
