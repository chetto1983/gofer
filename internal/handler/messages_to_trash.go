package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// messagesNotTrashed is why moveMessagesToTrash moved nothing: the messages
// named, as the request named them, that are in Trash already or have no Trash
// to go to, or, with Changed, that one moved or went while the request ran.
type messagesNotTrashed struct {
	InTrash []string `json:"in_trash,omitempty"`
	NoTrash []string `json:"no_trash,omitempty"`
	Changed bool     `json:"changed,omitempty"`
}

// moveMessagesToTrash moves every target to its mailbox's Trash, or none: it
// judges them all first and then moves them in one transaction, each out of
// the folder it was judged in. So a message that reaches Trash in between
// fails the move and stays in Trash, where the delete action, asked again,
// would delete it for good. Nothing here deletes. A refusal is 409 with
// messagesNotTrashed.
func (h *Handler) moveMessagesToTrash(ctx context.Context, w http.ResponseWriter, r *http.Request, targets []ownedMessageTarget) {
	type route struct{ accountID, from, to string }
	var refused messagesNotTrashed
	groups := map[route][]int64{}
	// Two messages of one conversation, both named, bring each other along.
	taken := map[int64]bool{}
	for _, target := range targets {
		inTrash, noTrash := false, false
		for _, info := range target.Infos {
			if info.FolderRole == "trash" {
				inTrash = true
				continue
			}
			trashFolderID, _, err := h.db.FolderIDByRoleNear(ctx, info.AccountID, info.FolderID, "trash")
			if missingFolder(w, info.AccountID, "trash", trashFolderID, err) {
				noTrash = true
				continue
			}
			if err != nil {
				log.Printf("move to Trash: find the Trash of account %s: %v", info.AccountID, err)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_folders"), http.StatusInternalServerError)
				return
			}
			if !taken[info.MessageID] {
				taken[info.MessageID] = true
				way := route{info.AccountID, info.FolderID, trashFolderID}
				groups[way] = append(groups[way], info.MessageID)
			}
		}
		if inTrash {
			refused.InTrash = append(refused.InTrash, target.Target.ID)
		}
		if noTrash {
			refused.NoTrash = append(refused.NoTrash, target.Target.ID)
		}
	}
	if len(refused.InTrash)+len(refused.NoTrash) > 0 {
		writeMessagesNotTrashed(w, refused)
		return
	}

	moves := make([]storage.MessageMove, 0, len(groups))
	for way, ids := range groups {
		moves = append(moves, storage.MessageMove{MessageIDs: ids, SourceFolderID: way.from, DestinationFolderID: way.to})
	}
	err := h.db.MoveMessageGroupsAndQueueForUser(storage.WithUserMailAction(ctx, storage.MailActionDelete), moves, h.userID(ctx))
	if errors.Is(err, sql.ErrNoRows) {
		writeMessagesNotTrashed(w, messagesNotTrashed{Changed: true})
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

func writeMessagesNotTrashed(w http.ResponseWriter, refused messagesNotTrashed) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(refused)
}
