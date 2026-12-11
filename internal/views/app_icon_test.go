package views

import (
	"bytes"
	"context"
	"regexp"
	"testing"
)

// Browsers fetch a web app manifest without cookies unless its link asks for
// them. Behind a proxy that signs people in, such as an access gateway in
// front of the site Gofer shares, that fetch is sent to sign in and the app
// can't be installed.
func TestAppIconFetchesTheManifestWithCredentials(t *testing.T) {
	var out bytes.Buffer
	if err := AppIcon().Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`<link rel="manifest"[^>]*>`).FindString(out.String())
	if !regexp.MustCompile(`\scrossorigin="use-credentials"`).MatchString(link) {
		t.Fatalf("manifest link %q does not ask for credentials", link)
	}
}
