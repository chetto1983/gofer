package mail

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// measuredScopeRefusal is Google's answer to a permanent delete made with the
// PIM's grant, measured on the lab VM 2026-12-11.
const measuredScopeRefusal = `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","errors":[{"message":"Insufficient Permission","domain":"global","reason":"insufficientPermissions"}],"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT","domain":"googleapis.com","metadata":{"method":"caribou.api.proto.MailboxService.BatchDeleteMessages","service":"gmail.googleapis.com"}}]}}`

const rateLimitRefusal = `{"error":{"code":403,"message":"User Rate Limit Exceeded","errors":[{"message":"User Rate Limit Exceeded","domain":"usageLimits","reason":"rateLimitExceeded"}],"status":"PERMISSION_DENIED"}}`

func TestGmailMailAccessFailureOnlyForScopeRefusal(t *testing.T) {
	scope := &providerAPIError{StatusCode: http.StatusForbidden, Body: measuredScopeRefusal}
	for _, c := range []struct {
		name     string
		provider string
		err      error
		want     bool
	}{
		{"measured scope refusal", "gmail", scope, true},
		{"wrapped as a refused batch", "gmail", fmt.Errorf("%w: %w", ErrBatchRefused, scope), true},
		{"rate limit 403", "gmail", &providerAPIError{StatusCode: http.StatusForbidden, Body: rateLimitRefusal}, false},
		{"the same body from Outlook", "outlook", scope, false},
		{"the same body with 401", "gmail", &providerAPIError{StatusCode: http.StatusUnauthorized, Body: measuredScopeRefusal}, false},
		{"another domain", "gmail", &providerAPIError{StatusCode: http.StatusForbidden, Body: strings.Replace(measuredScopeRefusal, `"domain":"googleapis.com"`, `"domain":"evil.test"`, 1)}, false},
		{"not JSON", "gmail", &providerAPIError{StatusCode: http.StatusForbidden, Body: "ACCESS_TOKEN_SCOPE_INSUFFICIENT"}, false},
		{"plain error naming the reason", "gmail", errors.New("provider api returned 403: " + measuredScopeRefusal), false},
		{"no error", "gmail", nil, false},
	} {
		if got := gmailNeedsMailAccess(c.provider, c.err); got != c.want {
			t.Errorf("%s: gmailNeedsMailAccess = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMutationFailureTextMarksOnlyMailAccess(t *testing.T) {
	scope := &providerAPIError{StatusCode: http.StatusForbidden, Body: measuredScopeRefusal}
	if text := mutationFailureText("gmail", scope); !strings.HasPrefix(text, models.GmailMailAccessError) || !strings.Contains(text, "ACCESS_TOKEN_SCOPE_INSUFFICIENT") {
		t.Fatalf("scope refusal recorded as %q", text)
	}
	limited := &providerAPIError{StatusCode: http.StatusForbidden, Body: rateLimitRefusal}
	if text := mutationFailureText("gmail", limited); text != limited.Error() {
		t.Fatalf("rate limit recorded as %q, want the provider's answer unchanged", text)
	}
}
