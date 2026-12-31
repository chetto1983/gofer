package handler

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpNamedEvent is a calendar tool's call on h's event edit-event, without the
// title. reached counts what gets past Gofer to the calendar's provider.
type mcpNamedEvent struct {
	tool    string
	args    map[string]any
	h       *Handler
	reached *int
}

// mcpNamedEvents are the calls that change, answer and delete an event titled
// title: a single one, or with series every date of the series it is one of,
// which its provider titles Original series.
func mcpNamedEvents(t *testing.T, title string, series bool) []mcpNamedEvent {
	t.Helper()
	updated, answered, deleted := 0, 0, 0

	update := calendarUpdateFixture(t)
	if series {
		update, _ = calendarSeriesFixture(t)
		read := update.calendarReadSeries
		update.calendarReadSeries = func(ctx context.Context, source storage.CalendarSource, id string) (calendar.RemoteEvent, error) {
			updated++
			return read(ctx, source, id)
		}
	}
	update.calendarUpdateEvent = func(_ context.Context, _ storage.CalendarSource, existing storage.CalendarEvent, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		updated++
		remote := calendarCreatedRemote(draft)
		remote.RemoteID, remote.ETag, remote.ICalUID = existing.RemoteID, `"v2"`, existing.ICalUID
		if draft.Recurrence != nil {
			remote.Recurrence = []byte(`["RRULE:` + calendarRecurrenceRule(draft) + `"]`)
		}
		return remote, nil
	}

	respond := calendarResponseFixture(t, series)
	read, send := respond.calendarReadResponse, respond.calendarSendResponse
	respond.calendarReadResponse = func(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, scope string) (calendarResponseTarget, error) {
		answered++
		return read(ctx, source, event, scope)
	}
	respond.calendarSendResponse = func(ctx context.Context, source storage.CalendarSource, event storage.CalendarEvent, target calendarResponseTarget, response string) (calendarResponseResult, error) {
		answered++
		return send(ctx, source, event, target, response)
	}

	remove := calendarUpdateFixture(t)
	if series {
		var master calendar.RemoteEvent
		remove, master = calendarSeriesFixture(t)
		// Gofer deletes a series at the version it holds for the date.
		master.ETag = `"occurrence-v1"`
		remove.calendarReadSeries = func(context.Context, storage.CalendarSource, string) (calendar.RemoteEvent, error) {
			deleted++
			return master, nil
		}
	}
	remove.calendarDeleteEvent = func(context.Context, storage.CalendarSource, storage.CalendarEvent) error {
		deleted++
		return nil
	}

	calls := []mcpNamedEvent{
		{"update_event", map[string]any{"summary": "Dinner"}, update, &updated},
		{"respond_to_event", map[string]any{"response": "accepted", "recipients": []string{"host@example.com"}}, respond, &answered},
		{"delete_event", map[string]any{"confirm": true}, remove, &deleted},
	}
	for _, c := range calls {
		c.args["event_id"] = "edit-event"
		if series {
			c.args["series"] = true
		}
		if _, err := c.h.db.Write().Exec(`UPDATE calendar_events SET summary = ? WHERE id = 'edit-event'`, title); err != nil {
			t.Fatal(err)
		}
	}
	return calls
}

// mcpCalendarState is every event h holds.
func mcpCalendarState(t *testing.T, h *Handler) string {
	t.Helper()
	rows, err := h.db.Read().QueryContext(t.Context(), `SELECT id, summary, etag, response_status, is_deleted FROM calendar_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var id, summary, etag, response, deleted string
		if err := rows.Scan(&id, &summary, &etag, &response, &deleted); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%q\n", []string{id, summary, etag, response, deleted})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// mcpRefusedName calls c's tool with each wrong value of n, with none and with
// null. Every call must be refused before the provider is asked anything, a
// wrong one with the real name of what.
func mcpRefusedName(t *testing.T, session *mcp.ClientSession, c mcpNamedEvent, n mcpNamed, what string) {
	t.Helper()
	before := mcpCalendarState(t, c.h)
	refused := func(label string, args map[string]any, want string) {
		t.Helper()
		failed, text := managedCalendarCall(t, session, c.tool, args)
		effect, message := mcpNotSentEffect(t, c.tool, text)
		if !failed || !strings.Contains(message, want) || (mcpSendTools[c.tool] && effect != "none") {
			t.Errorf("%s with %s: %v %s, want %s", c.tool, label, failed, text, want)
		}
		if *c.reached != 0 || mcpCalendarState(t, c.h) != before {
			t.Fatalf("%s with %s: something changed, or the provider was asked (%d times)", c.tool, label, *c.reached)
		}
	}
	right := mcpWith(c.args, n.argument, n.real)
	for _, wrong := range n.wrong {
		refused(fmt.Sprintf("%q", wrong), mcpWith(right, n.argument, wrong), n.argument+" must be "+what+", which is "+mcpQuotedName(n.real))
	}
	missing := maps.Clone(right)
	delete(missing, n.argument)
	refused("no name", missing, `missing properties: ["`+n.argument+`"]`)
	refused("a null name", mcpWith(right, n.argument, nil), "/properties/"+n.argument)
}

// The calendar's changes name their event: a wrong or missing title changes
// nothing and emails nobody, and the right one, however it is spaced, goes on.
func TestMCPCalendarChangesNameTheirEvent(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		series       bool
		title        mcpNamed
		// Titles that are wrong besides those of mcpName.
		wrong []string
	}{
		{"a title", "Original", false, mcpName("event", "Original", " Original\n"), []string{" ", "Untitled event", "Dinner"}},
		{"a title on two lines", "Lunch\r\n on  Friday?", false, mcpName("event", "Lunch on Friday?", "Lunch  on Friday?"), nil},
		{"a character that shows as nothing", "Lunch\u200b", false, mcpName("event", "Lunch\u200b", "Lunch\u200b "), []string{"Lunch"}},
		{"no title", "", false, mcpName("event", "Untitled event", "Untitled  event"), []string{" ", "(no subject)"}},
		{"a title of spaces", " \t", false, mcpName("event", "Untitled event", "Untitled event "), []string{" \t"}},
		// Named by the date whose ID it is, as list_events shows it.
		{"a series", "Original", true, mcpName("event", "Original", "Original "), []string{"Original series"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.title.wrong = append(tc.title.wrong, tc.wrong...)
			for _, c := range mcpNamedEvents(t, tc.stored, tc.series) {
				session := mcpCalendarSession(t, c.h, []string{MCPScopeCalendarManage})
				mcpRefusedName(t, session, c, tc.title, "the event's title")
				before := mcpCalendarState(t, c.h)
				failed, text := managedCalendarCall(t, session, c.tool, mcpWith(c.args, "event", tc.title.spaced))
				// Gofer shows an answer to a series once it reads the series again.
				changed := mcpCalendarState(t, c.h) != before || tc.series
				if failed || *c.reached == 0 || !changed {
					t.Errorf("%s with the right title, provider asked %d times: %s", c.tool, *c.reached, text)
				}
			}
		})
	}
}

// What has no name is called what the web app calls it, in the language of the
// request.
func TestMCPShownNameIsInTheRequestsLanguage(t *testing.T) {
	italian, ok := i18n.FromSetting("it")
	if !ok {
		t.Fatal("no Italian")
	}
	ctx := i18n.WithLocale(t.Context(), italian)
	for untitled, want := range map[string]string{"calendar.untitled_event": "Evento senza titolo", "calendar.untitled_calendar": "Calendario senza titolo"} {
		if got := mcpShownName(ctx, " ", untitled); got != want {
			t.Errorf("%s = %q, want %q", untitled, got, want)
		}
		if got := mcpShownName(ctx, " Team\r\n lunch", untitled); got != "Team lunch" {
			t.Errorf("a real name is shown as %q", got)
		}
	}
}

// create_event names its calendar and the calendar's account: a wrong or missing
// name invites nobody.
func TestMCPCreateEventNamesItsCalendar(t *testing.T) {
	for _, tc := range []struct {
		stored string
		name   mcpNamed
	}{
		{"Work", mcpName("calendar", "Work", " Work\n")},
		{"", mcpName("calendar", "Untitled calendar", "Untitled  calendar")},
	} {
		t.Run(tc.name.real, func(t *testing.T) {
			h := calendarCreateFixture(t)
			if _, err := h.db.Write().Exec(`UPDATE calendar_sources SET name = ? WHERE id = 'one-source'`, tc.stored); err != nil {
				t.Fatal(err)
			}
			created := 0
			h.calendarCreateEvent = func(_ context.Context, _ storage.CalendarSource, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
				created++
				return calendarCreatedRemote(draft), nil
			}
			session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
			c := mcpNamedEvent{"create_event", mcpLunchArgs("one-source", tc.name.spaced, " ONE@example.com"), h, &created}
			mcpRefusedName(t, session, c, tc.name, "the calendar's name")
			mcpRefusedName(t, session, c, mcpNamedAddress("account", "one@example.com"), "the account's address")
			if failed, text := managedCalendarCall(t, session, c.tool, c.args); failed || created != 1 {
				t.Fatalf("the right name, %d created: %s", created, text)
			}
		})
	}
}

// Two accounts keep a calendar of one name each: the account says which gets
// the event, and two wrong names are told at once.
func TestMCPCalendarIsNamedWithItsAccount(t *testing.T) {
	h := calendarCreateFixture(t)
	if _, err := h.db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, email_sync_enabled) VALUES ('club-account', 'one', 'gmail', 'club@example.com', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := h.db.ReplaceCalendarSources(t.Context(), "one", "club-account", "gmail", []storage.CalendarSource{{ID: "club-source", RemoteID: "primary", Name: "one", AccessRole: "owner", IsSelected: true}}); err != nil {
		t.Fatal(err)
	}
	var created []string
	h.calendarCreateEvent = func(_ context.Context, source storage.CalendarSource, draft calendar.EventDraft) (calendar.RemoteEvent, error) {
		created = append(created, source.ID)
		return calendarCreatedRemote(draft), nil
	}
	session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage})
	refused := func(args map[string]any, want string) {
		t.Helper()
		_, text := managedCalendarCall(t, session, "create_event", args)
		if effect, message := mcpNotSentEffect(t, "create_event", text); effect != "none" || message != want {
			t.Errorf("%v: %s, want %s", args, text, want)
		}
	}
	refused(mcpLunchArgs("one-source", "one", "club@example.com"), `account must be the account's address, which is "one@example.com"`)
	refused(mcpLunchArgs("club-source", "one", "one@example.com"), `account must be the account's address, which is "club@example.com"`)
	refused(mcpLunchArgs("club-source", "Club", "one@example.com"), `calendar must be the calendar's name, which is "one"`+"\n"+`account must be the account's address, which is "club@example.com"`)
	if len(created) != 0 {
		t.Fatalf("a refused call created an event on %v", created)
	}
	if failed, text := managedCalendarCall(t, session, "create_event", mcpLunchArgs("club-source", "one", "club@example.com")); failed || len(created) != 1 || created[0] != "club-source" {
		t.Fatalf("by its own account, on %v: %s", created, text)
	}
}

// Another person's event or calendar, and one of a mailbox the token may not
// reach, answer as an ID of nothing does, whether the name is right or wrong:
// the refusal neither shows the name nor confirms a guess.
func TestMCPCalendarChangesDoNotNameWhatTheCallerMayNotSee(t *testing.T) {
	h := mcpCalendarFixture(t)
	for _, tc := range []struct {
		whose, eventID, title, calendarID, calendar, account string
		mailboxes                                            []string
	}{
		{"another person's", "two-event", "Not yours", "two-source", "two", "two@example.com", nil},
		{"a mailbox out of reach", "edit-event", "Original", "one-source", "one", "one@example.com", []string{mcpOwnMailboxKey("other-account")}},
	} {
		t.Run(tc.whose, func(t *testing.T) {
			session := mcpCalendarSession(t, h, []string{MCPScopeCalendarManage}, tc.mailboxes...)
			before := mcpCalendarState(t, h)
			for _, c := range []struct {
				tool, idArgument, nameArgument, id, name string
				args                                     map[string]any
			}{
				{"update_event", "event_id", "event", tc.eventID, tc.title, map[string]any{"summary": "Dinner"}},
				{"respond_to_event", "event_id", "event", tc.eventID, tc.title, map[string]any{"response": "accepted"}},
				{"delete_event", "event_id", "event", tc.eventID, tc.title, map[string]any{"confirm": true}},
				{"create_event", "calendar_id", "calendar", tc.calendarID, tc.calendar, mcpLunchArgs("", "", tc.account)},
			} {
				for _, name := range []string{c.name, "x", ""} {
					args := mcpWith(c.args, c.nameArgument, name)
					failed, got := managedCalendarCall(t, session, c.tool, mcpWith(args, c.idArgument, c.id))
					_, want := managedCalendarCall(t, session, c.tool, mcpWith(args, c.idArgument, "nowhere"))
					if !failed || got != want || !strings.Contains(got, "no such ") {
						t.Errorf("%s named %q: %v %s, want the answer to an ID of nothing, %s", c.tool, name, failed, got, want)
					}
				}
			}
			if mcpCalendarState(t, h) != before {
				t.Error("something changed")
			}
		})
	}
}
