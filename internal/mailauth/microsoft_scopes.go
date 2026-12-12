package mailauth

import (
	"slices"
	"strings"
)

// microsoftOfflineScope asks Microsoft to renew the refresh token.
const microsoftOfflineScope = "offline_access"

// renewingScopes are what a refresh for scopes asks Microsoft for. A new
// refresh token comes back only when offline_access is asked (measured on a
// personal account, 2026-12-12), and one that is never replaced stops
// working, mostly 90 days after the sign-in:
// https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens
// Every grant with a refresh token has the scope, since without it the
// sign-in would have returned none. It isn't a permission an access token
// carries, so nothing compares it with an answer's scopes.
func renewingScopes(scopes []string) []string {
	return append(slices.Clone(scopes), microsoftOfflineScope)
}

// scopesWithinGrant are the Graph scopes a refresh of record for scopes asks
// for. Microsoft refuses the whole refresh when it names one scope the
// person never allowed (measured on a personal account, 2026-12-12), so the
// mailbox settings are left out for a grant known to have mail access
// without them. A grant with no mail scope recorded is asked for everything,
// since nothing says what it lacks.
func scopesWithinGrant(record userCredentialRecord, scopes []string) []string {
	if !ownedGraphHasScopes(record.grantedScopes, microsoftGraphMailScope) || ownedGraphHasScopes(record.grantedScopes, microsoftGraphMailboxSettingsScope) {
		return scopes
	}
	return slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return scope == microsoftGraphMailboxSettingsScope })
}

// wideGraphKey is the ownedScopeKey of the Graph permission that covers
// key's too: X.ReadWrite for X.Read, else "".
func wideGraphKey(key string) string {
	if strings.HasPrefix(key, "https://graph.microsoft.com/") && strings.HasSuffix(key, ".read") {
		return key + "write"
	}
	return ""
}
