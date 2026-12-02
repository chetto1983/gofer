package handler

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// verify checks raw with the managed MCP server's trusted-issuer check.
func (f *managedMCPFixture) verify(t *testing.T, raw string) (*auth.TokenInfo, error) {
	t.Helper()
	return f.h.ownedMailbox.verifyExternalMCPToken(t.Context(), raw, nil)
}

func TestExternalMCPTokenAudiences(t *testing.T) {
	f := newManagedMCPFixture(t, "http://127.0.0.1:8097/mcp", "http://aura-gofer:8090/mcp")
	for _, audience := range []string{
		"http://127.0.0.1:8097/mcp", "http://127.0.0.1:8097/mcp/",
		"http://aura-gofer:8090/mcp", "http://aura-gofer:8090/mcp/",
	} {
		info, err := f.verify(t, f.issuer.token(t, managedMCPAlex, audience))
		if err != nil || info.UserID != managedMCPAlex {
			t.Errorf("audience %q = %+v, %v", audience, info, err)
		}
	}
	for _, audience := range []string{"http://evil.example/mcp", "http://aura-gofer:8090/", "http://aura-gofer:8090/mcp/x", ""} {
		if info, err := f.verify(t, f.issuer.token(t, managedMCPSam, audience)); !errors.Is(err, auth.ErrInvalidToken) || info != nil {
			t.Errorf("audience %q = %+v, %v; want ErrInvalidToken", audience, info, err)
		}
	}
	if users, _ := f.userCount(t); users != 1 {
		t.Fatalf("%d users, want only Alex", users)
	}
}

func TestExternalMCPTokenGrantsEveryToolToItsSubject(t *testing.T) {
	f := newManagedMCPFixture(t)
	info, err := f.verify(t, f.issuer.token(t, managedMCPAlex, "http://127.0.0.1:8097/mcp"))
	if err != nil {
		t.Fatal(err)
	}
	if info.UserID != managedMCPAlex || len(info.Scopes) != len(MCPScopes) || info.Expiration.Before(time.Now()) {
		t.Fatalf("token info = %+v", info)
	}
	// No mailbox list: the token reaches every mailbox of its user.
	if _, limited := info.Extra["mailboxes"]; limited || info.Extra["issuer"] != managedMCPIssuer {
		t.Fatalf("token extra = %+v", info.Extra)
	}
}

func TestExternalMCPTokenRefusals(t *testing.T) {
	f := newManagedMCPFixture(t)
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const audience = "http://aura-gofer:8090/mcp"
	mutated := func(change func(jwt.MapClaims)) jwt.MapClaims {
		claims := f.issuer.claims(managedMCPAlex, audience)
		change(claims)
		return claims
	}
	signWith := func(method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
		token := jwt.NewWithClaims(method, claims)
		token.Header["kid"] = f.issuer.kid
		raw, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	valid := f.issuer.claims(managedMCPAlex, audience)
	for name, raw := range map[string]string{
		"expired":         f.issuer.sign(t, mutated(func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() })),
		"no expiry":       f.issuer.sign(t, mutated(func(c jwt.MapClaims) { delete(c, "exp") })),
		"other issuer":    f.issuer.sign(t, mutated(func(c jwt.MapClaims) { c["iss"] = "https://other.example" })),
		"no audience":     f.issuer.sign(t, mutated(func(c jwt.MapClaims) { delete(c, "aud") })),
		"no scope":        f.issuer.sign(t, mutated(func(c jwt.MapClaims) { delete(c, "scope") })),
		"other scope":     f.issuer.sign(t, mutated(func(c jwt.MapClaims) { c["scope"] = "openid mcp:tools.read" })),
		"subject no UUID": f.issuer.sign(t, mutated(func(c jwt.MapClaims) { c["sub"] = "alex" })),
		"no subject":      f.issuer.sign(t, mutated(func(c jwt.MapClaims) { delete(c, "sub") })),
		"other key":       signWith(jwt.SigningMethodEdDSA, otherKey, valid),
		"HS256":           signWith(jwt.SigningMethodHS256, []byte("0123456789abcdef0123456789abcdef"), valid),
		"alg none":        signWith(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid),
		"garbage":         "a.b.c",
	} {
		if info, err := f.verify(t, raw); !errors.Is(err, auth.ErrInvalidToken) || info != nil {
			t.Errorf("%s = %+v, %v; want ErrInvalidToken", name, info, err)
		}
		if status := f.postMCP(t, raw); status != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, status)
		}
	}
	if users, identities := f.userCount(t); users != 0 || identities != 0 {
		t.Fatalf("%d users and %d identities created", users, identities)
	}
	// The valid claims themselves pass, so each refusal above is its change.
	if _, err := f.verify(t, f.issuer.sign(t, valid)); err != nil {
		t.Fatal(err)
	}
}

func TestExternalMCPTokenRefusesInactiveUser(t *testing.T) {
	for name, update := range map[string]string{
		"disabled":         `UPDATE users SET status = 'disabled' WHERE id = ?`,
		"deletion pending": `UPDATE users SET status = 'disabled', deletion_pending = 1 WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newManagedMCPFixture(t)
			token := f.issuer.token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")
			if _, err := f.verify(t, token); err != nil {
				t.Fatal(err)
			}
			if _, err := f.system.Write().Exec(update, managedMCPAlex); err != nil {
				t.Fatal(err)
			}
			if info, err := f.verify(t, token); !errors.Is(err, auth.ErrInvalidToken) || info != nil {
				t.Fatalf("inactive user = %+v, %v; want ErrInvalidToken", info, err)
			}
			if status := f.postMCP(t, token); status != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", status)
			}
			if users, identities := f.userCount(t); users != 1 || identities != 1 {
				t.Fatalf("%d users and %d identities, want one of each", users, identities)
			}
		})
	}
}

// Two first calls of a new user at once (eight here) make one user, and
// each is answered.
func TestExternalMCPTokenConcurrentFirstCalls(t *testing.T) {
	f := newManagedMCPFixture(t)
	token := f.issuer.token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")
	const calls = 8
	statuses := make([]int, calls)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range calls {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			statuses[i] = f.postMCP(t, token)
		}()
	}
	start.Done()
	done.Wait()
	for i, status := range statuses {
		if status != http.StatusOK {
			t.Errorf("call %d: status %d, want 200", i, status)
		}
	}
	if users, identities := f.userCount(t); users != 1 || identities != 1 {
		t.Fatalf("%d users and %d identities, want one of each", users, identities)
	}
}

func TestMCPExternalIssuerFromEnv(t *testing.T) {
	set := func(issuer, jwks, audiences string) {
		t.Setenv("GOFER_MCP_ISSUER", issuer)
		t.Setenv("GOFER_MCP_JWKS_URL", jwks)
		t.Setenv("GOFER_MCP_AUDIENCES", audiences)
	}
	set("", "http://aura:9080/oauth/jwks", "http://aura-gofer:8090/mcp")
	if got, err := MCPExternalIssuerFromEnv(); got != nil || err != nil {
		t.Fatalf("unset issuer = %+v, %v", got, err)
	}
	set(managedMCPIssuer, "http://aura:9080/oauth/jwks", " http://127.0.0.1:8097/mcp, ,http://aura-gofer:8090/mcp/,")
	got, err := MCPExternalIssuerFromEnv()
	if err != nil || got.Issuer != managedMCPIssuer || got.JWKSURL != "http://aura:9080/oauth/jwks" ||
		len(got.Audiences) != 2 || got.Audiences[0] != "http://127.0.0.1:8097/mcp" || got.Audiences[1] != "http://aura-gofer:8090/mcp/" {
		t.Fatalf("issuer = %+v, %v", got, err)
	}
	for name, env := range map[string][3]string{
		"no JWKS":           {managedMCPIssuer, "", "http://aura-gofer:8090/mcp"},
		"relative JWKS":     {managedMCPIssuer, "/oauth/jwks", "http://aura-gofer:8090/mcp"},
		"no audiences":      {managedMCPIssuer, "http://aura:9080/oauth/jwks", " , "},
		"relative audience": {managedMCPIssuer, "http://aura:9080/oauth/jwks", "/mcp"},
		"issuer not a URL":  {"aura", "http://aura:9080/oauth/jwks", "http://aura-gofer:8090/mcp"},
	} {
		set(env[0], env[1], env[2])
		if got, err := MCPExternalIssuerFromEnv(); err == nil || got != nil {
			t.Errorf("%s = %+v, %v; want an error", name, got, err)
		}
	}
}
