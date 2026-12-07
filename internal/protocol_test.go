package backend

import (
	"archive/zip"
	"bytes"
	"crypto/rsa"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Captured website signing data, without any user's credentials or headers.
//
//go:embed protocol_fixture.json
var capturedProtocol []byte

type protocolFixture struct {
	Cipher string `json:"cipher"`
	Get    struct {
		Params   map[string]any `json:"params"`
		Expected string         `json:"expected"`
	} `json:"get"`
	Post struct {
		Params   map[string]any `json:"params"`
		Expected string         `json:"expected"`
	} `json:"post"`
}

func capturedKey(t *testing.T) (*rsa.PrivateKey, protocolFixture) {
	t.Helper()
	var fixture protocolFixture
	if err := decodeJSON(capturedProtocol, &fixture); err != nil {
		t.Fatal(err)
	}
	key, err := decryptKey(fixture.Cipher, aesPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	return key, fixture
}

func TestSignaturesMatchCapturedBrowserRequests(t *testing.T) {
	key, fixture := capturedKey(t)
	for _, test := range []struct {
		name     string
		params   map[string]any
		expected string
	}{{"GET search", fixture.Get.Params, fixture.Get.Expected}, {"POST download with array fields", fixture.Post.Params, fixture.Post.Expected}} {
		t.Run(test.name, func(t *testing.T) {
			s, err := signed(test.params, key)
			if err != nil {
				t.Fatal(err)
			}
			if s["sign"] != test.expected {
				t.Fatal("signature differs from the actual browser capture")
			}
		})
	}
	derived, err := deriveKey(`<script>window.config={apiKey:"` + fixture.Cipher + `"}</script>`)
	if err != nil || derived.N.Cmp(key.N) != 0 {
		t.Fatalf("homepage key extraction: %v", err)
	}
}

func TestSigningParameterSemantics(t *testing.T) {
	got := signString(map[string]any{"fields": []string{"ip", "port"}, "page": json.Number("0"), "empty": "", "nil": nil, "sign": "ignored", "app_id": "ignored", "full": false})
	if got != "fieldsip,portfullfalsepage0" {
		t.Fatal(got)
	}
	for _, input := range []string{"", "bad base64", "U2FsdGVkX18="} {
		if _, err := decryptKey(input, aesPassphrase); err == nil {
			t.Fatalf("accepted invalid cipher %q", input)
		}
	}
}

func TestLoginPageAttributeOrderAndEntities(t *testing.T) {
	page := parseLoginPage(`<input value='a&amp;b' id="x" name="authenticity_token"><input value="LT-1" type="hidden" name="lt"><div data-action="login" data-sitekey="site-1" class="cf-turnstile"></div>`)
	if page.CSRF != "a&b" || page.LT != "LT-1" || page.SiteKey != "site-1" || page.Action != "login" {
		t.Fatalf("%+v", page)
	}
	fallback := parseLoginPage(`<meta content="meta-token" name="csrf-token">`)
	if fallback.CSRF != "meta-token" {
		t.Fatal(fallback)
	}
}

func TestSearchValidationAndThreshold(t *testing.T) {
	for _, test := range []struct {
		size int
		mode string
	}{{1, "direct"}, {50, "direct"}, {51, "download"}, {10000, "download"}} {
		r := SearchRequest{Query: `title="中文 + 测试"`, Size: test.size}
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
		if r.Mode() != test.mode {
			t.Fatalf("size %d: %s", test.size, r.Mode())
		}
	}
	for _, r := range []SearchRequest{{Query: ""}, {Query: "x", Size: -1}, {Query: "x", Size: 10001}, {Query: "x", Page: -1}, {Query: "x", Fields: []string{"host", "host"}}, {Query: "x", Fields: []string{"host;delete"}}, {Query: "x", Size: 501, Fields: []string{"body"}}, {Query: "x", Size: 2001, Fields: []string{"banner"}}} {
		if r.Validate() == nil {
			t.Fatalf("accepted invalid request %+v", r)
		}
	}
}

func TestQuotaIntegerUnknownAndUnlimited(t *testing.T) {
	for _, v := range []any{nil, true, 1.5, json.Number("1.5"), json.Number("-2"), "", "12oops"} {
		if integer(v) != nil {
			t.Fatalf("accepted invalid quota %v", v)
		}
	}
	for _, v := range []any{json.Number("-1"), "-1", float64(-1)} {
		n := integer(v)
		if n == nil || *n != -1 {
			t.Fatal(v)
		}
	}
}

func TestWebsiteDottedFields(t *testing.T) {
	fields := []string{"host", "tls.version", "cert.subject.org", "cert.not_after"}
	request := SearchRequest{Query: `domain="example.com"`, Fields: fields}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{".cert", "cert.", "cert..domain", "cert.subject[0]"} {
		request.Fields = []string{field}
		if request.Validate() == nil {
			t.Fatalf("accepted malformed field %q", field)
		}
	}
	want := [][]any{{"example.com", "TLSv1.3", "Example Org", ""}}
	for name, payload := range map[string]string{
		"flat":           `[{"host":"example.com","tls.version":"TLSv1.3","cert.subject.org":"Example Org"}]`,
		"nested":         `[{"host":"example.com","tls":{"version":"TLSv1.3"},"cert":{"subject":{"org":"Example Org"}}}]`,
		"exact key wins": `[{"host":"example.com","tls.version":"TLSv1.3","tls":{"version":"TLSv1.2"},"cert.subject.org":"Example Org","cert":{"subject":{"org":"Other Org"}}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := parseDownload([]byte(payload), fields, fields)
			if err != nil || !reflect.DeepEqual(rows, want) {
				t.Fatalf("fields lost: %v, %#v", err, rows)
			}
		})
	}
}

func TestDownloadFormatsPreserveRequestedFieldOrder(t *testing.T) {
	fields := []string{"port", "title", "host"}
	want := [][]any{{"443", "中文,\"标题\"", "https://example.com"}}
	for name, payload := range map[string]string{
		"single object":          `{"host":"https://example.com","port":443,"title":"中文,\"标题\""}`,
		"array":                  `[{"host":"https://example.com","port":443,"title":"中文,\"标题\""}]`,
		"wrapped ordered arrays": `{"fields":["host","title","port"],"results":[["https://example.com","中文,\"标题\"",443]]}`,
		"nested":                 `{"data":{"assets":[{"host":"https://example.com","port":443,"title":"中文,\"标题\""}]}}`,
		"csv":                    "host,port,title\r\nhttps://example.com,443,\"中文,\"\"标题\"\"\"\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := parseDownload([]byte(payload), fields, fields)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("%#v", rows)
			}
		})
	}
	jsonl := "\ufeff{\"host\":\"a\",\"port\":443}\r\n\r\n{\"host\":\"b\",\"port\":80}\r\n"
	rows, err := parseDownload([]byte(jsonl), []string{"host", "port"}, []string{"host", "port"})
	if err != nil || len(rows) != 2 || rows[1][1] != "80" {
		t.Fatalf("JSONL: %v, %#v", err, rows)
	}
}

func TestDownloadErrorsRemainBusinessErrors(t *testing.T) {
	for name, payload := range map[string]string{"object": `{"code":-701,"message":"账号未登录"}`, "jsonl": "{\"host\":\"a\"}\n{\"code\":-701,\"message\":\"账号未登录\"}\n"} {
		t.Run(name, func(t *testing.T) {
			_, err := parseDownload([]byte(payload), []string{"host"}, []string{"host"})
			var e *Error
			if !errors.As(err, &e) || e.Code != "session_expired" {
				t.Fatalf("%v", err)
			}
		})
	}
	for _, payload := range []string{"<html>Login</html>", `{"message":"not an asset"}`, "{invalid}", `[null]`} {
		if _, err := parseDownload([]byte(payload), []string{"host"}, []string{"host"}); err == nil {
			t.Fatalf("accepted %s", payload)
		}
	}
}

func TestZIPDownloadsAndExpandedSizeLimit(t *testing.T) {
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, name := range []string{"part1.jsonl", "part2.json"} {
		f, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(`{"host":"example.com","port":443}`))
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := parseDownload(buf.Bytes(), []string{"host", "port"}, []string{"host", "port"})
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %#v", err, rows)
	}
	bomb := bytes.Clone(buf.Bytes())
	central := bytes.Index(bomb, []byte("PK\x01\x02"))
	if central < 0 {
		t.Fatal("missing ZIP directory")
	}
	binary.LittleEndian.PutUint32(bomb[central+24:], MaxFileBytes+1)
	_, err = parseDownload(bomb, []string{"host"}, []string{"host"})
	var e *Error
	if !errors.As(err, &e) || e.Code != "response_too_large" {
		t.Fatalf("%v", err)
	}
}

func TestCSVExportRoundTrip(t *testing.T) {
	result := &SearchResult{Fields: []string{"title", "port", "meta"}, Results: [][]any{{"中文,\"标题\"\n第二行", json.Number("443"), map[string]any{"x": "a"}}}}
	var b bytes.Buffer
	if err := writeCSV(&b, result); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.String(), "\ufefftitle,port,meta\r\n") {
		t.Fatal("missing Excel BOM or CRLF")
	}
	if !strings.Contains(b.String(), `"中文,""标题""`) {
		t.Fatal("CSV quoting failed")
	}
}
