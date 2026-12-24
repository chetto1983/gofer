package handler

import "testing"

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
func TestMCPNamesList(t *testing.T) {
	got := mcpNamesList([]string{"a, b", "In\u200bvoice \U000e0061 <1>\x07"})
	if want := `["a, b","In\u200bvoice \udb40\udc61 <1>\u0007"]`; got != want {
		t.Errorf("mcpNamesList = %s, want %s", got, want)
	}
}
