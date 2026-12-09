package auth

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestLoadConfigSeparatesGoogleLoginFromMailboxOAuth(t *testing.T) {
	t.Setenv("GOFER_AUTH_ENABLED", "true")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "mailbox-client")
	t.Setenv("GOOGLE_OAUTH_CLIENT_SECRET", "mailbox-secret")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_ID", "login-client")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_SECRET", "login-secret")

	cfg := LoadConfig("https://gofer.example")
	if !cfg.Enabled || cfg.GoogleLoginClient == nil {
		t.Fatalf("authentication config = %#v", cfg)
	}
	if cfg.GoogleLoginClient.ClientID != "login-client" || cfg.GoogleLoginClient.ClientSecret != "login-secret" {
		t.Fatalf("Google login client = %#v", cfg.GoogleLoginClient)
	}
	if cfg.GoogleLoginClient.RedirectURL != "https://gofer.example/auth/google/login/callback" {
		t.Fatalf("Google login redirect = %q", cfg.GoogleLoginClient.RedirectURL)
	}
	wantScopes := []string{"openid", "email", "profile"}
	if !slices.Equal(cfg.GoogleLoginClient.Scopes, wantScopes) {
		t.Fatalf("Google login scopes = %#v, want %#v", cfg.GoogleLoginClient.Scopes, wantScopes)
	}
	for _, scope := range cfg.GoogleLoginClient.Scopes {
		if scope == "https://mail.google.com/" || scope == "https://www.googleapis.com/auth/contacts" {
			t.Fatalf("Google application login requested mailbox scope %q", scope)
		}
	}
}

func TestLoadConfigKeepsLocalAuthenticationEnabledWithoutGoogleLogin(t *testing.T) {
	t.Setenv("GOFER_AUTH_ENABLED", "true")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_ID", "")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_SECRET", "")

	cfg := LoadConfig("https://gofer.example")
	if !cfg.Enabled {
		t.Fatal("local authentication was disabled because Google login was not configured")
	}
	if cfg.GoogleLoginClient != nil {
		t.Fatalf("Google login client = %#v, want nil", cfg.GoogleLoginClient)
	}
}

func TestLoadConfigDefaultsToPersonalMode(t *testing.T) {
	for _, test := range []struct {
		name, mode, legacy string
		unsetLegacy        bool
		want               Mode
	}{
		{name: "nothing set", unsetLegacy: true, want: ModePersonal},
		{name: "empty mode", mode: "", unsetLegacy: true, want: ModePersonal},
		{name: "explicit open", mode: "open", unsetLegacy: true, want: ModeOpen},
		{name: "legacy disabled", legacy: "false", want: ModeOpen},
		{name: "legacy enabled", legacy: "true", want: ModeManaged},
		{name: "mode wins over legacy", mode: "personal", legacy: "false", want: ModePersonal},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GOFER_AUTH_MODE", test.mode)
			t.Setenv("GOFER_AUTH_ENABLED", test.legacy)
			if test.unsetLegacy {
				os.Unsetenv("GOFER_AUTH_ENABLED")
			}
			cfg := LoadConfig("")
			if got := cfg.AuthenticationMode(); got != test.want || cfg.Enabled != (test.want != ModeOpen) {
				t.Fatalf("mode = %q enabled = %t, want %q", got, cfg.Enabled, test.want)
			}
		})
	}
}

// With a base path, sign-in still binds to the origin, while the pages
// sign-in providers send people back to are under the path.
func TestLoadConfigKeepsTheOriginAndPutsCallbacksUnderTheBasePath(t *testing.T) {
	t.Setenv("GOFER_AUTH_MODE", "managed")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_ID", "login-client")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_SECRET", "login-secret")
	t.Setenv("GOFER_MICROSOFT_LOGIN_CLIENT_ID", "microsoft-client")
	t.Setenv("GOFER_MICROSOFT_LOGIN_CLIENT_SECRET", "microsoft-secret")
	t.Setenv("GOFER_MICROSOFT_LOGIN_TENANT", "organizations")
	t.Setenv("GOFER_OIDC_LOGIN_CLIENT_ID", "oidc-client")
	t.Setenv("GOFER_OIDC_LOGIN_CLIENT_SECRET", "oidc-secret")
	t.Setenv("GOFER_OIDC_LOGIN_ISSUER", "https://id.example.com")

	cfg := LoadConfig("https://cockpit.example.com/MailClient")
	if cfg.BaseURL != "https://cockpit.example.com" {
		t.Fatalf("BaseURL = %q, want the origin", cfg.BaseURL)
	}
	for name, got := range map[string]string{
		"Google":    cfg.GoogleLoginClient.RedirectURL,
		"Microsoft": cfg.MicrosoftLoginClient.RedirectURL,
		"OIDC":      cfg.OIDCLoginClient.RedirectURL,
	} {
		if !strings.HasPrefix(got, "https://cockpit.example.com/MailClient/auth/") {
			t.Errorf("%s callback = %q, want it under the base path", name, got)
		}
	}
	for _, provider := range cfg.SignInProviders {
		if provider.CallbackURL != "" && !strings.HasPrefix(provider.CallbackURL, "https://cockpit.example.com/MailClient/") {
			t.Errorf("%s callback shown = %q", provider.Method, provider.CallbackURL)
		}
	}
	if origin, err := canonicalAuthOrigin(cfg.BaseURL); err != nil || origin != "https://cockpit.example.com" {
		t.Fatalf("canonicalAuthOrigin(BaseURL) = %q, %v", origin, err)
	}
}
