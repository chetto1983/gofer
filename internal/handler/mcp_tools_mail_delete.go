package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDeleteForGoodMost is how many messages one call deletes for good: few
// enough for a client to show every subject to the person it asks.
const mcpDeleteForGoodMost = 20

type mcpDeleteForGoodIn struct {
	MessageIDs []string `json:"message_ids" jsonschema:"message IDs from list_messages or search_messages, at most 20"`
	Subjects   []string `json:"subjects" jsonschema:"the subject of each message, in the order of message_ids, as list_messages, search_messages or read_message shows it; (no subject) for a message without one. The call is refused if one differs"`
}

// addMCPMailDeleteTools adds the tool that moves mail to Trash and the one
// that deletes it for good. They are two, so that a client can allow the
// first, which can be undone, and still ask about the second.
func (h *Handler) addMCPMailDeleteTools(server *mcp.Server, organize, destructive *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "delete_messages", Title: "Move to Trash", Annotations: organize,
		Description: "Move messages to Trash, from where they can be moved back. It refuses the whole call when a message you name, or one copy of it, is already in Trash, or its mailbox has no Trash; delete_messages_for_good deletes those. It also refuses a message waiting to be sent, which discard_draft cancels, or being sent. With thread it also takes the conversation's messages in the same folder as the one you name; those in other folders, such as Sent, stay."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpMessagesIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets, err := mcpTargets(in)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpCheckMessages(ctx, userID, in.MessageIDs, in.Thread); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpChange(ctx, "/api/messages/delete", messageBulkRequest{Targets: targets, TrashOnly: true})
			if err != nil {
				return nil, mcpChangeOut{}, fmt.Errorf("nothing was moved: %w", err)
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_messages_for_good", Title: "Delete messages for good", Annotations: destructive,
		Description: "Delete messages for good, from every folder of their mailbox that holds a copy, such as Sent and the Inbox for mail sent to oneself. It cannot be undone: use it only when the user asked for that, and delete_messages otherwise. Name each message by its subject. It refuses a message waiting to be sent, which discard_draft cancels, or being sent. A copy in a shared mailbox stays when the user's own mailbox has one too: still_in names, by message ID, the mailboxes that keep a copy, so tell the user."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDeleteForGoodIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			ids, err := mcpDistinctMessageIDs(in.MessageIDs)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			// Before the subjects are read, which a refusal repeats.
			mailboxes, stillIn, err := h.mcpPickMailboxes(ctx, userID, ids)
			if err != nil {
				return nil, mcpChangeOut{}, fmt.Errorf("nothing was deleted: %w", err)
			}
			if err := h.mcpCheckSubjects(ctx, userID, ids, in.Subjects); err != nil {
				return nil, mcpChangeOut{}, fmt.Errorf("nothing was deleted: %w", err)
			}
			targets := make([]messageBulkTarget, 0, len(ids))
			for _, id := range ids {
				targets = append(targets, messageBulkTarget{ID: strconv.FormatInt(id, 10)})
			}
			out, err := h.mcpChange(ctx, "/api/messages/delete", messageBulkRequest{Targets: targets, ForGood: true, Mailboxes: mailboxes})
			if err != nil {
				return nil, mcpChangeOut{}, fmt.Errorf("nothing was deleted: %w", err)
			}
			if len(stillIn) > 0 {
				out.Result["still_in"] = stillIn
			}
			return nil, out, nil
		})
}

// err says in words why the delete action changed nothing.
func (r deleteRefused) err() error {
	if r.Changed {
		return errors.New("a message was moved or deleted while this ran; look the messages up again")
	}
	if r.Syncing != 0 {
		return &storage.MessageSyncingError{MessageID: r.Syncing}
	}
	var sends []string
	if len(r.Waiting) > 0 {
		sends = append(sends, "To cancel a sending, use discard_draft with the internet_message_id read_message shows. These are waiting to be sent: "+mcpIDList(r.Waiting))
	}
	if len(r.Leaving) > 0 {
		sends = append(sends, "A sending under way cannot be stopped. These are being sent: "+mcpIDList(r.Leaving))
	}
	if len(sends) > 0 {
		return fmt.Errorf("leave out the messages below: deleting them would not stop their sending. %s", strings.Join(sends, ". "))
	}
	var why []string
	if len(r.InTrash) > 0 {
		why = append(why, "In Trash: "+mcpIDList(r.InTrash))
	}
	if len(r.NoTrash) > 0 {
		why = append(why, "In a mailbox with no Trash: "+mcpIDList(r.NoTrash))
	}
	// The IDs come last: a client may cut a long error.
	return fmt.Errorf("leave out the messages below, or if the user wants them gone for good, which cannot be undone, use delete_messages_for_good for them. %s", strings.Join(why, "; "))
}

func mcpIDList(ids []int64) string {
	return strings.Trim(strings.ReplaceAll(fmt.Sprint(ids), " ", ", "), "[]")
}

// mcpDistinctMessageIDs reads the IDs of a call that pairs each with a name.
// A blank or a repeated one is refused, never dropped as mcpTargets and
// messageBulkTargets do: the names after it would belong to other messages.
func mcpDistinctMessageIDs(raw []string) ([]int64, error) {
	if len(raw) == 0 {
		return nil, errors.New("message_ids is required")
	}
	if len(raw) > mcpDeleteForGoodMost {
		return nil, fmt.Errorf("at most %d messages at a time can be deleted for good", mcpDeleteForGoodMost)
	}
	ids := make([]int64, 0, len(raw))
	for _, given := range raw {
		id, err := strconv.ParseInt(strings.TrimSpace(given), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a message ID (see list_messages)", given)
		}
		// Compared as numbers: "12" and "012" are one message.
		if slices.Contains(ids, id) {
			return nil, fmt.Errorf("message %d is named twice: name each message once", id)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// mcpPickMailboxes finds the mailbox each message is deleted in: the account's
// own when it has a copy there, or the one shared mailbox that has it. mailboxes
// holds them by ID, as messageBulkRequest.Mailboxes does, and stillIn the other
// mailboxes that keep a copy. A message in two shared mailboxes alone is
// refused, since nothing says which was meant, and so is a mailbox the token may
// not reach.
func (h *Handler) mcpPickMailboxes(ctx context.Context, userID string, ids []int64) (mailboxes map[string]string, stillIn map[string][]string, err error) {
	mailboxes, stillIn = map[string]string{}, map[string][]string{}
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		for _, id := range ids {
			copies, err := db.MessageCopiesForUser(ctx, id, userID)
			if err != nil {
				return err
			}
			if len(copies) == 0 {
				return fmt.Errorf("no message with that ID: %d", id)
			}
			// The account's own mailbox comes first, as "".
			var holding []string
			for _, c := range copies {
				if !slices.Contains(holding, c.SharedMailbox) {
					holding = append(holding, c.SharedMailbox)
				}
			}
			slices.Sort(holding)
			allowed := func(mailbox string) bool { return mcpPolicy(ctx).AllowsFolder(copies[0].AccountID, mailbox) }
			named := func(mailboxes []string) []string {
				var names []string
				for _, mailbox := range mailboxes {
					// One the token may not reach is not named to it.
					if !allowed(mailbox) {
						mailbox = "another mailbox"
					}
					if !slices.Contains(names, mailbox) {
						names = append(names, mailbox)
					}
				}
				return names
			}
			twoShared := holding[0] != "" && len(holding) > 1
			if twoShared && slices.ContainsFunc(holding, allowed) {
				return fmt.Errorf("message %d is in %s, and nothing says which one is meant: the user can delete it in Gofer", id, strings.Join(named(holding), " and in "))
			}
			if !allowed(holding[0]) {
				return errMCPMailboxNotAllowed
			}
			key := strconv.FormatInt(id, 10)
			mailboxes[key] = holding[0]
			if len(holding) > 1 {
				stillIn[key] = named(holding[1:])
			}
		}
		return nil
	})
	return mailboxes, stillIn, err
}

// mcpCheckSubjects refuses subjects unless they are those of the user's
// messages ids, one for each in the same order. It answers with the real
// subject of each message that was misnamed, or of all when the counts differ:
// which one is missing is not known then.
func (h *Handler) mcpCheckSubjects(ctx context.Context, userID string, ids []int64, subjects []string) error {
	var wrong []string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		for i, id := range ids {
			stored, err := db.MessageSubjectForUser(ctx, id, userID)
			if err != nil {
				return fmt.Errorf("read the subject of message %d: %w", id, err)
			}
			if real := mcpShownSubject(stored); len(subjects) != len(ids) || !mcpSameName(subjects[i], real) {
				wrong = append(wrong, fmt.Sprintf("message %d: %s", id, mcpQuotedName(real)))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(subjects) != len(ids) {
		return fmt.Errorf("give the subject of each message, in the order of message_ids: there are %d subjects for %d messages. The real ones are %s", len(subjects), len(ids), strings.Join(wrong, "; "))
	}
	if len(wrong) > 0 {
		return fmt.Errorf("subjects must be the messages' own, and these are not. The real ones are %s", strings.Join(wrong, "; "))
	}
	return nil
}
