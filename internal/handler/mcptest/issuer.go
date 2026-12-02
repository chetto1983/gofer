// Package mcptest has a token issuer for tests in other packages, which the
// MCP server can trust in managed mode, as it trusts a service that hosts
// Gofer for its users.
package mcptest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Scope is the scope a trusted issuer's token holds to use the MCP server.
const Scope = "mcp:tools"

// Issuer signs tokens with an Ed25519 key it publishes as a JWKS.
type Issuer struct {
	// Issuer is the tokens' iss claim.
	Issuer string
	// JWKSURL serves the signing key.
	JWKSURL string
	// Key and KID sign the tokens.
	Key ed25519.PrivateKey
	KID string
}

// NewIssuer starts an issuer whose tokens say iss, serving its key until the
// test ends.
func NewIssuer(t testing.TB, iss string) *Issuer {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &Issuer{Issuer: iss, Key: private, KID: "test-key"}
	jwks, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": issuer.KID,
		"x": base64.RawURLEncoding.EncodeToString(public),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)
	issuer.JWKSURL = srv.URL + "/oauth/jwks"
	return issuer
}

// Claims are a valid token's claims for subject and audience, for five
// minutes.
func (i *Issuer) Claims(subject, audience string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": i.Issuer, "sub": subject, "aud": audience, "scope": Scope,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	}
}

// Sign signs claims with the issuer's key.
func (i *Issuer) Sign(t testing.TB, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = i.KID
	raw, err := token.SignedString(i.Key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Token is a valid token for subject, naming audience.
func (i *Issuer) Token(t testing.TB, subject, audience string) string {
	t.Helper()
	return i.Sign(t, i.Claims(subject, audience))
}
