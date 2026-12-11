package mail

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// googleScopeRefusal is the ErrorInfo Google gives a request whose token
// lacks every scope the method accepts (google/api/error_reason.proto,
// ACCESS_TOKEN_SCOPE_INSUFFICIENT, HTTP 403).
const googleScopeRefusal = "ACCESS_TOKEN_SCOPE_INSUFFICIENT"

// gmailNeedsMailAccess reports whether Gmail refused a change only because
// the account's grant lacks a scope, as a delete for good does without
// https://mail.google.com/. Any other 403, such as a rate limit, is not.
func gmailNeedsMailAccess(provider string, err error) bool {
	var api *providerAPIError
	if provider != "gmail" || !errors.As(err, &api) || api.StatusCode != http.StatusForbidden {
		return false
	}
	var answer struct {
		Error struct {
			Details []struct {
				Reason string `json:"reason"`
				Domain string `json:"domain"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(api.Body), &answer) != nil {
		return false
	}
	for _, detail := range answer.Error.Details {
		if detail.Reason == googleScopeRefusal && detail.Domain == "googleapis.com" {
			return true
		}
	}
	return false
}

// mutationFailureText is what a failed queued change records: the provider's
// answer, marked when the person can fix it by granting mail access.
func mutationFailureText(provider string, err error) string {
	if gmailNeedsMailAccess(provider, err) {
		return models.GmailMailAccessError + err.Error()
	}
	return err.Error()
}
