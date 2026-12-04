package handler

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A managed Gofer's MCP tools read and change the caller's own store: the
// caller's mail is there, and another user's IDs find nothing.

// managedMCPMailbox is what seedMailbox put in a user's own store.
type managedMCPMailbox struct {
	accountID, inboxID, draftID, eventID, contactID string
	// messageIDs are the inbox's messages, oldest first, as tools take them.
	messageIDs []string
}

// inStore runs fn on userID's own store.
func (f *managedMCPFixture) inStore(t *testing.T, userID string, fn func(*storage.DB) error) {
	t.Helper()
	if err := f.h.ownedMailbox.withUserDB(t.Context(), userID, fn); err != nil {
		t.Fatal(err)
	}
}

// seedMailbox gives the session's user, prefix, an account at address with
// an inbox holding one synced message per subject (the first with its body
// downloaded), a draft, a calendar event and a contact, all in the user's
// own store. Every ID it makes starts with prefix, but message IDs, which
// each store numbers from 1.
func (f *managedMCPFixture) seedMailbox(t *testing.T, session *mcp.ClientSession, userID, prefix, address string, subjects ...string) managedMCPMailbox {
	t.Helper()
	ctx := t.Context()
	// The first call makes the user.
	if _, result := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	account, err := f.accounts.CreateAccount(ctx, userID, &models.CreateAccountRequest{Provider: "imap", EmailAddress: address, DisplayName: prefix,
		IMAPHost: "imap.example.invalid", SMTPHost: "smtp.example.invalid", Username: address, Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	m := managedMCPMailbox{accountID: account.ID, inboxID: prefix + "-inbox", draftID: "<" + prefix + "-draft@example.com>", eventID: prefix + "-event"}
	f.inStore(t, userID, func(db *storage.DB) error {
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
			{ID: m.inboxID, AccountID: account.ID, RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
				CountsKnown: true, TotalCount: len(subjects), UnreadCount: len(subjects)},
			{ID: prefix + "-drafts", AccountID: account.ID, RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		}); err != nil {
			return err
		}
		received := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
		for i, subject := range subjects {
			internetID := "<" + prefix + "-" + strconv.Itoa(i) + "@example.com>"
			if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: account.ID, FolderID: m.inboxID, RemoteUID: uint32(i + 1),
				MessageID: internetID, Subject: subject, FromName: "Alex", FromEmail: "alex@example.com", DateSent: received.Add(time.Duration(i) * time.Hour),
				Snippet: subject + " preview", ToRecipients: []storage.Recipient{{Email: address}}}}); err != nil {
				return err
			}
			id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, account.ID, internetID)
			if err != nil {
				return err
			}
			m.messageIDs = append(m.messageIDs, strconv.FormatInt(id, 10))
			if i == 0 {
				path, err := f.h.ownedMailbox.blobStore.StoreBodyText(ctx, account.ID, id, []byte("Shall we try the new place on Friday at noon?"))
				if err != nil {
					return err
				}
				if err := db.UpdateMessageBodyInternal(ctx, id, path, "", "", subject+" preview", 0); err != nil {
					return err
				}
			}
		}
		if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: account.ID, FolderID: prefix + "-drafts", InternetMessageID: m.draftID,
			FromEmail: address, Subject: "Notes for Friday", ToRecipients: []storage.Recipient{{Email: "blake@example.com"}}}); err != nil {
			return err
		}
		if err := db.ReplaceCalendarSources(ctx, userID, account.ID, "caldav", []storage.CalendarSource{{ID: prefix + "-calendar", RemoteID: "personal", Name: "Personal", IsSelected: true}}); err != nil {
			return err
		}
		start := received.Add(48 * time.Hour)
		end := start.Add(time.Hour)
		if err := db.ReplaceCalendarEvents(ctx, userID, prefix+"-calendar", []storage.CalendarEvent{{ID: m.eventID, RemoteID: m.eventID, Summary: "Dentist", StartAt: &start, EndAt: &end}}, start.Add(-time.Hour), end.Add(time.Hour)); err != nil {
			return err
		}
		contact, err := db.SaveContact(ctx, userID, models.Contact{Name: "Blake", Email: "blake@example.com"})
		m.contactID = contact.ID
		return err
	})
	return m
}

func TestManagedMCPReadsTheUsersMail(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report")
	lunch := mailbox.messageIDs[0]

	folders, result := mcpCall[mcpListFoldersOut](t, alex, "list_folders", nil)
	found := false
	for _, folder := range folders.Folders {
		found = found || (folder.ID == mailbox.inboxID && folder.AccountID == mailbox.accountID)
	}
	if result.IsError || !found {
		t.Fatalf("list_folders = %+v (%s)", folders, mcpResultText(result))
	}

	page, result := mcpCall[mcpMessagePage](t, alex, "list_messages", map[string]any{"folder_id": mailbox.inboxID, "by_message": true})
	if result.IsError || !managedMCPPageHas(page, lunch, "Lunch on Friday?") {
		t.Fatalf("list_messages = %+v (%s)", page, mcpResultText(result))
	}

	message, result := mcpCall[mcpMessage](t, alex, "read_message", map[string]any{"message_id": lunch})
	if result.IsError || message.Subject != "Lunch on Friday?" || message.From.Email != "alex@example.com" || !strings.Contains(message.Body, "new place on Friday") {
		t.Fatalf("read_message = %+v (%s)", message, mcpResultText(result))
	}
	if _, err := time.Parse(time.RFC3339, message.Date); err != nil {
		t.Fatalf("read_message date %q: %v", message.Date, err)
	}
	// A body not downloaded yet is fetched through the mode's own route.
	// The server does not exist, so the message reads as what is stored.
	report, result := mcpCall[mcpMessage](t, alex, "read_message", map[string]any{"message_id": mailbox.messageIDs[1]})
	if result.IsError || report.Subject != "Re: the report" {
		t.Fatalf("read_message without a body = %+v (%s)", report, mcpResultText(result))
	}

	page, result = mcpCall[mcpMessagePage](t, alex, "search_messages", map[string]any{"query": "lunch"})
	if result.IsError || !managedMCPPageHas(page, lunch, "Lunch on Friday?") {
		t.Fatalf("search_messages = %+v (%s)", page, mcpResultText(result))
	}

	unread, result := mcpCall[mcpUnreadOut](t, alex, "get_unread_summary", nil)
	if result.IsError || unread.Unread != 2 || len(unread.Accounts) != 1 || unread.Accounts[0].AccountID != mailbox.accountID {
		t.Fatalf("get_unread_summary = %+v (%s)", unread, mcpResultText(result))
	}
}

func managedMCPPageHas(page mcpMessagePage, id, subject string) bool {
	for _, m := range page.Messages {
		if m.ID == id && m.Subject == subject && m.From.Email == "alex@example.com" {
			return true
		}
	}
	return false
}

// Sam, given Alex's IDs, gets the answer an ID that exists nowhere gets, and
// Alex's mail, draft, event and contact stay as they were. Sam has a mailbox
// of his own, so his store is open and numbers its messages from 1 too: his
// message and draft are 1 and 2, and Alex's third message, 3, is not in it.
func TestManagedMCPToolsCannotReachAnotherUsersMail(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex, sam := f.session(t, managedMCPAlex), f.session(t, managedMCPSam)
	theirs := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?", "Re: the report", "Tickets")
	f.seedMailbox(t, sam, managedMCPSam, "sam", "sam@example.org", "Quarterly numbers")
	message := theirs.messageIDs[2]

	answer := func(tool string, args map[string]any, ids ...string) string {
		t.Helper()
		_, result := mcpCall[map[string]any](t, sam, tool, args)
		text := mcpResultText(result)
		for _, id := range ids {
			text = strings.ReplaceAll(text, id, "ID")
		}
		return strconv.FormatBool(result.IsError) + " " + text
	}
	for _, tc := range []struct {
		tool         string
		theirs, none map[string]any
		ids          []string
	}{
		{"read_message", map[string]any{"message_id": message}, map[string]any{"message_id": "987654"}, []string{message, "987654"}},
		{"list_messages", map[string]any{"folder_id": theirs.inboxID}, map[string]any{"folder_id": "no-such-folder"}, []string{theirs.inboxID, "no-such-folder"}},
		{"list_folders", map[string]any{"account_id": theirs.accountID}, map[string]any{"account_id": "no-such-account"}, []string{theirs.accountID, "no-such-account"}},
		{"tag_messages", map[string]any{"message_ids": []string{message}, "tag": "Travel"}, map[string]any{"message_ids": []string{"987654"}, "tag": "Travel"}, []string{message, "987654"}},
		{"mark_messages", map[string]any{"message_ids": []string{message}, "read": true, "starred": true}, map[string]any{"message_ids": []string{"987654"}, "read": true, "starred": true}, []string{message, "987654"}},
		{"reply_to_message", map[string]any{"message_id": message, "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true}, map[string]any{"message_id": "987654", "recipients": []string{"alex@example.com"}, "body": "Sure.", "draft_only": true}, []string{message, "987654"}},
		{"discard_draft", map[string]any{"account_id": theirs.accountID, "draft_id": theirs.draftID}, map[string]any{"account_id": "no-such-account", "draft_id": "<none@example.com>"}, []string{theirs.accountID, theirs.draftID, "no-such-account", "<none@example.com>"}},
		{"read_event", map[string]any{"event_id": theirs.eventID}, map[string]any{"event_id": "no-such-event"}, []string{theirs.eventID, "no-such-event"}},
		{"read_contact", map[string]any{"contact_id": theirs.contactID}, map[string]any{"contact_id": "no-such-contact"}, []string{theirs.contactID, "no-such-contact"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			got, want := answer(tc.tool, tc.theirs, tc.ids...), answer(tc.tool, tc.none, tc.ids...)
			if got != want || !strings.HasPrefix(got, "true ") {
				t.Errorf("with Alex's IDs: %s\nwith IDs that exist nowhere: %s", got, want)
			}
		})
	}

	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		ctx := t.Context()
		email, err := db.GetEmailByIDForUser(ctx, message, managedMCPAlex)
		if err != nil || email == nil || email.IsRead || email.IsStarred || len(email.Labels) != 0 {
			t.Errorf("Alex's message is now %+v, %v", email, err)
		}
		if id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, theirs.accountID, theirs.draftID); err != nil || id == 0 {
			t.Errorf("Alex's draft is gone: %d, %v", id, err)
		}
		if _, err := db.GetCalendarEvent(ctx, managedMCPAlex, theirs.eventID); err != nil {
			t.Errorf("Alex's event: %v", err)
		}
		if contact, _, err := db.GetContactWithProfile(ctx, managedMCPAlex, theirs.contactID); err != nil || contact == nil || contact.IsDeleted {
			t.Errorf("Alex's contact is now %+v, %v", contact, err)
		}
		var sends int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM outgoing_sends`).Scan(&sends); err != nil || sends != 0 {
			t.Errorf("%d sends queued in Alex's store, %v", sends, err)
		}
		return nil
	})
}

// A draft of Alex's waiting to be sent is not saved over through MCP: the
// save would rewrite who its waiting send goes to.
func TestManagedMCPSaveDraftRefusesAQueuedDraft(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org")
	var sendID string
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), mailbox.accountID, mailbox.draftID)
		if err != nil {
			return err
		}
		send, err := db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{AccountID: mailbox.accountID, MessageID: localID, DraftID: mailbox.draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "me@example.org", EnvelopeRecipients: []string{"blake@example.com"},
			MIMEData: []byte("Subject: Notes for Friday\r\n\r\nSee you."), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		sendID = send.ID
		return err
	})
	_, result := mcpCall[mcpSendOut](t, alex, "save_draft", map[string]any{"draft_id": mailbox.draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."})
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a queued draft: %v %s", result.IsError, text)
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		send, err := db.GetOutgoingSend(t.Context(), sendID)
		if err == nil && (send.Status != storage.OutgoingSendPending || len(send.EnvelopeRecipients) != 1 || send.EnvelopeRecipients[0] != "blake@example.com") {
			t.Errorf("the waiting send is now %s to %v", send.Status, send.EnvelopeRecipients)
		}
		return err
	})
}

// mcpQueueBeforeDraftSave makes the next save_draft request find a send
// queued for its draft just before the save, as a send made at that moment in
// another window would: after the tool looked, before the save.
func mcpQueueBeforeDraftSave(h *Handler, queue func()) {
	routes := h.mcpDispatch
	var once sync.Once
	h.SetMCPDispatch(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/compose/draft" {
			once.Do(queue)
		}
		routes.ServeHTTP(w, r)
	}))
}

// queueDraft queues a send of Alex's draft to Blake, two hours from now,
// and returns its ID. It may run in its own goroutine, so a failure is
// reported, not fatal.
func (f *managedMCPFixture) queueDraft(t *testing.T, accountID, draftID string) string {
	ctx := t.Context()
	var sendID string
	err := f.h.ownedMailbox.withUserDB(ctx, managedMCPAlex, func(db *storage.DB) error {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID)
		if err != nil {
			return err
		}
		send, err := db.QueueOutgoingSend(ctx, storage.QueueOutgoingSendInput{AccountID: accountID, MessageID: localID, DraftID: draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "me@example.org", EnvelopeRecipients: []string{"blake@example.com"},
			MIMEData: []byte("Subject: Notes for Friday\r\n\r\nSee you."), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		sendID = send.ID
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return sendID
}

// checkQueuedToBlake fails the test unless send is still waiting, to Blake.
func (f *managedMCPFixture) checkQueuedToBlake(t *testing.T, sendID string) {
	t.Helper()
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		send, err := db.GetOutgoingSend(t.Context(), sendID)
		if err == nil && (send.Status != storage.OutgoingSendPending || !slices.Equal(send.EnvelopeRecipients, []string{"blake@example.com"})) {
			t.Errorf("the waiting send is now %s to %v", send.Status, send.EnvelopeRecipients)
		}
		return err
	})
}

// A send queued after save_draft looked, but before it saved, still stops
// the save: the check is made where the save is.
func TestManagedMCPSaveDraftRefusesADraftQueuedWhileSaving(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org")
	var sendID string
	mcpQueueBeforeDraftSave(f.h, func() { sendID = f.queueDraft(t, mailbox.accountID, mailbox.draftID) })
	_, result := mcpCall[mcpSendOut](t, alex, "save_draft", map[string]any{"draft_id": mailbox.draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."})
	if text := mcpResultText(result); sendID == "" || !result.IsError || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a draft queued while saving: %v %s", result.IsError, text)
	}
	f.checkQueuedToBlake(t, sendID)
}

// save_draft and a send of the same draft made at once: whichever comes
// first, the send goes to whom it was made for.
func TestManagedMCPSaveDraftRacesAQueuedSend(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org")
	for i := range 10 {
		draftID := "<race-" + strconv.Itoa(i) + "@example.com>"
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			_, err := db.SaveDraftMessage(t.Context(), storage.DraftMessageInput{AccountID: mailbox.accountID, FolderID: "alex-drafts", InternetMessageID: draftID,
				FromEmail: "me@example.org", Subject: "Notes for Friday", ToRecipients: []storage.Recipient{{Email: "blake@example.com"}}})
			return err
		})
		var sendID string
		var wg sync.WaitGroup
		wg.Go(func() { sendID = f.queueDraft(t, mailbox.accountID, draftID) })
		wg.Go(func() {
			result, err := alex.CallTool(t.Context(), &mcp.CallToolParams{Name: "save_draft", Arguments: map[string]any{"draft_id": draftID, "to": []string{"eve@example.org"}, "subject": "Notes for Friday", "body": "See you."}})
			if err != nil {
				t.Error(err)
			} else if text := mcpResultText(result); result.IsError && !strings.Contains(text, "waiting to be sent") {
				t.Errorf("save_draft: %s", text)
			}
		})
		wg.Wait()
		f.checkQueuedToBlake(t, sendID)
	}
}

// The first calls of a new user, made at once, open the user's store once
// and both answer.
func TestManagedMCPFirstCallsOfANewUserRace(t *testing.T) {
	f := newManagedMCPFixture(t)
	sessions := []*mcp.ClientSession{f.session(t, managedMCPAlex), f.session(t, managedMCPAlex)}
	var wg sync.WaitGroup
	for _, session := range sessions {
		wg.Go(func() {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_folders"})
			if err != nil {
				t.Errorf("list_folders: %v", err)
			} else if result.IsError {
				t.Errorf("list_folders: %s", mcpResultText(result))
			}
		})
	}
	wg.Wait()
	if users, identities := f.userCount(t); users != 1 || identities != 1 {
		t.Fatalf("%d users, %d identities", users, identities)
	}
}

// How often mail is checked is the caller's own setting: it is saved in the
// caller's store, through the managed route, and another user keeps theirs.
func TestManagedMCPSyncIntervalIsTheUsersOwn(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex, sam := f.session(t, managedMCPAlex), f.session(t, managedMCPSam)
	before, result := mcpCall[mcpSettingsOut](t, sam, "get_settings", nil)
	if result.IsError || before.SyncMinutes == 17 {
		t.Fatalf("Sam's settings = %+v (%s)", before, mcpResultText(result))
	}
	out, result := mcpCall[mcpSettingsOut](t, alex, "update_settings", map[string]any{"sync_interval_minutes": 17})
	if result.IsError || out.SyncMinutes != 17 {
		t.Fatalf("update_settings = %+v (%s)", out, mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		if minutes := db.GetSyncInterval(t.Context(), managedMCPAlex); minutes != 17 {
			t.Errorf("Alex's store checks every %d minutes", minutes)
		}
		return nil
	})
	after, result := mcpCall[mcpSettingsOut](t, sam, "get_settings", nil)
	if result.IsError || after.SyncMinutes != before.SyncMinutes {
		t.Fatalf("Sam's interval went from %d to %d (%s)", before.SyncMinutes, after.SyncMinutes, mcpResultText(result))
	}
}

// A shared mailbox is turned on and named in its owner's store.
func TestManagedMCPChangesASharedMailboxInTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org")
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.PresetSharedMailboxes(t.Context(), mailbox.accountID, map[string]bool{"support@example.com": false})
	})
	if _, result := mcpCall[mcpAccount](t, alex, "set_shared_mailbox_enabled", map[string]any{"account_id": mailbox.accountID, "email": "support@example.com", "enabled": true}); result.IsError {
		t.Fatalf("set_shared_mailbox_enabled: %s", mcpResultText(result))
	}
	if _, result := mcpCall[mcpAccount](t, alex, "rename_shared_mailbox", map[string]any{"account_id": mailbox.accountID, "email": "support@example.com", "name": "Support desk"}); result.IsError {
		t.Fatalf("rename_shared_mailbox: %s", mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		shared, err := db.ListSharedMailboxes(t.Context(), mailbox.accountID)
		if err == nil && (len(shared) != 1 || !shared[0].Enabled || shared[0].CustomName != "Support desk") {
			t.Errorf("Alex's shared mailboxes are %+v", shared)
		}
		return err
	})
}
