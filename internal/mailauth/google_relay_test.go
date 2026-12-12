package mailauth

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

const testGoogleRelay = "https://relay.example/google/callback/"

func setGoogleMailboxEnv(t *testing.T, relay string) {
	t.Helper()
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "google-mailbox-client")
	t.Setenv("GOOGLE_OAUTH_CLIENT_SECRET", "google-mailbox-secret")
	t.Setenv("GOOGLE_OAUTH_RELAY_URL", relay)
}

// Google refuses a LAN address as a redirect URI, so an install reached by
// one registers a relay page instead and Google only ever sees the relay.
func TestLoadConfigSendsGoogleBackThroughTheRelay(t *testing.T) {
	setGoogleMailboxEnv(t, testGoogleRelay)

	cfg := LoadConfig("https://192.168.1.10:8445", true)
	if cfg.GoogleClient == nil || cfg.GoogleClient.RedirectURL != testGoogleRelay {
		t.Fatalf("Google mailbox client = %#v, want the relay as redirect URI", cfg.GoogleClient)
	}
	if got := cfg.GoogleRedirectURL(); got != testGoogleRelay {
		t.Fatalf("GoogleRedirectURL() = %q, want %q", got, testGoogleRelay)
	}
}

func TestLoadConfigRefusesAGoogleRelayItCannotTrust(t *testing.T) {
	for _, relay := range []string{
		"http://relay.example/google/callback/",
		"https://relay.example/google/callback/?install=1",
		"https://relay.example/google/callback/#top",
		"https://user:pass@relay.example/google/callback/",
		"relay.example/google/callback/",
		"https:///google/callback/",
	} {
		t.Run(relay, func(t *testing.T) {
			setGoogleMailboxEnv(t, relay)

			cfg := LoadConfig("https://gofer.example", true)
			if cfg.GoogleClient != nil {
				t.Fatalf("Gmail stayed on with relay %q", relay)
			}
			if !slices.Contains(cfg.GoogleMissing, "GOOGLE_OAUTH_RELAY_URL") {
				t.Fatalf("GoogleMissing = %v, want GOOGLE_OAUTH_RELAY_URL", cfg.GoogleMissing)
			}
		})
	}
}

// The relay finds the install in state, as <nonce>.<base64url(callback)>.
func TestGoogleAccountOAuthURLNamesGofersCallbackInTheRelayedState(t *testing.T) {
	manager := New(&Config{
		BaseURL:        "https://192.168.1.10:8445",
		GoogleRelayURL: testGoogleRelay,
		GoogleClient:   &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.example/auth"}},
	}, nil, testMailboxCredentialKey)

	parsed, err := url.Parse(manager.GoogleAccountOAuthURL("abc123", "https://192.168.1.10:8445", "", false))
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	values := parsed.Query()
	if got := values.Get("redirect_uri"); got != testGoogleRelay {
		t.Fatalf("redirect_uri = %q, want the relay", got)
	}
	nonce, encoded, ok := strings.Cut(values.Get("state"), ".")
	if !ok || nonce != "abc123" {
		t.Fatalf("state = %q, want abc123.<callback>", values.Get("state"))
	}
	callback, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode relayed callback: %v", err)
	}
	if string(callback) != "https://192.168.1.10:8445/auth/google/mailbox/callback" {
		t.Fatalf("relayed callback = %q", callback)
	}
}

// Served under a base path, the relay must send the browser back to the
// callback under that path, at the address the sign-in started from.
func TestGoogleAccountOAuthURLNamesTheCallbackUnderTheBasePath(t *testing.T) {
	manager := New(&Config{
		BaseURL:        "https://192.168.1.10:8445",
		GoogleRelayURL: testGoogleRelay,
		GoogleClient:   &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.example/auth"}},
	}, nil, testMailboxCredentialKey)

	parsed, err := url.Parse(manager.GoogleAccountOAuthURL("abc123", "https://cockpit.example.com/MailClient", "", false))
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	_, encoded, _ := strings.Cut(parsed.Query().Get("state"), ".")
	callback, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || string(callback) != "https://cockpit.example.com/MailClient/auth/google/mailbox/callback" {
		t.Fatalf("relayed callback = %q, %v", callback, err)
	}
}

func TestGoogleAccountOAuthURLKeepsThePlainStateWithoutARelay(t *testing.T) {
	manager := New(&Config{
		BaseURL:      "https://gofer.example",
		GoogleClient: &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.example/auth"}},
	}, nil, testMailboxCredentialKey)

	parsed, err := url.Parse(manager.GoogleAccountOAuthURL("abc123", "https://gofer.example", "", false))
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	values := parsed.Query()
	if values.Get("state") != "abc123" || values.Get("redirect_uri") != "https://gofer.example/auth/google/mailbox/callback" {
		t.Fatalf("state = %q, redirect_uri = %q", values.Get("state"), values.Get("redirect_uri"))
	}
}

// Google requires the code to be redeemed with the redirect URI it was
// issued for, which is the relay's.
func TestExchangeAccountCodeSendsTheRelayAsRedirectURI(t *testing.T) {
	var redirectURI string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		redirectURI = r.PostForm.Get("redirect_uri")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()
	manager := New(&Config{
		BaseURL:        "https://192.168.1.10:8445",
		GoogleRelayURL: testGoogleRelay,
		GoogleClient: &oauth2.Config{ClientID: "client", ClientSecret: "secret",
			Endpoint: oauth2.Endpoint{TokenURL: server.URL, AuthStyle: oauth2.AuthStyleInParams}},
	}, nil, testMailboxCredentialKey)

	if _, err := manager.ExchangeAccountCode(context.Background(), "code"); err != nil {
		t.Fatalf("ExchangeAccountCode() error = %v", err)
	}
	if redirectURI != testGoogleRelay {
		t.Fatalf("redirect_uri = %q, want the relay", redirectURI)
	}
}
