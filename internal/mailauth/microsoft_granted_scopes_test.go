package mailauth

import (
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
)

// Microsoft refuses a whole refresh that names one scope the person never
// allowed. A grant recorded with mail access but without the mailbox settings
// is asked for what it has, and its token is then served from the cache.
func TestMicrosoftMailRefreshAsksOnlyForGrantedScopes(t *testing.T) {
	withoutSettings := []string{microsoftGraphMailScope, microsoftGraphMailSendScope}
	for _, tc := range []struct {
		name, recorded string
		short          bool
		want           []string
	}{
		{"settings granted", strings.Join(microsoftGraphMailScopes(), " "), false, microsoftGraphMailScopes()},
		{"settings granted, short names", "mailboxsettings.readwrite mail.send Mail.ReadWrite", true, microsoftGraphMailScopes()},
		{"settings missing", strings.Join(withoutSettings, " "), false, withoutSettings},
		{"settings missing, short names", "mail.send MAIL.ReadWrite contacts.readwrite", true, withoutSettings},
		{"nothing recorded", "", false, microsoftGraphMailScopes()},
		{"no mail scope recorded", microsoftGraphContactsScope, false, microsoftGraphMailScopes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := &microsofttest.Endpoint{ShortScopes: tc.short}
			f := strictMicrosoftFixture(t, endpoint, tc.recorded, tc.want...)
			first, err := f.service.GetMicrosoftGraphMailTokenForUser(t.Context(), "alice", f.ids["outlook"])
			if err != nil {
				t.Fatal(err)
			}
			if asked := endpoint.Requests()[0].Scopes; !slices.Equal(asked, append(slices.Clone(tc.want), "offline_access")) {
				t.Fatalf("asked for %v", asked)
			}
			again, err := f.service.GetMicrosoftGraphMailTokenForUser(t.Context(), "alice", f.ids["outlook"])
			if err != nil || again != first || len(endpoint.Requests()) != 1 {
				t.Fatalf("second token %q %v after %d requests, want the cached one", again, err, len(endpoint.Requests()))
			}
		})
	}
}

func TestGraphReadWriteCoversRead(t *testing.T) {
	for _, permission := range []string{"Calendars", "Contacts", "Mail"} {
		read, write := microsofttest.Graph+permission+".Read", microsofttest.Graph+permission+".ReadWrite"
		if !ownedGraphHasScopes(write, read) || !ownedGraphHasScopes(strings.ToLower(permission)+".readwrite", read) || ownedGraphHasScopes(read, write) {
			t.Errorf("%s: ReadWrite must cover Read, and Read must not cover ReadWrite", permission)
		}
	}
	if ownedGraphHasScopes("https://example.test/Mail.ReadWrite", microsofttest.Graph+"Mail.Read") {
		t.Error("another resource's permission covered Graph's")
	}
}
