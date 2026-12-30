package handler

import (
	"testing"
)

// A catch-all address that is also the identity of a mailbox turned off is not
// one to tell a reply to use: the next call would be refused.
func TestMCPReplyDoesNotRecommendAnAddressTurnedOff(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	if err := db.SetChosenCatchAllDomainsGuarded(t.Context(), "owner", "victim-account", []string{"example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	message := mcpSaveMessage(t, db, "<to-support@example.net>", "alex@example.net", []string{"support@example.com"}, nil)
	for tool, args := range mcpAnswers(message, "alex@example.net", "Lunch on Friday?") {
		for _, from := range []string{"", "alex@example.org"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{`"owner@example.com"`, `"sales@example.com"`}, []string{"leaves from", `"support@example.com"`})
		}
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "support@example.com"), []string{"support@example.com is turned off", `"owner@example.com"`}, []string{"leaves from"})
		if _, isErr, text := call(tool, mcpWith(args, "from", "owner@example.com")); isErr {
			t.Errorf("%s from another address of the account: %s", tool, text)
		}
	}
}

// An address whose first identity is put aside is refused, so a refusal does
// not list it among those that can send, whatever a later identity says.
func TestMCPSendListsNoAddressItRefuses(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	mcpAddIdentity(t, db, "victim-account", "Support by hand", "support@example.com")
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "support@example.com"}),
		[]string{"support@example.com is turned off", `"owner@example.com"`}, []string{`"support@example.com"`})

	// Nor is a reply to it told to use it.
	message := mcpSaveMessage(t, db, "<to-support@example.net>", "alex@example.net", []string{"support@example.com"}, nil)
	for tool, args := range mcpAnswers(message, "alex@example.net", "Lunch on Friday?") {
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", ""), []string{`"owner@example.com"`}, []string{"leaves from", `"support@example.com"`})
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "support@example.com"), []string{"support@example.com is turned off", `"owner@example.com"`}, []string{"leaves from"})
	}
}

// A message in an Outlook shared mailbox that can't send any more is not one
// to answer from the personal account: that is never the address told to use,
// though the person may still choose it.
func TestMCPOutlookSharedReplyDoesNotRecommendThePersonalAddress(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook' WHERE id='victim-account'`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	for tool, args := range mcpAnswers(ticket, "customer@example.net", "Ticket") {
		for _, from := range []string{"", "alex@example.org"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{`"owner@example.com"`}, []string{"leaves from"})
		}
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "support@example.com"), []string{"support@example.com is turned off"}, []string{"leaves from"})
	}
}
