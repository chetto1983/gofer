package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A sender chooses the bytes of these files, and they are served from the
// app's own origin: under a base path, the origin Gofer shares with the page
// that embeds it. Each file is sent HTML, SVG and PDF that try to read the
// reader's data.
var mailFileFixtures = []struct {
	kind, filename, contentType, data string
}{
	{"html", "invoice.html", "text/html", `<script>fetch("/api/accounts")</script>`},
	{"svg", "logo.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" onload="fetch('/api/accounts')"/>`},
	{"pdf", "statement.pdf", "application/pdf", "%PDF-1.4\n/OpenAction << /JS (app.alert(1)) >>\n"},
}

type mailFileRoute struct {
	name, path string
	// asFile routes serve the sender's bytes as a file: anything but a raster
	// image, or an SVG an <img> loads, is downloaded.
	asFile bool
}

func TestMailFileRoutesAreSandboxed(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	routes := seedMailFileRoutes(t, h, db)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "owner", Username: "owner"})))
	})

	for _, base := range []string{"", "/MailClient"} {
		guard := mailFileGuard(t, base)
		stack := guard.ServeUnderBasePath(guard.Middleware(guard.RewriteBasePathBodies(signedIn)))
		for _, route := range routes {
			for _, dest := range []string{"document", "image"} {
				t.Run(strings.TrimPrefix(base+" "+route.name+" "+dest, " "), func(t *testing.T) {
					req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8097"+base+route.path, nil)
					req.Header.Set("Sec-Fetch-Dest", dest)
					rec := httptest.NewRecorder()
					stack.ServeHTTP(rec, req)
					checkMailFileResponse(t, route, dest, rec)
				})
			}
		}
	}
}

func checkMailFileResponse(t *testing.T, route mailFileRoute, dest string, rec *httptest.ResponseRecorder) {
	t.Helper()
	header := rec.Header()
	if header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("status %d may be type-sniffed: %v", rec.Code, header)
	}
	if rec.Code != http.StatusOK {
		for _, fixture := range mailFileFixtures {
			if strings.Contains(rec.Body.String(), fixture.data) {
				t.Fatalf("status %d served the sender's %s: %v", rec.Code, fixture.kind, header)
			}
		}
		return
	}
	csp := header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("Content-Security-Policy = %q, want a sandbox without the app's origin", csp)
	}
	mediaType := mailFileMediaType(header.Get("Content-Type"))
	disposition := header.Get("Content-Disposition")
	if route.asFile {
		inline := mailFileRasterTypes[mediaType] || (mediaType == "image/svg+xml" && dest == "image")
		if !inline && (!strings.HasPrefix(disposition, "attachment") || mediaType != "application/octet-stream") {
			t.Fatalf("%s with Sec-Fetch-Dest %s is %q, want an application/octet-stream attachment: %v", mediaType, dest, disposition, header)
		}
		return
	}
	// The other routes show what they serve in place by design, inside the
	// sandbox: the message frame, the source as plain text, and avatars with
	// no scripts.
	switch {
	case strings.HasPrefix(route.path, "/email/"):
		if mediaType != "text/html" || !strings.Contains(csp, "sandbox allow-scripts") || !strings.Contains(csp, "'nonce-") {
			t.Fatalf("body document: Content-Type %q CSP %q", mediaType, csp)
		}
	case strings.HasPrefix(route.path, "/api/messages/"):
		if mediaType != "text/plain" && !strings.HasPrefix(disposition, "attachment") {
			t.Fatalf("message source: Content-Type %q Content-Disposition %q", mediaType, disposition)
		}
	default:
		if !strings.HasPrefix(mediaType, "image/") || !strings.Contains(csp, "script-src 'none'") {
			t.Fatalf("avatar: Content-Type %q CSP %q", mediaType, csp)
		}
	}
}

func mailFileGuard(t *testing.T, base string) *httpguard.Config {
	t.Helper()
	t.Setenv("GOFER_ADDR", "127.0.0.1:8097")
	t.Setenv("GOFER_BASE_URL", "http://127.0.0.1:8097"+base)
	guard, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return guard
}

// seedMailFileRoutes stores each fixture as everything a message can carry
// and returns the address of each.
func seedMailFileRoutes(t *testing.T, h *Handler, db *storage.DB) []mailFileRoute {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	exec := func(query string, args ...any) int64 {
		t.Helper()
		result, err := db.Write().ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := result.LastInsertId()
		return id
	}
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exec(`INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('files-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox')`)
	if err := db.SetUISettings(ctx, "owner", map[string]string{"translation_provider": "google"}); err != nil {
		t.Fatal(err)
	}
	h.googleTranslator = contentTranslationConnector(t, nil)
	h.providerAvatarHTTPClient = mailFileAvatarClient()

	var routes []mailFileRoute
	for i, fixture := range mailFileFixtures {
		id := strconv.Itoa(200 + i)
		raw := "From: sender@example.com\r\nSubject: " + fixture.kind + "\r\nContent-Type: " + fixture.contentType + "\r\n\r\n" + fixture.data
		exec(`INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email, body_html_path, raw_path, has_attachments)
			VALUES (?, 'victim-account', ?, ?, ?, 'sender@example.com', ?, ?, 1)`,
			id, "<"+fixture.kind+"@example.com>", "files-"+id, fixture.kind, write(id+"-body.html", fixture.data), write(id+".eml", raw))
		exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (?, 'files-inbox', ?)`, id, id)
		attachment := exec(`INSERT INTO attachments (message_id, filename, content_type, content_id, size_bytes, storage_path, inline)
			VALUES (?, ?, ?, ?, ?, ?, 1)`, id, fixture.filename, fixture.contentType, fixture.kind+"-part", len(fixture.data), write(id+"-"+fixture.filename, fixture.data))
		asset, err := h.blobStore.StoreRemoteAsset("victim-account", int64(200+i), "https://assets.example/"+fixture.filename, []byte(fixture.data))
		if err != nil {
			t.Fatal(err)
		}
		draft, _, err := h.blobStore.StoreComposeAttachment(ctx, "owner", fixture.filename, strings.NewReader(fixture.data))
		if err != nil {
			t.Fatal(err)
		}
		avatarHash := seedMailFileAvatar(t, h, db, 300+i, fixture.kind+"@sender.example", fixture.contentType, fixture.data)
		photo := "https://lh3.googleusercontent.com/" + fixture.kind
		exec(`INSERT INTO contact_profiles (id, user_id, display_name, primary_email, avatar_url) VALUES (?, 'owner', ?, ?, ?)`,
			"files-"+fixture.kind, fixture.kind, fixture.kind+"@contact.example", photo)

		attachmentID := strconv.FormatInt(attachment, 10)
		routes = append(routes,
			mailFileRoute{fixture.kind + " attachment download", "/api/attachments/" + attachmentID + "/download", true},
			mailFileRoute{fixture.kind + " attachment preview", "/api/attachments/" + attachmentID + "/preview", true},
			mailFileRoute{fixture.kind + " inline content", "/api/inline-content/" + id + "/" + fixture.kind + "-part", true},
			mailFileRoute{fixture.kind + " draft attachment preview", "/compose/attachments/" + draft + "/preview", true},
			mailFileRoute{fixture.kind + " remote asset", "/api/remote-assets/" + id + "/" + filepath.Base(asset), true},
			mailFileRoute{fixture.kind + " message source", "/api/messages/" + id + "/source", false},
			mailFileRoute{fixture.kind + " message source download", "/api/messages/" + id + "/source?download=1", false},
			mailFileRoute{fixture.kind + " body", "/email/" + id + "/body", false},
			mailFileRoute{fixture.kind + " translated body", "/email/" + id + "/body/translated", false},
			mailFileRoute{fixture.kind + " printed body", "/email/" + id + "/body?print=1", false},
			mailFileRoute{fixture.kind + " sender avatar", "/api/avatars/" + avatarHash, false},
			mailFileRoute{fixture.kind + " provider avatar", "/api/provider-avatar?url=" + url.QueryEscape(photo), false},
		)
	}
	return routes
}

func seedMailFileAvatar(t *testing.T, h *Handler, db *storage.DB, messageID int, email, contentType, data string) string {
	t.Helper()
	hash := avatarresolver.GravatarHash(email)
	path, err := h.blobStore.StoreAvatar(hash, contentType, []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSenderAvatarFound(t.Context(), hash, email, "bimi", contentType, path, nil, time.Now().Add(time.Hour), "missing", "found"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO messages (id, account_id, internet_message_id, from_email) VALUES (?, 'victim-account', ?, ?)`, messageID, "<avatar-"+email+">", email); err != nil {
		t.Fatal(err)
	}
	return hash
}

// mailFileAvatarClient answers for the contact photo host with the fixture
// the photo address names, as a provider that served whatever it was given
// would.
func mailFileAvatarClient() *http.Client {
	return &http.Client{Transport: calendarActionTransportFunc(func(r *http.Request) (*http.Response, error) {
		for _, fixture := range mailFileFixtures {
			if strings.HasSuffix(r.URL.Path, "/"+fixture.kind) {
				header := http.Header{"Content-Type": {fixture.contentType}}
				return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader([]byte(fixture.data))), Request: r}, nil
			}
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
}
