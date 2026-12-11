package server

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tab Google's consent ran in lands on a page that tells the frame the
// accounts changed, then closes itself.
func TestOAuthTabLandingPostsAndCloses(t *testing.T) {
	issuer := edgeEnvironment(t)
	served := withHealth(openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db")), nil)
	alex := issuer.Token(t, edgeAlex, edgeAudience)
	for back, want := range map[string]string{
		"/settings/operations":         `data-oauth-tab-return="/settings/operations"`,
		"/calendar?view=week":          `data-oauth-tab-return="/calendar?view=week"`,
		"//evil.example/settings":      `data-oauth-tab-return="/settings/accounts"`,
		"https://evil.example/x":       `data-oauth-tab-return="/settings/accounts"`,
		"/settings/x\nSet-Cookie: a=b": `data-oauth-tab-return="/settings/accounts"`,
	} {
		page := edgeRequest{host: "10.0.0.5", path: "/MailClient/settings/accounts?oauth_tab=1&return=" + url.QueryEscape(back), assertion: alex}.send(served)
		body := page.Body.String()
		if page.Code != 200 || !strings.Contains(body, "data-oauth-tab-landing") || strings.Contains(body, `id="settings-content"`) {
			t.Fatalf("%q: landing = %d %s", back, page.Code, body)
		}
		if !strings.Contains(body, want) {
			t.Errorf("%q: landing does not send the frame to %s: %s", back, want, body)
		}
		if !strings.Contains(body, `src="/MailClient/assets/js/oauth-tab.js`) {
			t.Errorf("%q: landing does not load oauth-tab.js", back)
		}
	}
	// Without oauth_tab the page is the settings page as before.
	if page := (edgeRequest{host: "10.0.0.5", path: "/MailClient/settings/accounts", assertion: alex}.send(served)); strings.Contains(page.Body.String(), "data-oauth-tab-landing") {
		t.Fatal("the accounts page became the landing")
	}
	script, err := os.ReadFile("../../assets/js/oauth-tab.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`new BroadcastChannel("gofer-accounts")`, `"accounts-changed"`, `window.close()`} {
		if !strings.Contains(string(script), want) {
			t.Errorf("oauth-tab.js lacks %s", want)
		}
	}
}
