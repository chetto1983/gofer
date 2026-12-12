package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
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

func (m *fakeMicrosoft) answerCalendarList(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calendarStatus = status
}

func (m *fakeMicrosoft) calendarListCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calendarLists
}

func (m *fakeMicrosoft) refusedGraph() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.refused)
}

// redeems are the imports' token requests, which alone ask for an id_token.
func (m *fakeMicrosoft) redeems() []microsofttest.Request {
	return slices.DeleteFunc(m.Requests(), func(request microsofttest.Request) bool { return !slices.Contains(request.Scopes, "openid") })
}

// newMicrosoftFixture is the instance with both Microsoft apps pushed on one
// client id, as the host has them, and a personal account's grant behind
// "pim-refresh".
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

func microsoftImport(provider, source, refresh string) string {
	return fmt.Sprintf(`{"source_id":%q,"provider":%q,"email":"","display_name":"","oauth":{"refresh_token":%q}}`, source, provider, refresh)
}

func (f *instanceFixture) credentialApp(account string) (app string) {
	f.t.Helper()
	if err := f.app.storage.central.Read().QueryRow(`SELECT provider_app FROM gofer_mailbox_credentials WHERE account_id=?`, account).Scan(&app); err != nil {
		f.t.Fatal(err)
	}
	return app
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

func TestMicrosoftImportMovesTheAccount(t *testing.T) {
	for provider, tenant := range map[string]string{"microsoft365": "common", "outlook.com": "consumers"} {
		t.Run(provider, func(t *testing.T) {
			f, microsoft := newMicrosoftFixture(t)
			code, answer := f.importAccount(edgeAlex, microsoftImport(provider, "ms-1", "pim-refresh"))
			if code != http.StatusCreated || answer.Status != "imported" || answer.AccountID == "" {
				t.Fatalf("import = %d %+v", code, answer)
			}
			redeems := microsoft.redeems()
			want := append([]string{"openid", "profile", "offline_access"}, pimMicrosoftScopes()...)
			slices.Sort(want)
			if len(redeems) != 1 || redeems[0].Tenant != tenant || redeems[0].Client != "ms-client" || !slices.Equal(slices.Sorted(slices.Values(redeems[0].Scopes)), want) {
				t.Fatalf("redeemed %+v", redeems)
			}
			owner := f.owner(edgeAlex)
			if ids := f.accountIDs(owner); len(ids) != 1 || ids[0] != answer.AccountID {
				t.Fatalf("accounts %v, imported %s", ids, answer.AccountID)
			}
			if err := f.app.storage.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
				var kind, subject, address, name string
				if err := db.Read().QueryRow(`SELECT provider,provider_account_id,email_address,display_name FROM accounts WHERE id=?`, answer.AccountID).Scan(&kind, &subject, &address, &name); err != nil {
					return err
				}
				if kind != providers.ProviderOutlook || subject != "ms-subject" || address != "alex@outlook.test" || name != "Alex" {
					t.Errorf("account %s %s %s %s", kind, subject, address, name)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// A personal account refreshes through the app for personal
			// accounts, whichever app it was moved with.
			if _, client := f.credentialRevision(answer.AccountID); client != "ms-client" || f.credentialApp(answer.AccountID) != "outlook.com" {
				t.Fatalf("credential of %q through %q", client, f.credentialApp(answer.AccountID))
			}
			f.waitForPrimaryCalendar(owner, answer.AccountID)

			f.expireCredential(answer.AccountID)
			f.eachOutlookToken(owner, answer.AccountID, func(service, permission, token string, err error) {
				if err != nil || !microsoft.Allows(token, permission) {
					t.Errorf("%s token allows %s: %v, %v", service, permission, microsoft.Allows(token, permission), err)
				}
			})
			if refused := microsoft.refusedGraph(); len(refused) != 0 {
				t.Errorf("Graph requests with a token that can't make them: %v", refused)
			}
			for _, request := range microsoft.Requests() {
				if !slices.Contains(request.Scopes, "openid") && (request.Client != "ms-client" || request.Tenant != "consumers") {
					t.Errorf("refreshed through %+v", request)
				}
				if strings.Contains(strings.Join(request.Scopes, " "), "MailboxSettings") {
					t.Errorf("asked for a permission the grant lacks: %v", request.Scopes)
				}
			}

			code, again := f.importAccount(edgeAlex, microsoftImport(provider, "ms-1", "pim-refresh"))
			if code != http.StatusOK || again.Status != "already-imported" || again.AccountID != answer.AccountID || len(microsoft.redeems()) != 1 {
				t.Fatalf("second import = %d %+v after %d redeems", code, again, len(microsoft.redeems()))
			}
		})
	}
}

// A run that stopped before the ledger is finished by the next one, whether
// or not it had saved the grant.
func TestMicrosoftImportFinishesAnInterruptedRun(t *testing.T) {
	f, _ := newMicrosoftFixture(t)
	body := microsoftImport("microsoft365", "ms-1", "pim-refresh")
	_, first := f.importAccount(edgeAlex, body)
	owner := f.owner(edgeAlex)
	f.waitForPrimaryCalendar(owner, first.AccountID)
	for _, lost := range [][]string{{"instance_imports"}, {"instance_imports", "gofer_mailbox_credentials"}} {
		for _, table := range lost {
			if _, err := f.app.storage.central.Write().Exec(`DELETE FROM ` + table); err != nil {
				t.Fatal(err)
			}
		}
		f.restart()
		code, answer := f.importAccount(edgeAlex, body)
		if ids := f.accountIDs(owner); code != http.StatusCreated || answer.AccountID != first.AccountID || len(ids) != 1 || f.ledgerRows(edgeAlex) != 1 {
			t.Fatalf("without %v: %d %+v, accounts %v", lost, code, answer, ids)
		}
		f.expireCredential(first.AccountID)
		f.eachOutlookToken(owner, first.AccountID, func(service, _, _ string, err error) {
			if err != nil {
				t.Errorf("without %v: %s: %v", lost, service, err)
			}
		})
	}
}

func TestRacingMicrosoftImportsMakeOneAccount(t *testing.T) {
	f, _ := newMicrosoftFixture(t)
	// The host may hold the same mailbox under both of its names.
	bodies := []string{microsoftImport("microsoft365", "ms-1", "pim-refresh"), microsoftImport("outlook.com", "ms-2", "pim-refresh")}
	statuses := make(chan int, 2*len(bodies))
	var wg sync.WaitGroup
	for range 2 {
		for _, body := range bodies {
			wg.Go(func() {
				code, _ := f.importAccount(edgeAlex, body)
				statuses <- code
			})
		}
	}
	wg.Wait()
	close(statuses)
	seen := map[int]int{}
	for code := range statuses {
		seen[code]++
	}
	if ids := f.accountIDs(f.owner(edgeAlex)); seen[http.StatusCreated] != 2 || seen[http.StatusOK] != 2 || len(ids) != 1 || f.ledgerRows(edgeAlex) != 2 {
		t.Fatalf("racing imports answered %v and made %v", seen, ids)
	}
}

// An account the person connected in Gofer keeps its own, wider grant.
// Microsoft gives each client another subject for the same mailbox, so the
// address finds it when Gofer has its own client.
func TestMicrosoftImportAdoptsAnAccountConnectedInGofer(t *testing.T) {
	for name, linked := range map[string]struct{ address, subject string }{
		"by address": {"Alex@Outlook.test", "subject-for-gofers-client"},
		"by subject": {"renamed@outlook.test", "ms-subject"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newMicrosoftFixture(t)
			owner := f.owner(edgeAlex)
			account, err := f.accounts().CreateAccount(t.Context(), owner, providers.OutlookAccountRequest(linked.address, "Alex", linked.subject))
			if err != nil {
				t.Fatal(err)
			}
			wider := strings.Join(append(pimMicrosoftScopes(), microsofttest.Graph+"MailboxSettings.ReadWrite"), " ")
			later := time.Now().Add(time.Hour)
			if err := f.app.credentials.UpsertForUser(t.Context(), owner, account.ID, providers.OAuthMicrosoft, linked.subject, "own-access", "own-refresh", "Bearer", &later, wider); err != nil {
				t.Fatal(err)
			}
			code, answer := f.importAccount(edgeAlex, microsoftImport("outlook.com", "ms-1", "pim-refresh"))
			if ids := f.accountIDs(owner); code != http.StatusCreated || answer.AccountID != account.ID || len(ids) != 1 {
				t.Fatalf("import = %d %+v, accounts %v", code, answer, ids)
			}
			if f.credentialApp(account.ID) != "" {
				t.Fatal("the import replaced the app of the person's own grant")
			}
			if token, err := f.app.credentials.GetMicrosoftGraphMailTokenForUser(t.Context(), owner, account.ID); err != nil || token != "own-access" {
				t.Fatalf("token after the import = %q %v, want the person's own", token, err)
			}
		})
	}
}

func TestMicrosoftImportRefusals(t *testing.T) {
	f, microsoft := newMicrosoftFixture(t)
	nameless := map[string]any{"sub": "ms-subject", "tid": microsofttest.PersonalTenant}
	microsoft.Issue("no-id-token", microsofttest.Grant{Client: "ms-client", Scopes: pimMicrosoftScopes()})
	microsoft.Issue("no-address", microsofttest.Grant{Client: "ms-client", Scopes: pimMicrosoftScopes(), Claims: nameless})
	microsoft.Issue("other-client", microsofttest.Grant{Client: "another-client", Scopes: pimMicrosoftScopes(), Claims: nameless})
	microsoft.Issue("too-narrow", microsofttest.Grant{Client: "ms-client", Scopes: pimMicrosoftScopes()[:2], Claims: nameless})
	for refresh, want := range map[string]string{
		"unknown": "invalid_grant", "other-client": "invalid_grant", "too-narrow": "invalid_grant",
		"no-id-token": "profile-unavailable", "no-address": "profile-unavailable",
	} {
		if code, answer := f.importAccount(edgeAlex, microsoftImport("outlook.com", "ms-1", refresh)); code != http.StatusBadGateway || answer.Error != want {
			t.Errorf("%s = %d %+v, want %s", refresh, code, answer, want)
		}
	}
	microsoft.Fail(http.StatusServiceUnavailable)
	if code, answer := f.importAccount(edgeAlex, microsoftImport("outlook.com", "ms-1", "pim-refresh")); code != http.StatusBadGateway || answer.Error != "temporarily_unavailable" {
		t.Errorf("with Microsoft down = %d %+v", code, answer)
	}
	microsoft.Fail(0)
	if ids := f.accountIDs(f.owner(edgeAlex)); len(ids) != 0 || f.ledgerRows(edgeAlex) != 0 {
		t.Fatalf("refused imports made accounts %v and %d ledger rows", ids, f.ledgerRows(edgeAlex))
	}
	// With no address from Microsoft, the account takes the one the host knows.
	body := `{"source_id":"ms-1","provider":"outlook.com","email":"alex@outlook.test","display_name":"Work","oauth":{"refresh_token":"no-address"}}`
	if code, answer := f.importAccount(edgeAlex, body); code != http.StatusCreated {
		t.Fatalf("import with the host's address = %d %+v", code, answer)
	}
}

// When the host pushes another client the grant can't refresh: the account
// needs a new link, and nothing is sent to Microsoft.
func TestMicrosoftImportNeedsRelinkWhenTheAppIsReplaced(t *testing.T) {
	f, microsoft := newMicrosoftFixture(t)
	_, answer := f.importAccount(edgeAlex, microsoftImport("microsoft365", "ms-1", "pim-refresh"))
	owner := f.owner(edgeAlex)
	f.waitForPrimaryCalendar(owner, answer.AccountID)
	f.putMicrosoft("outlook.com", "replacing-client", "consumers")
	settle()
	asked := len(microsoft.Requests())
	f.expireCredential(answer.AccountID)
	f.eachOutlookToken(owner, answer.AccountID, func(service, _, _ string, err error) {
		if !errors.Is(err, mailauth.ErrMailboxNeedsRelink) {
			t.Errorf("%s = %v, want needs re-link", service, err)
		}
	})
	if calls := len(microsoft.Requests()) - asked; calls != 0 {
		t.Errorf("%d requests reached Microsoft", calls)
	}
	f.putMicrosoft("outlook.com", "ms-client", "consumers")
	f.eachOutlookToken(owner, answer.AccountID, func(service, _, _ string, err error) {
		if err != nil {
			t.Errorf("%s with the first client back, and no restart: %v", service, err)
		}
	})
}

func TestMicrosoftAlreadyImportedHealsMissingCalendars(t *testing.T) {
	f, microsoft := newMicrosoftFixture(t)
	microsoft.answerCalendarList(http.StatusInternalServerError)
	body := microsoftImport("outlook.com", "ms-1", "pim-refresh")
	code, first := f.importAccount(edgeAlex, body)
	if code != http.StatusCreated {
		t.Fatalf("import with Calendar failing = %d %+v", code, first)
	}
	owner := f.owner(edgeAlex)
	f.waitFor("the failed calendar list", func() bool { return microsoft.calendarListCalls() > 0 })
	settle()
	if syncing, selected := f.calendarState(owner, first.AccountID); syncing || len(selected) != 0 {
		t.Fatalf("after a failed list: syncing %v, calendars %v", syncing, selected)
	}
	f.expireCredential(first.AccountID)
	microsoft.answerCalendarList(0)
	f.restart()
	if code, again := f.importAccount(edgeAlex, body); code != http.StatusOK || again.AccountID != first.AccountID {
		t.Fatalf("rerun = %d %+v", code, again)
	}
	f.waitForPrimaryCalendar(owner, first.AccountID)
	settle()
	lists := microsoft.calendarListCalls()
	f.importAccount(edgeAlex, body)
	settle()
	if microsoft.calendarListCalls() != lists {
		t.Fatal("a rerun read the calendars again, over the person's own choice")
	}
}

func TestDeletedMicrosoftImportStaysDeleted(t *testing.T) {
	f, microsoft := newMicrosoftFixture(t)
	microsoft.answerCalendarList(http.StatusInternalServerError)
	body := microsoftImport("outlook.com", "ms-1", "pim-refresh")
	_, first := f.importAccount(edgeAlex, body)
	owner := f.owner(edgeAlex)
	f.waitFor("the failed calendar list", func() bool { return microsoft.calendarListCalls() > 0 })
	if err := f.accounts().DeleteAccount(t.Context(), owner, first.AccountID, f.app.imap.Cleanup); err != nil {
		t.Fatal(err)
	}
	microsoft.answerCalendarList(0)
	settle()
	lists, asked := microsoft.calendarListCalls(), len(microsoft.Requests())
	code, again := f.importAccount(edgeAlex, body)
	settle()
	if code != http.StatusOK || again.Status != "already-imported" || len(f.accountIDs(owner)) != 0 {
		t.Fatalf("rerun after delete = %d %+v, accounts %v", code, again, f.accountIDs(owner))
	}
	if microsoft.calendarListCalls() != lists || len(microsoft.Requests()) != asked {
		t.Fatal("the rerun used a deleted account's grant")
	}
}
