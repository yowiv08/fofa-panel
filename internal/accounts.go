package backend

import (
	"context"
	"fmt"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode"
)

func publicAccount(a Account) map[string]any {
	return map[string]any{"id": a.ID, "name": a.Name, "email": a.Email, "password": a.Password, "enabled": a.Enabled, "quota_disabled": a.QuotaDisabled, "password_configured": a.Password != "", "logged_in": a.Session.AccessToken != "" && a.Session.RefreshToken != "", "access_token": a.Session.AccessToken, "refresh_token": a.Session.RefreshToken, "login_at": a.Session.LoginAt, "user_info": a.Session.UserInfo, "quota": a.Quota, "last_error": a.LastError, "created_at": a.CreatedAt, "updated_at": a.UpdatedAt}
}

func normalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email || parsed.Name != "" || len(email) > 254 {
		return "", NewError(400, "invalid_email", "请输入有效的 FOFA 登录邮箱")
	}
	return strings.ToLower(email), nil
}

func validatePassword(password string) error {
	if password == "" || len(password) > 4096 || strings.ContainsAny(password, "\x00\r\n") {
		return NewError(400, "invalid_password", "密码必填，最多 4096 字节，不能包含换行符")
	}
	return nil
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	state := s.store.Snapshot()
	accounts := make([]Account, 0, len(state.Accounts))
	for _, a := range state.Accounts {
		accounts = append(accounts, a)
	}
	slices.SortFunc(accounts, func(a, b Account) int { return a.CreatedAt.Compare(b.CreatedAt) })
	items := make([]map[string]any, 0, len(accounts))
	for _, a := range accounts {
		items = append(items, publicAccount(a))
	}
	writeJSON(w, 200, map[string]any{"accounts": items, "total": len(items)})
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	a, _, err := s.account(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, publicAccount(a))
}

type accountInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Enabled  *bool  `json:"enabled"`
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	var body accountInput
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	email, err := normalizeEmail(body.Email)
	if err != nil {
		writeError(w, err)
		return
	}
	if err = validatePassword(body.Password); err != nil {
		writeError(w, err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if len(name) > 128 {
		writeError(w, NewError(400, "invalid_name", "账号名称最多 128 字节"))
		return
	}
	if name == "" {
		name = email
	}
	now := time.Now().UTC()
	a := Account{ID: NewID(), Name: name, Email: email, Password: body.Password, Enabled: true, Revision: NewID(), CreatedAt: now, UpdatedAt: now, Downloads: []DownloadRecord{}}
	if body.Enabled != nil {
		a.Enabled = *body.Enabled
	}
	err = s.store.Update(func(state *State) error {
		for _, existing := range state.Accounts {
			if existing.Email == email {
				return NewError(409, "duplicate_account", "此邮箱已经存在")
			}
		}
		state.Accounts[a.ID] = a
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 201, publicAccount(a))
}

func (s *Server) patchAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     *string `json:"name"`
		Email    *string `json:"email"`
		Password *string `json:"password"`
		Enabled  *bool   `json:"enabled"`
	}
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	if body.Email != nil {
		v, err := normalizeEmail(*body.Email)
		if err != nil {
			writeError(w, err)
			return
		}
		body.Email = &v
	}
	if body.Password != nil {
		if err := validatePassword(*body.Password); err != nil {
			writeError(w, err)
			return
		}
	}
	if body.Name != nil && len(strings.TrimSpace(*body.Name)) > 128 {
		writeError(w, NewError(400, "invalid_name", "账号名称最多 128 字节"))
		return
	}
	id := r.PathValue("id")
	var saved Account
	changed := false
	err := s.store.Update(func(state *State) error {
		a, ok := state.Accounts[id]
		if !ok {
			return NewError(404, "account_not_found", "账号不存在")
		}
		credentialsChanged := (body.Email != nil && *body.Email != a.Email) || (body.Password != nil && *body.Password != a.Password)
		if body.Email != nil {
			for otherID, other := range state.Accounts {
				if otherID != id && other.Email == *body.Email {
					return NewError(409, "duplicate_account", "此邮箱已经存在")
				}
			}
			a.Email = *body.Email
		}
		if body.Password != nil {
			a.Password = *body.Password
		}
		if body.Name != nil {
			a.Name = strings.TrimSpace(*body.Name)
			if a.Name == "" {
				a.Name = a.Email
			}
		}
		changed = credentialsChanged || (body.Enabled != nil && (*body.Enabled != a.Enabled || a.QuotaDisabled))
		if body.Enabled != nil {
			a.Enabled = *body.Enabled
			a.QuotaDisabled = false
		}
		if credentialsChanged {
			a.Session = Session{}
			a.Quota = nil
			a.Downloads = []DownloadRecord{}
			a.LastError = ""
		}
		if changed {
			a.Revision = NewID()
		}
		a.applyQuotaThreshold(state.Settings.QueryThreshold)
		a.UpdatedAt = time.Now().UTC()
		state.Accounts[id] = a
		saved = a
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	if changed {
		s.jobs.cancelAccount(id)
	}
	writeJSON(w, 200, publicAccount(saved))
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.store.Update(func(state *State) error {
		if _, ok := state.Accounts[id]; !ok {
			return NewError(404, "account_not_found", "账号不存在")
		}
		delete(state.Accounts, id)
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	s.jobs.cancelAccount(id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clearSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var saved Account
	err := s.store.Update(func(state *State) error {
		a, ok := state.Accounts[id]
		if !ok {
			return NewError(404, "account_not_found", "账号不存在")
		}
		a.Session = Session{}
		a.Quota = nil
		a.LastError = ""
		a.applyQuotaThreshold(state.Settings.QueryThreshold)
		a.Revision = NewID()
		a.UpdatedAt = time.Now().UTC()
		state.Accounts[id] = a
		saved = a
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	s.jobs.cancelAccount(id)
	writeJSON(w, 200, publicAccount(saved))
}

func (s *Server) importAccounts(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	lines := strings.Split(strings.ReplaceAll(body.Text, "\r\n", "\n"), "\n")
	if len(lines) > 1001 {
		writeError(w, NewError(400, "import_too_large", "每次最多导入 1000 行"))
		return
	}
	var parsed []accountInput
	seen := map[string]bool{}
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var email, password string
		if pos := strings.Index(line, "---"); pos >= 0 {
			email, password = line[:pos], line[pos+3:]
		} else if pos := strings.IndexFunc(line, unicode.IsSpace); pos >= 0 {
			email, password = line[:pos], line[pos:]
		}
		email, err := normalizeEmail(email)
		password = strings.TrimSpace(password)
		if err != nil || validatePassword(password) != nil {
			writeError(w, NewError(400, "invalid_import", fmt.Sprintf("第 %d 行格式无效；使用 邮箱<Tab>密码 或 邮箱---密码", i+1)))
			return
		}
		if seen[email] {
			continue
		}
		seen[email] = true
		parsed = append(parsed, accountInput{Email: email, Password: password})
	}
	if len(parsed) == 0 {
		writeError(w, NewError(400, "empty_import", "没有可导入的账号"))
		return
	}
	created, updated := 0, 0
	changedIDs := []string{}
	ids := []string{}
	err := s.store.Update(func(state *State) error {
		for _, input := range parsed {
			var found Account
			for _, existing := range state.Accounts {
				if existing.Email == input.Email {
					found = existing
					break
				}
			}
			now := time.Now().UTC()
			if found.ID == "" {
				found = Account{ID: NewID(), Name: input.Email, Email: input.Email, Password: input.Password, Enabled: true, Revision: NewID(), CreatedAt: now, UpdatedAt: now, Downloads: []DownloadRecord{}}
				created++
			} else {
				updated++
				if found.Password != input.Password {
					found.Password = input.Password
					found.Revision = NewID()
					found.Session = Session{}
					found.Quota = nil
					found.Downloads = []DownloadRecord{}
					found.LastError = ""
					found.UpdatedAt = now
					changedIDs = append(changedIDs, found.ID)
				}
			}
			state.Accounts[found.ID] = found
			ids = append(ids, found.ID)
		}
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	for _, id := range changedIDs {
		s.jobs.cancelAccount(id)
	}
	writeJSON(w, 200, map[string]any{"created": created, "matched": updated, "account_ids": ids})
}

func publicSettings(cfg Config) map[string]any {
	origins := cfg.DownloadOrigins
	if origins == nil {
		origins = []string{}
	}
	return map[string]any{"max_concurrent_tasks": cfg.MaxConcurrentTasks, "captcha_provider": cfg.CaptchaProvider, "captcha_api": cfg.CaptchaAPI, "captcha_configured": cfg.captchaConfigured(), "yescaptcha_key": cfg.YesCaptchaKey, "yescaptcha_configured": cfg.YesCaptchaKey != "", "yescaptcha_endpoint": cfg.YesCaptchaEndpoint, "proxy_url": cfg.ProxyURL, "download_origins": origins, "query_threshold": cfg.QueryThreshold, "max_page_size": cfg.MaxPageSize, "same_origin_only": cfg.SameOriginOnly}
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, publicSettings(s.store.Snapshot().Settings))
}

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxConcurrentTasks *int              `json:"max_concurrent_tasks"`
		QueryThreshold     *int              `json:"query_threshold"`
		MaxPageSize        *int              `json:"max_page_size"`
		SameOriginOnly     *bool             `json:"same_origin_only"`
		CaptchaProvider    *string           `json:"captcha_provider"`
		CaptchaAPI         *CaptchaAPIConfig `json:"captcha_api"`
		YesCaptchaKey      *string           `json:"yescaptcha_key"`
		YesCaptchaEndpoint *string           `json:"yescaptcha_endpoint"`
		ProxyURL           *string           `json:"proxy_url"`
		DownloadOrigins    *[]string         `json:"download_origins"`
	}
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	var saved Config
	connectionChanged := false
	err := s.store.Update(func(state *State) error {
		cfg := state.Settings
		before := Fingerprint(cfg)
		if body.CaptchaProvider != nil {
			cfg.CaptchaProvider = *body.CaptchaProvider
		}
		if body.CaptchaAPI != nil {
			cfg.CaptchaAPI = *body.CaptchaAPI
		}
		if body.YesCaptchaKey != nil {
			cfg.YesCaptchaKey = strings.TrimSpace(*body.YesCaptchaKey)
			if len(cfg.YesCaptchaKey) > 512 {
				return NewError(400, "invalid_settings", "YesCaptcha Key 过长")
			}
		}
		if body.YesCaptchaEndpoint != nil {
			cfg.YesCaptchaEndpoint = *body.YesCaptchaEndpoint
		}
		if body.ProxyURL != nil {
			cfg.ProxyURL = strings.TrimSpace(*body.ProxyURL)
		}
		if body.DownloadOrigins != nil {
			cfg.DownloadOrigins = *body.DownloadOrigins
		}
		connectionChanged = before != Fingerprint(cfg)
		if body.SameOriginOnly != nil {
			cfg.SameOriginOnly = *body.SameOriginOnly
		}
		if body.MaxConcurrentTasks != nil {
			cfg.MaxConcurrentTasks = *body.MaxConcurrentTasks
		}
		if body.QueryThreshold != nil {
			if *body.QueryThreshold < 1 {
				return NewError(400, "invalid_settings", "直接查询阈值须为正整数")
			}
			cfg.QueryThreshold = *body.QueryThreshold
		}
		if body.MaxPageSize != nil {
			if *body.MaxPageSize < 1 {
				return NewError(400, "invalid_settings", "每页条数上限须为正整数")
			}
			cfg.MaxPageSize = *body.MaxPageSize
		}
		if err := cfg.Validate(); err != nil {
			return err
		}
		state.Settings = cfg
		if connectionChanged {
			state.SettingsRevision = NewID()
		}
		saved = cfg
		return nil
	})
	if err != nil {
		writeError(w, err)
		return
	}
	if connectionChanged {
		s.jobs.cancelAll()
	}
	s.jobs.dispatchQueued()
	writeJSON(w, 200, publicSettings(saved))
}

func (s *Server) checkTask(a Account, state State) error {
	current := s.store.Snapshot()
	latest, ok := current.Accounts[a.ID]
	if !ok || latest.Revision != a.Revision || current.SettingsRevision != state.SettingsRevision || !latest.sessionAllowed() {
		return NewError(409, "configuration_changed", "账号或连接配置已变化，请重新提交任务")
	}
	return nil
}

func (s *Server) recordAccountError(a Account, state State, err error) {
	if err == nil {
		return
	}
	e := publicError(err)
	_ = s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
		current.LastError = e.Message
		if e.Code == "session_expired" {
			current.Session.AccessToken = ""
			current.Session.RefreshToken = ""
		}
		return nil
	})
}

func (s *Server) loginAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TurnstileToken string `json:"turnstile_token"`
	}
	if err := readJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	if len(body.TurnstileToken) > 16384 {
		writeError(w, NewError(400, "invalid_token", "验证码 token 过长"))
		return
	}
	a, state, err := s.taskAccount(r.PathValue("id"), false)
	if err != nil {
		writeError(w, err)
		return
	}
	if body.TurnstileToken == "" && !state.Settings.captchaConfigured() {
		writeError(w, NewError(400, "captcha_required", "请先配置验证码服务或填写本次验证码 Token"))
		return
	}
	s.startJob(w, r, "login", a, state, Fingerprint(body.TurnstileToken), s.loginWork(a, state, body.TurnstileToken))
}

func (s *Server) loginWork(a Account, state State, turnstileToken string) jobWork {
	return func(ctx context.Context, progress func(string, string)) (*SearchResult, map[string]any, error) {
		if err := s.checkTask(a, state); err != nil {
			return nil, nil, err
		}
		client, err := s.newClient(state.Settings)
		if err != nil {
			return nil, nil, err
		}
		defer client.Close()
		session, err := client.Login(ctx, a.Email, a.Password, turnstileToken, progress)
		if err != nil {
			s.recordAccountError(a, state, err)
			return nil, nil, err
		}
		err = s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
			current.Session = session
			current.Quota = nil
			current.LastError = ""
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		progress("quota", "登录成功，正在读取账号额度")
		if err = client.Open(ctx, session); err != nil {
			s.recordAccountError(a, state, err)
			return nil, nil, err
		}
		quota, err := client.Quota(ctx)
		if err != nil {
			s.recordAccountError(a, state, err)
			return nil, nil, err
		}
		err = s.accountHooks(a, state).SaveQuota(quota, client.profile)
		return nil, map[string]any{"account_id": a.ID, "logged_in": true, "login_at": session.LoginAt, "quota": quota}, err
	}
}

func (s *Server) refreshQuota(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := readJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	a, state, err := s.taskAccount(r.PathValue("id"), true)
	if err != nil {
		writeError(w, err)
		return
	}
	s.startJob(w, r, "quota", a, state, nil, func(ctx context.Context, progress func(string, string)) (*SearchResult, map[string]any, error) {
		if err := s.checkTask(a, state); err != nil {
			return nil, nil, err
		}
		client, err := s.newClient(state.Settings)
		if err != nil {
			return nil, nil, err
		}
		defer client.Close()
		progress("quota", "正在刷新 FOFA 额度")
		if err = client.Open(ctx, a.Session); err != nil {
			s.recordAccountError(a, state, err)
			return nil, nil, err
		}
		q, err := client.Quota(ctx)
		if err != nil {
			s.recordAccountError(a, state, err)
			return nil, nil, err
		}
		err = s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
			current.Quota = &q
			current.Session.UserInfo = client.profile
			current.LastError = ""
			return nil
		})
		return nil, map[string]any{"account_id": a.ID, "quota": q}, err
	})
}

func (s *Server) listAccountDownloads(w http.ResponseWriter, r *http.Request) {
	a, _, err := s.account(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"downloads": a.Downloads})
}
