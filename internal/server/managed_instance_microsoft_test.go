package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// pimMicrosoftScopes is the grant the host's previous mail service holds.
func pimMicrosoftScopes() []string {
	return []string{microsofttest.Graph + "Mail.ReadWrite", microsofttest.Graph + "Mail.Send", microsofttest.Graph + "Calendars.ReadWrite", microsofttest.Graph + "Contacts.ReadWrite"}
}

// graphRefusal is in every error Graph answers with.
const graphRefusal = "graph-refusal-detail"

// fakeMicrosoft answers Microsoft's token endpoint and the calendar list of
// Microsoft Graph, and records the Graph requests whose token lacks the
// permission they need.
type fakeMicrosoft struct {
	microsofttest.Endpoint

	mu             sync.Mutex
	calendarLists  int
	calendarStatus int
	refused        []string
}

func (m *fakeMicrosoft) RoundTrip(r *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	if r.URL.Host == "graph.microsoft.com" {
		m.graph(recorder, r)
	} else {
		m.ServeHTTP(recorder, r)
	}
	response := recorder.Result()
	response.Request = r
	return response, nil
}

func (m *fakeMicrosoft) graph(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	scope := "Mail.ReadWrite"
	if strings.Contains(r.URL.Path, "/calendar") {
		scope = "Calendars.ReadWrite"
	} else if strings.Contains(r.URL.Path, "/contact") {
		scope = "Contacts.ReadWrite"
	}
	fail := func(status int) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"code":"Refused","message":%q}}`, graphRefusal)
	}
	w.Header().Set("Content-Type", "application/json")
	if !m.Allows(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), scope) {
		m.refused = append(m.refused, r.Method+" "+r.URL.Path)
		fail(http.StatusForbidden)
		return
	}
	if r.URL.Path != "/v1.0/me/calendars" {
		fail(http.StatusNotFound)
		return
	}
	m.calendarLists++
	if m.calendarStatus != 0 {
		fail(m.calendarStatus)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{
		{"id": "alex-primary", "name": "Calendar", "canEdit": true, "isDefaultCalendar": true},
		{"id": "team", "name": "Team"},
	}})
}

// newMicrosoftFixture is the instance with both Microsoft apps pushed on one
// client id, as the host has them, and a personal account's grant behind
// "pim-refresh", as an account moved in earlier still holds it.
func newMicrosoftFixture(t *testing.T) (*instanceFixture, *fakeMicrosoft) {
	t.Helper()
	f := newInstanceFixture(t, instanceSecret)
	microsoft := &fakeMicrosoft{}
	microsoft.Issue("pim-refresh", microsofttest.Grant{Client: "ms-client", Scopes: pimMicrosoftScopes(), Claims: map[string]any{
		"sub": "ms-subject", "oid": "ms-object", "tid": microsofttest.PersonalTenant, "preferred_username": "alex@outlook.test", "name": "Alex",
	}})
	f.google.mu.Lock()
	f.google.microsoft = microsoft
	f.google.mu.Unlock()
	f.putMicrosoft("microsoft365", "ms-client", "common")
	f.putMicrosoft("outlook.com", "ms-client", "consumers")
	return f, microsoft
}

func (f *instanceFixture) putMicrosoft(provider, client, tenant string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"client_id":%q,"client_secret":"","tenant":%q}`, client, tenant)
	if response := f.send(http.MethodPut, "/instance/providers/"+provider, instanceSecret, body); response.Code != http.StatusNoContent {
		f.t.Fatalf("PUT %s = %d %s", provider, response.Code, response.Body.String())
	}
}

// expireCredential makes the account's next token a refresh.
func (f *instanceFixture) expireCredential(account string) {
	f.t.Helper()
	if _, err := f.app.storage.central.Write().Exec(`UPDATE gofer_mailbox_credentials SET expires_at=? WHERE account_id=?`, time.Now().Add(-time.Hour), account); err != nil {
		f.t.Fatal(err)
	}
}

// eachOutlookToken gets a token for the account's mail, contacts and
// calendar reads and writes, with the Graph permission each must have.
func (f *instanceFixture) eachOutlookToken(owner, account string, check func(service, permission, token string, err error)) {
	f.t.Helper()
	for _, service := range []struct {
		name, permission string
		token            func(context.Context, string, string) (string, error)
	}{
		{"mail", "Mail.Send", f.app.credentials.GetMicrosoftGraphMailTokenForUser},
		{"contacts", "Contacts.ReadWrite", f.app.credentials.GetMicrosoftGraphContactsTokenForUser},
		{"calendar reads", "Calendars.ReadWrite", f.app.credentials.GetMicrosoftGraphCalendarTokenForUser},
		{"calendar writes", "Calendars.ReadWrite", f.app.credentials.GetMicrosoftGraphCalendarWriteTokenForUser},
	} {
		token, err := service.token(f.t.Context(), owner, account)
		check(service.name, service.permission, token, err)
	}
}

// When the host pushes another client the grant can't refresh: the account
// needs a new link, and nothing is sent to Microsoft.
func TestMicrosoftGrantNeedsRelinkWhenTheAppIsReplaced(t *testing.T) {
	f, microsoft := newMicrosoftFixture(t)
	owner := f.owner(edgeAlex)
	account, err := f.accounts().CreateAccount(t.Context(), owner, providers.OutlookAccountRequest("alex@outlook.test", "Alex", "ms-subject"))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	scopes := strings.Join(pimMicrosoftScopes(), " ")
	if err := f.app.credentials.UpsertForUserFromApp(t.Context(), mailauth.ProviderAppOutlookCom, owner, account.ID, providers.OAuthMicrosoft, "ms-subject", "ms-access-1", "pim-refresh", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	f.putMicrosoft("outlook.com", "replacing-client", "consumers")
	settle()
	asked := len(microsoft.Requests())
	f.expireCredential(account.ID)
	f.eachOutlookToken(owner, account.ID, func(service, _, _ string, err error) {
		if !errors.Is(err, mailauth.ErrMailboxNeedsRelink) {
			t.Errorf("%s = %v, want needs re-link", service, err)
		}
	})
	if calls := len(microsoft.Requests()) - asked; calls != 0 {
		t.Errorf("%d requests reached Microsoft", calls)
	}
	f.putMicrosoft("outlook.com", "ms-client", "consumers")
	f.eachOutlookToken(owner, account.ID, func(service, _, _ string, err error) {
		if err != nil {
			t.Errorf("%s with the first client back, and no restart: %v", service, err)
		}
	})
}
