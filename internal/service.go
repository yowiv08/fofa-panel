package backend

import (
	"context"
	"slices"
	"strings"
	"time"
)

func matchingDownload(a Account, request SearchRequest, queryThreshold int) bool {
	if request.Mode(queryThreshold) == "direct" {
		return false
	}
	signature := Fingerprint([]any{request.Query, request.Fields, request.Full})
	for _, record := range a.Downloads {
		if record.Signature == signature && record.State != "failed" && record.ExpiresAt.After(time.Now()) && record.Covers(request) {
			return true
		}
	}
	return false
}

func (s *Server) searchCandidates(state State, request SearchRequest, attempted map[string]bool) []string {
	accounts := make([]Account, 0, len(state.Accounts))
	reserved := false
	for _, a := range state.Accounts {
		if !a.sessionAllowed() || attempted[a.ID] || (request.AccountID != "" && request.AccountID != a.ID) {
			continue
		}
		if matchingDownload(a, request, state.Settings.QueryThreshold) {
			reserved = true
		} else if a.Quota != nil && a.Quota.RequireThreshold(state.Settings.QueryThreshold) != nil {
			continue
		}
		if a.Session.AccessToken != "" {
			accounts = append(accounts, a)
		}
	}
	slices.SortFunc(accounts, func(a, b Account) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(accounts) == 0 {
		return nil
	}
	start := int((s.dispatch.Add(1) - 1) % uint64(len(accounts)))
	preferred, rest := []string{}, []string{}
	for offset := range accounts {
		a := accounts[(start+offset)%len(accounts)]
		if matchingDownload(a, request, state.Settings.QueryThreshold) {
			preferred = append(preferred, a.ID)
		} else {
			rest = append(rest, a.ID)
		}
	}
	if reserved {
		// A busy/offline owner must not turn recovery into a new paid export on
		// another account. Re-login or wait for an existing owner's reservation.
		return preferred
	}
	return append(preferred, rest...)
}

// submitSearch is the single entry point used by the panel and the public API.
func (s *Server) submitSearch(request SearchRequest, idempotency string) (Job, bool, error) {
	return s.submitTokenSearch(request, idempotency, "")
}

func (s *Server) submitTokenSearch(request SearchRequest, idempotency, reservationID string) (Job, bool, error) {
	state := s.store.Snapshot()
	if err := request.Validate(state.Settings.MaxPageSize); err != nil {
		return Job{}, false, err
	}
	if len(idempotency) > 128 || strings.ContainsAny(idempotency, "\r\n") {
		return Job{}, false, NewError(400, "invalid_idempotency_key", "Idempotency-Key 最多 128 字节")
	}
	var revision string
	if request.AccountID != "" {
		a, ok := state.Accounts[request.AccountID]
		if !ok {
			return Job{}, false, NewError(404, "account_not_found", "账号不存在")
		}
		if !a.sessionAllowed() {
			return Job{}, false, NewError(409, "account_disabled", "账号已停用")
		}
		if a.Session.AccessToken == "" {
			return Job{}, false, NewError(401, "not_logged_in", "请先登录该 FOFA 账号")
		}
		revision = a.Revision
	}
	hash := Fingerprint([]any{"search", request, revision, state.SettingsRevision, request.Mode(state.Settings.QueryThreshold)})
	// Quota suspension must not prevent recovering an accepted request whose
	// response was lost after it consumed the account's remaining data.
	if idempotency != "" {
		key := Fingerprint(idempotency)
		for _, job := range state.Jobs {
			if job.IdempotencyHash == key {
				return s.jobs.startWithTokenRequest("search", nil, hash, idempotency, s.searchWork(request, state), reservationID)
			}
		}
	}
	if request.AccountID != "" {
		a := state.Accounts[request.AccountID]
		if a.Quota != nil && !matchingDownload(a, request, state.Settings.QueryThreshold) {
			if err := a.Quota.RequireThreshold(state.Settings.QueryThreshold); err != nil {
				return Job{}, false, err
			}
		}
	}
	candidates := s.searchCandidates(state, request, nil)
	if len(candidates) == 0 {
		for _, a := range state.Accounts {
			if a.sessionAllowed() && matchingDownload(a, request, state.Settings.QueryThreshold) {
				return Job{}, false, NewError(401, "not_logged_in", "已有下载的账号登录态已失效，请重新登录该账号后恢复下载")
			}
		}
		for _, a := range state.Accounts {
			if a.QuotaDisabled && a.Session.AccessToken != "" {
				return Job{}, false, NewError(409, "pool_empty", "账号池没有达到查询额度阈值的可用账号")
			}
		}
		return Job{}, false, NewError(409, "pool_empty", "账号池没有启用且已登录的 FOFA 账号")
	}
	return s.jobs.startWithTokenRequest("search", candidates, hash, idempotency, s.searchWork(request, state), reservationID)
}

func (s *Server) searchWork(request SearchRequest, initial State) jobWork {
	return func(ctx context.Context, progress func(string, string)) (*SearchResult, map[string]any, error) {
		// A submitted job keeps its query rules across queuing and account failover.
		// Connections, sessions and account availability still use the current state.
		snapshot := func() State {
			state := s.store.Snapshot()
			state.Settings.QueryThreshold = initial.Settings.QueryThreshold
			state.Settings.MaxPageSize = initial.Settings.MaxPageSize
			return state
		}
		jobID, _ := ctx.Value(jobContextKey{}).(string)
		job, err := s.job(jobID)
		if err != nil {
			return nil, nil, err
		}
		accountID := job.AccountID
		attempted := map[string]bool{}
		for {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			state := snapshot()
			if state.SettingsRevision != initial.SettingsRevision {
				return nil, nil, NewError(409, "configuration_changed", "连接配置已变化，请重新提交任务")
			}
			a, ok := state.Accounts[accountID]
			if !ok {
				return nil, nil, NewError(404, "account_not_found", "账号不存在")
			}
			attempted[accountID] = true
			actual := request
			actual.AccountID = accountID
			result, submitted, err := s.searchAttempt(ctx, actual, a, state, progress)
			if err == nil {
				return result, nil, nil
			}
			if submitted || request.AccountID != "" || !safePoolFailover(err) {
				return nil, nil, err
			}
			candidates := s.searchCandidates(snapshot(), request, attempted)
			if len(candidates) == 0 {
				return nil, nil, err
			}
			next, switchErr := s.jobs.switchAccount(jobID, candidates)
			if switchErr != nil {
				return nil, nil, switchErr
			}
			accountID = next
			progress("select_account", "正在选择下一个可用账号")
		}
	}
}

func safePoolFailover(err error) bool {
	switch publicError(err).Code {
	case "not_logged_in", "session_expired", "quota_exhausted", "field_forbidden":
		return true
	}
	return false
}

func (s *Server) searchAttempt(ctx context.Context, request SearchRequest, a Account, state State, progress func(string, string)) (*SearchResult, bool, error) {
	submitted := matchingDownload(a, request, state.Settings.QueryThreshold)
	if err := s.checkTask(a, state); err != nil {
		return nil, submitted, err
	}
	client, err := s.newClient(state.Settings)
	if err != nil {
		return nil, submitted, err
	}
	defer client.Close()
	progress("prepare", "正在准备 FOFA Web 搜索")
	if err = client.Open(ctx, a.Session); err != nil {
		s.recordAccountError(a, state, err)
		return nil, submitted, err
	}
	hooks := s.accountHooks(a, state)
	hooks.Progress = progress
	hooks.BeforeBillable = func() { submitted = true }
	result, err := client.Search(ctx, request, a.Downloads, hooks)
	if err != nil {
		s.recordAccountError(a, state, err)
	}
	return result, submitted, err
}

func (s *Server) accountHooks(a Account, state State) Hooks {
	return Hooks{
		SaveQuota: func(q Quota, profile map[string]any) error {
			return s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
				current.Quota, current.Session.UserInfo, current.LastError = &q, profile, ""
				return nil
			})
		},
		SaveDownload: func(record DownloadRecord) error {
			return s.store.UpdateAccount(a.ID, a.Revision, state.SettingsRevision, func(current *Account) error {
				records := []DownloadRecord{record}
				for _, old := range current.Downloads {
					if old.Name != record.Name && old.ExpiresAt.After(time.Now()) {
						records = append(records, old)
					}
				}
				current.Downloads = records[:min(len(records), 32)]
				return nil
			})
		},
	}
}
