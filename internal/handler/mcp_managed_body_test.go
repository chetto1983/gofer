package handler

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A message's body is read as the reading pane reads it: with the user's
// files pinned, at the reader's priority, and a body that can't be read is
// said so, not replaced by its preview.

// A reply quotes the message's body. When the body's file can't be read,
// the reply says so instead of quoting the preview as if it were the body.
func TestManagedMCPReplyRefusesABodyItCantRead(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		var path string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT body_text_path FROM messages WHERE id = ?`, mailbox.messageIDs[0]).Scan(&path); err != nil {
			return err
		}
		return os.Remove(path)
	})
	_, result := mcpCall[mcpSendOut](t, alex, "reply_to_message", map[string]any{"message_id": mailbox.messageIDs[0], "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true})
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "read text body") {
		t.Fatalf("reply to a message whose body is gone: %v %s", result.IsError, text)
	}
}

// While the user's files are being removed, reading a message or quoting it
// in a reply is refused, as the web app refuses it: the body could vanish
// mid-read. Once the removal ends, both read again.
func TestManagedMCPReadsPinTheUsersFiles(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	calls := map[string]map[string]any{
		"read_message":     {"message_id": mailbox.messageIDs[0]},
		"reply_to_message": {"message_id": mailbox.messageIDs[0], "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true},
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

// A body read_message downloads is fetched at the reader's priority, as the
// reading pane fetches it; the web app's prefetch stays background work.
func TestManagedMCPReadFetchesTheBodyForAWaitingReader(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report")
	var mu sync.Mutex
	var fetches []context.Context
	routes := f.h.mcpDispatch
	f.h.SetMCPDispatch(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/prefetch-body") {
			mu.Lock()
			fetches = append(fetches, r.Context())
			mu.Unlock()
		}
		routes.ServeHTTP(w, r)
	}))
	if _, result := mcpCall[mcpMessage](t, alex, "read_message", map[string]any{"message_id": mailbox.messageIDs[1]}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fetches) != 1 || prefetchInBackground(fetches[0]) {
		t.Fatalf("%d fetches; the first in the background: %v", len(fetches), len(fetches) > 0 && prefetchInBackground(fetches[0]))
	}
	if !prefetchInBackground(t.Context()) {
		t.Fatal("the web app's prefetch is not background work")
	}
}
