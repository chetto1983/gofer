package mailauth

import (
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"golang.org/x/oauth2"
)

// grantIssuer is the client a mailbox grant was issued to. app names the
// pushed Microsoft app it came through, ProviderAppMicrosoft365 or
// ProviderAppOutlookCom, and is empty for Gofer's own sign-in. Both apps may
// have the same client id, so the id alone doesn't say which tenant refreshes
// the grant.
type grantIssuer struct {
	app, clientID string
}

// microsoftClient is the OAuth client of a pushed Microsoft app, for
// redeeming and refreshing what it issued.
func (a ProviderApp) microsoftClient() *oauth2.Config {
	return &oauth2.Config{ClientID: a.ClientID, ClientSecret: a.ClientSecret, Endpoint: microsoftEndpoint(a.Tenant)}
}

// refreshClient is the client record's grant refreshes with: the one that
// issued it. A refresh token works only with that client, so when Gofer has
// another one now, or the app is gone, it is ErrMailboxNeedsRelink and
// nothing goes to the provider. A grant from before its client was recorded
// is not judged by it.
func (s *UserCredentials) refreshClient(record userCredentialRecord) (*oauth2.Config, error) {
	client, err := s.issuerClient(record)
	if err != nil {
		return nil, err
	}
	if record.issuer.clientID != "" && record.issuer.clientID != client.ClientID {
		return nil, ErrMailboxNeedsRelink
	}
	return client, nil
}

func (s *UserCredentials) issuerClient(record userCredentialRecord) (*oauth2.Config, error) {
	switch record.issuer.app {
	case "":
		return s.codec.oauthConfigForProvider(record.Provider)
	case ProviderAppMicrosoft365, ProviderAppOutlookCom:
		if app, ok := s.codec.config.pushed.get(record.issuer.app); ok && record.Provider == providers.OAuthMicrosoft {
			return app.microsoftClient(), nil
		}
	}
	return nil, ErrMailboxNeedsRelink
}
