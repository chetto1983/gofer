package handler

import (
	"context"
	"strconv"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// withMCPStore runs fn on the store that holds the MCP caller's mail, as
// the web routes do with withUserDB: in managed mode the caller's own
// store, leased for fn; in personal and open mode Gofer's one database. An
// error reaching the caller's store is fn's error: nothing falls back to
// the central database, which in managed mode holds nobody's mail.
//
// fn copies what it needs and returns: tool calls through mcpInvoke, and
// other helpers that lease the store, run outside it.
func (h *Handler) withMCPStore(ctx context.Context, fn func(*storage.DB) error) error {
	return h.withUserDB(ctx, h.userID(ctx), fn)
}

// mcpEnsureBody downloads a message's body the first time it is read, as
// the reading pane does, through the mode's own route. A download that
// fails leaves the message as it was, and the caller reads what is stored;
// only an error reaching the store is returned.
func (h *Handler) mcpEnsureBody(ctx context.Context, userID string, id int64) error {
	fetch := false
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		if db.IsBodyFetchedInternal(ctx, id) {
			return nil
		}
		info, err := db.GetMessageFetchInfoForUser(ctx, id, userID)
		fetch = info != nil
		return err
	})
	if err != nil || !fetch {
		return err
	}
	_, _ = h.mcpInvoke(ctx, mcpRequest{Path: "/api/messages/{id}/prefetch-body", PathValues: map[string]string{"id": strconv.FormatInt(id, 10)}})
	return nil
}

// mcpAccountIdentities are the From addresses of one of the caller's
// accounts.
func (h *Handler) mcpAccountIdentities(ctx context.Context, userID, accountID string) ([]models.Identity, error) {
	var identities []models.Identity
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		identities, err = db.ListAccountIdentities(ctx, userID, accountID)
		return err
	})
	return identities, err
}
