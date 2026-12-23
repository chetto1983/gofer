package handler

import (
	"strings"
	"testing"
)

// send_message sends the message in the call, never the one a draft holds. A
// call that names a draft and has no subject and no text would send an empty
// message, so it is refused, and the draft stays.
func TestMCPSendDraftNeedsItsText(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	to := []string{"alex@example.net"}
	draft, isErr, text := call("save_draft", map[string]any{"to": to, "subject": "Lunch", "body": "Noon?"})
	if isErr {
		t.Fatal(text)
	}
	send := func(more map[string]any) map[string]any {
		args := map[string]any{"draft_id": draft["draft_id"], "to": to}
		for key, value := range more {
			args[key] = value
		}
		return args
	}
	before := mcpWritten(t, db)
	for _, more := range []map[string]any{nil, {"subject": " ", "body": "\n", "html_body": " "}, {"send_at": "2126-12-01T10:00:00Z"}} {
		if _, isErr, text := call("send_message", send(more)); !isErr || !strings.Contains(text, "give the subject and the text to send") {
			t.Errorf("a draft sent with %v: %v %s", more, isErr, text)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("refused sends wrote %d messages or sends", after-before)
	}

	// An empty text under a subject is the caller's choice.
	out, isErr, text := call("send_message", send(map[string]any{"subject": "Lunch at noon?"}))
	if isErr {
		t.Fatal("a draft sent with a subject alone:", text)
	}
	queued, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if mime := string(queued.MIMEData); !strings.Contains(mime, "Subject: Lunch at noon?") || strings.Contains(mime, "Noon?") {
		t.Fatalf("queued %s", mime)
	}
	// So is a message without either, when no draft is named.
	if _, isErr, text := call("send_message", map[string]any{"to": to}); isErr {
		t.Fatal("an empty new message:", text)
	}

	for _, tool := range mcpListTools(t, MCPScopeMailSend) {
		if tool.Name == "save_draft" && !strings.Contains(tool.Description, "the whole message") {
			t.Errorf("save_draft does not say how a draft is sent: %s", tool.Description)
		}
	}
}
