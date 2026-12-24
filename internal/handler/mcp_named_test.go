package handler

import (
	"encoding/json"
	"testing"
)

func TestMCPNamedValues(t *testing.T) {
	for _, tc := range []struct {
		given, real   string
		name, address bool
	}{
		{"Receipts", "Receipts", true, true},
		{" Receipts\n", "Receipts", true, true},
		{"Old  receipts", "Old receipts", true, false},
		{"receipts", "Receipts", false, true},
		{"Receipt\u200bs", "Receipts", false, false},
		{"", "", true, true},
		{"", "Receipts", false, false},
		{"Alex@Example.com", "alex@example.com", false, true},
		{"alex@example.org", "alex@example.com", false, false},
	} {
		if got := mcpSameName(tc.given, tc.real); got != tc.name {
			t.Errorf("mcpSameName(%q, %q) = %v", tc.given, tc.real, got)
		}
		if got := mcpSameAddress(tc.given, tc.real); got != tc.address {
			t.Errorf("mcpSameAddress(%q, %q) = %v", tc.given, tc.real, got)
		}
	}
	for stored, want := range map[string]string{
		"": "(no subject)", " \t": "(no subject)", "(no subject)": "(no subject)", " Lunch\r\n on  Friday? ": "Lunch on Friday?",
	} {
		if got := mcpShownSubject(stored); got != want {
			t.Errorf("mcpShownSubject(%q) = %q, want %q", stored, got, want)
		}
	}
}

// A character that shows as nothing is spelled out, or a client could not
// tell why its value was refused; what comes back is still JSON.
func TestMCPQuotedName(t *testing.T) {
	for name, want := range map[string]string{
		`Offer, "revised" <1>`:                     `"Offer, \"revised\" <1>"`,
		"In\u200bvoice \U000e0061\x07":             `"In\u200bvoice \udb40\udc61\u0007"`,
		"Love \u2764\ufe0f and \u2764\ufe0e":       `"Love ❤\ufe0f and ❤\ufe0e"`,
		"\u845b\U000e0100":                         `"葛\udb40\udd00"`,
		"\ufe00\ufe0f\U000e01ef\U0001f600 a\u0301": `"\ufe00\ufe0f\udb40\uddef😀 á"`,
	} {
		got := mcpQuotedName(name)
		var back string
		if err := json.Unmarshal([]byte(got), &back); err != nil || back != name || got != want {
			t.Errorf("mcpQuotedName(%q) = %s, want %s (reads back %q, %v)", name, got, want, back, err)
		}
	}
}
