package mailauth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

func TestOutlookGrantWithoutSMTPNeedsMailAccess(t *testing.T) {
	f := newUserCredentialFixture(t, nil)
	needs := func(key string) bool {
		t.Helper()
		owner := key
		if key == "outlook" {
			owner = "alice"
		}
		needs, err := f.service.MicrosoftNeedsSMTPConsentForUser(t.Context(), owner, f.ids[key])
		if err != nil {
			t.Fatal(err)
		}
		return needs
	}
	if needs("outlook") {
		t.Fatal("an account with no grant needs the consent")
	}
	for scopes, want := range map[string]bool{
		microsoftGraphMailScope + " " + microsoftGraphIMAPScope + " " + microsoftGraphMailboxSettingsScope: true,
		microsoftGraphMailScope + " " + microsoftGraphSMTPScope:                                            false,
		microsoftGraphMailScope + " " + microsoftSMTPScope:                                                 false,
		"mail.readwrite smtp.send":                                                                         false,
		"Mail.ReadWrite HTTPS://GRAPH.MICROSOFT.COM/SMTP.SEND":                                             false,
		"Mail.ReadWrite SMTP.SendAsApp":                                                                    true,
	} {
		f.grant(t, "outlook", "access", "refresh", false, scopes)
		if got := needs("outlook"); got != want {
			t.Errorf("grant %q needs the consent = %v, want %v", scopes, got, want)
		}
	}
	f.grant(t, "alice", "access", "refresh", false, "https://mail.google.com/")
	if needs("alice") {
		t.Error("a Gmail account needs Outlook's consent")
	}
}

// A grant's scopes are renewed under Graph's names alone; the consent adds
// SMTP sending, IMAP and the mailbox settings to them.
func TestMicrosoftConsentScopesAreGraphOnly(t *testing.T) {
	signIn := []string{"openid", "email", "profile", "offline_access"}
	defaults := []string{microsoftGraphContactsScope, microsoftGraphCalendarWriteScope, microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphMailboxSettingsScope}
	files := "https://graph.microsoft.com/Files.Read"
	for name, test := range map[string]struct {
		granted        string
		grant, consent []string
	}{
		"nothing recorded": {"", defaults, slices.Concat(defaults, []string{microsoftGraphSMTPScope, microsoftGraphIMAPScope})},
		"only sign-in":     {"openid profile email offline_access", defaults, slices.Concat(defaults, []string{microsoftGraphSMTPScope, microsoftGraphIMAPScope})},
		"mixed forms":      {"MAIL.READWRITE " + microsoftGraphMailScope + " https://outlook.office.com/SMTP.Send Files.Read https://example.test/Other", []string{microsoftGraphMailScope, microsoftGraphSMTPScope, files}, []string{microsoftGraphMailScope, microsoftGraphSMTPScope, files, microsoftGraphIMAPScope, microsoftGraphMailboxSettingsScope}},
		"IMAP as Outlook's": {microsoftGraphMailScope + " " + microsoftIMAPScope, []string{microsoftGraphMailScope, microsoftGraphIMAPScope}, []string{microsoftGraphMailScope, microsoftGraphIMAPScope, microsoftGraphSMTPScope, microsoftGraphMailboxSettingsScope}},
		"already allowed":  {microsoftGraphSMTPScope + " " + microsoftGraphMailScope, []string{microsoftGraphSMTPScope, microsoftGraphMailScope}, []string{microsoftGraphSMTPScope, microsoftGraphMailScope, microsoftGraphIMAPScope, microsoftGraphMailboxSettingsScope}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, got := range []struct {
				scopes, want []string
			}{{microsoftGrantScopes(test.granted), slices.Concat(signIn, test.grant)}, {microsoftConsentScopes(test.granted), slices.Concat(signIn, test.consent)}} {
				if !slices.Equal(got.scopes, got.want) {
					t.Fatalf("scopes\n%v\nwant\n%v", got.scopes, got.want)
				}
				for _, scope := range got.scopes {
					if strings.Contains(scope, "://") && !strings.HasPrefix(scope, microsoftGraphPrefix) {
						t.Errorf("sign-in names another service's scope %q", scope)
					}
				}
			}
		})
	}
}

// A grant whose app is no longer pushed cannot be renewed through it, and
// is not renewed through another client either.
func TestOutlookReconnectRefusesAGrantWhoseAppIsGone(t *testing.T) {
	f := newUserCredentialFixture(t, http.NotFoundHandler())
	f.service.codec.config.MicrosoftDeviceCode = true
	expires := time.Now().Add(time.Hour)
	if err := f.service.saveGrant(t.Context(), "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "access", "refresh", "Bearer", &expires, microsoftGraphMailScope, grantIssuer{app: ProviderAppMicrosoft365, clientID: "gone-client"}); err != nil {
		t.Fatal(err)
	}
	for _, mailAccess := range []bool{false, true} {
		if _, err := f.service.MicrosoftReconnectFor(t.Context(), "alice", f.ids["outlook"], mailAccess); !errors.Is(err, ErrMailboxNeedsRelink) {
			t.Fatalf("reconnect through a gone app (mail access %v) = %v", mailAccess, err)
		}
	}
	if _, err := f.service.StartMicrosoftDeviceSignIn(t.Context(), "state", "alice", "session", MicrosoftSignIn{App: ProviderAppMicrosoft365}); !errors.Is(err, ErrMailboxNeedsRelink) {
		t.Fatalf("device sign-in through a gone app = %v", err)
	}
	if err := f.service.UpsertForUserFromApp(t.Context(), ProviderAppMicrosoft365, "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "new-access", "new-refresh", "Bearer", &expires, microsoftGraphSMTPScope); !errors.Is(err, ErrMailboxNeedsRelink) {
		t.Fatalf("saving a grant of a gone app = %v", err)
	}
	if issuer := f.grantIssuer(t); issuer != (grantIssuer{ProviderAppMicrosoft365, "gone-client"}) {
		t.Fatalf("grant issuer after the refusals = %+v", issuer)
	}
}

// A restart forgets the device sign-ins it had started: their polls find
// nothing and never reach Microsoft.
func TestMicrosoftDeviceSignInDoesNotOutliveARestart(t *testing.T) {
	server := newMicrosoftDeviceServer(t, "success")
	if _, err := newMicrosoftDeviceService(server).StartMicrosoftDeviceSignIn(context.Background(), "state", "alice", "session"); err != nil {
		t.Fatal(err)
	}
	restarted := newMicrosoftDeviceService(server)
	if _, err := restarted.PollMicrosoftDeviceSignIn(context.Background(), "state", "alice", "session"); !errors.Is(err, ErrAccountOAuthFlowNotFound) || server.polls.Load() != 0 {
		t.Fatalf("poll after a restart = %v after %d token requests", err, server.polls.Load())
	}
}
