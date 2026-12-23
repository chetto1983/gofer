package handler

import (
	"encoding/json"
	"testing"
)

// A client that isn't told what a failed send did must take it for one that may have gone out.
func TestMCPSendSaysWhenNothingWentOut(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	effect := func(tool string, args map[string]any) (string, string) {
		t.Helper()
		_, isErr, text := call(tool, args)
		if !isErr {
			t.Fatalf("%s with %v was not refused: %s", tool, args, text)
		}
		var refusal struct{ Outcome, Code, Message, Effect string }
		if json.Unmarshal([]byte(text), &refusal) != nil {
			return "", text
		}
		if refusal.Outcome != "rejected" || refusal.Code != "not_sent" {
			t.Errorf("%s refused with %+v", tool, refusal)
		}
		return refusal.Effect, refusal.Message
	}
	to := []string{"alex@example.net"}
	for _, c := range []struct {
		tool, why string
		args      map[string]any
	}{
		{"send_message", "before the call is read", map[string]any{"to": to, "body": "Noon?", "html_body": "<p>One?</p>"}},
		{"send_message", "by the tool", map[string]any{"account_id": "nobody", "to": to, "body": "Noon?"}},
		{"send_message", "by the compose form", map[string]any{"to": []string{"not an address"}, "body": "Noon?"}},
		{"send_message", "by the schedule form", map[string]any{"to": to, "body": "Noon?", "send_at": "2020-12-01T10:00:00Z"}},
		{"reply_to_message", "for a missing argument", map[string]any{"message_id": "1", "body": "Yes"}},
		{"reply_to_message", "by the tool", map[string]any{"message_id": "999999", "recipients": to, "body": "Yes"}},
		{"forward_message", "by the tool", map[string]any{"message_id": "999999", "to": to}},
	} {
		if got, message := effect(c.tool, c.args); got != "none" || message == "" {
			t.Errorf("%s refused %s: effect %q, message %q", c.tool, c.why, got, message)
		}
	}

	if _, err := db.Write().Exec(`CREATE TRIGGER full BEFORE INSERT ON outgoing_sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if got, message := effect("send_message", map[string]any{"to": to, "body": "Noon?"}); got != "" {
		t.Errorf("a failure while the message is queued has effect %q: %s", got, message)
	}
}
