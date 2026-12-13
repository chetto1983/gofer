package mailauth

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// An SMTP token is refreshed by the client that issued the grant, for
// Outlook's SMTP scope alone. A grant without SMTP sending, or whose app is
// gone, asks Microsoft nothing.
func TestMicrosoftSMTPTokenComesFromTheGrantsApp(t *testing.T) {
	endpoint := &microsofttest.Endpoint{}
	endpoint.Issue("moved-refresh", microsofttest.Grant{Client: "pushed-client", Scopes: append(narrowMicrosoftScopes(), microsoftSMTPScope)})
	t.Cleanup(netguard.UseAPITransportForTests(handlerTransport{endpoint}))
	f := newUserCredentialFixture(t, nil)
	f.pushMicrosoft(t, ProviderAppOutlookCom, "pushed-client", "consumers")
	grant := func(scopes ...string) {
		t.Helper()
		expires := time.Now().Add(time.Hour)
		if err := f.service.saveGrant(t.Context(), "alice", f.ids["outlook"], providers.OAuthMicrosoft, "microsoft-subject", "graph-access", "moved-refresh", "Bearer", &expires, strings.Join(scopes, " "), grantIssuer{app: ProviderAppOutlookCom, clientID: "pushed-client"}); err != nil {
			t.Fatal(err)
		}
	}
	smtpToken := func() (string, error) {
		return f.service.GetMicrosoftSMTPTokenForUser(t.Context(), "alice", f.ids["outlook"])
	}

	grant(narrowMicrosoftScopes()...)
	if _, err := smtpToken(); !errors.Is(err, ErrMicrosoftSMTPNotGranted) {
		t.Fatalf("SMTP token of a grant without SMTP.Send = %v", err)
	}
	if asked := endpoint.Requests(); len(asked) != 0 {
		t.Fatalf("%d requests reached Microsoft for a grant without SMTP.Send", len(asked))
	}

	grant(append(narrowMicrosoftScopes(), microsoftGraphSMTPScope)...)
	token, err := smtpToken()
	if err != nil || token == "" || token == "graph-access" {
		t.Fatalf("SMTP token = %v; want a fresh token, not the cached Graph one", err)
	}
	requests := endpoint.Requests()
	if len(requests) != 1 || requests[0].Tenant != "consumers" || requests[0].Client != "pushed-client" || !slices.Equal(requests[0].Scopes, []string{microsoftSMTPScope, "offline_access"}) {
		t.Fatalf("token requests = %+v", requests)
	}

	if _, err := f.system.Write().Exec(`DELETE FROM gofer_instance_provider_apps WHERE provider=?`, ProviderAppOutlookCom); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, err := smtpToken(); !errors.Is(err, ErrMailboxNeedsRelink) {
		t.Fatalf("SMTP token of a gone app's grant = %v, want needs re-link", err)
	}
	if asked := endpoint.Requests(); len(asked) != 1 {
		t.Fatalf("%d requests reached Microsoft, want the one before the app went", len(asked))
	}
}
