package handler

import (
	"strconv"
	"strings"
	"testing"
)

// A reply written in HTML says the same to someone who reads plain text: the
// answer first, then the quoted original.
func TestMCPReplyInHTMLKeepsItsAnswerInTheTextPart(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend, MCPScopeMailRead)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	const html = `<p>Yes, <b>one o'clock</b> at the usual place.</p><p>Bring the contract.</p>`
	reply := func(more map[string]any) map[string]any {
		args := map[string]any{"message_id": id, "recipients": []string{"alex@example.net"}, "html_body": html}
		for key, value := range more {
			args[key] = value
		}
		return args
	}
	sentParts := func(tool string, args map[string]any) map[string]string {
		t.Helper()
		out, isErr, text := call(tool, args)
		if isErr {
			t.Fatal(text)
		}
		send, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return mimeParts(t, send.MIMEData)
	}
	inOrder := func(text string) bool {
		answer, contract, quote := strings.Index(text, "Yes, one o'clock at the usual place."), strings.Index(text, "Bring the contract."), strings.Index(text, "alex@example.net wrote:")
		return answer == 0 && contract > answer && quote > contract && strings.Contains(text, "> ")
	}

	// A blank body is no body.
	for _, more := range []map[string]any{nil, {"body": " \n"}} {
		parts := sentParts("reply_to_message", reply(more))
		if !inOrder(parts["text/plain"]) {
			t.Errorf("text part with %v = %q, want the answer above the quote", more, parts["text/plain"])
		}
		if !strings.Contains(parts["text/html"], "Bring the contract.</p>") {
			t.Errorf("HTML part with %v = %q", more, parts["text/html"])
		}
	}

	// A draft reads back as what it says.
	out, isErr, text := call("reply_to_message", reply(map[string]any{"draft_only": true}))
	if isErr {
		t.Fatal(text)
	}
	local, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", out["draft_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	read, isErr, text := call("read_message", map[string]any{"message_id": strconv.FormatInt(local, 10)})
	if body, _ := read["body"].(string); isErr || !inOrder(body) {
		t.Errorf("the draft reads %q (%v %s)", body, isErr, text)
	}

	// Without a quote there is only the HTML, as in a new message.
	for tool, args := range map[string]map[string]any{
		"reply_to_message": reply(map[string]any{"body": " \n", "no_quote": true}),
		"send_message":     {"to": []string{"alex@example.net"}, "subject": "Lunch", "body": " \n", "html_body": html},
	} {
		parts := sentParts(tool, args)
		if text, found := parts["text/plain"]; found || !strings.Contains(parts["text/html"], "Bring the contract.") {
			t.Errorf("%s with a blank body and no quote: text part %q, HTML part %q", tool, text, parts["text/html"])
		}
	}
}
