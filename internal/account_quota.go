package backend

import "time"

const accountQuotaSchema = `
CREATE TABLE IF NOT EXISTS quota_disabled_accounts (
 account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE
);`

// Keep automatic quota suspension separate from a user's disabled switch.
// Login and quota refresh remain available so an account can recover.
func (a Account) sessionAllowed() bool {
	return a.Enabled || a.QuotaDisabled
}

func (a *Account) applyQuotaThreshold(threshold int) {
	if !a.sessionAllowed() {
		return
	}
	disabled := a.Quota != nil && a.Quota.Available < int64(threshold)
	if a.Enabled == !disabled && a.QuotaDisabled == disabled {
		return
	}
	a.Enabled, a.QuotaDisabled = !disabled, disabled
	a.UpdatedAt = time.Now().UTC()
}

func applyAccountQuotaPolicy(state *State) {
	for id, account := range state.Accounts {
		account.applyQuotaThreshold(state.Settings.QueryThreshold)
		state.Accounts[id] = account
	}
}
