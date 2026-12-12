package mailauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"golang.org/x/oauth2"
)

// personalMicrosoftTenant is the tid of every personal Microsoft account:
// https://learn.microsoft.com/en-us/entra/identity-platform/id-token-claims-reference
const personalMicrosoftTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// movedMicrosoftScopes are the Graph permissions a grant moved in from the
// host's previous mail service has. Microsoft refuses the whole request when
// it names one more, so a redeem that asks for these proves the grant has
// each of them, whatever form the answer lists them in.
func movedMicrosoftScopes() []string {
	return []string{microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphCalendarWriteScope, microsoftGraphContactsScope}
}

// ErrMicrosoftProfileUnavailable is a redeemed grant whose account Microsoft
// did not name in a way Gofer can use.
var ErrMicrosoftProfileUnavailable = errors.New("microsoft did not name the account")

// MovedMicrosoftGrant is a Microsoft grant another service held, redeemed,
// with the account it belongs to.
type MovedMicrosoftGrant struct {
	// Subject is the account's id for the app that issued the grant, which
	// Gofer's own sign-in stores too. Another app knows the account by
	// another one.
	Subject       string
	Address, Name string

	token  *oauth2.Token
	scopes string
	issuer grantIssuer
}

// RedeemMicrosoftGrant redeems a refresh token another service holds, once,
// with the pushed app that issued it: ProviderAppMicrosoft365 or
// ProviderAppOutlookCom. address is the account's when Microsoft names none. A
// provider refusal is an *OAuthTokenError, no pushed app is
// ErrProviderAppMissing, and an answer that does not say whose account it is
// is ErrMicrosoftProfileUnavailable.
//
// A personal account refreshes through the app for personal accounts when
// that is the same client, whichever of the two it was redeemed with.
func (s *UserCredentials) RedeemMicrosoftGrant(ctx context.Context, provider, refreshToken, address string) (*MovedMicrosoftGrant, error) {
	app, ok := s.codec.config.pushed.get(provider)
	if !ok || (provider != ProviderAppMicrosoft365 && provider != ProviderAppOutlookCom) {
		return nil, ErrProviderAppMissing
	}
	asked := movedMicrosoftScopes()
	token, err := refreshTokenForScopes(withOAuthProxy(ctx, nil), app.microsoftClient(), refreshToken, renewingScopes(append([]string{"openid", "profile"}, asked...)))
	if err != nil {
		return nil, fmt.Errorf("redeem the Microsoft grant: %w", err)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, errors.New("microsoft returned an empty access token")
	}
	if token.RefreshToken == "" {
		token.RefreshToken = refreshToken
	}
	idToken, _ := token.Extra("id_token").(string)
	info, err := microsoftIDTokenIdentity(idToken, app.ClientID, time.Now())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMicrosoftProfileUnavailable, err)
	}
	// preferred_username may be a phone number or a plain name.
	named := info.EmailAddress()
	if !strings.Contains(named, "@") {
		named = strings.TrimSpace(address)
	}
	if !strings.Contains(named, "@") {
		return nil, ErrMicrosoftProfileUnavailable
	}
	returned, _ := token.Extra("scope").(string)
	grant := &MovedMicrosoftGrant{
		Subject: info.ProviderAccountID(), Address: named, Name: strings.TrimSpace(info.Name),
		token: token, scopes: mergeKnownScopes(returned, strings.Join(asked, " ")),
		issuer: grantIssuer{app: provider, clientID: app.ClientID},
	}
	if strings.EqualFold(strings.TrimSpace(info.TenantID), personalMicrosoftTenant) {
		if personal, ok := s.codec.config.pushed.get(ProviderAppOutlookCom); ok && personal.ClientID == app.ClientID {
			grant.issuer.app = ProviderAppOutlookCom
		}
	}
	return grant, nil
}

// SaveMicrosoftGrant saves a redeemed grant as the owner's account's, with
// the app that issued it.
func (s *UserCredentials) SaveMicrosoftGrant(ctx context.Context, owner, id string, grant *MovedMicrosoftGrant) error {
	var expires *time.Time
	if !grant.token.Expiry.IsZero() {
		expires = &grant.token.Expiry
	}
	return s.saveGrant(ctx, owner, id, providers.OAuthMicrosoft, grant.Subject, grant.token.AccessToken, grant.token.RefreshToken, grant.token.TokenType, expires, grant.scopes, grant.issuer)
}

// HasGrantForUser reports whether the owner's account has a saved grant,
// good or not.
func (s *UserCredentials) HasGrantForUser(ctx context.Context, owner, id string) (bool, error) {
	var found bool
	err := s.routing.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gofer_mailbox_credentials WHERE account_id=? AND user_id=?)`, id, owner).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look for a mailbox grant: %w", err)
	}
	return found, nil
}
