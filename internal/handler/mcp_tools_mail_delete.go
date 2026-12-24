package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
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
		Description: "Move messages to Trash, from where they can be moved back. It refuses the whole call when a message is already in Trash or its mailbox has no Trash; delete_messages_for_good deletes those."},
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
			out, err := h.mcpMoveToTrash(ctx, targets)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_messages_for_good", Title: "Delete messages for good", Annotations: destructive,
		Description: "Delete messages for good, from Trash or any other folder. It cannot be undone: use it only when the user asked for that, and delete_messages otherwise. Name each message by its subject."},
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
			if err := h.mcpCheckMessages(ctx, userID, in.MessageIDs, false); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpCheckSubjects(ctx, userID, ids, in.Subjects); err != nil {
				return nil, mcpChangeOut{}, err
			}
			targets := make([]messageBulkTarget, 0, len(ids))
			for _, id := range ids {
				targets = append(targets, messageBulkTarget{ID: strconv.FormatInt(id, 10)})
			}
			out, err := h.mcpChange(ctx, "/api/messages/delete", messageBulkRequest{Targets: targets, ForGood: true})
			return nil, out, err
		})
}

// mcpMoveToTrash runs the delete action in the mode that only moves, and says
// in words why it moved nothing.
func (h *Handler) mcpMoveToTrash(ctx context.Context, targets []messageBulkTarget) (mcpChangeOut, error) {
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/messages/delete", JSON: messageBulkRequest{Targets: targets, TrashOnly: true}})
	if err != nil {
		return mcpChangeOut{}, err
	}
	if resp.Status == http.StatusConflict {
		var refused messagesNotTrashed
		if err := resp.Decode(&refused); err != nil {
			return mcpChangeOut{}, fmt.Errorf("nothing was moved: %w", resp.Err())
		}
		return mcpChangeOut{}, refused.err()
	}
	if err := resp.Err(); err != nil {
		return mcpChangeOut{}, err
	}
	out := mcpChangeOut{Result: map[string]any{}}
	_ = resp.Decode(&out.Result)
	return out, nil
}

func (r messagesNotTrashed) err() error {
	if r.Changed {
		return errors.New("nothing was moved: a message was moved or deleted while this ran; look the messages up again")
	}
	var why []string
	if len(r.InTrash) > 0 {
		why = append(why, "already in Trash: "+strings.Join(r.InTrash, ", "))
	}
	if len(r.NoTrash) > 0 {
		why = append(why, "in a mailbox with no Trash: "+strings.Join(r.NoTrash, ", "))
	}
	return fmt.Errorf("nothing was moved. Messages %s. Leave them out, or if the user wants them gone for good, which cannot be undone, use delete_messages_for_good for them", strings.Join(why, "; "))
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

// mcpCheckSubjects refuses subjects unless they are those of the user's
// messages ids, one for each in the same order, and answers with the real ones.
func (h *Handler) mcpCheckSubjects(ctx context.Context, userID string, ids []int64, subjects []string) error {
	real := make([]string, 0, len(ids))
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		for _, id := range ids {
			subject, err := db.MessageSubjectForUser(ctx, id, userID)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("no message with that ID: %d", id)
			}
			if err != nil {
				return fmt.Errorf("read the subject of message %d: %w", id, err)
			}
			real = append(real, mcpShownSubject(subject))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !slices.EqualFunc(subjects, real, mcpSameName) {
		return fmt.Errorf("nothing was deleted: subjects must be exactly the subjects of these messages, in the order of message_ids: %s", mcpNamesList(real))
	}
	return nil
}
