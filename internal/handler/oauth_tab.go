package handler

import (
	"net/http"
	"net/url"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Google refuses to be framed, so a Google sign-in started from Gofer in a
// frame runs in a tab of its own (assets/js/oauth-tab.js). Its form says so
// with oauth_tab=1, and the sign-in then ends on a landing that hands the
// page the frame should show to the frame, and closes the tab.

const oauthTabLandingPath = "/settings/accounts"

func oauthTabFlag(value string) string {
	if value == "1" {
		return "1"
	}
	return ""
}

// oauthTabLocation is where a sign-in started from form ends: location for
// one that ran where it started, the landing for one that ran in a tab.
func oauthTabLocation(form map[string]string, location string) string {
	if form["oauth_tab"] != "1" {
		return location
	}
	return oauthTabLandingPath + "?" + url.Values{"oauth_tab": {"1"}, "return": {location}}.Encode()
}

// serveOAuthTabLanding serves the page the tab lands on, when the accounts
// page is asked for as that landing. A return that is not a path of Gofer's
// own sends the frame to the accounts list instead.
func (h *Handler) serveOAuthTabLanding(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Query().Get("oauth_tab") != "1" {
		return false
	}
	back := accountOAuthReturnPath(r.URL.Query().Get("return"))
	if back == "" {
		back = oauthTabLandingPath
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	page, _ := url.Parse(back)
	failed := page != nil && page.Query().Get("error") != ""
	if err := views.OAuthTabLanding(back, failed).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
	return true
}
