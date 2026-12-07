package backend

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const testUIIndex = `<!doctype html><html><body><div id="app"></div><script type="module" src="/assets/index-A1b2C3d4.js"></script></body></html>`

func uiTestFiles() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                 {Data: []byte(testUIIndex)},
		"assets/index-A1b2C3d4.js":   {Data: []byte(`console.log("panel bootstrap");`)},
		"assets/index-E5f6G7h8.css":  {Data: []byte(`body { margin: 0; }`)},
		"assets/plain.js":            {Data: []byte(`console.log("unversioned");`)},
		"assets/_worker-I9j0K1l2.js": {Data: []byte(`self.postMessage("ready");`)},
		"assets/icons/logo.svg":      {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		"assets/nested/index.html":   {Data: []byte(testUIIndex)},
		"manifest.webmanifest":       {Data: []byte(`{"name":"FOFA panel"}`)},
		"api/index.html":             {Data: []byte(testUIIndex)},
		"api/v1/missing-A1b2C3d4.js": {Data: []byte(`console.log("must stay private");`)},
		"healthz":                    {Data: []byte(testUIIndex)},
		"openapi.json":               {Data: []byte(testUIIndex)},
		"OPENAPI.JSON":               {Data: []byte(testUIIndex)},
		"healthz/report.json":        {Data: []byte(testUIIndex)},
		"openapi.json/snapshot.txt":  {Data: []byte(testUIIndex)},
	}
}

func uiTestServer(t *testing.T, files fs.FS) *Server {
	t.Helper()
	s, err := NewServer(testStore(t), ServerOptions{
		UIFS: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}

func uiRequest(s *Server, method, target, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// A valid fs.FS need not return seekable files, unlike embed.FS and fstest.MapFS.
type nonSeekingUIFS struct{ fs.FS }

func (f nonSeekingUIFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return struct{ fs.File }{file}, nil
}

func TestUIBootstrapAndStaticAccess(t *testing.T) {
	files := uiTestFiles()
	for _, source := range []struct {
		name  string
		files fs.FS
	}{
		{"seekable", files},
		{"non-seeking", nonSeekingUIFS{files}},
	} {
		t.Run(source.name, func(t *testing.T) {
			s := uiTestServer(t, source.files)
			for _, tc := range []struct {
				target, file, contentType, cache string
			}{
				{"/", "index.html", "text/html", "no-cache"},
				{"/?bootstrap=1", "index.html", "text/html", "no-cache"},
				{"/index.html", "index.html", "text/html", "no-cache"},
				{"/assets/index-A1b2C3d4.js", "assets/index-A1b2C3d4.js", "javascript", "public, max-age=31536000, immutable"},
				{"/assets/index-E5f6G7h8.css?v=1", "assets/index-E5f6G7h8.css", "text/css", "public, max-age=31536000, immutable"},
				{"/assets/_worker-I9j0K1l2.js", "assets/_worker-I9j0K1l2.js", "javascript", "public, max-age=31536000, immutable"},
				{"/assets/plain.js", "assets/plain.js", "javascript", "no-cache"},
				{"/assets/icons/logo.svg", "assets/icons/logo.svg", "image/svg+xml", "no-cache"},
				{"/manifest.webmanifest", "manifest.webmanifest", "manifest+json", "no-cache"},
			} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					t.Run(method+tc.target, func(t *testing.T) {
						res := uiRequest(s, method, tc.target, "")
						if res.Code != http.StatusOK {
							t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
						}
						if got := res.Header().Get("Content-Type"); !strings.Contains(got, tc.contentType) {
							t.Errorf("Content-Type = %q, want %q", got, tc.contentType)
						}
						if got := res.Header().Get("Cache-Control"); got != tc.cache {
							t.Errorf("Cache-Control = %q, want %q", got, tc.cache)
						}
						data := files[tc.file].Data
						if got := res.Header().Get("Content-Length"); got != strconv.Itoa(len(data)) {
							t.Errorf("Content-Length = %q, want %d", got, len(data))
						}
						wantBody := string(data)
						if method == http.MethodHead {
							wantBody = ""
						}
						if res.Body.String() != wantBody {
							t.Errorf("body = %q, want %q", res.Body.String(), wantBody)
						}
						if res.Header().Get("WWW-Authenticate") != "" || res.Header().Get("Location") != "" {
							t.Error("public asset required authentication or redirected")
						}
						if res.Header().Get("X-Content-Type-Options") != "nosniff" || res.Header().Get("X-Request-ID") == "" {
							t.Error("static response bypassed common security headers")
						}
					})
				}
			}
			if res := uiRequest(s, http.MethodGet, "/", "Bearer stale-token"); res.Code != http.StatusOK || res.Body.String() != testUIIndex {
				t.Fatal("stale credentials prevent opening the UI to enter a new token")
			}
		})
	}
}

func TestUIRejectsUnknownPrivateAndNoncanonicalPaths(t *testing.T) {
	files := uiTestFiles()
	privateFiles := []string{
		"main.go", "go.mod", "go.sum", ".env", ".git/config", ".vite/manifest.json",
		"admin.token", "fofa.db", "fofa.db-wal", "fofa.db-shm", "state.json",
		"data/admin.token", "data/accounts.json", "data-verified/settings.json",
		"web/src/main.ts", "src/main.js", "internal/settings.json", "node_modules/module/index.js",
		"package.json", "package-lock.json", "tsconfig.json", "jsconfig.json",
		"assets/index-A1b2C3d4.js.map", "assets/Component.vue", "assets/main.ts",
	}
	for _, name := range privateFiles {
		files[name] = &fstest.MapFile{Data: []byte("private-file-sentinel")}
	}
	files["directory.js"] = &fstest.MapFile{Mode: fs.ModeDir | 0755}
	targets := []string{
		"/missing.js", "/accounts", "/settings", "/assets", "/assets/", "/assets/nested/", "/directory.js",
		"/../index.html", "/assets/../index.html", "/assets/../../data/admin.token",
		"/%2e%2e/index.html", "/assets/%2e%2e/index.html", "/assets%2f..%2findex.html",
		"/%252e%252e/index.html", "/assets%5c..%5cindex.html", `/assets\..\index.html`,
		"//index.html", "/assets//index-A1b2C3d4.js", "/./index.html", "/index.html/",
		"/assets/missing%00.js", "/C:%5cindex.html",
	}
	for _, name := range privateFiles {
		targets = append(targets, "/"+name)
	}
	s := uiTestServer(t, files)
	token := testAPIToken(t, s).Token
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			for _, auth := range []string{"", "Bearer " + token} {
				req := httptest.NewRequest(http.MethodGet, target, nil)
				req.Header.Set("Accept", "text/html")
				req.Header.Set("Authorization", auth)
				res := httptest.NewRecorder()
				s.ServeHTTP(res, req)
				if res.Code != http.StatusNotFound {
					t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
				}
				if strings.Contains(res.Header().Get("Content-Type"), "text/html") || strings.Contains(res.Body.String(), "private-file-sentinel") {
					t.Error("unknown or private path exposed a file or fell back to HTML")
				}
				if res.Header().Get("Location") != "" {
					t.Error("invalid path redirected instead of being rejected")
				}
			}
		})
	}
}

func TestUIAPIAuthenticationSeparation(t *testing.T) {
	s := uiTestServer(t, uiTestFiles())
	token := testAPIToken(t, s).Token
	for _, tc := range []struct {
		method, target string
		authorized     int
	}{
		{http.MethodGet, "/api/admin/accounts", http.StatusOK},
		{http.MethodGet, "/api/admin/settings", http.StatusOK},
		{http.MethodHead, "/api/admin/settings", http.StatusOK},
		{http.MethodGet, "/api", http.StatusNotFound},
		{http.MethodGet, "/api/", http.StatusNotFound},
		{http.MethodGet, "/api/admin/unknown", http.StatusNotFound},
		{http.MethodGet, "/api/index.html", http.StatusNotFound},
		{http.MethodGet, "/api/admin/missing-A1b2C3d4.js", http.StatusNotFound},
		{http.MethodPost, "/api/index.html", http.StatusNotFound},
		{http.MethodGet, "/api/../index.html", http.StatusNotFound},
		{http.MethodGet, "/api/%2e%2e/index.html", http.StatusNotFound},
		{http.MethodGet, "/%61pi/index.html", http.StatusNotFound},
		{http.MethodGet, "/api%2findex.html", http.StatusNotFound},
	} {
		t.Run(tc.method+tc.target, func(t *testing.T) {
			for _, auth := range []string{"", "Bearer wrong-token", "Basic " + token, "Bearer " + token, "cookie"} {
				req := httptest.NewRequest(tc.method, tc.target, nil)
				if auth == "cookie" {
					req.AddCookie(testSessionCookie(t, s))
				} else if auth != "" {
					req.Header.Set("Authorization", auth)
				}
				res := httptest.NewRecorder()
				s.ServeHTTP(res, req)
				want := http.StatusNotFound
				if strings.HasPrefix(req.URL.Path, "/api/admin/") {
					want = http.StatusUnauthorized
					if auth == "cookie" {
						want = tc.authorized
					} else if auth != "" {
						want = http.StatusForbidden
					}
				}
				if res.Code != want {
					t.Fatalf("HTTP %d, want %d: %s", res.Code, want, res.Body.String())
				}
				if res.Header().Get("WWW-Authenticate") != "" {
					t.Error("management endpoint advertised Bearer authentication")
				}
				if strings.Contains(res.Header().Get("Content-Type"), "text/html") || res.Header().Get("Location") != "" {
					t.Error("API request served or redirected to HTML")
				}
				if res.Header().Get("Cache-Control") != "no-store" {
					t.Error("API response inherited static caching")
				}
			}
		})
	}
	if res := uiRequest(s, http.MethodPost, "/api/admin/search", ""); res.Code != http.StatusUnauthorized {
		t.Fatal("search endpoint lost authentication")
	}
}

func TestUIOnlyGETAndHEADServeFiles(t *testing.T) {
	s := uiTestServer(t, uiTestFiles())
	for _, target := range []string{"/", "/index.html", "/assets/index-A1b2C3d4.js"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodTrace, http.MethodOptions} {
			t.Run(method+target, func(t *testing.T) {
				res := uiRequest(s, method, target, "")
				if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != "GET, HEAD" {
					t.Fatalf("HTTP %d, Allow %q", res.Code, res.Header().Get("Allow"))
				}
				if strings.Contains(res.Header().Get("Content-Type"), "text/html") || strings.Contains(res.Body.String(), "panel bootstrap") {
					t.Error("unsupported method returned a UI file")
				}
			})
		}
	}
	for _, target := range []string{"/", "/assets/index-A1b2C3d4.js", "/api/admin/search"} {
		req := httptest.NewRequest(http.MethodOptions, target, nil)
		req.Header.Set("Origin", "http://localhost:5173")
		req.Header.Set("Access-Control-Request-Method", http.MethodGet)
		req.Header.Set("Access-Control-Request-Headers", "Authorization")
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden || res.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("cross-origin preflight for %s was accepted: HTTP %d", target, res.Code)
		}
	}
}

func TestRemovedPublicRoutesWithAndWithoutUI(t *testing.T) {
	for _, ui := range []bool{false, true} {
		t.Run(strconv.FormatBool(ui), func(t *testing.T) {
			var files fs.FS
			if ui {
				files = uiTestFiles()
			}
			s := uiTestServer(t, files)
			for _, target := range []string{"/healthz", "/healthz/", "/healthz/report.json", "/%68ealthz", "/openapi.json", "/openapi%2ejson", "/OPENAPI.JSON", "/openapi.json/snapshot.txt"} {
				for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
					res := uiRequest(s, method, target, "")
					if res.Code != http.StatusNotFound || strings.Contains(res.Header().Get("Content-Type"), "text/html") || res.Header().Get("Location") != "" {
						t.Fatalf("removed route %s served or redirected to UI content: HTTP %d", target, res.Code)
					}
				}
			}
		})
	}
}

func TestStandaloneRootAndStaticPaths(t *testing.T) {
	s := uiTestServer(t, nil)
	token := testAPIToken(t, s).Token
	for _, target := range []string{"/", "/index.html", "/assets/index-A1b2C3d4.js", "/unknown"} {
		for _, auth := range []string{"", "Bearer " + token} {
			if res := uiRequest(s, http.MethodGet, target, auth); res.Code != http.StatusNotFound || strings.Contains(res.Header().Get("Content-Type"), "text/html") || strings.Contains(res.Body.String(), "fofa-panel") {
				t.Fatalf("standalone %s exposed UI or the retired root JSON: HTTP %d", target, res.Code)
			}
		}
	}
}
