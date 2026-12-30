package handler

import (
	"fmt"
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

// A reply to or a forward of a message in an Outlook shared mailbox that is
// turned off is refused with that, whether or not the mailbox has a From
// identity: neither its address nor the personal one is told as the one to
// use. The person may still choose their own.
func TestMCPOutlookSharedMailboxOffIsSaidAtOnce(t *testing.T) {
	for _, identity := range []bool{false, true} {
		t.Run(fmt.Sprintf("identity=%v", identity), func(t *testing.T) {
			_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
			if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook' WHERE id='victim-account'`); err != nil {
				t.Fatal(err)
			}
			if !identity {
				result, err := db.Write().Exec(`DELETE FROM account_identities WHERE email='support@example.com'`)
				if err != nil {
					t.Fatal(err)
				}
				if n, _ := result.RowsAffected(); n != 1 {
					t.Fatalf("removed %d identities", n)
				}
			}
			answers := mcpAnswers(ticket, "customer@example.net", "Ticket")
			for tool, args := range answers {
				mcpRefuses(t, db, call, tool, mcpWith(args, "from", ""), []string{`leaves from "support@example.com"`}, []string{"turned off"})
			}
			if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
				t.Fatal(err)
			}
			for tool, args := range answers {
				for _, from := range []string{"", "alex@example.org", "support@example.com"} {
					mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{"shared mailbox support@example.com, which is turned off"}, []string{"leaves from", "from must be", "owner@example.com"})
				}
				if out, isErr, text := call(tool, mcpWith(args, "from", "owner@example.com")); isErr || out["from"] != "owner@example.com" {
					t.Errorf("%s from the person's own address: %v %s", tool, out["from"], text)
				}
			}
		})
	}
}
