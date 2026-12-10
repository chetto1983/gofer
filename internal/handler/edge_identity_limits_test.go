package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
)

// An asserted event stream lasts as long as its assertion, no longer: it
// then ends, and the browser reconnects through the edge, which asks Aura
// again, so a stream never outlives the cockpit sign-out or a switch of
// person in that browser.
func TestEdgeAssertionEndsAnEventStreamAtItsExpiry(t *testing.T) {
	f := newEdgeFixtureServing(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			_, _ = io.WriteString(w, "none")
			return
		}
		_, _ = io.WriteString(w, strconv.FormatInt(deadline.Unix(), 10))
	}))
	expires := time.Now().Add(3 * time.Minute).Unix()
	claims := f.issuer.Claims(managedMCPAlex, edgeAudience)
	claims["exp"] = expires
	assertion := f.issuer.Sign(t, claims)
	for _, c := range []struct{ path, accept, want string }{
		{"/MailClient/api/events", "text/event-stream", strconv.FormatInt(expires, 10)},
		{"/MailClient/api/events", "", strconv.FormatInt(expires, 10)},
		{"/MailClient/calendar/live", "text/event-stream", strconv.FormatInt(expires, 10)},
		{"/MailClient/", "text/html", "none"},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5"+c.path, nil)
		request.Header.Set(edgeHeader, assertion)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		if c.accept != "" {
			request.Header.Set("Accept", c.accept)
		}
		response := httptest.NewRecorder()
		f.app.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Body.String() != c.want {
			t.Errorf("%s (%q): %d deadline %q, want %q", c.path, c.accept, response.Code, response.Body.String(), c.want)
		}
	}
}

func TestEdgeEventStreamEndsWhenItsAssertionExpires(t *testing.T) {
	f := newEdgeFixtureServing(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			_, _ = io.WriteString(w, "ended")
		case <-time.After(10 * time.Second):
			_, _ = io.WriteString(w, "still open")
		}
	}))
	claims := f.issuer.Claims(managedMCPAlex, edgeAudience)
	claims["exp"] = time.Now().Add(2 * time.Second).Unix()
	request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5/MailClient/api/events", nil)
	request.Header.Set(edgeHeader, f.issuer.Sign(t, claims))
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Accept", "text/event-stream")
	response := httptest.NewRecorder()
	f.app.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "ended" {
		t.Fatalf("stream = %d %q", response.Code, response.Body.String())
	}
}

// The message frame is another site, so its file requests carry no cookie
// and pass the edge without an assertion: a signed link already names its
// owner, session and expiry. Only GET and HEAD on that route are let
// through; everything else still needs the edge.
func TestSignedMessageFileIsServedBehindTheEdgeWithoutAnAssertion(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	fixture := insertVictimReadableMessage(t, h, db)
	manager := auth.NewManager(&auth.Config{Enabled: true, Mode: auth.ModeManaged, BaseURL: "https://localhost/MailClient"}, db)
	h.auth = manager
	network := edgeNetwork(t)
	h.SetNetworkConfig(network)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	app := network.ServeUnderBasePath(h.EdgeIdentity(network.Middleware(manager.Middleware(mux))))
	send := func(method, path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(method, "http://10.0.0.5/MailClient"+path, nil))
		return response
	}

	session, err := manager.CreateSession(t.Context(), "owner", "test browser")
	if err != nil {
		t.Fatal(err)
	}
	plain := "/api/inline-content/" + strconv.FormatInt(fixture.messageID, 10) + "/" + fixture.contentID
	link := signedMessageFileURL.FindString(string(h.signMessageFileLinks(auth.ContextWithSession(t.Context(), session), []byte(`<img src="`+plain+`">`), "owner", fixture.messageID)))
	if link == "" {
		t.Fatal("no signed link")
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if response := send(method, link); response.Code != http.StatusOK {
			t.Errorf("%s signed link = %d %q", method, response.Code, response.Body.String())
		}
	}
	tampered := strings.Replace(link, "s=", "s=0", 1)
	if response := send(http.MethodGet, tampered); response.Code != http.StatusNotFound {
		t.Errorf("tampered link = %d", response.Code)
	}
	traversal := strings.Replace(link, "/api/message-file/", "/api/message-file/../", 1)
	for path, method := range map[string]string{link: http.MethodPost, plain: http.MethodGet, traversal: http.MethodGet} {
		if response := send(method, path); response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with no assertion = %d", method, path, response.Code)
		}
	}
}
