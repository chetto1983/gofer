package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// deleteRefused is why moveMessagesToTrash or deleteEveryCopy changed nothing:
// the messages that have a copy in Trash already or no Trash to go to, or, with
// Changed, that one was moved or deleted while the request ran.
type deleteRefused struct {
	InTrash []int64 `json:"in_trash,omitempty"`
	NoTrash []int64 `json:"no_trash,omitempty"`
	Changed bool    `json:"changed,omitempty"`
}

// moveMessagesToTrash moves every target to its mailbox's Trash, or none: it
// judges them all first and then moves them in one transaction, each out of
// the folder it was judged in. So a message that reaches Trash in between
// fails the move and stays in Trash, where the delete action, asked again,
// would delete it for good. Nothing here deletes. A message with one copy in
// Trash is refused as well, since which copy is meant is not known, and so is
// a conversation with such a message. A refusal is 409 with deleteRefused.
func (h *Handler) moveMessagesToTrash(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget) {
	type route struct{ accountID, from, to string }
	var refused deleteRefused
	groups := map[route][]int64{}
	// Two messages of one conversation, both named, bring each other along.
	taken := map[int64]bool{}
	for _, target := range targets {
		copies, err := h.targetCopies(ctx, target)
		if err != nil {
			log.Printf("move to Trash: find the copies of message %s: %v", target.Target.ID, err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_message"), http.StatusInternalServerError)
			return
		}
		for _, c := range copies {
			if c.FolderRole == "trash" && !slices.Contains(refused.InTrash, c.MessageID) {
				refused.InTrash = append(refused.InTrash, c.MessageID)
			}
		}
		for _, info := range target.Infos {
			if taken[info.MessageID] || slices.Contains(refused.InTrash, info.MessageID) {
				continue
			}
			taken[info.MessageID] = true
			// Its folder may be of a mailbox turned off, whose copies are not
			// listed above.
			if info.FolderRole == "trash" {
				refused.InTrash = append(refused.InTrash, info.MessageID)
				continue
			}
			trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, info.AccountID, info.FolderID, "trash")
			if missingFolder(w, info.AccountID, "trash", trashFolderID, err) {
				refused.NoTrash = append(refused.NoTrash, info.MessageID)
				continue
			}
			if err != nil {
				log.Printf("move to Trash: find the Trash of account %s: %v", info.AccountID, err)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_folders"), http.StatusInternalServerError)
				return
			}
			way := route{info.AccountID, info.FolderID, trashFolderID}
			groups[way] = append(groups[way], info.MessageID)
		}
	}
	if len(refused.InTrash)+len(refused.NoTrash) > 0 {
		writeDeleteRefused(w, refused)
		return
	}

	moves := make([]storage.MessageMove, 0, len(groups))
	for way, ids := range groups {
		moves = append(moves, storage.MessageMove{MessageIDs: ids, SourceFolderID: way.from, DestinationFolderID: way.to})
	}
	err := h.db.MoveMessageGroupsAndQueueForUser(storage.WithUserMailAction(ctx, storage.MailActionDelete), moves, h.userID(ctx))
	if errors.Is(err, storage.ErrMessageElsewhere) {
		writeDeleteRefused(w, deleteRefused{Changed: true})
		return
	}
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}
	h.signalMessageMutationWorker()
	for way := range groups {
		h.publishMutation(way.accountID, way.from)
		h.publishMutation(way.accountID, way.to)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"updated": len(targets)})
}

// targetCopies are the copies of a target's message, or with Thread of every
// message of its conversation, in whatever folder they are.
func (h *Handler) targetCopies(ctx context.Context, target ownedMessageTarget) ([]storage.MessageCopy, error) {
	info := target.Infos[0]
	if target.Target.Thread {
		return h.db.ThreadCopiesForUser(ctx, info.AccountID, info.ThreadID, h.userID(ctx))
	}
	return h.db.MessageCopiesForUser(ctx, info.MessageID, h.userID(ctx))
}

// deleteEveryCopy deletes every target for good from all the folders that hold
// it, or deletes none, and counts messages, not copies. A message that is gone
// meanwhile is refused with 409 and deleteRefused.
func (h *Handler) deleteEveryCopy(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget) {
	var ids []int64
	for _, target := range targets {
		for _, info := range target.Infos {
			if !slices.Contains(ids, info.MessageID) {
				ids = append(ids, info.MessageID)
			}
		}
	}
	gone, err := h.db.DeleteEveryCopyAndQueueForUser(storage.WithUserMailAction(ctx, storage.MailActionDelete), ids, h.userID(ctx))
	if errors.Is(err, storage.ErrMessageElsewhere) {
		writeDeleteRefused(w, deleteRefused{Changed: true})
		return
	}
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusInternalServerError)
		return
	}
	h.signalMessageMutationWorker()
	told := map[string]bool{}
	for _, c := range gone {
		if !told[c.FolderID] {
			told[c.FolderID] = true
			h.publishMutation(c.AccountID, c.FolderID)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"updated": len(ids)})
}

func writeDeleteRefused(w http.ResponseWriter, refused deleteRefused) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(refused)
}
