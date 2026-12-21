package themecolors

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// styleVariables are the custom properties a style file sets, for light and
// for dark: the blocks whose selector carries the dark class are dark.
func styleVariables(t *testing.T, file string) (light, dark map[string]bool) {
	t.Helper()
	data, err := os.ReadFile("../../assets/css/themes/" + file)
	if err != nil {
		t.Fatal(err)
	}
	light, dark = map[string]bool{}, map[string]bool{}
	data = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAll(data, nil)
	name := regexp.MustCompile(`(--[a-z-]+)\s*:`)
	for _, rule := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(string(data), -1) {
		selector := strings.TrimSpace(rule[1])
		inside := false
		for _, part := range strings.Split(selector, ",") {
			inside = inside || len(strings.Fields(part)) > 1 || strings.Contains(part, ">")
		}
		if inside {
			continue // a rule for something inside the page, not the palette
		}
		target := light
		if strings.Contains(selector, ".dark") {
			target = dark
		}
		for _, m := range name.FindAllStringSubmatch(rule[2], -1) {
			target[m[1]] = true
		}
	}
	return light, dark
}

// Aura wears the cockpit's look in light and dark, so it sets every color
// Classic sets in each mode, or a part of Gofer would show Classic's.
func TestAuraStyleCoversEveryToken(t *testing.T) {
	classicLight, classicDark := styleVariables(t, "classic.css")
	auraLight, auraDark := styleVariables(t, "aura.css")
	if len(classicLight) < 30 || len(classicDark) < 30 {
		t.Fatalf("classic.css read as %d light and %d dark colors", len(classicLight), len(classicDark))
	}
	for name := range classicLight {
		if !auraLight[name] {
			t.Errorf("aura.css does not set %s in light mode", name)
		}
	}
	for name := range classicDark {
		if !auraDark[name] {
			t.Errorf("aura.css does not set %s in dark mode", name)
		}
	}
}
