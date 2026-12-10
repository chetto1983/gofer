package auth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// EdgeSession is the session for userID, whom an edge in front of Gofer has
// just signed in (handler.EdgeIdentity), given the browser's session token.
// The browser's own session is kept when it belongs to userID; otherwise a
// new one is made, and created is true, and a session of another person
// that the browser held is revoked. Each assertion counts as a fresh
// sign-in, so the session's step-up is kept within its window, written at
// most once per half window rather than on every request.
//
// A session is single-factor: the edge does not say how it signed the person
// in, so a person whose policy or enrolled second factor requires more gets
// ErrAuthenticationPolicyNotSatisfied for a new session.
func (m *Manager) EdgeSession(ctx context.Context, token, userID, userAgent string) (session *Session, created bool, err error) {
	session, err = m.PeekSessionByToken(ctx, token)
	if err != nil {
		return nil, false, err
	}
	if session == nil || session.UserID != userID {
		// Another person had this browser: their session ends with the switch.
		if session != nil {
			if _, err := m.RevokeSession(ctx, session.UserID, session.ID, session.UserID, SessionRevocationLogout); err != nil {
				return nil, false, fmt.Errorf("sign the browser's previous person out: %w", err)
			}
		}
		session, err = m.CreateAuthenticatedSession(ctx, userID, boundedUserAgent(userAgent), AuthenticationMethodFederatedOIDC, AssuranceLevelSingleFactor)
		if err != nil {
			return nil, false, err
		}
		created = true
	} else {
		// A session read back holds only the token's hash.
		session.Token = token
	}
	now := m.clock.Now().UTC()
	if session.StepUpAt != nil && now.Sub(*session.StepUpAt) < securityStepUpMaximumAge/2 {
		return session, created, nil
	}
	if _, err := m.RecordSessionStepUp(ctx, userID, session.ID, AuthenticationMethodFederatedOIDC); err != nil {
		return nil, false, fmt.Errorf("record the edge sign-in as a step-up: %w", err)
	}
	session.StepUpAt, session.StepUpMethod = &now, AuthenticationMethodFederatedOIDC
	return session, created, nil
}

// WithSessionToken is r with token as its only session cookie, every other
// cookie kept, so the sign-in middleware reads the session just bound.
func WithSessionToken(r *http.Request, token string) *http.Request {
	pairs := []string{(&http.Cookie{Name: sessionCookieName, Value: token}).String()}
	for _, cookie := range r.Cookies() {
		if cookie.Name != sessionCookieName {
			pairs = append(pairs, cookie.String())
		}
	}
	r = r.Clone(r.Context())
	r.Header.Set("Cookie", strings.Join(pairs, "; "))
	return r
}
