package handler

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpSaveSubject puts a synced message with subject in folderID, as a
// provider's sync does, and returns its ID.
func mcpSaveSubject(t *testing.T, db *storage.DB, folderID, subject string) string {
	t.Helper()
	ctx := t.Context()
	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM messages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	internetID := fmt.Sprintf("<subject-%d@example.com>", n)
	if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: "victim-account", FolderID: folderID, RemoteUID: uint32(100 + n),
		MessageID: internetID, Subject: "Placeholder", FromEmail: "alex@example.com", DateSent: time.Date(2026, 11, 27, 9, 30, n%60, 0, time.UTC)}}); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", internetID)
	if err != nil {
		t.Fatal(err)
	}
	// Set apart from the sync, which stores an empty subject by its
	// provider's habit.
	if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET subject = ? WHERE id = ?`, subject, id); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

// mcpInFolders is the folder that shows each message, or several with commas,
// "" for one that none shows.
func mcpInFolders(t *testing.T, db *storage.DB, ids ...string) []string {
	t.Helper()
	var out []string
	for _, id := range ids {
		var folder string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(GROUP_CONCAT(folder_id), '') FROM (SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0 ORDER BY folder_id)`, id).Scan(&folder); err != nil {
			t.Fatal(err)
		}
		out = append(out, folder)
	}
	return out
}

// mcpQueued counts the changes of one kind waiting for the mail server.
func mcpQueued(t *testing.T, db *storage.DB, kind string) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM message_mutations WHERE kind = ?`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A client that still asks delete_messages to delete for good is refused: an
// argument it no longer has is never ignored, which would leave the client
// believing the mail is gone.
func TestMCPDeleteMessagesRefusesItsOldArguments(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	for _, name := range []string{"permanent", "confirm"} {
		for _, value := range []bool{true, false} {
			_, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}, name: value})
			if !isErr || !strings.Contains(text, name) {
				t.Errorf("delete_messages with %s=%v: %v %s", name, value, isErr, text)
			}
		}
	}
	if got := mcpInFolders(t, db, ticket); got[0] != "support-inbox" {
		t.Fatalf("a refused call left the message in %q", got[0])
	}
}

// delete_messages takes mail to Trash and no further: for a message already
// there, or in a mailbox without a Trash, it refuses the whole call, moves
// nothing and names the tool that deletes for good.
func TestMCPDeleteMessagesOnlyMovesToTrash(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	lunch, report := mcpSaveSubject(t, db, "own-inbox", "Lunch on Friday?"), mcpSaveSubject(t, db, "own-inbox", "The report")

	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket, lunch}}); isErr {
		t.Fatalf("delete_messages: %s", text)
	}
	if got := mcpInFolders(t, db, ticket, lunch); !slices.Equal(got, []string{"support-trash", "own-trash"}) {
		t.Fatalf("moved to %v, want each mailbox's own Trash", got)
	}

	refused := func(name string, ids []string, want ...string) {
		t.Helper()
		before, moves := mcpInFolders(t, db, ticket, lunch, report), mcpQueued(t, db, storage.MessageMutationMove)
		_, isErr, text := call("delete_messages", map[string]any{"message_ids": ids})
		if !isErr {
			t.Fatalf("%s: not refused: %s", name, text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: the refusal lacks %q: %s", name, w, text)
			}
		}
		after, deletions := mcpInFolders(t, db, ticket, lunch, report), mcpQueued(t, db, storage.MessageMutationDelete)
		if !slices.Equal(before, after) || mcpQueued(t, db, storage.MessageMutationMove) != moves || deletions != 0 {
			t.Fatalf("%s: mail went from %v to %v, %d deletions queued", name, before, after, deletions)
		}
	}
	refused("in Trash", []string{lunch}, "delete_messages_for_good", lunch, "In Trash")
	refused("in a shared mailbox's Trash", []string{ticket}, "delete_messages_for_good", ticket, "In Trash")
	refused("the first in Trash", []string{lunch, report}, "delete_messages_for_good", lunch)
	refused("the last in Trash", []string{report, lunch}, "delete_messages_for_good", lunch)
	refused("one that is not there", []string{report, "987654"})
	refused("only blank ids", []string{" ", ""})
	refused("none", []string{})

	// The shared mailbox loses its Trash; the account's own is never used
	// in its place.
	if _, isErr, text := call("move_messages", map[string]any{"message_ids": []string{ticket}, "folder_id": "support-inbox"}); isErr {
		t.Fatalf("move back: %s", text)
	}
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE folders SET shared_role = 'custom' WHERE id = 'support-trash'`); err != nil {
		t.Fatal(err)
	}
	refused("without a Trash", []string{report, ticket}, "delete_messages_for_good", ticket, "no Trash")
}

// With thread, every message of the conversation goes, once, also when two of
// its messages are named; one in Trash is refused as a message alone is.
func TestMCPDeleteMessagesMovesConversations(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	first, second := mcpSaveSubject(t, db, "own-inbox", "Lunch on Friday?"), mcpSaveSubject(t, db, "own-inbox", "Re: Lunch on Friday?")
	other := mcpSaveSubject(t, db, "own-inbox", "The report")
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET thread_id = 'lunch' WHERE id IN (?, ?)`, first, second); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{first, second}, "thread": true}); isErr {
		t.Fatalf("delete_messages with thread: %s", text)
	}
	if got := mcpInFolders(t, db, first, second, other); !slices.Equal(got, []string{"own-trash", "own-trash", "own-inbox"}) {
		t.Fatalf("the conversation is in %v", got)
	}
	_, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{other, first}, "thread": true})
	if !isErr || !strings.Contains(text, "delete_messages_for_good") || mcpInFolders(t, db, other)[0] != "own-inbox" || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
		t.Fatalf("a conversation in Trash: %v %s", isErr, text)
	}
}

// mcpLongSubject is 998 characters, as long as one header line may be.
var mcpLongSubject = strings.Repeat("Agenda ", 142) + "2026"

// The subjects a person approved are those of the messages that go. Spacing
// may differ, and a message without a subject has a name to give.
func TestMCPDeleteForGoodTakesTheRealSubjects(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	for _, tc := range []struct{ name, stored, given string }{
		{"plain", "Lunch on Friday?", "Lunch on Friday?"},
		{"spacing", " Lunch\t on\r\n Friday? ", "Lunch on Friday?"},
		{"spacing in the call", "Lunch on Friday?", "  Lunch  on\nFriday?\u00a0"},
		{"none, as IMAP stores it", "", "(no subject)"},
		{"none, as Gmail stores it", "(no subject)", "(no subject)"},
		{"only spaces", " \t ", "(no subject)"},
		{"a comma", "Offer, revised", "Offer, revised"},
		{"998 characters", mcpLongSubject, mcpLongSubject},
		{"an invisible character", "In\u200bvoice", "In\u200bvoice"},
		{"right to left", "\u202eחשבונית 12", "\u202eחשבונית 12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, kept := mcpSaveSubject(t, db, "own-inbox", tc.stored), mcpSaveSubject(t, db, "own-inbox", tc.stored)
			if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{tc.given}}); isErr {
				t.Fatalf("delete_messages_for_good: %s", text)
			}
			if got := mcpInFolders(t, db, id, kept); !slices.Equal(got, []string{"", "own-inbox"}) || mcpQueued(t, db, storage.MessageMutationMove) != 0 {
				t.Fatalf("after deleting the first for good the messages are in %v", got)
			}
		})
	}
}

// Mail goes for good from its folder and from Trash alike, 20 messages a
// call and no more.
func TestMCPDeleteForGoodTakesTwenty(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	var ids, subjects []string
	for i := range 21 {
		subject := fmt.Sprintf("Invoice %d", i)
		ids = append(ids, mcpSaveSubject(t, db, []string{"own-inbox", "own-trash"}[i%2], subject))
		subjects = append(subjects, subject)
	}
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": ids, "subjects": subjects}); !isErr || !strings.Contains(text, "20") {
		t.Fatalf("21 messages: %v %s", isErr, text)
	}
	if got := mcpInFolders(t, db, ids...); slices.Contains(got, "") {
		t.Fatalf("a refused call deleted mail: %v", got)
	}
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": ids[:20], "subjects": subjects[:20]}); isErr {
		t.Fatalf("20 messages: %s", text)
	}
	if got := mcpInFolders(t, db, ids...); strings.Join(got, "") != "own-inbox" {
		t.Fatalf("after deleting 20 of 21 the messages are in %v", got)
	}
}

// Anything but the real subjects, in order, refuses the whole call and
// deletes nothing. When the ids are good, the answer holds the real subject of
// each message that was misnamed, so that the next call can be right.
func TestMCPDeleteForGoodRefusesOtherSubjects(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	offer, report := mcpSaveSubject(t, db, "own-inbox", "Offer, revised"), mcpSaveSubject(t, db, "own-trash", "The \"report\"\nfor May")
	blank, hidden := mcpSaveSubject(t, db, "own-inbox", ""), mcpSaveSubject(t, db, "own-inbox", "In\u200bvoice <1>")
	secretID, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "attacker-account", "<secret@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	secret := strconv.FormatInt(secretID, 10)
	one, other := `message `+offer+`: "Offer, revised"`, `message `+report+`: "The \"report\" for May"`
	both := one + "; " + other
	const (
		subject   = "Offer, revised"
		notThere  = "no message with that ID"
		notTwice  = "twice"
		notNumber = "not a message ID"
	)
	for _, tc := range []struct {
		name          string
		ids, subjects []string
		want          string // the answer holds it
	}{
		{"another letter case", []string{offer}, []string{"offer, revised"}, one},
		{"another subject", []string{offer}, []string{"Lunch on Friday?"}, one},
		{"a part of it", []string{offer}, []string{"Offer"}, one},
		{"swapped", []string{offer, report}, []string{`The "report" for May`, subject}, both},
		{"one right, one wrong", []string{offer, report}, []string{subject, "Report"}, other},
		{"one missing", []string{offer, report}, []string{subject}, both},
		{"one too many", []string{offer}, []string{subject, subject}, one},
		{"no subjects", []string{offer}, []string{}, one},
		{"an empty name for no subject", []string{blank}, []string{""}, `"(no subject)"`},
		{"without the invisible character", []string{hidden}, []string{"Invoice <1>"}, `"In\u200bvoice <1>"`},
		{"with an invisible character", []string{offer}, []string{"Offer,\u200b revised"}, one},
		{"a blank id", []string{offer, " "}, []string{subject, subject}, notNumber},
		{"a repeated id", []string{offer, offer}, []string{subject, subject}, notTwice},
		{"a repeated id with spaces", []string{offer, " " + offer + " "}, []string{subject, subject}, notTwice},
		{"a repeated id with a zero", []string{offer, "0" + offer}, []string{subject, subject}, notTwice},
		{"a repeated id with a sign", []string{offer, "+" + offer}, []string{subject, subject}, notTwice},
		{"not an id", []string{offer, "x"}, []string{subject, subject}, notNumber},
		{"a negative id", []string{"-" + offer}, []string{subject}, notNumber},
		{"nothing", []string{}, []string{}, "message_ids is required"},
		{"a message that is not there", []string{offer, "987654"}, []string{subject, subject}, notThere},
		{"another person's message", []string{offer, secret}, []string{subject, "Not yours"}, notThere},
		{"another person's message, guessed", []string{secret}, []string{"?"}, notThere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": tc.ids, "subjects": tc.subjects})
			if !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("want a refusal with %s, got %v %s", tc.want, isErr, text)
			}
			if tc.name == "one right, one wrong" && strings.Contains(text, one) {
				t.Errorf("the answer names the message that was right: %s", text)
			}
			if strings.Contains(text, "Not yours") {
				t.Errorf("the answer names another person's mail: %s", text)
			}
			got := mcpInFolders(t, db, offer, report, blank, hidden, secret)
			if !slices.Equal(got, []string{"own-inbox", "own-trash", "own-inbox", "own-inbox", "attacker-inbox"}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
				t.Fatalf("a refused call left the messages in %v", got)
			}
		})
	}
	// The other messages of a conversation would go unnamed.
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{offer}, "subjects": []string{subject}, "thread": true}); !isErr || !strings.Contains(text, "thread") {
		t.Fatalf("with thread: %v %s", isErr, text)
	}
}

// The answer names only the messages whose subject differs, so that one wrong
// subject among 20 long ones is not lost in a client that cuts long errors.
func TestMCPDeleteForGoodNamesOnlyTheWrongOnes(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	var ids, subjects []string
	for i := range 20 {
		subject := strconv.Itoa(i) + mcpLongSubject
		ids, subjects = append(ids, mcpSaveSubject(t, db, "own-inbox", subject)), append(subjects, subject)
	}
	wrong := slices.Clone(subjects)
	wrong[19] = strings.ToLower(wrong[19])
	_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": ids, "subjects": wrong})
	if !isErr || len(text) > 1500 || !strings.Contains(text, `message `+ids[19]+`: "`+subjects[19]+`"`) {
		t.Fatalf("one wrong subject of 20: %d bytes: %.300s", len(text), text)
	}
	// Without a subject for each, which one is wrong is not known.
	_, isErr, text = call("delete_messages_for_good", map[string]any{"message_ids": ids, "subjects": subjects[1:]})
	for i, id := range ids {
		if !isErr || !strings.Contains(text, `message `+id+`: "`+subjects[i]+`"`) {
			t.Fatalf("19 subjects for 20 messages: the answer lacks message %s", id)
		}
	}
	if got := mcpInFolders(t, db, ids...); slices.Contains(got, "") {
		t.Fatalf("a refused call deleted mail: %v", got)
	}
}

// A token limited to other mailboxes learns nothing of a message from what
// the refusal says.
func TestMCPDeleteForGoodHidesOtherMailboxesSubjects(t *testing.T) {
	_, db, ticket, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailOrganize)
	_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{ticket}, "subjects": []string{"?"}})
	if !isErr || strings.Contains(text, "Ticket") || !strings.Contains(text, "not allowed to reach") {
		t.Fatalf("another mailbox's message: %v %s", isErr, text)
	}
	if got := mcpInFolders(t, db, ticket); got[0] != "support-inbox" {
		t.Fatalf("the message is in %q", got[0])
	}
}
