package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpNotSentEffect reads tool's error: the effect it states, empty when it is
// plain text, and its message.
func mcpNotSentEffect(t *testing.T, tool, text string) (string, string) {
	t.Helper()
	var refusal struct{ Outcome, Code, Message, Effect string }
	if json.Unmarshal([]byte(text), &refusal) != nil {
		return "", text
	}
	if refusal.Outcome != "rejected" || refusal.Code != "not_sent" {
		t.Errorf("%s refused with %+v", tool, refusal)
	}
	return refusal.Effect, refusal.Message
}

// A client that isn't told what a failed send did must take it for one that may have gone out.
func TestMCPSendSaysWhenNothingWentOut(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	effect := func(tool string, args map[string]any) (string, string) {
		t.Helper()
		_, isErr, text := call(tool, args)
		if !isErr {
			t.Fatalf("%s with %v was not refused: %s", tool, args, text)
		}
		return mcpNotSentEffect(t, tool, text)
	}
	to := []string{"alex@example.net"}
	for _, c := range []struct {
		tool, why string
		args      map[string]any
	}{
		{"send_message", "before the call is read", map[string]any{"from": "owner@example.com", "to": to, "body": "Noon?", "html_body": "<p>One?</p>"}},
		{"send_message", "by the tool", map[string]any{"from": "nobody@example.org", "to": to, "body": "Noon?"}},
		{"send_message", "by the compose form", map[string]any{"from": "owner@example.com", "to": []string{"not an address"}, "body": "Noon?"}},
		{"send_message", "by the schedule form", map[string]any{"from": "owner@example.com", "to": to, "body": "Noon?", "send_at": "2020-12-01T10:00:00Z"}},
		{"reply_to_message", "for a missing argument", map[string]any{"message_id": "1", "body": "Yes"}},
		{"reply_to_message", "by the tool", map[string]any{"message_id": "999999", "original_subject": "Lunch", "from": "owner@example.com", "recipients": to, "body": "Yes"}},
		{"forward_message", "by the tool", map[string]any{"message_id": "999999", "from": "owner@example.com", "original_subject": "Lunch", "to": to}},
	} {
		if got, message := effect(c.tool, c.args); got != "none" || message == "" {
			t.Errorf("%s refused %s: effect %q, message %q", c.tool, c.why, got, message)
		}
	}

	if _, err := db.Write().Exec(`CREATE TRIGGER full BEFORE INSERT ON outgoing_sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if got, message := effect("send_message", map[string]any{"from": "owner@example.com", "to": to, "body": "Noon?"}); got != "" {
		t.Errorf("a failure while the message is queued has effect %q: %s", got, message)
	}
}

// mcpEventEffect calls a calendar tool that must fail, and checks whether its
// error says that nothing went out.
func mcpEventEffect(t *testing.T, session *mcp.ClientSession, why, tool string, args map[string]any, want string) {
	t.Helper()
	failed, text := managedCalendarCall(t, session, tool, args)
	if !failed {
		t.Fatalf("%s did not fail %s: %s", tool, why, text)
	}
	if got, message := mcpNotSentEffect(t, tool, text); got != want || message == "" {
		t.Errorf("%s failed %s: effect %q, want %q: %s", tool, why, got, want, text)
	}
}

// mcpWith is args with name set to value.
func mcpWith(args map[string]any, name string, value any) map[string]any {
	changed := maps.Clone(args)
	changed[name] = value
	return changed
}

func mcpLunchArgs(calendarID, calendar, account string) map[string]any {
	return map[string]any{"calendar_id": calendarID, "calendar": calendar, "account": account, "summary": "Lunch on Friday?", "start": "2026-10-09T12:30", "end": "2026-10-09T13:30",
		"time_zone": "Europe/Rome", "guests": []string{"blake@example.com"}}
}

func TestMCPCreateEventSaysWhenNothingWentOut(t *testing.T) {
	h := calendarCreateFixture(t)
	var failure error
	h.calendarCreateEvent = func(_ context.Context, _ storage.CalendarSource, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		return calendarCreatedRemote(draft), failure
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	lunch := mcpLunchArgs("one-source", "one", "one@example.com")
	mcpEventEffect(t, session, "before the call is read", "create_event", mcpWith(lunch, "guests", "blake@example.com"), "none")
	mcpEventEffect(t, session, "by the tool", "create_event", mcpWith(lunch, "calendar_id", "nowhere"), "none")
	mcpEventEffect(t, session, "for its calendar's name", "create_event", mcpWith(lunch, "calendar", "Home"), "none")
	mcpEventEffect(t, session, "by the event form", "create_event", mcpWith(lunch, "end", "2026-10-09T11:30"), "none")

	failure = calendarCreateProviderError{http.StatusForbidden}
	mcpEventEffect(t, session, "refused by the provider", "create_event", lunch, "")
	failure = context.DeadlineExceeded
	lunch["request_id"] = "cc77e9f1-81da-4fe3-9566-cd3b7e01700c"
	mcpEventEffect(t, session, "at the provider", "create_event", lunch, "")
	// The try before may have invited the guests, with other details.
	mcpEventEffect(t, session, "for a request ID already used", "create_event", mcpWith(lunch, "summary", "Lunch on Monday?"), "")
	failure = nil
	if _, err := h.db.Write().Exec(`CREATE TRIGGER full BEFORE INSERT ON calendar_events BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	mcpEventEffect(t, session, "after the provider saved it", "create_event", lunch, "")
}

func TestMCPUpdateEventSaysWhenNothingWentOut(t *testing.T) {
	h := calendarUpdateFixture(t)
	var failure error
	update := h.calendarUpdateEvent
	h.calendarUpdateEvent = func(ctx context.Context, source storage.CalendarSource, existing storage.CalendarEvent, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		if err := calendarCheckEmailed(ctx, "one@example.com", draft.Guests); err != nil {
			return calendar.RemoteEvent{}, err
		}
		if failure != nil {
			return calendar.RemoteEvent{}, failure
		}
		return update(ctx, source, existing, draft)
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	guests := []string{"blake@example.com"}
	args := map[string]any{"event_id": "edit-event", "event": "Original", "guests": guests, "recipients": guests}
	mcpEventEffect(t, session, "before the call is read", "update_event", mcpWith(args, "guests", "blake@example.com"), "none")
	mcpEventEffect(t, session, "by the tool", "update_event", mcpWith(args, "event_id", "missing"), "none")
	mcpEventEffect(t, session, "for the event's title", "update_event", mcpWith(args, "event", "Another"), "none")
	mcpEventEffect(t, session, "by the event form", "update_event", mcpWith(args, "time_zone", "Not/AZone"), "none")
	mcpEventEffect(t, session, "for its recipients", "update_event", mcpWith(args, "recipients", []string{"eve@example.org"}), "none")

	// The provider's own refusals answer 409 and 403, as the ones before it do.
	for _, failure = range []error{context.DeadlineExceeded, errCalendarUpdateConflict, errCalendarUpdateUnsupported} {
		mcpEventEffect(t, session, "at the provider", "update_event", args, "")
	}
	failure = nil
	if _, err := h.db.Write().Exec(`CREATE TRIGGER full BEFORE UPDATE ON calendar_events BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	mcpEventEffect(t, session, "after the provider saved it", "update_event", args, "")
}

// mcpQueueEventReply queues an emailed answer to the CalDAV event at remoteID.
func mcpQueueEventReply(ctx context.Context, db *storage.DB, source storage.CalendarSource, remoteID string) error {
	_, err := db.QueueCalendarReply(ctx, storage.CalendarReplyJob{UserID: source.UserID, SourceID: source.ID, ResourceID: remoteID, RemoteID: remoteID, Version: `"v1"`, Response: "declined", Payload: "{}"},
		storage.QueueOutgoingSendInput{AccountID: source.AccountID, Transport: "smtp", EnvelopeFrom: "alex@example.com", EnvelopeRecipients: []string{"host@example.com"}, MIMEData: []byte("answer"), MessageJSON: []byte("{}")})
	return err
}

func TestMCPRespondToEventSaysWhenNothingWentOut(t *testing.T) {
	h := calendarResponseFixture(t, false)
	h.calendarSendResponse = func(context.Context, storage.CalendarSource, storage.CalendarEvent, calendarResponseTarget, string) (calendarResponseResult, error) {
		return calendarResponseResult{}, context.DeadlineExceeded
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	args := map[string]any{"event_id": "edit-event", "event": "Original", "response": "accepted", "recipients": []string{"host@example.com"}}
	mcpEventEffect(t, session, "before the call is read", "respond_to_event", mcpWith(args, "recipients", "host@example.com"), "none")
	mcpEventEffect(t, session, "by the tool", "respond_to_event", mcpWith(args, "event_id", "missing"), "none")
	mcpEventEffect(t, session, "for the event's title", "respond_to_event", mcpWith(args, "event", "Another"), "none")
	mcpEventEffect(t, session, "by the response form", "respond_to_event", mcpWith(args, "response", "perhaps"), "none")
	mcpEventEffect(t, session, "for its recipients", "respond_to_event", mcpWith(args, "recipients", []string{"eve@example.org"}), "none")

	mcpEventEffect(t, session, "at the provider", "respond_to_event", args, "")
	mcpEventEffect(t, session, "after an answer that may have gone out", "respond_to_event", args, "")

	if _, err := h.db.Write().Exec(`UPDATE calendar_sources SET provider = 'caldav' WHERE id = 'one-source'`); err != nil {
		t.Fatal(err)
	}
	if err := mcpQueueEventReply(t.Context(), h.db, storage.CalendarSource{UserID: "one", ID: "one-source", AccountID: "one-account"}, "remote-event"); err != nil {
		t.Fatal(err)
	}
	mcpEventEffect(t, session, "while an answer is being emailed", "respond_to_event", args, "")
}

// In managed mode other routes serve the same tools, here with a CalDAV
// server that emails the guests itself.
func TestManagedMCPCalendarSaysWhenNothingWentOut(t *testing.T) {
	c := newManagedCalendar(t)
	lunch := mcpLunchArgs(managedCalendarSource, "Work", "alex@example.com")
	meeting := map[string]any{"event_id": "alex-meeting", "event": "Planning", "summary": "Planning moved", "recipients": []string{"blake@example.com"}}
	answer := map[string]any{"event_id": "alex-standup", "event": "Standup", "series": true, "response": "accepted", "recipients": []string{"host@example.com"}}
	eve := []string{"eve@example.org"}
	mcpEventEffect(t, c.alex, "by the event form", "create_event", mcpWith(lunch, "end", "2026-10-09T11:30"), "none")
	mcpEventEffect(t, c.alex, "for inviting its organizer", "create_event", mcpWith(lunch, "guests", []string{"alex@example.com"}), "none")
	mcpEventEffect(t, c.alex, "by the event form", "update_event", mcpWith(meeting, "time_zone", "Not/AZone"), "none")
	mcpEventEffect(t, c.alex, "for its recipients", "update_event", mcpWith(meeting, "recipients", eve), "none")
	mcpEventEffect(t, c.alex, "for its recipients", "respond_to_event", mcpWith(answer, "recipients", eve), "none")
	if puts := c.dav.written(); len(puts) != 0 {
		t.Fatalf("refused calls wrote %v", puts)
	}

	c.dav.failWrites()
	mcpEventEffect(t, c.alex, "at the server", "create_event", lunch, "")
	mcpEventEffect(t, c.alex, "at the server", "update_event", meeting, "")
	mcpEventEffect(t, c.alex, "at the server", "respond_to_event", answer, "")
	mcpEventEffect(t, c.alex, "after an answer that may have gone out", "respond_to_event", answer, "")
	if puts := c.dav.written(); len(puts) != 3 {
		t.Fatalf("the server was asked to write %v", puts)
	}
	c.f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		event, err := db.GetCalendarEvent(t.Context(), managedMCPAlex, "alex-standup")
		if err != nil {
			return err
		}
		sources, err := db.ListSelectedCalendarSources(t.Context(), managedMCPAlex)
		if err != nil {
			return err
		}
		return mcpQueueEventReply(t.Context(), db, sources[0], event.RemoteID)
	})
	mcpEventEffect(t, c.alex, "while an answer is being emailed", "respond_to_event", answer, "")
}
