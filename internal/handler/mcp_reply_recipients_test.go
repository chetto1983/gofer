package handler

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestMCPReplyRecipientsCheck(t *testing.T) {
	own := map[string]bool{"owner@example.com": true, "support@example.com": true}
	person := func(name, email string) models.Contact { return models.Contact{Name: name, Email: email} }
	fromAlex := &models.Email{From: person("Alex Field", "alex@example.net"),
		To: []models.Contact{person("", "Owner@Example.com"), person("Casey", "casey@example.net")},
		CC: []models.Contact{person("", "support@example.com"), person("Dana", "dana@example.net")}}
	sentByOwner := &models.Email{From: person("", "owner@example.com"),
		To: []models.Contact{person("Blake", "blake@example.net"), person("", "support@example.com")},
		CC: []models.Contact{person("", "dana@example.net")}}

	for _, tc := range []struct {
		name     string
		original *models.Email
		replyAll bool
		declared []string
		refused  string // a part of the refusal, or "" when accepted
	}{
		{"the sender", fromAlex, false, []string{"alex@example.net"}, ""},
		{"a name and another case", fromAlex, false, []string{"ALEX <Alex@EXAMPLE.net>"}, ""},
		{"the same address twice", fromAlex, false, []string{"alex@example.net", "Alex Field <ALEX@example.net>"}, ""},
		{"someone else", fromAlex, false, []string{"blake@example.net"}, "alex@example.net"},
		{"a recipient the reply does not reach", fromAlex, false, []string{"alex@example.net", "casey@example.net"}, "alex@example.net"},
		{"none", fromAlex, false, []string{}, "alex@example.net"},
		{"left out", fromAlex, false, nil, "alex@example.net"},
		{"not an address", fromAlex, false, []string{"alex"}, "not one address"},
		{"two addresses in one entry", fromAlex, false, []string{"alex@example.net, blake@example.net"}, "not one address"},
		{"everyone but the user", fromAlex, true, []string{"alex@example.net", "casey@example.net", "dana@example.net"}, ""},
		{"everyone, the user's own addresses too", fromAlex, true, []string{"alex@example.net", "casey@example.net", "dana@example.net", "owner@example.com", "Support <SUPPORT@example.com>"}, ""},
		{"everyone but one in Cc", fromAlex, true, []string{"alex@example.net", "casey@example.net"}, "dana@example.net"},
		{"everyone and a stranger", fromAlex, true, []string{"alex@example.net", "casey@example.net", "dana@example.net", "eve@example.org"}, "alex@example.net, casey@example.net, dana@example.net"},
		{"the user's own message goes to its To", sentByOwner, false, []string{"blake@example.net", "support@example.com"}, ""},
		{"the user's own message, not to its To", sentByOwner, false, []string{"owner@example.com"}, "blake@example.net, support@example.com"},
		{"the user's own message to all", sentByOwner, true, []string{"blake@example.net", "support@example.com", "dana@example.net"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to, cc := mcpReplyRecipients(tc.original, own, tc.replyAll)
			err := mcpCheckReplyRecipients(tc.declared, to, cc, own)
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("got %v, want a refusal naming %q", err, tc.refused)
			}
		})
	}
}

func TestMCPReplyRecipientsWorkedOut(t *testing.T) {
	own := map[string]bool{"owner@example.com": true}
	original := &models.Email{From: models.Contact{Name: "Alex Field", Email: "alex@example.net"},
		To: []models.Contact{{Email: "owner@example.com"}, {Email: "alex@example.net"}, {Name: "Casey", Email: "casey@example.net"}},
		CC: []models.Contact{{Email: "OWNER@example.com"}, {Email: "dana@example.net"}}}
	to, cc := mcpReplyRecipients(original, own, true)
	if strings.Join(to, "|") != `"Alex Field" <alex@example.net>|"Casey" <casey@example.net>` || strings.Join(cc, "|") != "dana@example.net" {
		t.Fatalf("to %q cc %q", to, cc)
	}
	to, cc = mcpReplyRecipients(original, own, false)
	if strings.Join(to, "|") != `"Alex Field" <alex@example.net>` || cc != nil {
		t.Fatalf("to %q cc %q", to, cc)
	}
}

func TestMCPReplyRecipientsUnreadableOriginal(t *testing.T) {
	if err := mcpCheckReplyRecipients([]string{"alex@example.net"}, []string{""}, nil, nil); err == nil {
		t.Fatal("accepted a reply with no address to go to")
	}
	if err := mcpCheckReplyRecipients([]string{"alex@example.net"}, []string{"<<<"}, nil, nil); err == nil {
		t.Fatal("accepted a reply whose addresses can't be read")
	}
}
