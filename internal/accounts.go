package backend

import (
	"context"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"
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
	Name         string `json:"name"`
	Email        string `json:"email"`
	Password     string `json:"password"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Enabled      *bool  `json:"enabled"`
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	var body accountInput
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
	}
	access, refresh, err := validateSessionPair(body.AccessToken, body.RefreshToken)
	if err != nil {
		writeError(w, err)
		return
	}
	hasSession := access != ""
	var email string
	var claims tokenClaims
	if hasSession {
		if strings.TrimSpace(body.Email) != "" {
			email, err = normalizeEmail(body.Email)
			if err != nil {
				writeError(w, err)
				return
			}
		}
		claims = extractTokenClaims(access, refresh)
		if email == "" && claims.Email != "" {
			email = claims.Email
		}
		if body.Password != "" {
			if email == "" {
				writeError(w, NewError(400, "invalid_email", "填写密码时必须同时提供有效的 FOFA 登录邮箱"))
				return
			}
			if err = validatePassword(body.Password); err != nil {
				writeError(w, err)
				return
			}
		}
	} else {
		email, err = normalizeEmail(body.Email)
		if err != nil {
			writeError(w, err)
			return
		}
		if err = validatePassword(body.Password); err != nil {
			writeError(w, err)
			return
		}
	}
	name := strings.TrimSpace(body.Name)
	if len(name) > 128 {
		writeError(w, NewError(400, "invalid_name", "账号名称最多 128 字节"))
		return
	}
	if name == "" {
		name = defaultAccountName(email, claims, access)
	}
	now := time.Now().UTC()
	a := Account{ID: NewID(), Name: name, Email: email, Password: body.Password, Enabled: true, Revision: NewID(), CreatedAt: now, UpdatedAt: now, Downloads: []DownloadRecord{}}
	if hasSession {
		a.Session = Session{AccessToken: access, RefreshToken: refresh, LoginAt: now}
	}
	if body.Enabled != nil {
		a.Enabled = *body.Enabled
	}
	err = s.store.Update(func(state *State) error {
		if email != "" {
			for _, existing := range state.Accounts {
				if strings.EqualFold(existing.Email, email) {
					return NewError(409, "duplicate_account", "此邮箱已经存在")
				}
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
		Name         *string `json:"name"`
		Email        *string `json:"email"`
		Password     *string `json:"password"`
		AccessToken  *string `json:"access_token"`
		RefreshToken *string `json:"refresh_token"`
		Enabled      *bool   `json:"enabled"`
	}
	if err := readJSON(w, r, &body, false); err != nil {
		writeError(w, err)
		return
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
		nextEmail := a.Email
		if body.Email != nil {
			if strings.TrimSpace(*body.Email) == "" {
				nextEmail = ""
			} else {
				v, err := normalizeEmail(*body.Email)
				if err != nil {
					return err
				}
				nextEmail = v
			}
		}
		nextPassword := a.Password
		if body.Password != nil {
			if *body.Password == "" {
				nextPassword = ""
			} else {
				if err := validatePassword(*body.Password); err != nil {
					return err
				}
				nextPassword = *body.Password
			}
		}
		tokensProvided := body.AccessToken != nil || body.RefreshToken != nil
		nextAccess, nextRefresh := a.Session.AccessToken, a.Session.RefreshToken
		if body.AccessToken != nil {
			nextAccess = strings.TrimSpace(*body.AccessToken)
		}
		if body.RefreshToken != nil {
			nextRefresh = strings.TrimSpace(*body.RefreshToken)
		}
		if tokensProvided {
			var err error
			nextAccess, nextRefresh, err = validateSessionPair(nextAccess, nextRefresh)
			if err != nil {
				return err
			}
		}
		if nextPassword != "" && nextEmail == "" {
			return NewError(400, "invalid_email", "填写密码时必须同时提供有效的 FOFA 登录邮箱")
		}
		if body.Password != nil && nextPassword == "" && nextAccess == "" {
			return NewError(400, "invalid_password", "未保存登录令牌时密码必填")
		}
		if body.Email != nil && nextEmail == "" && nextAccess == "" {
			return NewError(400, "invalid_email", "未保存登录令牌时邮箱必填")
		}
		if nextEmail == "" && tokensProvided && nextAccess != "" {
			if claims := extractTokenClaims(nextAccess, nextRefresh); claims.Email != "" {
				conflict := false
				for otherID, other := range state.Accounts {
					if otherID != id && strings.EqualFold(other.Email, claims.Email) {
						conflict = true
						break
					}
				}
				if !conflict {
					nextEmail = claims.Email
				}
			}
		}
		if nextEmail != "" && !strings.EqualFold(nextEmail, a.Email) {
			for otherID, other := range state.Accounts {
				if otherID != id && strings.EqualFold(other.Email, nextEmail) {
					return NewError(409, "duplicate_account", "此邮箱已经存在")
				}
			}
		}
		credentialsChanged := nextEmail != a.Email || nextPassword != a.Password
		tokensChanged := tokensProvided && (nextAccess != a.Session.AccessToken || nextRefresh != a.Session.RefreshToken)
		a.Email = nextEmail
		a.Password = nextPassword
		now := time.Now().UTC()
		if body.Name != nil {
			a.Name = strings.TrimSpace(*body.Name)
			if a.Name == "" {
				a.Name = defaultAccountName(a.Email, extractTokenClaims(nextAccess, nextRefresh), nextAccess)
			}
		}
		changed = credentialsChanged || tokensChanged || (body.Enabled != nil && (*body.Enabled != a.Enabled || a.QuotaDisabled))
		if body.Enabled != nil {
			a.Enabled = *body.Enabled
			a.QuotaDisabled = false
		}
		if tokensProvided && tokensChanged {
			if nextAccess == "" {
				a.Session = Session{}
			} else {
				a.Session = Session{AccessToken: nextAccess, RefreshToken: nextRefresh, LoginAt: now}
			}
			a.Quota = nil
			a.LastError = ""
			if credentialsChanged {
				a.Downloads = []DownloadRecord{}
			}
		} else if credentialsChanged {
			a.Session = Session{}
			a.Quota = nil
			a.Downloads = []DownloadRecord{}
			a.LastError = ""
		}
		if changed {
			a.Revision = NewID()
		}
		a.applyQuotaThreshold(state.Settings.QueryThreshold)
		a.UpdatedAt = now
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
	raw := strings.TrimPrefix(body.Text, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if len(lines) > 1001 {
		writeError(w, NewError(400, "import_too_large", "每次最多导入 1000 行"))
		return
	}
	var parsed []importedAccount
	seen := map[string]bool{}
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		item, err := parseImportLine(line, i+1)
		if err != nil {
			writeError(w, err)
			return
		}
		key := item.dedupKey()
		if seen[key] {
			continue
		}
		seen[key] = true
		parsed = append(parsed, item)
	}
	if len(parsed) == 0 {
		writeError(w, NewError(400, "empty_import", "没有可导入的账号"))
		return
	}
	created, updated := 0, 0
	changedIDs := []string{}
	ids := []string{}
	seenIDs := map[string]bool{}
	finalAccounts := map[string]Account{}
	err := s.store.Update(func(state *State) error {
		for _, input := range parsed {
			found := matchExistingAccount(state.Accounts, input)
			now := time.Now().UTC()
			if found.ID == "" {
				name := defaultAccountName(input.Email, input.Claims, input.AccessToken)
				var session Session
				if input.AccessToken != "" {
					session = Session{AccessToken: input.AccessToken, RefreshToken: input.RefreshToken, LoginAt: now}
				}
				found = Account{ID: NewID(), Name: name, Email: input.Email, Password: input.Password, Enabled: true, Revision: NewID(), Session: session, CreatedAt: now, UpdatedAt: now, Downloads: []DownloadRecord{}}
				created++
			} else {
				if !seenIDs[found.ID] {
					updated++
				}
				mutated := false
				resetDownloads := false
				if input.Email != "" && found.Email == "" {
					found.Email = input.Email
					if found.Name == "" || isGeneratedAccountName(found.Name) {
						found.Name = input.Email
					}
					mutated = true
				}
				if input.Password != "" && found.Password != input.Password {
					found.Password = input.Password
					mutated = true
					resetDownloads = true
				}
				if input.AccessToken != "" {
					if found.Session.AccessToken != input.AccessToken || found.Session.RefreshToken != input.RefreshToken {
						found.Session = Session{AccessToken: input.AccessToken, RefreshToken: input.RefreshToken, LoginAt: now}
						found.Quota = nil
						found.LastError = ""
						mutated = true
					}
				} else if resetDownloads {
					found.Session = Session{}
					found.Quota = nil
					found.LastError = ""
				}
				if resetDownloads {
					found.Downloads = []DownloadRecord{}
				}
				if mutated {
					found.Revision = NewID()
					found.UpdatedAt = now
					changedIDs = append(changedIDs, found.ID)
				}
			}
			state.Accounts[found.ID] = found
			finalAccounts[found.ID] = found
			if !seenIDs[found.ID] {
				seenIDs[found.ID] = true
				ids = append(ids, found.ID)
			}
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
	withSession := 0
	loginIDs := []string{}
	for _, id := range ids {
		a := finalAccounts[id]
		if a.Session.AccessToken != "" && a.Session.RefreshToken != "" {
			withSession++
		} else if a.Email != "" && a.Password != "" && a.sessionAllowed() {
			loginIDs = append(loginIDs, id)
		}
	}
	writeJSON(w, 200, map[string]any{"created": created, "matched": updated, "with_session": withSession, "account_ids": ids, "login_account_ids": loginIDs})
}

func publicSettings(cfg Config, db DatabaseMigrationStatus) map[string]any {
	origins := cfg.DownloadOrigins
	if origins == nil {
		origins = []string{}
	}
	return map[string]any{"max_concurrent_tasks": cfg.MaxConcurrentTasks, "captcha_provider": cfg.CaptchaProvider, "captcha_api": cfg.CaptchaAPI, "captcha_configured": cfg.captchaConfigured(), "yescaptcha_key": cfg.YesCaptchaKey, "yescaptcha_configured": cfg.YesCaptchaKey != "", "yescaptcha_endpoint": cfg.YesCaptchaEndpoint, "proxy_url": cfg.ProxyURL, "download_origins": origins, "query_threshold": cfg.QueryThreshold, "max_page_size": cfg.MaxPageSize, "same_origin_only": cfg.SameOriginOnly, "database": db}
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, publicSettings(s.store.Snapshot().Settings, s.store.DatabaseMigrationStatus()))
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
	writeJSON(w, 200, publicSettings(saved, s.store.DatabaseMigrationStatus()))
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
		AccessToken    string `json:"access_token"`
		RefreshToken   string `json:"refresh_token"`
	}
	if err := readJSON(w, r, &body, true); err != nil {
		writeError(w, err)
		return
	}
	if len(body.TurnstileToken) > 16384 {
		writeError(w, NewError(400, "invalid_token", "验证码 token 过长"))
		return
	}
	access, refresh, err := validateSessionPair(body.AccessToken, body.RefreshToken)
	if err != nil {
		writeError(w, err)
		return
	}
	if access != "" && strings.TrimSpace(body.TurnstileToken) != "" {
		writeError(w, NewError(400, "invalid_login_request", "密码登录与令牌登录不能同时提交"))
		return
	}
	a, state, err := s.taskAccount(r.PathValue("id"), false)
	if err != nil {
		writeError(w, err)
		return
	}
	if access != "" {
		s.startJob(w, r, "login", a, state, Fingerprint([]string{"token", access, refresh}), s.tokenLoginWork(a, state, access, refresh))
		return
	}
	if a.Email == "" || a.Password == "" {
		writeError(w, NewError(400, "credentials_required", "该账号未填写邮箱或密码，请使用令牌登录"))
		return
	}
	if body.TurnstileToken == "" && !state.Settings.captchaConfigured() {
		writeError(w, NewError(400, "captcha_required", "请先配置验证码服务或填写本次验证码 Token"))
		return
	}
	s.startJob(w, r, "login", a, state, Fingerprint(body.TurnstileToken), s.loginWork(a, state, body.TurnstileToken))
}

func (s *Server) saveAccountQuota(a Account, state State, q Quota, profile map[string]any, session *Session) error {
	return s.store.Update(func(next *State) error {
		current, ok := next.Accounts[a.ID]
		if !ok {
			return NewError(404, "account_not_found", "账号不存在")
		}
		if current.Revision != a.Revision || next.SettingsRevision != state.SettingsRevision {
			return NewError(409, "configuration_changed", "账号或连接配置已变化，本次任务停止")
		}
		if session != nil {
			current.Session = *session
		}
		current.Quota = &q
		current.Session.UserInfo = profile
		current.LastError = ""
		applyProfileIdentity(next, &current, profile)
		current.UpdatedAt = time.Now().UTC()
		next.Accounts[a.ID] = current
		return nil
	})
}

func (s *Server) tokenLoginWork(a Account, state State, access, refresh string) jobWork {
	return func(ctx context.Context, progress func(string, string)) (*SearchResult, map[string]any, error) {
		if err := s.checkTask(a, state); err != nil {
			return nil, nil, err
		}
		client, err := s.newClient(state.Settings)
		if err != nil {
			return nil, nil, err
		}
		defer client.Close()
		session := Session{AccessToken: access, RefreshToken: refresh, LoginAt: time.Now().UTC()}
		progress("quota", "正在验证登录令牌并读取账号额度")
		if err = client.Open(ctx, session); err != nil {
			s.recordTokenLoginError(a, state, access, err)
			return nil, nil, err
		}
		quota, err := client.Quota(ctx)
		if err != nil {
			s.recordTokenLoginError(a, state, access, err)
			return nil, nil, err
		}
		session.UserInfo = client.profile
		err = s.saveAccountQuota(a, state, quota, client.profile, &session)
		return nil, map[string]any{"account_id": a.ID, "logged_in": true, "login_at": session.LoginAt, "quota": quota}, err
	}
}

func (s *Server) recordTokenLoginError(a Account, state State, access string, err error) {
	if err == nil {
		return
	}
	e := publicError(err)
	_ = s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
		current.LastError = e.Message
		if e.Code == "session_expired" && current.Session.AccessToken == access {
			current.Session.AccessToken = ""
			current.Session.RefreshToken = ""
		}
		return nil
	})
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
		err = s.saveAccountQuota(a, state, q, client.profile, nil)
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
