package backend

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5" // FOFA's CryptoJS/OpenSSL KDF requires MD5 for compatibility.
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var homeKeyPattern = regexp.MustCompile(`(?:"apiKey"|\bapiKey)\s*:\s*["']([^"']+)["']`)

func deriveKey(html string) (*rsa.PrivateKey, error) {
	m := homeKeyPattern.FindStringSubmatch(html)
	if len(m) != 2 {
		return nil, NewError(502, "website_changed", "FOFA 首页未找到签名配置，网站接口可能已变更")
	}
	return decryptKey(m[1], aesPassphrase)
}

func evpKey(passphrase, salt []byte) ([]byte, []byte) {
	var material, previous []byte
	for len(material) < 48 {
		h := md5.New()
		h.Write(previous)
		h.Write(passphrase)
		h.Write(salt)
		previous = h.Sum(nil)
		material = append(material, previous...)
	}
	return material[:32], material[32:48]
}

func decryptKey(encoded, passphrase string) (*rsa.PrivateKey, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	bad := func() (*rsa.PrivateKey, error) {
		return nil, NewError(502, "signing_key_invalid", "FOFA 签名配置无法解密，网站签名算法可能已变更")
	}
	if err != nil || len(raw) <= 16 || string(raw[:8]) != "Salted__" || (len(raw)-16)%aes.BlockSize != 0 {
		return bad()
	}
	key, iv := evpKey([]byte(passphrase), raw[8:16])
	block, _ := aes.NewCipher(key)
	plain := make([]byte, len(raw)-16)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, raw[16:])
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return bad()
	}
	for _, v := range plain[len(plain)-pad:] {
		if int(v) != pad {
			return bad()
		}
	}
	part, _ := pem.Decode(plain[:len(plain)-pad])
	if part == nil {
		return bad()
	}
	if parsed, e := x509.ParsePKCS1PrivateKey(part.Bytes); e == nil {
		return parsed, nil
	}
	parsed, e := x509.ParsePKCS8PrivateKey(part.Bytes)
	if e != nil {
		return bad()
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return bad()
	}
	return rsaKey, nil
}

// jsString matches String(value) for the parameter types the website signs.
func jsString(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case []string:
		return strings.Join(n, ",")
	case []any:
		parts := make([]string, len(n))
		for i := range n {
			parts[i] = jsString(n[i])
		}
		return strings.Join(parts, ",")
	case json.Number:
		return n.String()
	default:
		return fmt.Sprint(v)
	}
}

func signString(params map[string]any) string {
	names := make([]string, 0, len(params))
	for name, value := range params {
		if name != "sign" && name != "app_id" && jsString(value) != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var text strings.Builder
	for _, name := range names {
		text.WriteString(name)
		text.WriteString(jsString(params[name]))
	}
	return text.String()
}

func signed(params map[string]any, key *rsa.PrivateKey) (map[string]any, error) {
	digest := sha256.Sum256([]byte(signString(params)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return nil, NewError(500, "signing_failed", "FOFA 请求签名失败")
	}
	out := make(map[string]any, len(params)+2)
	for k, v := range params {
		out[k] = v
	}
	out["sign"], out["app_id"] = base64.StdEncoding.EncodeToString(sig), appID
	return out, nil
}

func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("cryptographic random source unavailable")
	}
	return hex.EncodeToString(b)
}

func Fingerprint(v any) string {
	b, _ := json.Marshal(v)
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}
