package views

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Google refuses to be framed, and Gofer runs in the cockpit's frame, so
// every control that sends the person to Google's consent opens a tab of its
// own and asks to land on the page that closes it. Outlook and IMAP stay in
// the frame.

var authorizeForm = regexp.MustCompile(`(?s)<form[^>]*action="/api/accounts/oauth2/authorize"[^>]*>.*?</form>`)

func renderedForms(t *testing.T, component templ.Component) []string {
	t.Helper()
	var out bytes.Buffer
	if err := component.Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	return authorizeForm.FindAllString(out.String(), -1)
}

func opensTab(form string) bool {
	open, _, _ := strings.Cut(form, ">")
	return strings.Contains(open, `target="_blank"`) && strings.Contains(form, `name="oauth_tab" value="1"`)
}

func TestGmailControlsOpenNewTab(t *testing.T) {
	gmail := models.Account{ID: "gmail-1", Provider: "gmail", Email: "alex@example.com", Name: "Alex", ReconnectNeeds: []string{reconnectSignIn}}
	outlook := models.Account{ID: "outlook-1", Provider: "outlook", Email: "alex@example.net", Name: "Alex", ReconnectNeeds: []string{reconnectSignIn}}
	for name, component := range map[string]templ.Component{
		"#gmail-form":                GmailAccountDialog(),
		"Gmail reauth form":          GmailReauthForm(gmail),
		"Gmail reconnect button":     AccountReconnectButton(gmail),
		"GoogleCalendarManageAccess": GoogleCalendarManageAccess(models.EditAccountData{EmailAddress: gmail.Email}),
		"mail access grant":          GmailMailAccessButton(gmail.ID, gmail.Email, "", "/settings/operations"),
	} {
		forms := renderedForms(t, component)
		if len(forms) != 1 || !opensTab(forms[0]) {
			t.Errorf("%s: %d forms, opening a tab: %v", name, len(forms), len(forms) == 1 && opensTab(forms[0]))
		}
	}
	if forms := renderedForms(t, AccountReconnectButton(outlook)); len(forms) != 1 || strings.Contains(forms[0], "_blank") || strings.Contains(forms[0], "oauth_tab") {
		t.Errorf("Outlook's reconnect leaves the frame: %v", forms)
	}
}

// The forms Gofer's scripts build for Google open a tab too, and only for
// Google.
func TestGmailScriptFormsOpenNewTab(t *testing.T) {
	for file, sites := range map[string][]string{
		"../../assets/js/app.js":           {"function offerFullCalendarAccess(", "function showEmailBodyError("},
		"../../assets/js/settings-page.js": {"function setupMailDiscoveryOAuthSubmit("},
	} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, site := range sites {
			start := strings.Index(string(source), site)
			if start < 0 {
				t.Fatalf("%s: %s is gone", file, site)
			}
			body := string(source[start:])
			if end := strings.Index(body[1:], "\nfunction "); end > 0 {
				body = body[:end+1]
			}
			if !strings.Contains(body, "openGoogleConsentInTab(") {
				t.Errorf("%s: %s does not open Google's consent in a tab", file, site)
			}
			// submit() fires no submit event, which is how the page learns
			// that the person started a sign-in (oauth-tab.js).
			if strings.Contains(strings.ToLower(body), "form.submit()") {
				t.Errorf("%s: %s submits without a submit event", file, site)
			}
		}
	}
}
