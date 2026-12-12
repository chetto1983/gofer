package mailauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
)

// The host holds a personal account under either name. It refreshes through
// the app for personal accounts when that app is the client that issued the
// grant, and nothing ever moves a grant to another client.
func TestMovedGrantRecordsTheAppItRefreshesThrough(t *testing.T) {
	const work = "5c1f0e7a-0000-4000-8000-0000000000b0"
	endpoint := &microsofttest.Endpoint{}
	t.Cleanup(netguard.UseAPITransportForTests(handlerTransport{endpoint}))
	f := newUserCredentialFixture(t, http.NotFoundHandler())
	f.pushMicrosoft(t, ProviderAppMicrosoft365, "one", "common")
	for i, tc := range []struct {
		name             string
		personalClient   string // the pushed outlook.com app's, "" for none yet
		pushedAs, tenant string
		want             string
	}{
		{"personal, only the work app", "", ProviderAppMicrosoft365, microsofttest.PersonalTenant, ProviderAppMicrosoft365},
		{"personal as microsoft365", "one", ProviderAppMicrosoft365, microsofttest.PersonalTenant, ProviderAppOutlookCom},
		{"personal, the tenant in capitals", "one", ProviderAppMicrosoft365, strings.ToUpper(microsofttest.PersonalTenant), ProviderAppOutlookCom},
		{"personal as outlook.com", "one", ProviderAppOutlookCom, microsofttest.PersonalTenant, ProviderAppOutlookCom},
		{"work", "one", ProviderAppMicrosoft365, work, ProviderAppMicrosoft365},
		{"no tenant named", "one", ProviderAppMicrosoft365, "", ProviderAppMicrosoft365},
		{"personal, the apps have different clients", "two", ProviderAppMicrosoft365, microsofttest.PersonalTenant, ProviderAppMicrosoft365},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint.Issue("pim-refresh", microsofttest.Grant{Client: "one", Scopes: narrowMicrosoftScopes(), Claims: map[string]any{"sub": "subject", "tid": tc.tenant, "preferred_username": "alice@outlook.test"}})
			if tc.personalClient != "" {
				f.pushMicrosoft(t, ProviderAppOutlookCom, tc.personalClient, "consumers")
			}
			grant, err := f.service.RedeemMicrosoftGrant(t.Context(), tc.pushedAs, "pim-refresh", "")
			if err != nil {
				t.Fatal(err)
			}
			if grant.issuer != (grantIssuer{tc.want, "one"}) || grant.Subject != "subject" || grant.Address != "alice@outlook.test" {
				t.Fatalf("grant of %s %s through %+v", grant.Subject, grant.Address, grant.issuer)
			}
			if requests := endpoint.Requests(); len(requests) != i+1 {
				t.Fatalf("redeemed %d times in all", len(requests))
			}
		})
	}
}

// answerGrant serves every token request with answer as it then is.
func answerGrant(t *testing.T, answer *map[string]any) *userCredentialFixture {
	t.Helper()
	t.Cleanup(netguard.UseAPITransportForTests(handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(*answer)
	})}))
	f := newUserCredentialFixture(t, http.NotFoundHandler())
	f.pushMicrosoft(t, ProviderAppOutlookCom, "pushed-client", "consumers")
	return f
}

func idToken(claims string) string {
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".signature"
}

// An import never makes up who the account is: a subject is required, and
// an address comes from Microsoft or from the host, or not at all.
func TestMovedGrantNamesItsAccount(t *testing.T) {
	var answer map[string]any
	f := answerGrant(t, &answer)
	for name, tc := range map[string]struct {
		idToken any
		hosts   string // the address the host knows
		want    string // the address, "" for a refusal
	}{
		"preferred username":         {idToken(`{"aud":"pushed-client","sub":"s","preferred_username":"alice@outlook.test"}`), "host@outlook.test", "alice@outlook.test"},
		"email first":                {idToken(`{"aud":"pushed-client","sub":"s","email":"mail@outlook.test","preferred_username":"alice@outlook.test"}`), "", "mail@outlook.test"},
		"a phone number":             {idToken(`{"aud":"pushed-client","sub":"s","preferred_username":"+390000000"}`), " host@outlook.test ", "host@outlook.test"},
		"a phone number and no more": {idToken(`{"aud":"pushed-client","sub":"s","preferred_username":"+390000000"}`), "", ""},
		"no address, host's":         {idToken(`{"aud":"pushed-client","sub":"s"}`), "host@outlook.test", "host@outlook.test"},
		"host's is no address":       {idToken(`{"aud":"pushed-client","sub":"s"}`), "host", ""},
		"no subject":                 {idToken(`{"aud":"pushed-client","preferred_username":"alice@outlook.test"}`), "", ""},
		"for another client":         {idToken(`{"aud":"another","sub":"s","preferred_username":"alice@outlook.test"}`), "", ""},
		"expired":                    {idToken(`{"aud":"pushed-client","sub":"s","exp":1,"preferred_username":"alice@outlook.test"}`), "", ""},
		"not JSON":                   {idToken(`nope`), "host@outlook.test", ""},
		"not a token":                {"nope", "host@outlook.test", ""},
		"empty":                      {"", "host@outlook.test", ""},
		"missing":                    {nil, "host@outlook.test", ""},
	} {
		t.Run(name, func(t *testing.T) {
			answer = map[string]any{"access_token": "access", "expires_in": 3600}
			if tc.idToken != nil {
				answer["id_token"] = tc.idToken
			}
			grant, err := f.service.RedeemMicrosoftGrant(t.Context(), ProviderAppOutlookCom, "pim-refresh", tc.hosts)
			if tc.want == "" {
				if !errors.Is(err, ErrMicrosoftProfileUnavailable) {
					t.Fatalf("grant %+v, %v", grant, err)
				}
				return
			}
			if err != nil || grant.Address != tc.want {
				t.Fatalf("grant %+v, %v, want %s", grant, err, tc.want)
			}
			// Microsoft sent no refresh token and named no scope: the pushed
			// one stays, and the grant has what it was asked for.
			if grant.token.RefreshToken != "pim-refresh" || !ownedGraphHasScopes(grant.scopes, narrowMicrosoftScopes()...) {
				t.Fatalf("kept refresh %q, scopes %q", grant.token.RefreshToken, grant.scopes)
			}
		})
	}
}

func TestMovedGrantRefusals(t *testing.T) {
	f := answerGrant(t, &map[string]any{"access_token": " ", "id_token": idToken(`{"aud":"pushed-client","sub":"s"}`)})
	if _, err := f.service.RedeemMicrosoftGrant(t.Context(), ProviderAppOutlookCom, "pim-refresh", "host@outlook.test"); err == nil || strings.Contains(fmt.Sprint(err), "pim-refresh") {
		t.Fatalf("an empty access token = %v", err)
	}
	for _, provider := range []string{ProviderAppMicrosoft365, ProviderAppGoogle, "", "unknown"} {
		if _, err := f.service.RedeemMicrosoftGrant(t.Context(), provider, "pim-refresh", "host@outlook.test"); !errors.Is(err, ErrProviderAppMissing) {
			t.Errorf("with no %q app = %v", provider, err)
		}
	}
}
