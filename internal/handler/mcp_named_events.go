package handler

import (
	"context"
	"errors"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpShownName names an event or a calendar by its saved name. One without a
// name is called what the web app calls it, by the message key untitled: the
// tools that list it leave the name empty, which would tell a person nothing.
func mcpShownName(ctx context.Context, stored, untitled string) string {
	if name := mcpOneSpacing(stored); name != "" {
		return name
	}
	return i18n.T(ctx, untitled)
}

// mcpNamedCalendarEvent is mcpCalendarEvent for a call that names the event,
// refused unless title is the event's. A date of a series is named by its own
// title, also when the call is for the whole series.
func (h *Handler) mcpNamedCalendarEvent(ctx context.Context, userID, eventID, title string) (storage.CalendarEvent, storage.CalendarSource, error) {
	event, source, err := h.mcpCalendarEvent(ctx, userID, eventID)
	if err != nil {
		return event, source, err
	}
	return event, source, mcpCheckName("event", "the event's title", title, mcpShownName(ctx, event.Summary, "calendar.untitled_event"))
}

// mcpCheckCalendarName refuses name and account unless they are those of the
// caller's calendar source: two accounts can each have a calendar of one name.
func (h *Handler) mcpCheckCalendarName(ctx context.Context, userID string, source storage.CalendarSource, name, account string) error {
	owner, err := h.mcpOneAccount(ctx, userID, source.AccountID)
	if err != nil {
		return err
	}
	return errors.Join(mcpCheckName("calendar", "the calendar's name", name, mcpShownName(ctx, source.Name, "calendar.untitled_calendar")), mcpCheckAccountName(owner, account))
}
