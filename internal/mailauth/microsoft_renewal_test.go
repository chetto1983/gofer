package mailauth

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
)

// strictMicrosoftFixture is the owner's Outlook account, its access token
// expired, against Microsoft's endpoint as measured. The grant allows
// allowed, and Gofer recorded it as recorded.
func strictMicrosoftFixture(t *testing.T, endpoint *microsofttest.Endpoint, recorded string, allowed ...string) *userCredentialFixture {
	t.Helper()
	endpoint.Issue("first-refresh", microsofttest.Grant{Client: "client", Scopes: allowed})
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The fixture's token URL has no path; the endpoint wants Microsoft's.
		r.URL.Path = "/common/oauth2/v2.0/token"
		endpoint.ServeHTTP(w, r)
	}))
	f.grant(t, "outlook", "expired-access", "first-refresh", true, recorded)
	return f
}

func (f *userCredentialFixture) storedRefresh(t *testing.T) string {
	t.Helper()
	record, err := f.service.load(t.Context(), "alice", f.ids["outlook"])
	if err != nil {
		t.Fatal(err)
	}
	return record.RefreshToken
}

// outlookRefreshes force a refresh of the owner's Outlook account for mail,
// contacts, and calendar reads and writes.
func (f *userCredentialFixture) outlookRefreshes(t *testing.T) []func() (string, error) {
	account := f.ids["outlook"]
	return []func() (string, error){
		func() (string, error) { return f.service.RefreshOAuthTokenForUser(t.Context(), "alice", account) },
		func() (string, error) {
			return f.service.ContactsAccount("alice", account).RefreshOAuthTokenForAccount(t.Context(), account)
		},
		func() (string, error) {
			return f.service.CalendarAccount("alice", account, false).RefreshOAuthTokenForAccount(t.Context(), account)
		},
		func() (string, error) {
			return f.service.CalendarAccount("alice", account, true).RefreshOAuthTokenForAccount(t.Context(), account)
		},
	}
}

func allMicrosoftScopes() []string {
	return append(microsoftGraphMailScopes(), microsoftGraphContactsScope, microsoftGraphCalendarScope, microsoftGraphCalendarWriteScope, microsoftIMAPScope)
}

// Microsoft gives a new refresh token only when offline_access is asked, and
// one that is never renewed stops working. Every refresh, for mail or a
// service, stores the new one, and the next refresh uses it.
func TestMicrosoftRefreshesRenewTheRefreshToken(t *testing.T) {
	endpoint := &microsofttest.Endpoint{}
	f := strictMicrosoftFixture(t, endpoint, strings.Join(allMicrosoftScopes(), " "), allMicrosoftScopes()...)
	refreshes := append(f.outlookRefreshes(t), func() (string, error) {
		return f.service.GetMicrosoftIMAPTokenForUser(t.Context(), "alice", f.ids["outlook"])
	})
	last := "first-refresh"
	for i, refresh := range refreshes {
		if _, err := refresh(); err != nil {
			t.Fatalf("refresh %d: %v", i, err)
		}
		requests := endpoint.Requests()
		if got := requests[len(requests)-1].RefreshToken; len(requests) != i+1 || got != last {
			t.Fatalf("refresh %d sent %q after %d requests, want %q", i, got, len(requests), last)
		}
		renewed := f.storedRefresh(t)
		if renewed == last {
			t.Fatalf("refresh %d kept %q, want a renewed token", i, renewed)
		}
		last = renewed
	}
}

// An answer with no refresh token leaves the one in hand.
func TestMicrosoftRefreshWithoutARenewalKeepsTheToken(t *testing.T) {
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh","token_type":"Bearer","expires_in":3600}`))
	}))
	f.grant(t, "outlook", "expired-access", "first-refresh", true, strings.Join(allMicrosoftScopes(), " "))
	for i, refresh := range f.outlookRefreshes(t) {
		if _, err := refresh(); err != nil {
			t.Fatalf("refresh %d: %v", i, err)
		}
		if kept := f.storedRefresh(t); kept != "first-refresh" {
			t.Fatalf("refresh %d stored %q", i, kept)
		}
	}
}

// Refreshes at once for mail, contacts and calendar all succeed, and the
// token they leave behind still works.
func TestRacingMicrosoftRefreshesLeaveAUsableToken(t *testing.T) {
	endpoint := &microsofttest.Endpoint{}
	f := strictMicrosoftFixture(t, endpoint, strings.Join(allMicrosoftScopes(), " "), allMicrosoftScopes()...)
	refreshes := f.outlookRefreshes(t)
	failures := make(chan error, 3*len(refreshes))
	var wg sync.WaitGroup
	for range 3 {
		for _, refresh := range refreshes {
			wg.Go(func() {
				if _, err := refresh(); err != nil {
					failures <- err
				}
			})
		}
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("a racing refresh failed: %v", err)
	}
	if stored := f.storedRefresh(t); stored == "first-refresh" {
		t.Error("no refresh renewed the token")
	}
	if _, err := refreshes[0](); err != nil {
		t.Fatalf("the token left behind does not refresh: %v", err)
	}
}

// A sign-in that lands while a refresh is at Microsoft wins: the renewed
// token belongs to the grant it replaced.
func TestMicrosoftRefreshDoesNotOverwriteANewerSignIn(t *testing.T) {
	for i, name := range []string{"mail", "contacts", "calendar read", "calendar write"} {
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"late","refresh_token":"late-refresh","expires_in":3600}`))
			}))
			granted := strings.Join(allMicrosoftScopes(), " ")
			f.grant(t, "outlook", "expired-access", "first-refresh", true, granted)
			result := asyncCredential(f.outlookRefreshes(t)[i])
			awaitSignal(t, entered)
			f.grant(t, "outlook", "signed-in", "signed-in-refresh", false, granted)
			unblock()
			if late := awaitCredential(t, result); !errors.Is(late.err, ErrMailboxAuthorizationChanged) {
				t.Fatalf("the overtaken refresh = %q %v", late.token, late.err)
			}
			if stored := f.storedRefresh(t); stored != "signed-in-refresh" {
				t.Fatalf("stored refresh token %q, want the sign-in's", stored)
			}
		})
	}
}

// When Microsoft withdraws the shared mailboxes' permissions, the retry for
// personal mail asks for what the grant has: a scope it lacks would have the
// retry refused too. It renews the refresh token as every refresh does.
func TestMicrosoftRefreshWithoutSharedMailStaysWithinTheGrant(t *testing.T) {
	personal := []string{microsoftGraphMailScope, microsoftGraphMailSendScope}
	recorded := MicrosoftGrantScopes(strings.Join(withSharedMailScopes(personal, true), " "), true)
	endpoint := &microsofttest.Endpoint{}
	f := strictMicrosoftFixture(t, endpoint, recorded, personal...)
	if !f.service.MicrosoftSharedEnabled(t.Context(), "alice", f.ids["outlook"]) {
		t.Fatal("the grant has no shared mail")
	}
	if _, err := f.service.RefreshOAuthTokenForUser(t.Context(), "alice", f.ids["outlook"]); err != nil {
		t.Fatal(err)
	}
	requests := endpoint.Requests()
	if len(requests) != 2 || !slices.Equal(requests[0].Scopes, renewingScopes(withSharedMailScopes(personal, true))) || !slices.Equal(requests[1].Scopes, renewingScopes(personal)) {
		t.Fatalf("refreshes asked %+v", requests)
	}
	if f.service.MicrosoftSharedEnabled(t.Context(), "alice", f.ids["outlook"]) {
		t.Error("shared mail stays allowed after Microsoft withdrew it")
	}
	if f.storedRefresh(t) == "first-refresh" {
		t.Error("the retry kept the old refresh token")
	}
}
