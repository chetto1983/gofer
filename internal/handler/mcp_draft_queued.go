package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpCheckDraftNotQueued refuses to save over a draft that is waiting to be
// sent, such as one sent with send_at. Saving a draft updates its waiting
// send too, so a changed recipient would get mail that only a send was meant
// to reach. A new draft (no draftID), or one with nothing waiting, passes.
// The draft is looked for in the caller's own store, where the save lands.
func (h *Handler) mcpCheckDraftNotQueued(ctx context.Context, accountID, draftID string) error {
	draftID = strings.TrimSpace(draftID)
	if draftID == "" {
		return nil
	}
	var send *storage.OutgoingSend
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID)
		if err != nil {
			return fmt.Errorf("find the draft: %w", err)
		}
		if localID == 0 {
			return nil // Not stored yet: saving it makes a new draft.
		}
		if send, err = db.OutgoingSendForMessageInternal(ctx, localID); err != nil {
			return fmt.Errorf("check the draft's sending: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if send != nil && (send.Status == storage.OutgoingSendPending || send.Status == storage.OutgoingSendSending) {
		return errors.New("this draft is waiting to be sent (send_id " + send.ID + "): cancel it with get_send_status and cancel: true before changing it, or send it with send_message")
	}
	return nil
}
