package httpguard

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// A base path lets Gofer live under a path of another site's origin, such as
// https://cockpit.example/MailClient/, when GOFER_BASE_URL names that path.
// The rest of Gofer keeps routing as if it were served at the root:
// ServeUnderBasePath takes the path off each request and puts it back on the
// root paths of the redirects, htmx headers and cookies Gofer answers with,
// and RewriteBasePathBodies does the same in the HTML, CSS and web manifest it
// serves. In the browser, assets/js/basepath.js puts the path on the requests
// and navigations Gofer's scripts make. The path must therefore not be the
// first segment of any Gofer route, or those URLs would be taken as already
// under it.

// BasePath is the path GOFER_BASE_URL serves Gofer under, such as
// "/MailClient", or "" at the root.
func (c *Config) BasePath() string { return c.basePath }

// PublicURL is where links to Gofer's pages start: GOFER_BASE_URL with its
// path and no trailing slash, or in edge mode r's public origin with the path
// (edge.go). r is the request the link is made for, nil when it is made
// outside one, such as in the startup notice.
func (c *Config) PublicURL(r *http.Request) string {
	if c.edgeHeader == "" || r == nil {
		return c.BaseURL
	}
	return c.PublicOrigin(r) + c.basePath
}

var basePathSegment = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// cleanBasePath accepts a path of plain segments, such as /MailClient: no
// empty, dot or percent-encoded segments, so the path means the same to the
// proxy, the browser and Gofer, and needs no escaping where it is written.
func cleanBasePath(u *url.URL) (string, error) {
	if u.Path == "" || u.Path == "/" {
		return "", nil
	}
	if u.RawPath != "" {
		return "", errors.New("the path must not be percent-encoded")
	}
	clean := strings.TrimSuffix(u.Path, "/")
	for _, segment := range strings.Split(strings.TrimPrefix(clean, "/"), "/") {
		if segment == "." || segment == ".." || !basePathSegment.MatchString(segment) {
			return "", errors.New("the path must be made of plain segments, such as /MailClient")
		}
	}
	return clean, nil
}

// rootExempt reports whether a path stays at Gofer's root with a base path:
// the MCP server, its OAuth metadata and the health check. Only the servers
// that host Gofer dial them, never a browser, so they keep one address that
// does not depend on where the web pages are published.
func rootExempt(p string) bool {
	return p == MCPPath || p == MCPPath+"/" || p == "/healthz" ||
		strings.HasPrefix(p, OAuthProtectedResourcePath) || strings.HasPrefix(p, OAuthServerMetadataPath)
}

// ServeUnderBasePath answers only requests under the base path, and the root
// exemptions, and hands them on with the path taken off. It wraps every other
// handler, so each redirect and cookie Gofer sends passes through it.
func (c *Config) ServeUnderBasePath(next http.Handler) http.Handler {
	base := c.basePath
	if base == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rootExempt(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == base {
			target := base + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
			return
		}
		stripped, ok := stripBasePath(base, r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		headers := &basePathHeaders{ResponseWriter: w, base: base}
		next.ServeHTTP(headers, stripped)
		headers.rewrite()
	})
}

// stripBasePath is r with base taken off its path, the way http.StripPrefix
// takes it off. It refuses a path outside base, one whose dot segments lead
// out of it, and the root exemptions, which live only at the root.
func stripBasePath(base string, r *http.Request) (*http.Request, bool) {
	rest, ok := strings.CutPrefix(r.URL.Path, base)
	if !ok || !strings.HasPrefix(rest, "/") || !underBasePath(base, path.Clean(r.URL.Path)) || rootExempt(rest) {
		return nil, false
	}
	rawRest := ""
	if r.URL.RawPath != "" {
		if rawRest, ok = strings.CutPrefix(r.URL.RawPath, base+"/"); !ok {
			return nil, false
		}
		rawRest = "/" + rawRest
	}
	stripped := r.WithContext(r.Context())
	u := *r.URL
	u.Path, u.RawPath = rest, rawRest
	stripped.URL = &u
	return stripped, true
}

// underBasePath reports whether the path part of a URL path is base or below it.
func underBasePath(base, value string) bool {
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		value = value[:i]
	}
	return value == base || strings.HasPrefix(value, base+"/")
}

// withBasePath puts base on a root path ("/x", not "//x" or "https://..."),
// once: a path already under base is left as it is.
func withBasePath(base, value string) string {
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || underBasePath(base, value) {
		return value
	}
	return base + value
}

var (
	cookiePathAttribute = regexp.MustCompile(`(?i)(;\s*path=)([^;]*)`)
	reportURIDirective  = regexp.MustCompile(`(report-uri\s+)([^\s;]+)`)
	hxLocationPath      = regexp.MustCompile(`("path"\s*:\s*")([^"]*)`)
	refreshURL          = regexp.MustCompile(`(?i)(url=)(\S+)`)
)

// replaceRootPaths rewrites, with rewrite, the value each match of re
// captures in its second group, after the first.
func replaceRootPaths(re *regexp.Regexp, value string, rewrite func(string) string) string {
	return re.ReplaceAllStringFunc(value, func(match string) string {
		parts := re.FindStringSubmatch(match)
		return parts[1] + rewrite(parts[2]) + match[len(parts[1])+len(parts[2]):]
	})
}

var basePathRedirectHeaders = []string{"Location", "Content-Location", "HX-Redirect", "HX-Push-Url", "HX-Replace-Url"}

// basePathHeaders puts the base path on the root paths of a response's
// headers, once, just before they are sent.
type basePathHeaders struct {
	http.ResponseWriter
	base    string
	written bool
}

func (w *basePathHeaders) rewrite() {
	if w.written {
		return
	}
	w.written = true
	h := w.ResponseWriter.Header()
	prefix := func(value string) string { return withBasePath(w.base, value) }
	for _, name := range basePathRedirectHeaders {
		if v := h.Get(name); v != "" {
			h.Set(name, prefix(v))
		}
	}
	if v := h.Get("HX-Location"); strings.HasPrefix(v, "{") {
		h.Set("HX-Location", replaceRootPaths(hxLocationPath, v, prefix))
	} else if v != "" {
		h.Set("HX-Location", prefix(v))
	}
	if v := h.Get("Refresh"); v != "" {
		h.Set("Refresh", replaceRootPaths(refreshURL, v, prefix))
	}
	if v := h.Get("Content-Security-Policy"); v != "" {
		h.Set("Content-Security-Policy", replaceRootPaths(reportURIDirective, v, prefix))
	}
	// A cookie for the whole site becomes a cookie for the base path.
	cookiePath := func(value string) string {
		if strings.TrimSpace(value) == "/" {
			return w.base
		}
		return prefix(value)
	}
	for i, cookie := range h.Values("Set-Cookie") {
		h["Set-Cookie"][i] = replaceRootPaths(cookiePathAttribute, cookie, cookiePath)
	}
}

func (w *basePathHeaders) WriteHeader(status int) {
	w.rewrite()
	w.ResponseWriter.WriteHeader(status)
}

func (w *basePathHeaders) Write(b []byte) (int, error) {
	w.rewrite()
	return w.ResponseWriter.Write(b)
}

// Flush sends the headers too, so it rewrites them first. Event streams
// assert http.Flusher themselves rather than go through Unwrap.
func (w *basePathHeaders) Flush() {
	w.rewrite()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *basePathHeaders) Unwrap() http.ResponseWriter { return w.ResponseWriter }
