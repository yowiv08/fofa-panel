package backend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type tokenClaims struct {
	Email    string
	Username string
	UserID   string
}

type importedAccount struct {
	Email        string
	Password     string
	AccessToken  string
	RefreshToken string
	Claims       tokenClaims
}

func validateSessionToken(token string) error {
	if token == "" || len(token) > 8192 {
		return NewError(400, "invalid_session_token", "登录令牌必填，最多 8192 字节")
	}
	for _, r := range token {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return NewError(400, "invalid_session_token", "登录令牌不能包含空白或控制字符")
		}
	}
	return nil
}

func validateSessionPair(access, refresh string) (string, string, error) {
	access = strings.TrimSpace(access)
	refresh = strings.TrimSpace(refresh)
	if access == "" && refresh == "" {
		return "", "", nil
	}
	if access == "" || refresh == "" {
		return "", "", NewError(400, "invalid_session_token", "Access token 和 Refresh token 须同时填写或同时留空")
	}
	if err := validateSessionToken(access); err != nil {
		return "", "", err
	}
	if err := validateSessionToken(refresh); err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

func decodeJWTSegment(segment string) (map[string]any, bool) {
	segment = strings.TrimRight(segment, "=")
	if segment == "" {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return nil, false
	}
	var obj map[string]any
	if err = json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func parseJWTClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[2] == "" {
		return nil, false
	}
	if _, ok := decodeJWTSegment(parts[0]); !ok {
		return nil, false
	}
	return decodeJWTSegment(parts[1])
}

func extractTokenClaims(access, refresh string) tokenClaims {
	var claims tokenClaims
	for _, token := range []string{access, refresh} {
		payload, ok := parseJWTClaims(token)
		if !ok {
			continue
		}
		if claims.Email == "" {
			if email, err := normalizeEmail(text(payload["email"])); err == nil {
				claims.Email = email
			}
		}
		if claims.Username == "" {
			if username := strings.TrimSpace(text(payload["username"])); username != "" && len(username) <= 128 && !strings.ContainsAny(username, "\x00\r\n") {
				claims.Username = username
			}
		}
		if claims.UserID == "" {
			if n := integerValue(payload["id"]); n != nil && *n > 0 {
				claims.UserID = strconv.FormatInt(*n, 10)
			}
		}
	}
	return claims
}

func looksLikeToken(token string) bool {
	if strings.Contains(token, "@") || validateSessionToken(token) != nil {
		return false
	}
	if _, ok := parseJWTClaims(token); ok {
		return true
	}
	return len(token) >= 16
}

func looksLikeTokenPair(access, refresh string) bool {
	if strings.Contains(access, "@") || strings.Contains(refresh, "@") {
		return false
	}
	if validateSessionToken(access) != nil || validateSessionToken(refresh) != nil {
		return false
	}
	if _, ok := parseJWTClaims(access); ok {
		return true
	}
	return len(access) >= 16 && len(refresh) >= 16
}

func defaultAccountName(email string, claims tokenClaims, access string) string {
	if email != "" {
		return email
	}
	if claims.Username != "" {
		return claims.Username
	}
	if claims.UserID != "" {
		return "fofa-" + claims.UserID
	}
	if access != "" {
		return "token-" + Fingerprint(access)[:8]
	}
	return "account"
}

func isGeneratedAccountName(name string) bool {
	if strings.HasPrefix(name, "token-") && len(name) == 14 {
		for _, r := range name[6:] {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(name, "fofa-") && len(name) > 5 {
		for _, r := range name[5:] {
			if r < '0' || r > '9' {
				return false
			}
		}
		return true
	}
	return false
}

func accountUserID(a Account) string {
	if n := integerValue(a.Session.UserInfo["id"]); n != nil && *n > 0 {
		return strconv.FormatInt(*n, 10)
	}
	return extractTokenClaims(a.Session.AccessToken, a.Session.RefreshToken).UserID
}

func applyProfileIdentity(state *State, current *Account, profile map[string]any) {
	if profile == nil {
		return
	}
	if current.Email == "" {
		if email, err := normalizeEmail(text(profile["email"])); err == nil {
			conflict := false
			for otherID, other := range state.Accounts {
				if otherID != current.ID && strings.EqualFold(other.Email, email) {
					conflict = true
					break
				}
			}
			if !conflict {
				if current.Name == "" || isGeneratedAccountName(current.Name) {
					current.Name = email
				}
				current.Email = email
			}
		}
	}
	if current.Name == "" {
		if username := strings.TrimSpace(text(profile["username"])); username != "" && len(username) <= 128 && !strings.ContainsAny(username, "\x00\r\n") {
			current.Name = username
		} else if current.Email != "" {
			current.Name = current.Email
		}
	}
}

func parseImportLine(line string, lineNo int) (importedAccount, error) {
	invalid := func() error {
		return NewError(400, "invalid_import", fmt.Sprintf("第 %d 行格式无效；支持 邮箱---密码、邮箱<Tab>密码、账号---密码---Access token---Refresh token 或 Access token---Refresh token", lineNo))
	}
	parts := strings.Split(line, "---")
	switch {
	case len(parts) >= 4:
		emailPart := strings.TrimSpace(parts[0])
		passPart := strings.TrimSpace(strings.Join(parts[1:len(parts)-2], "---"))
		accessPart := strings.TrimSpace(parts[len(parts)-2])
		refreshPart := strings.TrimSpace(parts[len(parts)-1])

		// Exported unlogged-in account: email---password------
		if accessPart == "" && refreshPart == "" {
			email, err := normalizeEmail(emailPart)
			if err != nil || validatePassword(passPart) != nil {
				return importedAccount{}, invalid()
			}
			return importedAccount{Email: email, Password: passPart}, nil
		}

		// Explicit 4-part token format: email---password---access_token---refresh_token
		// (email and/or password may be empty for exported token-only accounts).
		if accessPart != "" && refreshPart != "" && looksLikeTokenPair(accessPart, refreshPart) {
			var email string
			if emailPart != "" {
				var err error
				email, err = normalizeEmail(emailPart)
				if err != nil {
					return importedAccount{}, invalid()
				}
			}
			if passPart != "" {
				if email == "" || validatePassword(passPart) != nil {
					return importedAccount{}, invalid()
				}
			}
			claims := extractTokenClaims(accessPart, refreshPart)
			if email == "" && claims.Email != "" {
				email = claims.Email
			}
			return importedAccount{
				Email: email, Password: passPart,
				AccessToken: accessPart, RefreshToken: refreshPart, Claims: claims,
			}, nil
		}

		// One token present and the other empty: reject rather than misreading as password.
		if (accessPart == "") != (refreshPart == "") {
			present := accessPart
			if present == "" {
				present = refreshPart
			}
			if looksLikeToken(present) || emailPart == "" {
				return importedAccount{}, NewError(400, "invalid_import", fmt.Sprintf("第 %d 行缺少配对令牌；Access token 和 Refresh token 须同时提供或同时留空", lineNo))
			}
		}

		// Fallback for legacy 2-field email---password where password itself contains "---".
		if email, err := normalizeEmail(emailPart); err == nil {
			rest := strings.TrimSpace(line[strings.Index(line, "---")+3:])
			if validatePassword(rest) == nil {
				return importedAccount{Email: email, Password: rest}, nil
			}
		}
		return importedAccount{}, invalid()

	case len(parts) == 3:
		emailPart := strings.TrimSpace(parts[0])
		if _, isJWT := parseJWTClaims(strings.TrimSpace(parts[2])); isJWT {
			return importedAccount{}, NewError(400, "invalid_import", fmt.Sprintf("第 %d 行缺少 Refresh token；请使用 账号---密码---Access token---Refresh token", lineNo))
		}
		if email, err := normalizeEmail(emailPart); err == nil {
			rest := strings.TrimSpace(line[strings.Index(line, "---")+3:])
			if validatePassword(rest) == nil {
				return importedAccount{Email: email, Password: rest}, nil
			}
		}
		return importedAccount{}, invalid()

	case len(parts) == 2:
		left := strings.TrimSpace(parts[0])
		right := strings.TrimSpace(parts[1])
		if email, err := normalizeEmail(left); err == nil {
			if validatePassword(right) != nil {
				return importedAccount{}, invalid()
			}
			return importedAccount{Email: email, Password: right}, nil
		}
		if looksLikeTokenPair(left, right) {
			claims := extractTokenClaims(left, right)
			return importedAccount{
				Email: claims.Email, AccessToken: left, RefreshToken: right, Claims: claims,
			}, nil
		}
		return importedAccount{}, invalid()

	default:
		pos := strings.IndexFunc(line, unicode.IsSpace)
		if pos < 0 {
			return importedAccount{}, invalid()
		}
		email, err := normalizeEmail(line[:pos])
		password := strings.TrimSpace(line[pos:])
		if err != nil || validatePassword(password) != nil {
			return importedAccount{}, invalid()
		}
		return importedAccount{Email: email, Password: password}, nil
	}
}

func (item importedAccount) dedupKey() string {
	if item.Email != "" {
		return "email:" + item.Email
	}
	if item.Claims.UserID != "" {
		return "uid:" + item.Claims.UserID
	}
	return "token:" + item.AccessToken
}

func matchExistingAccount(accounts map[string]Account, input importedAccount) Account {
	if input.Email != "" {
		for _, existing := range accounts {
			if strings.EqualFold(existing.Email, input.Email) {
				return existing
			}
		}
		if input.AccessToken == "" {
			return Account{}
		}
		// Upgrade an existing token-only account (without email) when the same token/user is imported with email.
		for _, existing := range accounts {
			if existing.Email != "" {
				continue
			}
			if existing.Session.AccessToken == input.AccessToken || (input.RefreshToken != "" && existing.Session.RefreshToken == input.RefreshToken) {
				return existing
			}
		}
		if input.Claims.UserID != "" {
			var matched Account
			count := 0
			for _, existing := range accounts {
				if existing.Email == "" && accountUserID(existing) == input.Claims.UserID {
					matched = existing
					count++
				}
			}
			if count == 1 {
				return matched
			}
		}
		return Account{}
	}

	// Token-only line without email: match exact token first, then unique FOFA user ID.
	for _, existing := range accounts {
		if existing.Session.AccessToken == input.AccessToken || (input.RefreshToken != "" && existing.Session.RefreshToken == input.RefreshToken) {
			return existing
		}
	}
	if input.Claims.UserID != "" {
		var matched Account
		count := 0
		for _, existing := range accounts {
			if accountUserID(existing) == input.Claims.UserID {
				matched = existing
				count++
			}
		}
		if count == 1 {
			return matched
		}
	}
	return Account{}
}
