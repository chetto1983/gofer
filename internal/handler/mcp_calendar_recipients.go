package handler

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpRecipientsKey holds, in the context of an MCP calendar call, who the
// caller says the call emails (mcpDeclaredRecipients).
type mcpRecipientsKey struct{}

type mcpDeclaredRecipients struct {
	declared []string
	own      map[string]bool
}

// withMCPRecipients marks ctx as a call that emails only declared, besides
// the user's own addresses in own (lower-cased). The calendar code that
// emails guests or organizers checks it with calendarCheckEmailed, where it
// knows who it emails.
func withMCPRecipients(ctx context.Context, declared []string, own map[string]bool) context.Context {
	return context.WithValue(ctx, mcpRecipientsKey{}, mcpDeclaredRecipients{declared: declared, own: own})
}

// mcpCalendarRecipients is ctx for an MCP call on event that declared
// declared. The user's own addresses, those of the event's account and its
// identities, may be named too.
func (h *Handler) mcpCalendarRecipients(ctx context.Context, userID string, event storage.CalendarEvent, source storage.CalendarSource, declared []string) context.Context {
	identities, _ := h.db.ListAccountIdentities(ctx, userID, source.AccountID)
	own := map[string]bool{}
	for _, address := range ownAddresses(&models.Account{Email: event.AccountEmail}, identities) {
		own[address] = true
	}
	return withMCPRecipients(ctx, declared, own)
}

// calendarCheckEmailed refuses a calendar change that would email people
// other than those its MCP call declared, or leave out one it emails. groups
// are everyone the change emails, by Gofer or by the provider, with organizer
// left out. Outside an MCP call (the web app) it checks nothing, and a change
// that emails nobody needs no declared recipients.
func calendarCheckEmailed(ctx context.Context, organizer string, groups ...[]calendar.GuestDraft) error {
	call, ok := ctx.Value(mcpRecipientsKey{}).(mcpDeclaredRecipients)
	if !ok {
		return nil
	}
	organizer = mcpBareAddress(organizer)
	seen := map[string]bool{}
	var emailed []string
	for _, guests := range groups {
		for _, guest := range guests {
			address := mcpBareAddress(guest.Email)
			if address == "" || address == organizer || seen[address] {
				continue
			}
			seen[address] = true
			emailed = append(emailed, address)
		}
	}
	if len(emailed) == 0 {
		return nil
	}
	if err := mcpMatchRecipients(call.declared, emailed, call.own, "this change emails"); err != nil {
		return calendarRecipientsError{err}
	}
	return nil
}

// calendarRecipientsError is a refused calendar change. It reads as the
// refusal alone, and the edit and delete pages show it as they show a change
// Gofer can't make (errCalendarUpdateUnsupported).
type calendarRecipientsError struct{ error }

func (e calendarRecipientsError) Unwrap() []error {
	return []error{e.error, errCalendarUpdateUnsupported}
}

// calendarResponseOrganizer is who an answer to target goes to: the organizer
// a CalDAV reply is mailed to (or the server tells), or the one the provider
// tells.
func calendarResponseOrganizer(target calendarResponseTarget) []calendar.GuestDraft {
	organizer := target.Event.OrganizerEmail
	if target.CalDAV != nil && target.CalDAV.Selected != nil {
		if prop := target.CalDAV.Selected.Props.Get("ORGANIZER"); prop != nil {
			organizer = calendarReplyAddress(prop.Value)
		}
	}
	return []calendar.GuestDraft{{Email: organizer}}
}

// calendarEmailsChecked reports whether ctx is an MCP call whose emails
// calendarCheckEmailed checks, so who a change emails must be known.
func calendarEmailsChecked(ctx context.Context) bool {
	_, ok := ctx.Value(mcpRecipientsKey{}).(mcpDeclaredRecipients)
	return ok
}

// calendarCheckEmailedAttendees is calendarCheckEmailed for a provider
// event's attendees as the provider stores them, with guests besides.
func calendarCheckEmailedAttendees(ctx context.Context, organizer string, attendees json.RawMessage, guests []calendar.GuestDraft) error {
	if !calendarEmailsChecked(ctx) {
		return nil
	}
	current, err := calendarMeetingGuests(attendees)
	if err != nil {
		return err
	}
	return calendarCheckEmailed(ctx, strings.TrimSpace(organizer), current, guests)
}
