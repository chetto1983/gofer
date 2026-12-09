package httpguard

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// RewriteBasePathBodies puts the base path on the root paths of the HTML, CSS
// and web manifest Gofer serves, and tells every page that runs Gofer's own
// scripts the path, for basepath.js. It must sit inside the response
// compression, so it sees bodies before they are encoded.
func (c *Config) RewriteBasePathBodies(next http.Handler) http.Handler {
	base := c.basePath
	if base == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".css") || strings.HasSuffix(r.URL.Path, ".webmanifest") {
			// A precompressed asset would hide its body from the rewrite.
			r = r.Clone(r.Context())
			r.Header.Del("Accept-Encoding")
		}
		body := &basePathBody{ResponseWriter: w, base: base}
		next.ServeHTTP(body, r)
		body.finish()
	})
}

type bodyKind int

const (
	bodyPassed bodyKind = iota
	bodyHTML
	bodyCSS
	bodyManifest
)

// basePathBody holds an HTML, CSS or manifest body until the handler ends,
// and passes every other body, and every flush, straight through.
type basePathBody struct {
	http.ResponseWriter
	base    string
	status  int
	kind    bodyKind
	decided bool
	buffer  bytes.Buffer
}

// decide picks what to do with the body from its type, sniffed from its
// first bytes when the handler set none.
func (w *basePathBody) decide(first []byte) {
	if w.decided {
		return
	}
	w.decided = true
	h := w.ResponseWriter.Header()
	contentType := h.Get("Content-Type")
	if contentType == "" && len(first) > 0 {
		contentType = http.DetectContentType(first)
		h.Set("Content-Type", contentType)
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch {
	case h.Get("Content-Encoding") != "":
	case mediaType == "text/html":
		w.kind = bodyHTML
	case mediaType == "text/css":
		w.kind = bodyCSS
	case mediaType == "application/manifest+json":
		w.kind = bodyManifest
	}
	if w.kind == bodyPassed {
		w.ResponseWriter.WriteHeader(w.status)
		return
	}
	h.Del("Content-Length")
}

func (w *basePathBody) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	// These carry no body to rewrite.
	if status == http.StatusNoContent || status == http.StatusNotModified || (status >= 300 && status < 400) {
		w.decided = true
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.ResponseWriter.Header().Get("Content-Type") != "" {
		w.decide(nil)
	}
}

func (w *basePathBody) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.decide(b)
	if w.kind == bodyPassed {
		return w.ResponseWriter.Write(b)
	}
	return w.buffer.Write(b)
}

// Flush passes a stream's flushes on. A held body waits for the end: templ
// flushes after every render.
func (w *basePathBody) Flush() {
	if !w.decided {
		if w.status == 0 {
			w.status = http.StatusOK
		}
		w.decide(nil)
	}
	if w.kind != bodyPassed {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *basePathBody) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *basePathBody) finish() {
	if !w.decided {
		if w.status != 0 {
			w.ResponseWriter.WriteHeader(w.status)
		}
		return
	}
	if w.kind == bodyPassed {
		return
	}
	var out []byte
	switch w.kind {
	case bodyHTML:
		tellPath := strings.Contains(w.ResponseWriter.Header().Get("Content-Security-Policy"), "script-src 'self'")
		out = rewriteHTML(w.buffer.Bytes(), w.base, tellPath)
	case bodyCSS:
		out = rewriteBasePathURLs(cssURL, w.buffer.Bytes(), w.base)
	case bodyManifest:
		out = rewriteBasePathURLs(manifestPath, w.buffer.Bytes(), w.base)
	}
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(out)
}

var (
	// Attributes the browser itself loads or navigates to. htmx and data-*
	// attributes are left alone: basepath.js puts the path on the requests
	// they make.
	urlAttribute = regexp.MustCompile(`(?i)(\s(?:href|src|action|formaction|poster|data|xlink:href)\s*=\s*["']?)(/[^"'\s>]*)`)
	cssURL       = regexp.MustCompile(`(url\(\s*(?:["']|&#39;|&#34;|&quot;)?)(/[^"'&\s)]*)`)
	manifestPath = regexp.MustCompile(`("(?:id|start_url|scope|src|url)"\s*:\s*")(/[^"]*)`)
)

// rewriteBasePathURLs puts base on the root path each match of re captures
// in its second group.
func rewriteBasePathURLs(re *regexp.Regexp, b []byte, base string) []byte {
	return re.ReplaceAllFunc(b, func(match []byte) []byte {
		parts := re.FindSubmatch(match)
		rewritten := withBasePath(base, string(parts[2]))
		return append(append(append([]byte{}, parts[1]...), rewritten...), match[len(parts[1])+len(parts[2]):]...)
	})
}

// rewriteHTML rewrites the URL attributes and styles of every tag, and the
// text of <style> elements. With tellPath, it adds the base path's <meta>
// right after <head>, so basepath.js, loaded later in the head, reads it.
func rewriteHTML(b []byte, base string, tellPath bool) []byte {
	var out bytes.Buffer
	out.Grow(len(b) + 256)
	z := html.NewTokenizer(bytes.NewReader(b))
	inStyle := false
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if z.Err() != io.EOF {
				return b
			}
			break
		}
		raw := z.Raw()
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			out.Write(rewriteBasePathURLs(cssURL, rewriteBasePathURLs(urlAttribute, raw, base), base))
			name, _ := z.TagName()
			switch string(name) {
			case "style":
				inStyle = tt == html.StartTagToken
			case "head":
				if tellPath {
					out.WriteString(`<meta name="gofer-base-path" content="` + base + `">`)
					tellPath = false
				}
			}
		case html.EndTagToken:
			out.Write(raw)
			if name, _ := z.TagName(); string(name) == "style" {
				inStyle = false
			}
		case html.TextToken:
			if inStyle {
				out.Write(rewriteBasePathURLs(cssURL, raw, base))
			} else {
				out.Write(raw)
			}
		default:
			out.Write(raw)
		}
	}
	return out.Bytes()
}
