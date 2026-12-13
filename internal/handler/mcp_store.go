package handler

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/config"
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

// withMCPFiles is withMCPStore for fn that reads message files, such as a
// body: in managed mode the caller's files are pinned, as the web routes pin
// them, so a cleanup pass can't remove one mid-read, and a user whose files
// are being removed is refused. Personal mode keeps no per-user files.
func (h *Handler) withMCPFiles(ctx context.Context, fn func(*storage.DB) error) error {
	if h.userStorage == nil || h.blobStore == nil {
		return h.withMCPStore(ctx, fn)
	}
	userID := h.userID(ctx)
	release, err := h.blobStore.PinUserFiles(ctx, userID)
	if err != nil {
		return err
	}
	defer release()
	// A removal may have run while the pin waited: check the user again.
	if err := h.userStorage.ValidateUser(ctx, userID); err != nil {
		return err
	}
	return h.withMCPStore(ctx, fn)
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

// withMCPMessages runs fn with a handler that finds the caller's messages
// as the selection bar's actions do (userMessageMutationHandler): in
// managed mode one on the caller's own store, leased for fn; elsewhere h.
// fn only reads: what it would change is never delivered.
func (h *Handler) withMCPMessages(ctx context.Context, fn func(*Handler) error) error {
	if h.userAccounts == nil {
		return fn(h)
	}
	state := &userMessageMutationState{owner: h.userID(ctx), routing: h.userStorage, checked: make(map[string]bool), credentials: h.userCredentials != nil}
	return h.userAccounts.WithUser(ctx, state.owner, func(accounts *config.AccountStore, db *storage.DB) error {
		state.accounts = accounts
		return fn(&Handler{db: db, auth: h.auth, userMutationState: state})
	})
}
