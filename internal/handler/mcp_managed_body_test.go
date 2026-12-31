package handler

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A message's body is read as the reading pane reads it: with the user's
// files pinned, and a body that can't be read or downloaded is said so, not
// replaced by its preview.

// A reply quotes the message's body. When the body's file can't be read,
// the reply says so instead of quoting the preview as if it were the body.
func TestManagedMCPReplyRefusesABodyItCantRead(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		var path string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT body_text_path FROM messages WHERE id = ?`, mailbox.messageIDs[0]).Scan(&path); err != nil {
			return err
		}
		return os.Remove(path)
	})
	_, result := mcpCall[mcpSendOut](t, alex, "reply_to_message", map[string]any{"message_id": mailbox.messageIDs[0], "original_subject": "Lunch on Friday?", "from": "me@example.org", "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true})
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "read text body") {
		t.Fatalf("reply to a message whose body is gone: %v %s", result.IsError, text)
	}
}

// A forward carries the message's text, and a reply quotes it, even when the
// message is so short its text is its whole preview.
func TestManagedMCPForwardCarriesAShortMessagesText(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Room for Tuesday")
	const text = "Confirmed for Tuesday 10:00, room B"
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		id, err := strconv.ParseInt(mailbox.messageIDs[1], 10, 64)
		if err != nil {
			return err
		}
		path, err := f.h.ownedMailbox.blobStore.StoreBodyText(t.Context(), mailbox.accountID, id, []byte(text))
		if err != nil {
			return err
		}
		return db.UpdateMessageBodyInternal(t.Context(), id, path, "", "", text, 0)
	})
	calls := map[string]map[string]any{
		"forward_message":  {"message_id": mailbox.messageIDs[1], "from": "me@example.org", "original_subject": "Room for Tuesday", "to": []string{"sam@example.com"}, "body": "FYI"},
		"reply_to_message": {"message_id": mailbox.messageIDs[1], "original_subject": "Room for Tuesday", "from": "me@example.org", "recipients": []string{"alex@example.com"}, "body": "Thanks."},
	}
	for tool, args := range calls {
		out, result := mcpCall[mcpSendOut](t, alex, tool, args)
		if result.IsError || out.SendID == "" {
			t.Fatalf("%s: %s", tool, mcpResultText(result))
		}
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			send, err := db.GetOutgoingSend(t.Context(), out.SendID)
			if err == nil && !strings.Contains(string(send.MIMEData), text) {
				t.Errorf("%s went without the message's text:\n%s", tool, send.MIMEData)
			}
			return err
		})
	}
}

// While the user's files are being removed, reading a message or quoting it
// in a reply is refused, as the web app refuses it: the body could vanish
// mid-read. Once the removal ends, both read again.
func TestManagedMCPReadsPinTheUsersFiles(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	calls := map[string]map[string]any{
		"read_message":     {"message_id": mailbox.messageIDs[0]},
		"reply_to_message": {"message_id": mailbox.messageIDs[0], "original_subject": "Lunch on Friday?", "from": "me@example.org", "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true},
	}
	release, err := f.h.ownedMailbox.blobStore.BeginUserFileRemoval(t.Context(), managedMCPAlex)
	if err != nil {
		t.Fatal(err)
	}
	for tool, args := range calls {
		if _, result := mcpCall[map[string]any](t, alex, tool, args); !result.IsError || !strings.Contains(mcpResultText(result), "user files are being removed") {
			t.Errorf("%s while the files are removed: %v %s", tool, result.IsError, mcpResultText(result))
		}
	}
	release()
	for tool, args := range calls {
		if _, result := mcpCall[map[string]any](t, alex, tool, args); result.IsError {
			t.Errorf("%s after: %s", tool, mcpResultText(result))
		}
	}
}

// A body that isn't here yet and can't be downloaded is said so: the mail
// server of this account gives no answer, and the preview is not the body.
func TestManagedMCPReadSaysWhenTheBodyCantBeDownloaded(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report")
	calls := map[string]map[string]any{
		"read_message":     {"message_id": mailbox.messageIDs[1]},
		"reply_to_message": {"message_id": mailbox.messageIDs[1], "original_subject": "Re: the report", "from": "me@example.org", "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true},
	}
	for tool, args := range calls {
		if _, result := mcpCall[map[string]any](t, alex, tool, args); !result.IsError || !strings.Contains(mcpResultText(result), "couldn't be downloaded") {
			t.Errorf("%s: %v %s", tool, result.IsError, mcpResultText(result))
		}
	}
}
