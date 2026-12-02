package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// In managed mode the MCP server can trust the access tokens of another
// service that already knows the people using it, such as an assistant
// that hosts Gofer for them. Its tokens are JWTs signed with EdDSA; the
// token's subject, a UUID, is the Gofer user, created the first time it
// calls. Gofer does not issue these tokens and holds no secret for them.

// mcpExternalScope is the scope a trusted issuer's token must hold to use
// the MCP server. It grants every tool, as the issuer decides who may call.
const mcpExternalScope = "mcp:tools"

// MCPExternalIssuer is a token issuer the MCP server trusts in managed mode.
type MCPExternalIssuer struct {
	// Issuer is the tokens' iss claim, exactly.
	Issuer string
	// JWKSURL is where the issuer publishes its signing keys.
	JWKSURL string
	// Audiences are the addresses of Gofer's MCP server the issuer's
	// tokens may name in aud; a token must name one of them.
	Audiences []string
}

// MCPExternalIssuerFromEnv reads the trusted issuer from GOFER_MCP_ISSUER,
// GOFER_MCP_JWKS_URL and GOFER_MCP_AUDIENCES (comma-separated). It is nil,
// with no error, when GOFER_MCP_ISSUER is unset; with the issuer set, the
// other two are required.
func MCPExternalIssuerFromEnv() (*MCPExternalIssuer, error) {
	issuer := strings.TrimSpace(os.Getenv("GOFER_MCP_ISSUER"))
	if issuer == "" {
		return nil, nil
	}
	out := &MCPExternalIssuer{Issuer: issuer, JWKSURL: strings.TrimSpace(os.Getenv("GOFER_MCP_JWKS_URL"))}
	if !absoluteHTTPURL(out.Issuer) {
		return nil, errors.New("GOFER_MCP_ISSUER must be an http or https address")
	}
	if !absoluteHTTPURL(out.JWKSURL) {
		return nil, errors.New("GOFER_MCP_JWKS_URL must be set to an http or https address when GOFER_MCP_ISSUER is set")
	}
	for _, audience := range strings.Split(os.Getenv("GOFER_MCP_AUDIENCES"), ",") {
		audience = strings.TrimSpace(audience)
		if audience == "" {
			continue
		}
		if !absoluteHTTPURL(audience) {
			return nil, fmt.Errorf("GOFER_MCP_AUDIENCES: %q is not an http or https address", audience)
		}
		out.Audiences = append(out.Audiences, audience)
	}
	if len(out.Audiences) == 0 {
		return nil, errors.New("GOFER_MCP_AUDIENCES must list the MCP server's addresses when GOFER_MCP_ISSUER is set")
	}
	return out, nil
}

func absoluteHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// mcpExternalVerifier checks a trusted issuer's tokens.
type mcpExternalVerifier struct {
	issuer    string
	audiences []string
	verifier  *oidc.IDTokenVerifier
}

// newMCPExternalVerifier builds the verifier once. ctx bounds the key
// set's fetches, so it lives as long as the server. The keys are fetched
// on the first token, and again when a token names a key not yet seen, so
// Gofer starts before the issuer does and follows its key changes.
func newMCPExternalVerifier(ctx context.Context, issuer *MCPExternalIssuer) *mcpExternalVerifier {
	return &mcpExternalVerifier{
		issuer:    issuer.Issuer,
		audiences: issuer.Audiences,
		// The audience is an MCP resource, not an OAuth client ID, so it is
		// checked below with the MCP SDK's resource matching.
		verifier: oidc.NewVerifier(issuer.Issuer, oidc.NewRemoteKeySet(ctx, issuer.JWKSURL),
			&oidc.Config{SkipClientIDCheck: true, SupportedSigningAlgs: []string{oidc.EdDSA}}),
	}
}

func (v *mcpExternalVerifier) allowsAudience(claims []string) bool {
	for _, audience := range v.audiences {
		if oauthex.MatchesResource(claims, audience) {
			return true
		}
	}
	return false
}

// looksLikeJWT tells a JWT (three dot-separated parts) from Gofer's own
// tokens, which have no dots.
func looksLikeJWT(raw string) bool { return strings.Count(raw, ".") == 2 }

// verifyMCPBearer checks a bearer token for the MCP server: a JWT, when a
// trusted issuer is set, goes to that issuer's check, and anything else to
// Gofer's own tokens in personal and open mode. Managed mode makes no
// tokens of its own, and one left in the central database from before the
// switch to managed mode is refused.
func (h *Handler) verifyMCPBearer(ctx context.Context, raw string, r *http.Request) (*auth.TokenInfo, error) {
	if h.mcpExternal != nil && looksLikeJWT(raw) {
		return h.verifyExternalMCPToken(ctx, raw, r)
	}
	if h.userStorage != nil {
		return nil, auth.ErrInvalidToken
	}
	return h.verifyMCPToken(ctx, raw, r)
}

// verifyExternalMCPToken checks a trusted issuer's token: its signature,
// issuer, expiry, audience and scope, then finds or creates the Gofer user
// its subject names. Any failure is auth.ErrInvalidToken, a 401; the
// reason is only logged.
func (h *Handler) verifyExternalMCPToken(ctx context.Context, raw string, _ *http.Request) (*auth.TokenInfo, error) {
	v := h.mcpExternal
	if v == nil {
		return nil, auth.ErrInvalidToken
	}
	token, err := v.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, refuseExternalMCPToken(err)
	}
	if !v.allowsAudience(token.Audience) {
		return nil, refuseExternalMCPToken(fmt.Errorf("audience %q is not this server", token.Audience))
	}
	var claims struct {
		Scope string `json:"scope"`
	}
	if err := token.Claims(&claims); err != nil {
		return nil, refuseExternalMCPToken(err)
	}
	if !slices.Contains(strings.Fields(claims.Scope), mcpExternalScope) {
		return nil, refuseExternalMCPToken(fmt.Errorf("scope %q lacks %s", claims.Scope, mcpExternalScope))
	}
	user, err := h.auth.EnsureExternalUser(ctx, token.Issuer, token.Subject)
	if err != nil {
		return nil, refuseExternalMCPToken(fmt.Errorf("subject %q: %w", token.Subject, err))
	}
	return &auth.TokenInfo{
		UserID:     user.ID,
		Scopes:     MCPScopes,
		Expiration: token.Expiry,
		Extra:      map[string]any{"token_name": "aura", "issuer": token.Issuer},
	}, nil
}

func refuseExternalMCPToken(reason error) error {
	log.Printf("mcp: refused a token from the trusted issuer: %v", reason)
	return auth.ErrInvalidToken
}

// RegisterManagedMCPRoutes serves the MCP server in managed mode, on the
// per-user routes RegisterUserStorageRoutes mounted, for the tokens of
// issuer. With no issuer, the MCP server stays off, as before.
func (h *Handler) RegisterManagedMCPRoutes(ctx context.Context, mux *http.ServeMux, issuer *MCPExternalIssuer) error {
	routed := h.ownedMailbox
	if routed == nil {
		return errors.New("the managed MCP server needs the per-user routes")
	}
	if issuer != nil {
		routed.mcpExternal = newMCPExternalVerifier(ctx, issuer)
		routed.registerMCPResourceMetadata(mux, issuer.Issuer, []string{mcpExternalScope})
	}
	routed.registerMCPRoutes(mux)
	return nil
}
