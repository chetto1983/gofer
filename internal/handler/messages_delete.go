package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// deleteRefused is why moveMessagesToTrash or deleteMailboxCopies changed
// nothing: the messages that have a copy in Trash already or no Trash to go to,
// or are Waiting to be sent or Leaving, or, with Changed, that one was moved or
// deleted while the request ran, or the one that is still Syncing.
type deleteRefused struct {
	InTrash []int64 `json:"in_trash,omitempty"`
	NoTrash []int64 `json:"no_trash,omitempty"`
	Waiting []int64 `json:"waiting,omitempty"`
	Leaving []int64 `json:"leaving,omitempty"`
	Changed bool    `json:"changed,omitempty"`
	Syncing int64   `json:"syncing,omitempty"`
}

// moveMessagesToTrash moves every target to its mailbox's Trash, or none: it
// judges them all first and then moves them in one transaction, each out of
// the folder it was judged in. So a message that reaches Trash in between
// fails the move and stays in Trash, where the delete action, asked again,
// would delete it for good. Nothing here deletes. A message named with one copy
// in that Trash is refused as well, since which copy is meant is not known, and
// so is one in the account's own Trash, or a call made twice would go on to the
// copy in a shared mailbox. What else of its conversation is in Trash stays
// there. A refusal is 409 with deleteRefused.
func (h *Handler) moveMessagesToTrash(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget) {
	type route struct{ accountID, from, to string }
	var refused deleteRefused
	groups := map[route][]int64{}
	// Two messages of one conversation, both named, bring each other along.
	taken := map[int64]bool{}
	if h.refuseWaitingSends(ctx, w, r, targets) {
		return
	}
	for _, target := range targets {
		named, err := strconv.ParseInt(target.Target.ID, 10, 64)
		var copies []storage.MessageCopy
		var mailbox string
		if err == nil {
			copies, err = h.db.MessageCopiesForUser(ctx, named, h.userID(ctx))
		}
		if err == nil {
			mailbox, err = h.db.FolderSharedMailbox(ctx, target.Infos[0].FolderID)
		}
		if err != nil {
			log.Printf("move to Trash: find the copies of message %s: %v", target.Target.ID, err)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_message"), http.StatusInternalServerError)
			return
		}
		// The folder it is taken from, the same for its whole conversation,
		// may be of a mailbox turned off, whose copies are not listed.
		inTrash := func(c storage.MessageCopy) bool {
			return c.FolderRole == "trash" && (c.SharedMailbox == mailbox || c.SharedMailbox == "")
		}
		if target.Infos[0].FolderRole == "trash" || slices.ContainsFunc(copies, inTrash) {
			refused.InTrash = append(refused.InTrash, named)
			continue
		}
		for _, info := range target.Infos {
			if taken[info.MessageID] {
				continue
			}
			taken[info.MessageID] = true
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

// deleteMailboxCopies deletes every target for good from all the folders of its
// mailbox that hold it, or deletes none, and counts messages, not copies. A
// target without a mailbox is a bad request, and one that is gone from its
// mailbox meanwhile or still being synced is refused with 409 and deleteRefused.
func (h *Handler) deleteMailboxCopies(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget, mailboxes map[string]string) {
	if h.refuseWaitingSends(ctx, w, r, targets) {
		return
	}
	messages := make([]storage.MailboxMessage, 0, len(targets))
	for _, target := range targets {
		mailbox, ok := mailboxes[target.Target.ID]
		if !ok || target.Target.Thread {
			http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
			return
		}
		messages = append(messages, storage.MailboxMessage{ID: target.Infos[0].MessageID, SharedMailbox: mailbox})
	}
	gone, err := h.db.DeleteMailboxCopiesAndQueueForUser(storage.WithUserMailAction(ctx, storage.MailActionDelete), messages, h.userID(ctx))
	if errors.Is(err, storage.ErrMessageElsewhere) {
		writeDeleteRefused(w, deleteRefused{Changed: true})
		return
	}
	var syncing *storage.MessageSyncingError
	if errors.As(err, &syncing) {
		writeDeleteRefused(w, deleteRefused{Syncing: syncing.MessageID})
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
	json.NewEncoder(w).Encode(map[string]int{"updated": len(messages)})
}

// refuseWaitingSends answers the request, and reports that it did, when a
// message of targets is waiting to be sent or being sent: deleting it would
// leave the send in place.
func (h *Handler) refuseWaitingSends(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget) bool {
	var refused deleteRefused
	seen := map[int64]bool{}
	for _, target := range targets {
		for _, info := range target.Infos {
			send, err := h.db.MessageSendUnderWay(ctx, info.MessageID)
			if err != nil {
				log.Printf("delete: %v", err)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_message"), http.StatusInternalServerError)
				return true
			}
			switch {
			case seen[info.MessageID]:
			case send == storage.OutgoingSendPending:
				refused.Waiting = append(refused.Waiting, info.MessageID)
			case send == storage.OutgoingSendSending:
				refused.Leaving = append(refused.Leaving, info.MessageID)
			}
			seen[info.MessageID] = true
		}
	}
	if len(refused.Waiting)+len(refused.Leaving) == 0 {
		return false
	}
	writeDeleteRefused(w, refused)
	return true
}

func writeDeleteRefused(w http.ResponseWriter, refused deleteRefused) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(refused)
}
