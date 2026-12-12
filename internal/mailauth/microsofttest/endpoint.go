// Package microsofttest has Microsoft's token endpoint for tests in other
// packages, answering as it was measured to for a personal account: it
// refuses a whole refresh that names one scope outside the grant, returns a
// refresh token only when offline_access is asked, and leaves a redeemed
// refresh token working.
package microsofttest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Graph is the prefix of Microsoft Graph's scopes.
const Graph = "https://graph.microsoft.com/"

// PersonalTenant is the tid of every personal Microsoft account.
const PersonalTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// RefusalDetail is in the description of every refusal, for tests that look
// for it where nothing of Microsoft's answer may go.
const RefusalDetail = "microsoft-refusal-detail"

// Grant is what a refresh token stands for.
type Grant struct {
	// Client is the client the grant was issued to; no other redeems it.
	Client string
	// Scopes are the resource scopes the person allowed.
	Scopes []string
	// Claims are the id_token's, beside aud and exp. An answer has no
	// id_token without them.
	Claims map[string]any
}

// Request is one token request, with the tenant its URL named.
type Request struct {
	Tenant, Client, RefreshToken string
	Scopes                       []string
}

// Endpoint serves /{tenant}/oauth2/v2.0/token for the refresh tokens Issue
// gives it.
type Endpoint struct {
	// ShortScopes answers with bare scope names in another order and case:
	// Microsoft's exact form was not recorded.
	ShortScopes bool

	mu       sync.Mutex
	grants   map[string]Grant
	requests []Request
	access   map[string][]string
	failing  int
}

// Issue makes refreshToken stand for grant.
func (e *Endpoint) Issue(refreshToken string, grant Grant) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.grants == nil {
		e.grants = map[string]Grant{}
	}
	e.grants[refreshToken] = grant
}

// Revoke makes every refresh token so far stand for nothing.
func (e *Endpoint) Revoke() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.grants = nil
}

// Fail answers every request with status, until it is called with 0.
func (e *Endpoint) Fail(status int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failing = status
}

// Requests are the token requests so far.
func (e *Endpoint) Requests() []Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.requests)
}

// Allows reports whether an access token the endpoint gave has scope, a
// Graph permission such as Mail.ReadWrite.
func (e *Endpoint) Allows(accessToken, scope string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Contains(e.access[accessToken], Graph+scope)
}

func (e *Endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	refuse := func(code, description string) {
		answer(http.StatusBadRequest, map[string]any{"error": code, "error_description": description + " " + RefusalDetail})
	}
	tenant, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if err := r.ParseForm(); err != nil || rest != "oauth2/v2.0/token" || r.PostForm.Get("grant_type") != "refresh_token" {
		refuse("invalid_request", "AADSTS900144: malformed request.")
		return
	}
	request := Request{Tenant: tenant, Client: r.PostForm.Get("client_id"), RefreshToken: r.PostForm.Get("refresh_token"), Scopes: strings.Fields(r.PostForm.Get("scope"))}
	e.requests = append(e.requests, request)
	if e.failing != 0 {
		answer(e.failing, map[string]any{"error": "temporarily_unavailable"})
		return
	}
	grant, known := e.grants[request.RefreshToken]
	if !known || grant.Client != request.Client {
		refuse("invalid_grant", "AADSTS700082: The refresh token is not valid for this client.")
		return
	}
	var resource []string
	for _, scope := range request.Scopes {
		if slices.Contains([]string{"openid", "profile", "offline_access"}, scope) {
			continue
		}
		if !slices.Contains(grant.Scopes, scope) {
			refuse("invalid_grant", "AADSTS70000: The request was denied because one or more scopes requested are unauthorized or expired.")
			return
		}
		resource = append(resource, scope)
	}
	serial := len(e.requests)
	access := fmt.Sprintf("ms-access-%d", serial)
	if e.access == nil {
		e.access = map[string][]string{}
	}
	e.access[access] = resource
	named := slices.Clone(resource)
	if e.ShortScopes {
		slices.Reverse(named)
		for i, scope := range named {
			named[i] = strings.ToLower(strings.TrimPrefix(scope, Graph))
		}
	}
	body := map[string]any{"token_type": "Bearer", "scope": strings.Join(named, " "), "expires_in": 3600, "access_token": access}
	if slices.Contains(request.Scopes, "offline_access") {
		renewed := fmt.Sprintf("ms-refresh-%d", serial)
		e.grants[renewed] = grant
		body["refresh_token"] = renewed
	}
	if slices.Contains(request.Scopes, "openid") && grant.Claims != nil {
		claims := map[string]any{"aud": grant.Client, "exp": time.Now().Add(time.Hour).Unix()}
		for name, value := range grant.Claims {
			claims[name] = value
		}
		payload, _ := json.Marshal(claims)
		body["id_token"] = "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
	}
	answer(http.StatusOK, body)
}
