package server

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
)

// lockedBuffer takes the log of every worker at once.
type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// Neither the log nor an answer carries a token, an address or the words of
// a refused token request: not from the imports, nor from the workers that
// then find the grant refused. What the imports log of Graph has none of its
// words either; the sync workers do quote Graph's errors, for every account.
func TestMicrosoftImportKeepsSecretsOutOfLogsAndAnswers(t *testing.T) {
	logged := &lockedBuffer{}
	previous := log.Writer()
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	f, microsoft := newMicrosoftFixture(t)
	microsoft.Issue("no-address", microsofttest.Grant{Client: "ms-client", Scopes: pimMicrosoftScopes(), Claims: map[string]any{"sub": "ms-subject"}})
	microsoft.answerCalendarList(http.StatusInternalServerError)
	var answers strings.Builder
	push := func(refresh string) {
		answers.WriteString(f.send(http.MethodPost, "/instance/users/"+edgeAlex+"/imports", instanceSecret, microsoftImport("outlook.com", "ms-1", refresh)).Body.String())
	}
	push("unknown-refresh")
	push("no-address")
	push("pim-refresh")
	f.waitFor("the failed calendar list", func() bool { return strings.Contains(logged.String(), "calendar discovery after connect") })
	microsoft.answerCalendarList(0)
	push("pim-refresh")
	ids := f.accountIDs(f.owner(edgeAlex))
	if len(ids) != 1 {
		t.Fatalf("accounts %v", ids)
	}
	f.waitForPrimaryCalendar(f.owner(edgeAlex), ids[0])
	microsoft.Revoke()
	asked := len(microsoft.Requests())
	f.expireCredential(ids[0])
	f.restart()
	f.waitFor("a worker to find the grant refused", func() bool { return len(microsoft.Requests()) > asked })
	settle()
	for where, text := range map[string]string{"log": logged.String(), "answers": answers.String()} {
		for _, secret := range []string{"pim-refresh", "unknown-refresh", "no-address", "ms-access-", "ms-refresh-", "alex@outlook.test", microsofttest.RefusalDetail, "AADSTS"} {
			if at := strings.Index(text, secret); at >= 0 {
				t.Errorf("%s has %q: %.200q", where, secret, text[max(0, at-80):])
			}
		}
	}
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, graphRefusal) && (strings.Contains(line, "instance import") || strings.Contains(line, "calendar discovery")) {
			t.Errorf("the import logged Graph's answer: %s", line)
		}
	}
	if !strings.Contains(logged.String(), "invalid_grant") {
		t.Error("the log doesn't say the grant was refused")
	}
}
