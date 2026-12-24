package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// Some calls name what they act on beside its ID, such as the subject of a
// message to delete: a person asked before the call sees the call, and an ID
// tells them nothing. Gofer compares each name with the real one and refuses
// the call when they differ.

// mcpOneSpacing trims a name and makes each run of white space one space:
// mail folds long subjects over lines, and clients show them on one.
func mcpOneSpacing(name string) string { return strings.Join(strings.Fields(name), " ") }

// mcpSameName reports whether given names real. Letter case counts, and so
// does a character that shows as nothing.
func mcpSameName(given, real string) bool { return mcpOneSpacing(given) == mcpOneSpacing(real) }

// mcpSameAddress is mcpSameName for an email address, whose letter case does
// not count, as recipients are compared (mcpMatchRecipients).
func mcpSameAddress(given, real string) bool { return mcpBareAddress(given) == mcpBareAddress(real) }

// mcpShownSubject names a message by its saved subject. One without a subject
// is i18n.NoSubject, however its provider's sync saved that.
func mcpShownSubject(stored string) string {
	if subject := mcpOneSpacing(stored); subject != "" {
		return subject
	}
	return i18n.NoSubject
}

// mcpQuotedName writes a name for a refusal as a JSON string, to be copied into
// the next call. Characters that show as nothing, or only change how the one
// before them looks, are escaped, or the client could not tell why its value
// was refused.
func mcpQuotedName(name string) string {
	var quoted bytes.Buffer
	enc := json.NewEncoder(&quoted)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(name) // a string always encodes
	var b strings.Builder
	for _, r := range strings.TrimSpace(quoted.String()) {
		if !unicode.In(r, unicode.Cf, unicode.Variation_Selector) {
			b.WriteRune(r)
			continue
		}
		for _, unit := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&b, `\u%04x`, unit)
		}
	}
	return b.String()
}
