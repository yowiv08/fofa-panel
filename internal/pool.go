package backend

import (
	"math"
	"net/http"
	"time"
)

type PoolSummary struct {
	Accounts          int        `json:"accounts"`
	EnabledAccounts   int        `json:"enabled_accounts"`
	LoggedInAccounts  int        `json:"logged_in_accounts"`
	AvailableAccounts int        `json:"available_accounts"`
	RemainingQueries  *int64     `json:"remaining_queries"`
	RemainingData     *int64     `json:"remaining_data"`
	CheckedAt         *time.Time `json:"checked_at"`
}

func quotaQueries(q *Quota) *int64 {
	if q == nil {
		return nil
	}
	remaining, unknown := int64(-1), false
	for _, name := range []string{"web_query", "query"} {
		value := q.Remaining[name]
		if value == nil {
			if limit := q.Limits[name]; limit != nil && *limit == -1 {
				continue
			}
			unknown = true
			continue
		}
		if *value >= 0 && (remaining == -1 || *value < remaining) {
			remaining = *value
		}
	}
	if unknown && remaining != 0 {
		return nil
	}
	return &remaining
}

// Null means at least one participating account has an unknown value. -1
// means an explicitly unlimited metric, never a guessed value or zero.
func sumAccounts(accounts []Account, metric func(Account) *int64) *int64 {
	var total int64
	for _, a := range accounts {
		n := metric(a)
		if n == nil {
			return nil
		}
		if *n == -1 || total == -1 {
			total = -1
			continue
		}
		if *n < 0 || total > math.MaxInt64-*n {
			return nil
		}
		total += *n
	}
	return &total
}

func poolSnapshot(state State) (PoolSummary, []Account) {
	pool := PoolSummary{Accounts: len(state.Accounts)}
	accounts := []Account{}
	for _, a := range state.Accounts {
		if !a.Enabled {
			continue
		}
		pool.EnabledAccounts++
		if a.Session.AccessToken == "" {
			continue
		}
		pool.LoggedInAccounts++
		accounts = append(accounts, a)
		if a.Quota == nil {
			continue
		}
		queries := quotaQueries(a.Quota)
		if queries != nil && *queries != 0 && a.Quota.Available > 0 {
			pool.AvailableAccounts++
		}
		if !a.Quota.CheckedAt.IsZero() && (pool.CheckedAt == nil || a.Quota.CheckedAt.Before(*pool.CheckedAt)) {
			t := a.Quota.CheckedAt
			pool.CheckedAt = &t
		}
	}
	pool.RemainingQueries = sumAccounts(accounts, func(a Account) *int64 { return quotaQueries(a.Quota) })
	pool.RemainingData = sumAccounts(accounts, func(a Account) *int64 {
		if a.Quota == nil {
			return nil
		}
		return &a.Quota.Available
	})
	return pool, accounts
}

func (s *Server) getPool(w http.ResponseWriter, r *http.Request) {
	pool, _ := poolSnapshot(s.store.Snapshot())
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) poolInfo() (map[string]any, error) {
	pool, accounts := poolSnapshot(s.store.Snapshot())
	if len(accounts) == 0 {
		return nil, NewError(409, "pool_empty", "账号池没有启用且已登录的 FOFA 账号")
	}
	username, err := s.store.adminUsername()
	if err != nil {
		return nil, err
	}
	info := map[string]any{
		"error": false, "email": "", "username": username, "category": "user",
		"remain_api_query": pool.RemainingQueries, "remain_api_data": pool.RemainingData,
		"isvip": nil, "vip_level": nil, "is_verified": nil, "avatar": "", "message": "",
	}
	for field, aliases := range map[string][]string{
		"fcoin": {"fcoin", "coins"}, "fofa_point": {"fofa_point"}, "remain_free_point": {"remain_free_point"},
	} {
		info[field] = sumAccounts(accounts, func(a Account) *int64 {
			for _, alias := range aliases {
				if n := integerValue(a.Session.UserInfo[alias]); n != nil && *n >= 0 {
					return n
				}
			}
			return nil
		})
	}
	// Web profiles don't always expose the official membership fields. Do not
	// invent a membership tier from data quota or from an unrelated rank field.
	vipKnown, levelKnown, vip, level := true, true, false, int64(0)
	for _, a := range accounts {
		value, ok := a.Session.UserInfo["isvip"].(bool)
		vipKnown, vip = vipKnown && ok, vip || value
		if n := integerValue(a.Session.UserInfo["vip_level"]); n != nil && *n >= 0 {
			level = max(level, *n)
		} else {
			levelKnown = false
		}
	}
	if vipKnown {
		info["isvip"] = vip
	}
	if levelKnown {
		info["vip_level"] = level
	}
	return info, nil
}
