package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
)

// EdgeIdentity signs people in from the edge in front of Gofer
// (GOFER_EDGE_IDENTITY_HEADER): the edge, which already signed the person
// in, sends with each request a JWT from the MCP server's trusted issuer
// whose only audience is GOFER_EDGE_IDENTITY_AUDIENCE and whose subject is
// the Gofer user, made on first sight as for MCP. The browser's session is
// bound to that user, or rebound when the cookie names someone else.
//
// It runs before the HTTP guard, which trusts the request's Host only once
// this has marked the request as asserted. A request without an assertion
// is refused, except at the root exemptions, which carry their own tokens,
// signed message-file reads (httpguard.SignedFileRequest), the two instance
// routes, which carry the host's secret (httpguard.InstanceRequest), and on a
// loopback Host, the admin door, which keeps Gofer's own sign-in. An event
// stream ends when its assertion expires.
// Every failure refuses: a bad assertion or unknown person is a 401, a
// failure to read or write the user or the session a 5xx, and no session.
func (h *Handler) EdgeIdentity(next http.Handler) http.Handler {
	header := h.network.EdgeIdentityHeader()
	if header == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if httpguard.RootExempt(r.URL.Path) || httpguard.SignedFileRequest(r) || httpguard.InstanceRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		assertions := r.Header.Values(header)
		if len(assertions) == 0 && httpguard.LoopbackHost(r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		user, expires, err := h.verifyEdgeAssertion(r.Context(), assertions)
		if err != nil {
			refuseEdgeRequest(w, r, err)
			return
		}
		session, created, err := h.auth.EdgeSession(r.Context(), auth.GetSessionToken(r), user.ID, r.UserAgent())
		if err != nil {
			refuseEdgeRequest(w, r, err)
			return
		}
		if created {
			auth.SetSessionCookie(w, session.Token, h.auth.Config().SecureCookies)
		}
		r = auth.WithSessionToken(httpguard.WithEdgeAsserted(r), session.Token)
		r.Header.Del(header)
		// The edge asks again only when a request is made: a stream that
		// stayed open would outlive a sign-out or a switch of person.
		if httpguard.EventStream(r) {
			ctx, cancel := context.WithDeadline(r.Context(), expires)
			defer cancel()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

var errEdgeAssertion = errors.New("no valid edge assertion")

// verifyEdgeAssertion checks the one assertion a request may carry with the
// MCP issuer's verifier: signature, issuer, expiry and not-before, and an
// audience that is the edge's alone, so a token minted for the MCP server
// or for several resources never signs a browser in. Then it finds or
// makes the user, and returns when the assertion expires.
func (h *Handler) verifyEdgeAssertion(ctx context.Context, assertions []string) (*auth.User, time.Time, error) {
	if len(assertions) != 1 || !looksLikeJWT(assertions[0]) {
		return nil, time.Time{}, fmt.Errorf("%w: %d values", errEdgeAssertion, len(assertions))
	}
	v := h.edgeVerifier()
	if v == nil {
		return nil, time.Time{}, fmt.Errorf("%w: no trusted issuer", errEdgeAssertion)
	}
	token, err := v.verifier.Verify(ctx, assertions[0])
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: %v", errEdgeAssertion, err)
	}
	// go-oidc accepts a token at its exp second; RFC 7519 4.1.4 does not.
	if !time.Now().Before(token.Expiry) {
		return nil, time.Time{}, fmt.Errorf("%w: expired", errEdgeAssertion)
	}
	audience := h.network.EdgeIdentityAudience()
	if len(token.Audience) != 1 || token.Audience[0] != audience {
		return nil, time.Time{}, fmt.Errorf("%w: audience %q is not %q alone", errEdgeAssertion, token.Audience, audience)
	}
	user, err := h.auth.EnsureExternalUser(ctx, token.Issuer, token.Subject)
	return user, token.Expiry, err
}

// edgeVerifier is the MCP server's trusted-issuer check, which the managed
// MCP routes set up on the routed handler (RegisterManagedMCPRoutes).
func (h *Handler) edgeVerifier() *mcpExternalVerifier {
	if h.ownedMailbox != nil {
		return h.ownedMailbox.mcpExternal
	}
	return h.mcpExternal
}

func refuseEdgeRequest(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("edge identity: refused %s %s: %v", r.Method, r.URL.Path, err)
	httpguard.SetSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errEdgeAssertion), errors.Is(err, auth.ErrExternalSubject), errors.Is(err, auth.ErrUserNotActive):
		status = http.StatusUnauthorized
	case errors.Is(err, auth.ErrAuthenticationPolicyNotSatisfied):
		status = http.StatusForbidden
	}
	http.Error(w, http.StatusText(status), status)
}
