package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpToolsListJSON is the tools of the server's own answer to tools/list, for
// a token holding every scope, as a client receives it: decoding it into the
// SDK's types would hide the difference between [], null and nothing.
func mcpToolsListJSON(t *testing.T) []json.RawMessage {
	t.Helper()
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list = %d, %v: %s", resp.StatusCode, err, body)
	}
	if _, data, ok := bytes.Cut(body, []byte("data: ")); ok {
		body, _, _ = bytes.Cut(data, []byte("\n"))
	}
	var answer struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || len(answer.Result.Tools) != len(mcpToolScopes) {
		t.Fatalf("tools/list has %d tools, want %d (%v)", len(answer.Result.Tools), len(mcpToolScopes), err)
	}
	return answer.Result.Tools
}

// The names are shown to a person in the order declared, and an empty list,
// a message with no text of its own, is not the same as none. Every tool that
// sends a message says of what kind it is, and no other tool does.
func TestMCPMessageFieldsAreDeclaredInToolsList(t *testing.T) {
	type declaration struct{ kind, fields, unless string }
	want := map[string]declaration{
		"send_message":     {`"new"`, `["subject","body","html_body"]`, ""},
		"reply_to_message": {`"reply"`, `["body","html_body"]`, `["draft_only"]`},
		"forward_message":  {`"forward"`, `["body"]`, `["draft_only"]`},
		"create_event":     {`"invitation"`, `["summary","description"]`, ""},
		"update_event":     {`"invitation_update"`, `["summary","description"]`, ""},
		"respond_to_event": {`"invitation_answer"`, `[]`, ""},
	}
	for _, raw := range mcpToolsListJSON(t) {
		var tool struct {
			Name        string                     `json:"name"`
			Meta        map[string]json.RawMessage `json:"_meta"`
			InputSchema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"inputSchema"`
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		if got := (declaration{string(tool.Meta["message_kind"]), string(tool.Meta["message_fields"]), string(tool.Meta["message_unless"])}); got != want[tool.Name] {
			t.Errorf("%s declares message_kind, message_fields and message_unless %+v, want %+v", tool.Name, got, want[tool.Name])
		}
		if want[tool.Name].fields != "" && tool.Meta["recipient_fields"] == nil {
			t.Errorf("%s declares a message and no recipient_fields", tool.Name)
		}
		// A client reads each declared name from the call's arguments, so
		// each must be one the tool takes.
		for _, key := range []string{"recipient_fields", "message_fields", "message_unless"} {
			var names []string
			if value := tool.Meta[key]; value != nil {
				if err := json.Unmarshal(value, &names); err != nil {
					t.Errorf("%s %s = %s: %v", tool.Name, key, value, err)
				}
			}
			for _, name := range names {
				if tool.InputSchema.Properties[name] == nil {
					t.Errorf("%s names %q in %s, which is not in its input schema", tool.Name, name, key)
				}
			}
		}
		delete(want, tool.Name)
	}
	for name := range want {
		t.Errorf("%s is not listed", name)
	}
}

// Only a tool that refuses a wrong name may declare one in place of an ID.
func TestMCPNamedByIsDeclaredInToolsList(t *testing.T) {
	want := map[string]string{
		"send_message":             `{"draft_id":"draft"}`,
		"reply_to_message":         `{"message_id":"original_subject"}`,
		"forward_message":          `{"message_id":"original_subject"}`,
		"delete_messages_for_good": `{"message_id":"subject"}`,
		"delete_folder":            `{"folder_id":"folder"}`,
		"empty_folder":             `{"folder_id":"folder"}`,
		"mark_folder_read":         `{"folder_id":"folder"}`,
		"delete_tag":               `{"tag_id":"name"}`,
		"delete_identity":          `{"account_id":"account","identity_id":"email"}`,
		"delete_signature":         `{"signature_id":"name"}`,
		"remove_account":           `{"account_id":"account"}`,
		"discard_draft":            `{"account_id":"account","draft_id":"subject"}`,
		"create_event":             `{"calendar_id":"calendar"}`,
		"update_event":             `{"event_id":"event"}`,
		"respond_to_event":         `{"event_id":"event"}`,
		"delete_event":             `{"event_id":"event"}`,
	}
	for _, raw := range mcpToolsListJSON(t) {
		var tool struct {
			Name string `json:"name"`
			Meta struct {
				NamedBy json.RawMessage `json:"named_by"`
			} `json:"_meta"`
			InputSchema struct {
				Properties map[string]struct {
					Items struct {
						Properties map[string]json.RawMessage `json:"properties"`
					} `json:"items"`
				} `json:"properties"`
			} `json:"inputSchema"`
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		if got := string(tool.Meta.NamedBy); got != want[tool.Name] {
			t.Errorf("%s declares named_by %s, want %s", tool.Name, got, want[tool.Name])
		}
		var pairs map[string]string
		if tool.Meta.NamedBy != nil {
			if err := json.Unmarshal(tool.Meta.NamedBy, &pairs); err != nil {
				t.Errorf("%s named_by = %s: %v", tool.Name, tool.Meta.NamedBy, err)
			}
		}
		for id, name := range pairs {
			for _, argument := range []string{id, name} {
				_, taken := tool.InputSchema.Properties[argument]
				if tool.Name == "delete_messages_for_good" {
					_, taken = tool.InputSchema.Properties["messages"].Items.Properties[argument]
				}
				if !taken {
					t.Errorf("%s names %q in named_by, which is not in its input schema", tool.Name, argument)
				}
			}
		}
		delete(want, tool.Name)
	}
	for name := range want {
		t.Errorf("%s is not listed", name)
	}
}

// A message's text is given once, as plain text or as HTML: with both, a
// client that shows or changes one would send the other unseen.
func TestMCPOneBody(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	tools := map[string]map[string]any{
		"send_message":     {"from": "owner@example.com", "to": []string{"alex@example.net"}, "subject": "Lunch"},
		"save_draft":       {"to": []string{"alex@example.net"}, "subject": "Lunch"},
		"reply_to_message": {"message_id": id, "original_subject": "Lunch on Friday?", "from": "owner@example.com", "recipients": []string{"alex@example.net"}},
	}
	with := func(args map[string]any, body, html string) map[string]any {
		out := map[string]any{"body": body, "html_body": html}
		for key, value := range args {
			out[key] = value
		}
		return out
	}
	for name, args := range tools {
		before := mcpWritten(t, db)
		_, isErr, text := call(name, with(args, "Noon?", "<p>One o'clock?</p>"))
		if !isErr || !strings.Contains(text, "body or html_body, not both") {
			t.Errorf("%s with body and html_body: %v %s", name, isErr, text)
		}
		if after := mcpWritten(t, db); after != before {
			t.Errorf("a refused %s wrote %d messages or sends", name, after-before)
		}
		// A reply quotes the original in its text by itself, which is not a
		// second body; an empty one isn't either.
		if _, isErr, text := call(name, with(args, " \n", "<p>Noon?</p>")); isErr {
			t.Errorf("%s with html_body alone: %s", name, text)
		}
		if _, isErr, text := call(name, with(args, "Noon?", "")); isErr {
			t.Errorf("%s with body alone: %s", name, text)
		}
	}
	draft := with(tools["reply_to_message"], "Noon?", "<p>One o'clock?</p>")
	draft["draft_only"] = true
	if _, isErr, text := call("reply_to_message", draft); !isErr || !strings.Contains(text, "body or html_body, not both") {
		t.Errorf("a draft reply with body and html_body: %v %s", isErr, text)
	}
}
