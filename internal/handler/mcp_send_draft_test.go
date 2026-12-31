package handler

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDraftRows is what the store holds of every message and send, which a
// refused send must leave as it was.
func mcpDraftRows(t *testing.T, db *storage.DB) string {
	t.Helper()
	var rows string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT
		(SELECT COALESCE(GROUP_CONCAT(line, '; '), '') FROM (SELECT m.id || ' ' || m.subject || ' ' || mfs.folder_id || ' ' || mfs.is_draft || ' ' || mfs.is_deleted AS line
			FROM messages m JOIN message_folder_state mfs ON mfs.message_id = m.id ORDER BY m.id, mfs.folder_id))
		|| ' sends ' || (SELECT COUNT(*) FROM outgoing_sends)`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// send_message names the draft whose place it takes: with a wrong or missing
// subject nothing is sent and the draft stays, and the right one, however it
// is spaced, sends.
func TestMCPSendNamesTheDraftItSends(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	to := []string{"alex@example.net"}
	for _, tc := range []struct {
		saved string
		draft mcpNamed
		wrong []string
	}{
		{"Plan for Monday", mcpName("draft", "Plan for Monday", " Plan  for\r\n Monday "), []string{" ", "(no subject)", "Dinner"}},
		{"Lunch\u200b", mcpName("draft", "Lunch\u200b", "Lunch\u200b "), []string{"Lunch"}},
		{"", mcpName("draft", "(no subject)", "(no  subject)"), []string{" "}},
	} {
		t.Run(tc.draft.real, func(t *testing.T) {
			draft, isErr, text := call("save_draft", map[string]any{"to": to, "subject": tc.saved, "body": "Noon?"})
			if isErr {
				t.Fatal(text)
			}
			// The message's own subject is another matter.
			args := map[string]any{"from": "owner@example.com", "to": to, "subject": "Dinner", "body": "Eight?", "draft_id": draft["draft_id"]}
			before := mcpDraftRows(t, db)
			refused := func(label string, args map[string]any, want string) {
				t.Helper()
				_, isErr, text := call("send_message", args)
				effect, message := mcpNotSentEffect(t, "send_message", text)
				if !isErr || effect != "none" || !strings.Contains(message, want) {
					t.Errorf("%s: %v %s, want %s", label, isErr, text, want)
				}
				if after := mcpDraftRows(t, db); after != before {
					t.Fatalf("%s: the store holds %s\nit held %s", label, after, before)
				}
			}
			real := "draft must be the draft's subject, which is " + mcpQuotedName(tc.draft.real)
			for _, wrong := range append(tc.draft.wrong, tc.wrong...) {
				if wrong != tc.draft.real {
					refused("draft="+wrong, mcpWith(args, "draft", wrong), real)
				}
			}
			refused("no draft", args, real)
			refused("a null draft", mcpWith(args, "draft", nil), "/properties/draft")
			refused("a wrong draft, later", mcpWith(mcpWith(args, "draft", "Other"), "send_at", "2126-12-01T10:00:00Z"), real)
			out, isErr, text := call("send_message", mcpWith(args, "draft", tc.draft.spaced))
			if isErr || out["send_id"] == nil {
				t.Fatalf("the right name: %s", text)
			}
		})
	}
}

// A draft whose subject changed after the client read it is not sent by the old
// one, and draft without a draft_id names nothing.
func TestMCPSendDraftNameIsTheOneSavedNow(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	to := []string{"alex@example.net"}
	draft, isErr, text := call("save_draft", map[string]any{"to": to, "subject": "Lunch", "body": "Noon?"})
	if isErr {
		t.Fatal(text)
	}
	if _, isErr, text := call("save_draft", map[string]any{"draft_id": draft["draft_id"], "to": to, "subject": "Dinner", "body": "Eight?"}); isErr {
		t.Fatal(text)
	}
	message := map[string]any{"from": "owner@example.com", "to": to, "subject": "Lunch", "body": "Noon?", "draft": "Lunch"}
	before := mcpDraftRows(t, db)
	for want, args := range map[string]map[string]any{
		`draft must be the draft's subject, which is "Dinner"`: mcpWith(message, "draft_id", draft["draft_id"]),
		"draft names the draft in draft_id: leave it out":      message,
		"no draft with that ID in the account":                 mcpWith(message, "draft_id", "<none@example.com>"),
	} {
		_, isErr, text := call("send_message", args)
		if effect, reason := mcpNotSentEffect(t, "send_message", text); !isErr || effect != "none" || !strings.Contains(reason, want) {
			t.Errorf("%v %s, want %s", isErr, text, want)
		}
	}
	if after := mcpDraftRows(t, db); after != before {
		t.Fatalf("the store holds %s\nit held %s", after, before)
	}
	// An empty one is the same as none.
	if _, isErr, text := call("send_message", mcpWith(message, "draft", "")); isErr {
		t.Fatalf("without a draft: %s", text)
	}
}

// A draft of another account, of another person or of a mailbox the token may
// not reach answers as one that does not exist, named right or wrong.
func TestMCPSendDoesNotNameADraftOutOfReach(t *testing.T) {
	for _, tc := range []struct {
		name, from, draftID, subject string
		mailboxes                    []string
	}{
		{"another account's", "owner@example.com", "<picnic@example.com>", "Picnic", nil},
		{"another person's", "owner@example.com", "<secret@example.com>", "Not yours", nil},
		{"a mailbox out of reach", "support@example.com", "<plan@example.com>", "Team plan", []string{mcpSharedMailboxKey("victim-account", "support@example.com")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailSend)
			mcpSecondAccount(t, db)
			for _, draft := range []storage.DraftMessageInput{
				{AccountID: "victim-account", FolderID: "own-drafts", InternetMessageID: "<plan@example.com>", FromEmail: "owner@example.com", Subject: "Team plan"},
				{AccountID: "second-account", FolderID: "second-drafts", InternetMessageID: "<picnic@example.com>", FromEmail: "club@example.com", Subject: "Picnic"},
			} {
				if _, err := db.SaveDraftMessage(t.Context(), draft); err != nil {
					t.Fatal(err)
				}
			}
			before := mcpDraftRows(t, db)
			for _, name := range []string{tc.subject, "x", ""} {
				args := map[string]any{"from": tc.from, "to": []string{"alex@example.net"}, "subject": "Dinner", "body": "Eight?", "draft_id": tc.draftID, "draft": name}
				_, isErr, got := call("send_message", args)
				_, _, want := call("send_message", mcpWith(args, "draft_id", "<none@example.com>"))
				if !isErr || got != want || !strings.Contains(got, "no draft with that ID") {
					t.Errorf("named %q: %v %s, want the answer to an ID of nothing, %s", name, isErr, got, want)
				}
			}
			if after := mcpDraftRows(t, db); after != before {
				t.Fatalf("the store holds %s\nit held %s", after, before)
			}
		})
	}
}
