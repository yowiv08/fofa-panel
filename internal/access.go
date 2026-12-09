package backend

import (
	"net/http"
	"net/url"
	"strings"
)

// Only called when the administrator has disabled the same-origin restriction.
// CORS handles browser transport; the actual request still passes authentication.
func (s *Server) allowCrossOrigin(w http.ResponseWriter, r *http.Request, publicAPI bool) bool {
	w.Header().Add("Vary", "Origin")
	origins := r.Header.Values("Origin")
	if len(origins) != 1 || !validRequestOrigin(origins[0]) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origins[0])
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, Location, X-Request-ID")
	if r.Method != http.MethodOptions || r.Header.Get("Access-Control-Request-Method") == "" {
		return false
	}
	w.Header().Add("Vary", "Access-Control-Request-Method")
	w.Header().Add("Vary", "Access-Control-Request-Headers")
	methods := r.Header.Values("Access-Control-Request-Method")
	if len(methods) != 1 || !validUIPath(r.URL.Path) {
		return false
	}
	if publicAPI {
		if methods[0] != http.MethodGet || (r.URL.Path != "/api/v1/search/all" && r.URL.Path != "/api/v1/info/my") {
			return false
		}
	} else {
		// A preflight has no session cookie. Resolve its intended method before
		// authentication, without turning an unknown route into a CORS endpoint.
		probe := r.Clone(r.Context())
		probe.Method = methods[0]
		if _, pattern := s.mux.Handler(probe); pattern == "" {
			return false
		}
	}
	w.Header().Set("Access-Control-Allow-Methods", methods[0])
	if headers := r.Header.Values("Access-Control-Request-Headers"); len(headers) != 0 {
		w.Header().Set("Access-Control-Allow-Headers", strings.Join(headers, ", "))
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func validRequestOrigin(value string) bool {
	if value == "null" {
		return true
	}
	origin, err := url.Parse(value)
	return err == nil && (origin.Scheme == "http" || origin.Scheme == "https") &&
		origin.Hostname() != "" && origin.User == nil && origin.Opaque == "" &&
		origin.Path == "" && origin.RawQuery == "" && !origin.ForceQuery &&
		origin.Fragment == "" && !strings.ContainsAny(value, "# \t\r\n")
}
