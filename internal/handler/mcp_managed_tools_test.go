package handler

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpToolBroken are the answers of a tool that does not run at all: it
// panicked, or it reached for a store it could not open.
var mcpToolBroken = []string{"the tool failed unexpectedly", "user storage unavailable", "no routes to run through"}

// mcpRouteLog records the requests MCP tools send through the managed
// routes, and the pattern each one matched.
type mcpRouteLog struct {
	mu       sync.Mutex
	requests []string
	missing  []string
}

// take returns what was recorded since the last take, and forgets it.
func (l *mcpRouteLog) take() (requests, missing []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	requests, missing = l.requests, l.missing
	l.requests, l.missing = nil, nil
	return requests, missing
}

// recordRoutes sends the tools' requests through the fixture's routes, and
// notes each one with the pattern it matched: none means the managed routes
// do not serve it.
func (f *managedMCPFixture) recordRoutes() *mcpRouteLog {
	log := &mcpRouteLog{}
	f.h.SetMCPDispatch(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := f.mux.Handler(r)
		log.mu.Lock()
		request := r.Method + " " + r.URL.Path
		log.requests = append(log.requests, request+" ("+pattern+")")
		if pattern == "" {
			log.missing = append(log.missing, request)
		}
		log.mu.Unlock()
		f.mux.ServeHTTP(w, r)
	}))
	return log
}

// seedSettings gives the session's user, in m's account, a tag, a From
// address, a signature and a send waiting two hours, and returns their IDs
// by the argument names tools take them by.
func (f *managedMCPFixture) seedSettings(t *testing.T, session *mcp.ClientSession, userID string, m managedMCPMailbox) map[string]any {
	t.Helper()
	ctx := t.Context()
	if _, result := mcpCall[mcpChangeOut](t, session, "tag_messages", map[string]any{"message_ids": []string{m.messageIDs[0]}, "tag": "Travel"}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	tags, result := mcpCall[mcpTagsOut](t, session, "list_tags", nil)
	ids := map[string]any{}
	for _, tag := range tags.Tags {
		if tag.AccountID == m.accountID {
			ids["tag_id"] = tag.ID
		}
	}
	if result.IsError || ids["tag_id"] == nil {
		t.Fatalf("list_tags = %+v (%s)", tags, mcpResultText(result))
	}
	f.inStore(t, userID, func(db *storage.DB) error {
		identity, err := db.SaveAccountIdentityGuarded(ctx, userID, models.Identity{AccountID: m.accountID, Name: "Alex at the desk", Email: "desk@example.org"}, nil)
		if err != nil {
			return err
		}
		signature, err := db.SaveSignature(ctx, userID, models.Signature{Name: "Short", TextBody: "Alex"})
		if err != nil {
			return err
		}
		localID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, m.accountID, m.draftID)
		if err != nil {
			return err
		}
		send, err := db.QueueOutgoingSend(ctx, storage.QueueOutgoingSendInput{AccountID: m.accountID, MessageID: localID, DraftID: m.draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "alex@example.org", EnvelopeRecipients: []string{"blake@example.com"},
			MIMEData: []byte("Subject: Notes for Friday\r\n\r\nSee you."), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		if err != nil {
			return err
		}
		ids["identity_id"], ids["signature_id"], ids["send_id"] = identity.ID, signature.ID, send.ID
		// A shared mailbox, with the From address Gofer makes for it.
		if err := db.MergeUISettings(ctx, userID, map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
			return err
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(ctx, m.accountID, []string{"support@example.com"}, true, time.Now()); err != nil {
			return err
		}
		shared, err := db.ListSharedMailboxIdentities(ctx, m.accountID)
		if err == nil && len(shared) == 1 {
			ids["shared_identity_id"] = shared[0].IdentityID
		}
		return err
	})
	return ids
}

// mcpSeededOverrides are the seeded arguments that differ by tool: a
// shared mailbox's tools take its address, and its From address; the send
// tools take the address they send from, recipients (a reply, the ones it
// answers) and the subject of the message to answer, of the one to forward or
// of the draft to send; mark_messages
// takes a change; add_account takes a login it does not test; the deletions
// and the calendar's changes take the name of what they act on.
func mcpSeededOverrides(tool string, settings map[string]any) map[string]any {
	switch tool {
	case "set_shared_mailbox_enabled", "rename_shared_mailbox":
		return map[string]any{"email": "support@example.com"}
	case "set_shared_identity_enabled":
		return map[string]any{"identity_id": settings["shared_identity_id"]}
	case "send_message":
		return map[string]any{"from": settings["address"], "through": settings["address"], "to": []string{"sam@example.com"}, "draft": "Notes for Friday"}
	case "forward_message":
		return map[string]any{"from": settings["address"], "original_subject": "Lunch on Friday?", "to": []string{"sam@example.com"}}
	case "reply_to_message":
		return map[string]any{"from": settings["address"], "original_subject": "Lunch on Friday?", "recipients": []string{"alex@example.com"}}
	case "mark_messages":
		return map[string]any{"read": true}
	case "delete_folder", "empty_folder", "mark_folder_read":
		return map[string]any{"folder": "Inbox", "account": settings["address"]}
	case "remove_account":
		return map[string]any{"account": settings["address"]}
	case "discard_draft":
		return map[string]any{"subject": "Notes for Friday", "account": settings["address"]}
	case "delete_tag":
		return map[string]any{"name": "Travel", "account": settings["address"]}
	case "delete_identity":
		return map[string]any{"email": "desk@example.org", "account": settings["address"]}
	case "create_event":
		return map[string]any{"calendar": "Personal", "account": settings["address"]}
	case "update_event", "respond_to_event", "delete_event":
		return map[string]any{"event": "Dentist"}
	case "delete_signature":
		return map[string]any{"name": "Short"}
	case "add_account":
		return map[string]any{"email": "new@example.org", "password": "synthetic", "imap_host": "imap.example.invalid", "smtp_host": "smtp.example.invalid", "skip_test": true}
	}
	return nil
}

// mcpSeededNotFound are the tools that answer not found to the user's own
// IDs by design, in every mode: the seeded tag is Gofer's, on an IMAP
// account, and these tools rename and delete Gmail's labels.
var mcpSeededNotFound = map[string]bool{"rename_tag": true, "delete_tag": true}

// mcpSeededReachesRoute are the tools whose seeded call must reach a route:
// the ones that refuse placeholder arguments before they dispatch. Many
// others read the user's store without a route. test_account_connection
// asks for server settings the seeded call does not give, so it stops
// before its route.
var mcpSeededReachesRoute = map[string]bool{"send_message": true, "reply_to_message": true, "forward_message": true,
	"save_draft": true, "mark_messages": true, "add_account": true,
	// A call the name check refused would reach no route.
	"delete_folder": true, "empty_folder": true, "mark_folder_read": true, "discard_draft": true,
	"delete_identity": true, "delete_signature": true, "remove_account": true,
	"create_event": true, "respond_to_event": true, "delete_event": true}

// mcpMisnamed is, for each tool that names what it deletes or changes, one of
// its naming arguments. Given a wrong value it answers with the real one, which it
// can only have read from the user's own store, and reaches no route.
var mcpMisnamed = map[string]string{"delete_folder": "folder", "empty_folder": "folder", "mark_folder_read": "account",
	"discard_draft": "subject", "delete_identity": "email", "delete_signature": "name", "remove_account": "account",
	"send_message": "draft", "create_event": "calendar", "update_event": "event", "respond_to_event": "event", "delete_event": "event"}

// mcpSeededArgs puts the IDs of what seedMailbox and seedSettings made in
// the arguments a tool takes by these names, and confirms what asks for it,
// so the call reaches the route behind the tool.
func mcpSeededArgs(t *testing.T, args map[string]any, tool *mcp.Tool, m managedMCPMailbox, calendarID string, settings map[string]any) {
	t.Helper()
	var schema struct {
		Properties map[string]any `json:"properties"`
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err == nil {
		err = json.Unmarshal(raw, &schema)
	}
	if err != nil {
		t.Fatalf("%s input schema: %v", tool.Name, err)
	}
	seeded := map[string]any{"account_id": m.accountID, "folder_id": m.inboxID, "message_id": m.messageIDs[0], "message_ids": []string{m.messageIDs[0]},
		"event_id": m.eventID, "contact_id": m.contactID, "draft_id": m.draftID, "subject": "Lunch on Friday?", "body": "See you.", "calendar_id": calendarID, "confirm": true,
		"time_zone": "Europe/Rome", "start": "2026-12-10T10:00", "end": "2026-12-10T11:00", "response": "accepted"}
	for name, value := range settings {
		seeded[name] = value
	}
	for name, value := range mcpSeededOverrides(tool.Name, settings) {
		seeded[name] = value
	}
	for name, value := range seeded {
		if _, ok := schema.Properties[name]; ok {
			args[name] = value
		}
	}
}

// mcpNotFound are a tool's answers to an ID that is not the user's, and
// the calendar tools' answers when they look for the calendar in the
// central database, which holds no user's calendars in managed mode.
var mcpNotFound = []string{"no account with that ID", "no folder with that ID", "no message with that ID", "no message being sent with that ID",
	"no such event", "no such contact", "no such calendar", "404 page not found",
	"could not verify the calendar", "this calendar can't answer invitations"}

// Every tool answers an Aura token in managed mode: each request it makes
// is one the managed routes serve, and with the IDs of the user's own mail
// it finds them. Each tool gets a mailbox of its own, so one that deletes
// leaves the next tool's alone.
func TestManagedMCPEveryToolAnswersForAnAuraToken(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	log := f.recordRoutes()
	tools := mcpListedTools(t, alex)
	if len(tools) != len(mcpToolScopes) {
		t.Fatalf("%d tools listed, %d known", len(tools), len(mcpToolScopes))
	}
	for i, tool := range tools {
		t.Run(tool.Name, func(t *testing.T) {
			prefix := "t" + strings.ReplaceAll(tool.Name, "_", "")
			mailbox := f.seedMailbox(t, managedMCPAlex, prefix, prefix+"@example.org", "Lunch on Friday?")
			settings := f.seedSettings(t, alex, managedMCPAlex, mailbox)
			settings["address"] = prefix + "@example.org"
			log.take()
			for _, pass := range []string{"placeholders", "misnamed", "seeded"} {
				args := mcpPlaceholderArgs(t, tool)
				if pass != "placeholders" {
					mcpSeededArgs(t, args, tool, mailbox, prefix+"-calendar", settings)
				}
				if pass == "misnamed" {
					if mcpMisnamed[tool.Name] == "" {
						continue
					}
					args[mcpMisnamed[tool.Name]] = "Another"
				}
				result, err := alex.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				text := mcpResultText(result)
				requests, missing := log.take()
				t.Logf("%s (#%d): error %v: %.300s; requests %v", pass, i, result.IsError, text, requests)
				if pass == "misnamed" && (!strings.Contains(text, "which is ") || len(requests) > 0) {
					t.Errorf("misnamed: %s; requests %v", text, requests)
				}
				for _, broken := range mcpToolBroken {
					if strings.Contains(text, broken) {
						t.Errorf("%s: answers %q", pass, text)
					}
				}
				if len(missing) > 0 {
					t.Errorf("%s: no managed route for %v", pass, missing)
				}
				if pass == "seeded" && len(requests) == 0 && mcpSeededReachesRoute[tool.Name] {
					t.Errorf("seeded: reached no route: %s", text)
				}
				if pass == "seeded" && !mcpSeededNotFound[tool.Name] {
					for _, notFound := range mcpNotFound {
						if strings.Contains(text, notFound) {
							t.Errorf("seeded: does not find the user's own: %s", text)
						}
					}
				}
			}
		})
	}
}

// tools/list shows an Aura token every tool, as a personal token holding
// every scope sees them.
func TestManagedMCPToolsListForAnAuraToken(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, all, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	var personal, managed []string
	for _, tool := range mcpListedTools(t, mcpConnect(t, srv, all)) {
		personal = append(personal, tool.Name)
	}
	f := newManagedMCPFixture(t)
	for _, tool := range mcpListedTools(t, f.session(t, managedMCPAlex)) {
		managed = append(managed, tool.Name)
	}
	slices.Sort(personal)
	slices.Sort(managed)
	if len(managed) != len(mcpToolScopes) || !slices.Equal(personal, managed) {
		t.Fatalf("managed lists %v\npersonal lists %v", managed, personal)
	}
}
