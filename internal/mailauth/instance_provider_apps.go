package mailauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// The provider apps the host of a managed Gofer pushes through the instance
// route (handler.RegisterInstanceRoutes), under the host's own names. The
// host keeps them in its settings and pushes them on every save and start, so
// Gofer's GOOGLE_OAUTH_* are no longer the only source: a pushed Google app
// outranks them from the next sign-in and refresh on, with no restart.
const (
	ProviderAppGoogle       = "google"
	ProviderAppMicrosoft365 = "microsoft365"
	ProviderAppOutlookCom   = "outlook.com"
)

// outlookComTenant is the only audience a personal Microsoft account signs in
// through.
const outlookComTenant = "consumers"

// ErrInvalidProviderApp wraps every refusal of a pushed app.
var ErrInvalidProviderApp = errors.New("invalid provider app")

// ProviderApp is one provider's OAuth client. ClientSecret is empty for a
// Microsoft public client.
type ProviderApp struct {
	Provider     string
	ClientID     string
	ClientSecret string
	Tenant       string
}

const instanceProviderAppSchema = `
		CREATE TABLE IF NOT EXISTS gofer_instance_provider_apps (
			provider TEXT PRIMARY KEY CHECK(provider IN ('google','microsoft365','outlook.com')),
			client_id TEXT NOT NULL CHECK(client_id<>''),
			client_secret_ciphertext BLOB CHECK(client_secret_ciphertext IS NULL OR length(client_secret_ciphertext)>0),
			tenant TEXT NOT NULL DEFAULT '',
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

// providerApps holds the pushed apps in memory, shared by every service that
// reads the same Config.
type providerApps struct {
	mu   sync.RWMutex
	apps map[string]ProviderApp
}

func (p *providerApps) get(provider string) (ProviderApp, bool) {
	if p == nil {
		return ProviderApp{}, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	app, ok := p.apps[provider]
	return app, ok
}

func (p *providerApps) set(app ProviderApp) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.apps == nil {
		p.apps = map[string]ProviderApp{}
	}
	p.apps[app.Provider] = app
}

// GoogleOAuthClient is the client Gmail accounts sign in and refresh with:
// the pushed Google app when there is one, else GOOGLE_OAUTH_*, or nil when
// Gmail is off. A broken GOOGLE_OAUTH_RELAY_URL keeps Gmail off either way.
func (c *Config) GoogleOAuthClient() *oauth2.Config {
	if c == nil {
		return nil
	}
	if app, ok := c.pushed.get(ProviderAppGoogle); ok && !c.googleRelayBroken {
		return &oauth2.Config{
			ClientID:     app.ClientID,
			ClientSecret: app.ClientSecret,
			RedirectURL:  c.GoogleRedirectURL(),
			Scopes:       googleAccountScopes(),
			Endpoint:     google.Endpoint,
		}
	}
	return c.GoogleClient
}

func (a ProviderApp) validate() error {
	for name, value := range map[string]string{"client_id": a.ClientID, "client_secret": a.ClientSecret, "tenant": a.Tenant} {
		if len(value) > 1024 || strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.TrimSpace(value) != value {
			return fmt.Errorf("%w: %s is malformed", ErrInvalidProviderApp, name)
		}
	}
	if a.ClientID == "" {
		return fmt.Errorf("%w: client_id is required", ErrInvalidProviderApp)
	}
	switch a.Provider {
	case ProviderAppGoogle:
		if a.ClientSecret == "" || a.Tenant != "" {
			return fmt.Errorf("%w: google takes a client_secret and no tenant", ErrInvalidProviderApp)
		}
	case ProviderAppMicrosoft365:
		if a.Tenant == "" {
			return fmt.Errorf("%w: microsoft365 needs its tenant", ErrInvalidProviderApp)
		}
	case ProviderAppOutlookCom:
		if a.Tenant != outlookComTenant {
			return fmt.Errorf("%w: outlook.com signs in through the %s tenant", ErrInvalidProviderApp, outlookComTenant)
		}
	default:
		return fmt.Errorf("%w: unknown provider %q", ErrInvalidProviderApp, a.Provider)
	}
	return nil
}

// providerAppSecretContext binds a sealed client secret to its provider and
// client, so a row copied onto another provider or client does not open.
func providerAppSecretContext(app ProviderApp) oauthCredentialContext {
	return oauthCredentialContext{ID: "instance-provider-app", Provider: app.Provider, ProviderAccountID: app.ClientID}
}

// PutProviderApp stores app sealed in the system database, then makes it the
// one every later sign-in and refresh reads. An invalid app wraps
// ErrInvalidProviderApp and changes nothing.
func (s *UserCredentials) PutProviderApp(ctx context.Context, app ProviderApp) error {
	if err := app.validate(); err != nil {
		return err
	}
	secret, err := s.codec.encryptOAuthToken(providerAppSecretContext(app), "client_secret", app.ClientSecret)
	if err != nil {
		return err
	}
	if _, err := s.routing.System().Write().ExecContext(ctx, `INSERT INTO gofer_instance_provider_apps(provider,client_id,client_secret_ciphertext,tenant) VALUES(?,?,?,?)
		ON CONFLICT(provider) DO UPDATE SET client_id=excluded.client_id, client_secret_ciphertext=excluded.client_secret_ciphertext, tenant=excluded.tenant, updated_at=CURRENT_TIMESTAMP`,
		app.Provider, app.ClientID, secret, app.Tenant); err != nil {
		return fmt.Errorf("save provider app: %w", err)
	}
	s.codec.config.pushed.set(app)
	return nil
}

// loadProviderApps reads the pushed apps at start. A row that no longer opens
// fails the start rather than leaving Gmail on an older client.
func (s *UserCredentials) loadProviderApps(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT provider,client_id,client_secret_ciphertext,tenant FROM gofer_instance_provider_apps`)
	if err != nil {
		return fmt.Errorf("load provider apps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var app ProviderApp
		var secret []byte
		if err := rows.Scan(&app.Provider, &app.ClientID, &secret, &app.Tenant); err != nil {
			return err
		}
		if app.ClientSecret, err = s.codec.decryptOAuthToken(providerAppSecretContext(app), "client_secret", secret, mailboxCredentialKeyVersion); err != nil {
			return fmt.Errorf("open the %s provider app: %w", app.Provider, err)
		}
		s.codec.config.pushed.set(app)
	}
	return rows.Err()
}

// HasProviderApp reports whether an app was pushed for provider.
func (s *UserCredentials) HasProviderApp(provider string) bool {
	_, ok := s.codec.config.pushed.get(provider)
	return ok
}
