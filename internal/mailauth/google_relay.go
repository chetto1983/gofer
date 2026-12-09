package mailauth

import (
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
)

// A Google relay is a fixed page, registered as the Google client's only
// redirect URI, that forwards the browser to the install named in state.
// Google refuses a LAN address as a redirect URI, so an install reached by
// one connects Gmail through a relay. The relay contract is
// <nonce>.<base64url(callback URL)> in state, with Google's query string
// forwarded untouched; the install, not the relay, checks the nonce.

const googleRelaySetting = "GOOGLE_OAUTH_RELAY_URL"

// parseGoogleRelayURL accepts only an https page with no credentials, query
// or fragment, since Google matches the redirect URI byte for byte and the
// code travels through it.
func parseGoogleRelayURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(raw, "?#") {
		return "", errors.New("the Google relay must be an https URL with no credentials, query or fragment")
	}
	return raw, nil
}

// GoogleRedirectURL is the redirect URI the Google client registers: the
// relay when one is set, else Gofer's own callback.
func (c *Config) GoogleRedirectURL() string {
	if c.GoogleRelayURL != "" {
		return c.GoogleRelayURL
	}
	return c.BaseURL + GoogleMailboxCallbackPath
}

// googleState is the state Google carries back. Through a relay it names,
// after the nonce, Gofer's own callback under publicURL, the address the
// sign-in started from.
func (c *Config) googleState(nonce, publicURL string) string {
	if c.GoogleRelayURL == "" {
		return nonce
	}
	return nonce + "." + base64.RawURLEncoding.EncodeToString([]byte(publicURL+GoogleMailboxCallbackPath))
}

// flowNonce is the part of a returned state that names the flow: a relayed
// state's callback is only the relay's routing.
func flowNonce(state string) string {
	nonce, _, _ := strings.Cut(strings.TrimSpace(state), ".")
	return nonce
}
