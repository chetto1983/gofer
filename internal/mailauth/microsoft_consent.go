package mailauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"golang.org/x/oauth2"
)

const (
	// microsoftSMTPScope sends mail through Microsoft's SMTP server.
	microsoftSMTPScope = "https://outlook.office.com/SMTP.Send"
	// microsoftGraphSMTPScope is the same permission under Graph's name, which
	// a device sign-in asks for as it does IMAP (microsoftGraphIMAPScope):
	// https://learn.microsoft.com/en-us/graph/permissions-reference#smtpsend
	microsoftGraphSMTPScope = "https://graph.microsoft.com/SMTP.Send"
	microsoftGraphPrefix    = "https://graph.microsoft.com/"
)

// microsoftSignInScopes name the person, not a service's permission.
var microsoftSignInScopes = []string{"openid", "email", "profile", microsoftOfflineScope}

// MicrosoftSignIn is the client and permissions an Outlook device sign-in
// asks with. The zero value is a new account's: Gofer's own client and the
// permissions it always asks for.
type MicrosoftSignIn struct {
	// App is the pushed app that issued the grant being renewed, "" for
	// Gofer's own client.
	App    string
	scopes []string
}

// microsoftGrantSummary is what a saved grant says without opening its
// tokens.
type microsoftGrantSummary struct {
	provider, app, scopes string
}

// MicrosoftReconnectFor is how the owner's Outlook account signs in again:
// through the client that issued its grant, since a refresh token works only
// with that client and the account's id is the app's own, asking in one
// consent for the grant's Graph permissions and the ones SMTP sending, IMAP
// and the mailbox settings need. An account with no grant signs in through
// Gofer's own client. A grant that cannot be read, or whose app is no longer
// pushed, is an error and starts nothing.
func (s *UserCredentials) MicrosoftReconnectFor(ctx context.Context, owner, id string) (MicrosoftSignIn, error) {
	grant, found, err := s.grantSummary(ctx, owner, id)
	if err != nil {
		return MicrosoftSignIn{}, err
	}
	if found && grant.provider != providers.OAuthMicrosoft {
		return MicrosoftSignIn{}, errors.New("mailbox grant is not a Microsoft one")
	}
	signIn := MicrosoftSignIn{App: grant.app, scopes: microsoftConsentScopes(grant.scopes)}
	if _, err := s.issuerClient(issuerRecord(providers.OAuthMicrosoft, signIn.App)); err != nil {
		return MicrosoftSignIn{}, err
	}
	return signIn, nil
}

// MicrosoftNeedsSMTPConsentForUser reports whether the owner's Outlook
// account has a grant that does not allow sending over SMTP yet. An account
// with no grant has nothing to add a permission to. A grant that cannot be
// read is an error.
func (s *UserCredentials) MicrosoftNeedsSMTPConsentForUser(ctx context.Context, owner, id string) (bool, error) {
	grant, found, err := s.grantSummary(ctx, owner, id)
	if err != nil || !found {
		return false, err
	}
	return grant.provider == providers.OAuthMicrosoft && !grantAllowsSMTP(grant.scopes), nil
}

func (s *UserCredentials) grantSummary(ctx context.Context, owner, id string) (grant microsoftGrantSummary, found bool, err error) {
	err = s.operation(ctx, owner, id, false, func(ctx context.Context) error {
		err := s.routing.System().Read().QueryRowContext(ctx, `SELECT provider,provider_app,COALESCE(NULLIF(granted_scopes,''),scopes) FROM gofer_mailbox_credentials WHERE account_id=? AND user_id=?`, id, owner).Scan(&grant.provider, &grant.app, &grant.scopes)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read mailbox grant: %w", err)
		}
		found = true
		return nil
	})
	return grant, found, err
}

// ErrMicrosoftSMTPNotGranted is the answer for an Outlook account whose grant
// does not allow sending over SMTP, such as one from before Gofer asked for
// it. Its mail goes through Graph instead.
var ErrMicrosoftSMTPNotGranted = errors.New("this Outlook account's sign-in does not allow sending over SMTP")

// grantAllowsSMTP reports whether granted names SMTP sending under Graph's
// name, bare or in full, or Outlook's.
func grantAllowsSMTP(granted string) bool {
	for _, scope := range strings.Fields(granted) {
		switch strings.ToLower(scope) {
		case "smtp.send", strings.ToLower(microsoftGraphSMTPScope), strings.ToLower(microsoftSMTPScope):
			return true
		}
	}
	return false
}

// microsoftConsentScopes are what a reconnect asks for: the sign-in scopes,
// the grant's Graph permissions and the ones SMTP sending, IMAP and the
// mailbox settings need. All are Graph's, since Microsoft refuses to redeem
// a device sign-in that names two services (AADSTS70011). A grant with no
// Graph permission recorded is asked for what Gofer always asks, since
// nothing says what it had.
func microsoftConsentScopes(granted string) []string {
	graph := grantGraphScopes(granted)
	if len(graph) == 0 {
		graph = grantGraphScopes(strings.Join(microsoftAccountTokenExchangeScopes(), " "))
	}
	scopes := append(append([]string(nil), microsoftSignInScopes...), graph...)
	return appendMissingScopes(scopes, microsoftGraphSMTPScope, microsoftGraphIMAPScope, microsoftGraphMailboxSettingsScope)
}

// grantGraphScopes are granted's Graph permissions, each under its full
// Graph name once. A bare name is Graph's; another service's is left out.
func grantGraphScopes(granted string) []string {
	var graph []string
	for _, scope := range strings.Fields(granted) {
		name, found := strings.CutPrefix(strings.ToLower(scope), microsoftGraphPrefix)
		switch {
		case found:
			name = scope[len(microsoftGraphPrefix):]
		case strings.Contains(scope, "://") || isMicrosoftSignInScope(scope):
			continue
		default:
			name = scope
		}
		graph = appendMissingScopes(graph, canonicalGraphScope(name))
	}
	return graph
}

// canonicalGraphScope is name under the spelling Gofer asks for, when Gofer
// knows the permission: Microsoft's answers were not recorded in one case.
func canonicalGraphScope(name string) string {
	full := microsoftGraphPrefix + name
	for _, known := range []string{microsoftGraphContactsScope, microsoftGraphCalendarScope, microsoftGraphCalendarWriteScope, microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphMailboxSettingsScope, microsoftGraphIMAPScope, microsoftGraphSMTPScope} {
		if strings.EqualFold(known, full) {
			return known
		}
	}
	return full
}

func isMicrosoftSignInScope(scope string) bool {
	for _, known := range microsoftSignInScopes {
		if strings.EqualFold(known, scope) {
			return true
		}
	}
	return false
}

// appendMissingScopes appends each of more that scopes does not name yet,
// in any case.
func appendMissingScopes(scopes []string, more ...string) []string {
	for _, scope := range more {
		missing := true
		for _, named := range scopes {
			if strings.EqualFold(named, scope) {
				missing = false
				break
			}
		}
		if missing {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

// issuerRecord is a record whose grant app issued, for issuerClient.
func issuerRecord(provider, app string) userCredentialRecord {
	var record userCredentialRecord
	record.Provider = provider
	record.issuer.app = app
	return record
}

// StartMicrosoftDeviceSignIn asks Microsoft for a user code as signIn says:
// through its app's client, for its permissions.
func (s *UserCredentials) StartMicrosoftDeviceSignIn(ctx context.Context, state, owner, session string, signIn MicrosoftSignIn) (*MicrosoftDeviceSignIn, error) {
	if err := s.routing.ValidateUser(ctx, owner); err != nil {
		return nil, err
	}
	if strings.TrimSpace(session) == "" {
		return nil, errors.New("authenticated session required")
	}
	if !s.UsesMicrosoftDeviceCode() {
		return nil, errors.New("microsoft device sign-in is not configured")
	}
	client, err := s.issuerClient(issuerRecord(providers.OAuthMicrosoft, signIn.App))
	if err != nil {
		return nil, err
	}
	scopes := signIn.scopes
	if scopes == nil {
		scopes = microsoftDeviceSignInScopes()
	}
	return s.codec.startMicrosoftDeviceSignIn(ctx, client, scopes, state, owner, session)
}

// microsoftAccountInfo names the account an Outlook token belongs to. The
// id_token is the client's that issued it, so its audience is that client.
func (s *UserCredentials) microsoftAccountInfo(app string, token *oauth2.Token) (*MicrosoftAccountInfo, error) {
	client, err := s.issuerClient(issuerRecord(providers.OAuthMicrosoft, app))
	if err != nil {
		return nil, err
	}
	idToken, _ := token.Extra("id_token").(string)
	if strings.TrimSpace(idToken) == "" {
		return nil, errors.New("microsoft id token not returned")
	}
	return microsoftAccountInfoFromIDToken(idToken, client.ClientID, time.Now())
}
