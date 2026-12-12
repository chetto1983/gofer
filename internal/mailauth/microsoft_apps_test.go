package mailauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// narrowMicrosoftScopes are what the moved grant allows: it names neither
// Calendars.Read nor the mailbox settings nor IMAP.
func narrowMicrosoftScopes() []string {
	return []string{microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphCalendarWriteScope, microsoftGraphContactsScope}
}

// handlerTransport serves every request with a handler, so a pushed app's
// refresh, which goes to Microsoft's own address, reaches the test's endpoint.
type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	// The token URL of the fixture's own client has no path.
	if r.URL.Path == "" {
		r = r.Clone(r.Context())
		r.URL.Path = "/common/oauth2/v2.0/token"
	}
	h.ServeHTTP(recorder, r)
	response := recorder.Result()
	response.Request = r
	return response, nil
}

// movedMicrosoftFixture is the owner's Outlook account holding a grant that
// app issued as client, expired, with both pushed apps on client.
func movedMicrosoftFixture(t *testing.T, app string) (*userCredentialFixture, *microsofttest.Endpoint) {
	t.Helper()
	endpoint := &microsofttest.Endpoint{}
	endpoint.Issue("moved-refresh", microsofttest.Grant{Client: "pushed-client", Scopes: narrowMicrosoftScopes()})
	t.Cleanup(netguard.UseAPITransportForTests(handlerTransport{endpoint}))
	f := newUserCredentialFixture(t, http.NotFoundHandler())
	f.pushMicrosoft(t, ProviderAppMicrosoft365, "pushed-client", "common")
	f.pushMicrosoft(t, ProviderAppOutlookCom, "pushed-client", "consumers")
	f.moveMicrosoft(t, app, "pushed-client")
	return f, endpoint
}

func (f *userCredentialFixture) pushMicrosoft(t *testing.T, provider, client, tenant string) {
	t.Helper()
	if err := f.service.PutProviderApp(t.Context(), ProviderApp{Provider: provider, ClientID: client, Tenant: tenant}); err != nil {
		t.Fatal(err)
	}
}

func (f *userCredentialFixture) moveMicrosoft(t *testing.T, app, client string) {
	t.Helper()
	expired := time.Now().Add(-time.Hour)
	if err := f.service.saveGrant(t.Context(), "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "expired-access", "moved-refresh", "Bearer", &expired, strings.Join(narrowMicrosoftScopes(), " "), grantIssuer{app: app, clientID: client}); err != nil {
		t.Fatal(err)
	}
}

func (f *userCredentialFixture) grantIssuer(t *testing.T) grantIssuer {
	t.Helper()
	var issuer grantIssuer
	if err := f.system.Read().QueryRow(`SELECT provider_app,client_id FROM gofer_mailbox_credentials WHERE account_id=?`, f.ids["outlook"]).Scan(&issuer.app, &issuer.clientID); err != nil {
		t.Fatal(err)
	}
	return issuer
}

// Two pushed apps may share one client id, so the client alone does not say
// which tenant a grant refreshes through: the recorded app does. Asked only
// for what the grant has, mail, contacts and calendar all refresh.
func TestMicrosoftGrantRefreshesThroughTheAppThatIssuedIt(t *testing.T) {
	for app, tenant := range map[string]string{ProviderAppMicrosoft365: "common", ProviderAppOutlookCom: "consumers"} {
		t.Run(app, func(t *testing.T) {
			f, endpoint := movedMicrosoftFixture(t, app)
			for i, refresh := range f.outlookRefreshes(t) {
				if _, err := refresh(); err != nil {
					t.Fatalf("refresh %d: %v", i, err)
				}
			}
			if _, err := f.service.GetMicrosoftIMAPTokenForUser(t.Context(), "alice", f.ids["outlook"]); !errors.Is(err, ErrMicrosoftIMAPNotGranted) {
				t.Fatalf("IMAP without its scope = %v", err)
			}
			want := [][]string{
				{microsoftGraphMailScope, microsoftGraphMailSendScope, "offline_access"},
				{microsoftGraphContactsScope, "offline_access"},
				{microsoftGraphCalendarWriteScope, "offline_access"},
				{microsoftGraphCalendarWriteScope, "offline_access"},
				{microsoftIMAPScope, "offline_access"},
			}
			requests := endpoint.Requests()
			if len(requests) != len(want) {
				t.Fatalf("%d requests", len(requests))
			}
			for i, request := range requests {
				if request.Tenant != tenant || request.Client != "pushed-client" || !slices.Equal(request.Scopes, want[i]) {
					t.Errorf("request %d = %+v, want tenant %s and scopes %v", i, request, tenant, want[i])
				}
			}
			if issuer := f.grantIssuer(t); issuer != (grantIssuer{app, "pushed-client"}) {
				t.Errorf("after the refreshes the grant's issuer is %+v", issuer)
			}
		})
	}
}

// The calendar read token taken with Calendars.ReadWrite is served for reads
// by the mailbox cache check too: a moved grant does not refresh every call.
func TestMovedGrantServesItsCachedToken(t *testing.T) {
	f, endpoint := movedMicrosoftFixture(t, ProviderAppOutlookCom)
	later := time.Now().Add(time.Hour)
	if err := f.service.saveGrant(t.Context(), "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "cached-access", "moved-refresh", "Bearer", &later, strings.Join(narrowMicrosoftScopes(), " "), grantIssuer{app: ProviderAppOutlookCom, clientID: "pushed-client"}); err != nil {
		t.Fatal(err)
	}
	account := f.ids["outlook"]
	for name, get := range map[string]func(context.Context, string, string) (string, error){
		"mail":           f.service.GetMicrosoftGraphMailTokenForUser,
		"contacts":       f.service.GetMicrosoftGraphContactsTokenForUser,
		"calendar read":  f.service.GetMicrosoftGraphCalendarTokenForUser,
		"calendar write": f.service.GetMicrosoftGraphCalendarWriteTokenForUser,
	} {
		if token, err := get(t.Context(), "alice", account); err != nil || token != "cached-access" {
			t.Errorf("%s = %q %v", name, token, err)
		}
	}
	if len(endpoint.Requests()) != 0 {
		t.Fatalf("%d refreshes for a token in hand", len(endpoint.Requests()))
	}
}

// Every read scope Gofer may ask of Graph follows the same rule as
// Calendars.Read, and only for a grant a pushed app issued.
func TestScopesWithinAMovedGrant(t *testing.T) {
	for _, permission := range []string{"Calendars", "Contacts", "Mail"} {
		read, write := microsofttest.Graph+permission+".Read", microsofttest.Graph+permission+".ReadWrite"
		for _, tc := range []struct{ app, granted, want string }{
			{ProviderAppOutlookCom, write, write},
			{ProviderAppOutlookCom, strings.ToLower(permission) + ".readwrite", write},
			{ProviderAppOutlookCom, read + " " + write, read},
			{ProviderAppOutlookCom, read, read},
			{ProviderAppOutlookCom, "", read},
			{"", write, read},
		} {
			record := userCredentialRecord{grantedScopes: tc.granted, issuer: grantIssuer{app: tc.app}}
			if got := scopesWithinGrant(record, []string{read}); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("app %q granted %q: asks for %v, want %s", tc.app, tc.granted, got, tc.want)
			}
		}
	}
}

// A refresh token works only with the client it was issued to. When the app
// now has another client, or is gone, no refresh of any kind is sent, and the
// first client's return makes the grant good again, with no restart.
func TestMicrosoftGrantOfAReplacedAppNeedsRelink(t *testing.T) {
	f, endpoint := movedMicrosoftFixture(t, ProviderAppOutlookCom)
	refuse := func(when string) {
		t.Helper()
		refreshes := append(f.outlookRefreshes(t), func() (string, error) {
			return f.service.GetMicrosoftIMAPTokenForUser(t.Context(), "alice", f.ids["outlook"])
		})
		for i, refresh := range refreshes {
			if _, err := refresh(); !errors.Is(err, ErrMailboxNeedsRelink) {
				t.Errorf("%s: refresh %d = %v, want needs re-link", when, i, err)
			}
		}
		if asked := endpoint.Requests(); len(asked) != 0 {
			t.Fatalf("%s: %d requests reached Microsoft", when, len(asked))
		}
	}
	// The other app still has the grant's client, which changes nothing.
	f.pushMicrosoft(t, ProviderAppOutlookCom, "another-client", "consumers")
	refuse("app replaced")

	if _, err := f.system.Write().Exec(`DELETE FROM gofer_instance_provider_apps WHERE provider=?`, ProviderAppOutlookCom); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	refuse("app gone")

	f.pushMicrosoft(t, ProviderAppOutlookCom, "pushed-client", "consumers")
	if _, err := f.outlookRefreshes(t)[0](); err != nil {
		t.Fatalf("with the first client back: %v", err)
	}
}

// reopen replaces the service with one that reads the database afresh, as a
// restart does.
func (f *userCredentialFixture) reopen(t *testing.T) {
	t.Helper()
	config := *f.service.codec.config
	config.pushed = nil
	ctx, cancel := context.WithCancel(context.Background())
	service, err := NewUserCredentials(ctx, &config, f.routing, testMailboxCredentialKey)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); service.Wait() })
	f.service = service
}

// The service refreshes of a Google grant have the same guard as its mail.
func TestGoogleServiceRefreshOfAnEarlierClientNeedsRelink(t *testing.T) {
	calls := 0
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++ }))
	f.grant(t, "alice", "expired", "refresh", true, GoogleCalendarReadOnlyScope+" "+GoogleCalendarEventsScope)
	if err := f.service.PutProviderApp(t.Context(), ProviderApp{Provider: ProviderAppGoogle, ClientID: "another-client", ClientSecret: "secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.GetGoogleCalendarTokenForUser(t.Context(), "alice", f.ids["alice"]); !errors.Is(err, ErrMailboxNeedsRelink) || calls != 0 {
		t.Fatalf("calendar refresh = %v after %d requests", err, calls)
	}
}

// Signing a moved account in through Gofer replaces the grant and its app:
// it then refreshes with Gofer's own client. A sign-in that returned no
// refresh token cannot keep the app's, which Gofer's client can't redeem.
func TestSignInInGoferReplacesTheMovedGrant(t *testing.T) {
	f, endpoint := movedMicrosoftFixture(t, ProviderAppOutlookCom)
	later := time.Now().Add(time.Hour)
	granted := strings.Join(allMicrosoftScopes(), " ")
	signIn := func(refresh string) error {
		return f.service.UpsertForUser(t.Context(), "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "signed-in", refresh, "Bearer", &later, granted)
	}
	if err := signIn(""); err == nil {
		t.Fatal("a sign-in kept the refresh token another client was issued")
	}
	if issuer := f.grantIssuer(t); issuer != (grantIssuer{ProviderAppOutlookCom, "pushed-client"}) || f.storedRefresh(t) != "moved-refresh" {
		t.Fatalf("the refused sign-in changed the grant: %+v", issuer)
	}
	if err := signIn("own-refresh"); err != nil {
		t.Fatal(err)
	}
	if issuer := f.grantIssuer(t); issuer != (grantIssuer{"", "client"}) {
		t.Fatalf("after the sign-in the issuer is %+v", issuer)
	}
	if err := signIn(""); err != nil || f.storedRefresh(t) != "own-refresh" {
		t.Fatalf("a sign-in through the same client lost its refresh token: %v", err)
	}
	if _, err := f.outlookRefreshes(t)[0](); err == nil {
		t.Fatal("the fixture's endpoint knows no grant of Gofer's own")
	}
	if requests := endpoint.Requests(); len(requests) != 1 || requests[0].Client != "client" {
		t.Fatalf("refreshed with %+v, want Gofer's own client", requests)
	}
}
