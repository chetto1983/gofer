package views

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// basepath.js defines goferNav and goferPath, which Gofer's scripts use for
// every navigation, so it is the first script of every page, with or
// without a base path.
func TestI18nScriptsLoadsBasePathFirst(t *testing.T) {
	var out bytes.Buffer
	if err := I18nScripts().Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), `<script src="/assets/js/basepath.js`) {
		t.Fatalf("I18nScripts starts with %q", out.String())
	}
}

var headScriptPattern = regexp.MustCompile(`<script\b|@\w[\w.]*Script\w*\(\)|@I18nScripts\(\)`)

func TestEveryPageHeadLoadsI18nScriptsBeforeAnyScript(t *testing.T) {
	files, err := filepath.Glob("*.templ")
	if err != nil {
		t.Fatal(err)
	}
	heads := map[string]int{}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(source), "<head ") {
			t.Errorf("%s: a head with attributes escapes this check", file)
		}
		parts := strings.Split(string(source), "<head>")
		for _, head := range parts[1:] {
			heads[file]++
			head, _, _ = strings.Cut(head, "</head>")
			// A page without scripts, such as leaving_page.templ, needs none.
			if first := headScriptPattern.FindString(head); first != "" && first != "@I18nScripts()" {
				t.Errorf("%s: a page head's first script is %q, not @I18nScripts()", file, first)
			}
		}
	}
	// The full pages: the mail layout, sign-in, setup, the admin console and
	// the pages people reach from a link before signing in.
	for _, file := range []string{"layout.templ", "login.templ", "setup.templ", "personal_setup.templ", "admin_shell.templ",
		"admin_sign_in.templ", "calendar.templ", "enrollment_redemption.templ", "mcp_oauth.templ", "password_reset_request.templ"} {
		if heads[file] == 0 {
			t.Errorf("%s: no page head found", file)
		}
	}
}
