package backend

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
)

// Vite names generated assets with a URL-safe content hash after a dash.
var hashedUIAsset = regexp.MustCompile(`[-.][A-Za-z0-9_-]{8,}\.[^.]+$`)

// Explicit types avoid depending on the host's MIME registry, notably on Windows.
var uiContentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json",
	".txt":         "text/plain; charset=utf-8",
	".ico":         "image/x-icon",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".svg":         "image/svg+xml",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".eot":         "application/vnd.ms-fontobject",
	".wasm":        "application/wasm",
}

func validUIPath(urlPath string) bool {
	return strings.HasPrefix(urlPath, "/") && !strings.ContainsAny(urlPath, "\\:\x00") &&
		(urlPath == "/" || fs.ValidPath(strings.TrimPrefix(urlPath, "/")))
}

func removedPublicRoute(urlPath string) bool {
	name := strings.ToLower(strings.TrimPrefix(urlPath, "/"))
	return name == "healthz" || strings.HasPrefix(name, "healthz/") || name == "openapi.json" || strings.HasPrefix(name, "openapi.json/")
}

func uiFileName(urlPath string) (string, bool) {
	if !validUIPath(urlPath) || removedPublicRoute(urlPath) {
		return "", false
	}
	if urlPath == "/" {
		return "index.html", true
	}
	name := strings.TrimPrefix(urlPath, "/")
	parts := strings.Split(name, "/")
	for i, part := range parts {
		part = strings.ToLower(part)
		if strings.HasPrefix(part, ".") {
			return "", false
		}
		if i < len(parts)-1 {
			switch part {
			case "src", "internal", "web", "node_modules", "data":
				return "", false
			}
			if strings.HasPrefix(part, "data-") {
				return "", false
			}
		}
	}
	switch strings.ToLower(path.Base(name)) {
	case "package.json", "package-lock.json", "tsconfig.json", "jsconfig.json", "state.json":
		return "", false
	}
	// Only browser assets are public, even if source maps or private files were
	// accidentally copied into dist. No filesystem outside UIFS is consulted.
	_, ok := uiContentTypes[strings.ToLower(path.Ext(name))]
	return name, ok
}

func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := uiFileName(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	file, err := s.opts.UIFS.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	content, ok := file.(io.ReadSeeker)
	if !ok {
		// fs.FS does not require seeking; embed.FS supports the direct path above.
		data, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "cannot read UI asset", http.StatusInternalServerError)
			return
		}
		content = bytes.NewReader(data)
	}
	w.Header().Set("Content-Type", uiContentTypes[strings.ToLower(path.Ext(name))])
	w.Header().Set("Cache-Control", "no-cache")
	if strings.HasPrefix(name, "assets/") && !strings.EqualFold(path.Ext(name), ".html") && hashedUIAsset.MatchString(path.Base(name)) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	// Exact files only: hash routing needs neither directory indexes nor an SPA fallback.
	http.ServeContent(w, r, name, info.ModTime(), content)
}
