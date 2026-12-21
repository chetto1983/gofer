package server

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth/microsofttest"
	"github.com/cristianadrielbraun/gofer/internal/providers"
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
// a refused token request when the workers find a moved-in grant refused.
// The sync workers do quote Graph's errors, for every account.
func TestMicrosoftWorkerKeepsSecretsOutOfLogs(t *testing.T) {
	logged := &lockedBuffer{}
	previous := log.Writer()
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(previous) })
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
	microsoft.Revoke()
	asked := len(microsoft.Requests())
	f.expireCredential(account.ID)
	f.restart()
	f.waitFor("a worker to find the grant refused", func() bool { return len(microsoft.Requests()) > asked })
	settle()
	for _, secret := range []string{"pim-refresh", "ms-access-", "ms-refresh-", "alex@outlook.test", microsofttest.RefusalDetail, "AADSTS"} {
		if at := strings.Index(logged.String(), secret); at >= 0 {
			t.Errorf("log has %q: %.200q", secret, logged.String()[max(0, at-80):])
		}
	}
	if !strings.Contains(logged.String(), "invalid_grant") {
		t.Error("the log doesn't say the grant was refused")
	}
}
