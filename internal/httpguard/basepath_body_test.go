package httpguard

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const nonceBodyPolicy = "sandbox allow-scripts; default-src 'none'; script-src 'nonce-abc'; img-src 'self' data:"

func serveBody(t *testing.T, cfg *Config, target, contentType, policy, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	cfg.RewriteBasePathBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		if policy != "" {
			w.Header().Set("Content-Security-Policy", policy)
		}
		_, _ = io.WriteString(w, body)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

const pageFixture = `<!DOCTYPE html><html><head><meta charset="UTF-8"/>` +
	`<script src="/assets/js/basepath.js?v=1"></script>` +
	`<link rel="stylesheet" href="/assets/css/output.css?v=1"/>` +
	`<style>@font-face{src:url(/assets/fonts/a.woff2)}</style></head>` +
	`<body><a href="/x">x</a><img src="/y" alt=""><form action="/send"></form>` +
	`<div hx-get="/z" data-url="/w" style="background:url('/bg.png')"></div>` +
	`<a href="/MailClient/already">a</a><a href="//cdn.example.com/x">c</a>` +
	`<a href="https://accounts.google.com/o/oauth2/auth">g</a><a href="#top">t</a>` +
	`<p>Text with href="/not-an-attribute" in it.</p></body></html>`

func TestBasePathRewritesHTMLAndCSS(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	page := serveBody(t, cfg, "/folder/inbox", "text/html; charset=utf-8", PagePolicy, pageFixture).Body.String()
	for _, want := range []string{
		`<head><meta name="gofer-base-path" content="/MailClient"><meta charset="UTF-8"/>`,
		`<script src="/MailClient/assets/js/basepath.js?v=1"></script>`,
		`href="/MailClient/assets/css/output.css?v=1"`,
		`url(/MailClient/assets/fonts/a.woff2)`,
		`<a href="/MailClient/x">`, `<img src="/MailClient/y" alt="">`, `<form action="/MailClient/send">`,
		`hx-get="/z"`, `data-url="/w"`, `url('/MailClient/bg.png')`,
		`href="/MailClient/already"`, `href="//cdn.example.com/x"`,
		`href="https://accounts.google.com/o/oauth2/auth"`, `href="#top"`,
		`Text with href="/not-an-attribute" in it.`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s:\n%s", want, page)
		}
	}

	css := serveBody(t, cfg, "/assets/css/output.css", "text/css; charset=utf-8", "",
		`a{mask:url("/assets/logo.svg")}b{src:url(/assets/f.woff)}c{src:url('/x')}d{background:url(data:image/png;base64,AA)}`).Body.String()
	if css != `a{mask:url("/MailClient/assets/logo.svg")}b{src:url(/MailClient/assets/f.woff)}c{src:url('/MailClient/x')}d{background:url(data:image/png;base64,AA)}` {
		t.Errorf("css = %s", css)
	}

	manifest := serveBody(t, cfg, "/assets/manifest.webmanifest", "application/manifest+json; charset=utf-8", "",
		`{"id": "/","start_url":"/","scope":"/","icons":[{"src":"/assets/logo.svg"}],"protocol_handlers":[{"url":"/?mailto=%s"}]}`).Body.String()
	if manifest != `{"id": "/MailClient/","start_url":"/MailClient/","scope":"/MailClient/","icons":[{"src":"/MailClient/assets/logo.svg"}],"protocol_handlers":[{"url":"/MailClient/?mailto=%s"}]}` {
		t.Errorf("manifest = %s", manifest)
	}
}

// A message body runs under its own nonce policy, not Gofer's scripts: it
// is not told the path, but its own links still need it to reach Gofer.
func TestBasePathInjectsOnlyIntoGofersPages(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	body := `<html><head><style>p{}</style></head><body><img src="/api/inline-content/1/a"></body></html>`
	got := serveBody(t, cfg, "/email/1/body", "text/html; charset=utf-8", nonceBodyPolicy, body).Body.String()
	if strings.Contains(got, "gofer-base-path") {
		t.Fatalf("a message body was told the base path:\n%s", got)
	}
	if !strings.Contains(got, `<img src="/MailClient/api/inline-content/1/a">`) {
		t.Fatalf("a message body's own file is not under the path:\n%s", got)
	}
	withoutPolicy := serveBody(t, cfg, "/x", "text/html", "", `<head></head>`).Body.String()
	if withoutPolicy != `<head></head>` {
		t.Fatalf("a page without Gofer's policy was told the base path: %s", withoutPolicy)
	}
}

func TestBasePathAtTheRootPassesBodiesByteIdentical(t *testing.T) {
	cfg := basePathConfig(t, "https://mail.example.test")
	for _, tc := range []struct{ contentType, body string }{
		{"text/html; charset=utf-8", pageFixture},
		{"text/css", `a{mask:url("/assets/logo.svg")}`},
		{"application/manifest+json", `{"start_url":"/"}`},
	} {
		rec := serveBody(t, cfg, "/x", tc.contentType, PagePolicy, tc.body)
		if rec.Body.String() != tc.body {
			t.Fatalf("%s changed at the root:\n%s", tc.contentType, rec.Body.String())
		}
	}
}

func TestBasePathRewritesBodiesWithoutAContentType(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	rec := serveBody(t, cfg, "/x", "", "", `<!DOCTYPE html><html><body><a href="/x">x</a></body></html>`)
	if !strings.Contains(rec.Body.String(), `href="/MailClient/x"`) {
		t.Fatalf("sniffed page not rewritten: %s", rec.Body.String())
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("a rewritten body kept a Content-Length")
	}
}

func TestBasePathLeavesOtherBodiesAlone(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	for _, contentType := range []string{"application/json", "text/javascript", "image/svg+xml", "application/octet-stream", "text/plain"} {
		body := `{"href":"/x"} <a href="/x"> url(/x)`
		if got := serveBody(t, cfg, "/x", contentType, PagePolicy, body).Body.String(); got != body {
			t.Fatalf("%s rewritten: %s", contentType, got)
		}
	}
}

func TestBasePathPassesStreams(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, "data: second\n\n")
	})
	mux.HandleFunc("GET /empty", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /unchanged", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("ETag", `"v1"`)
		w.WriteHeader(http.StatusNotModified)
	})
	server := httptest.NewServer(cfg.ServeUnderBasePath(cfg.RewriteBasePathBodies(mux)))
	defer server.Close()

	response, err := http.Get(server.URL + "/MailClient/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(response.Body).ReadString('\n')
		lines <- line
	}()
	select {
	case line := <-lines:
		if line != "data: first\n" {
			t.Fatalf("first line = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream's first event was held back")
	}
	close(release)

	for path, status := range map[string]int{"/MailClient/empty": http.StatusNoContent, "/MailClient/unchanged": http.StatusNotModified} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != status || len(body) != 0 {
			t.Fatalf("%s: status %d with %d bytes, want %d and none", path, response.StatusCode, len(body), status)
		}
	}
}
