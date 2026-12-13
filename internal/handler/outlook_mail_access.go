package handler

import (
	"context"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// markOutlookMailAccess notes the owner's Outlook accounts whose grant does
// not allow sending over SMTP yet, which one consent adds. A grant that
// cannot be read is noted too: signing in again is what repairs it.
func (h *Handler) markOutlookMailAccess(ctx context.Context, owner string, accounts []models.Account) {
	if h.userCredentials == nil {
		return
	}
	for i := range accounts {
		account := &accounts[i]
		if account.Provider != providers.ProviderOutlook || account.IsDeleting {
			continue
		}
		needs, err := h.userCredentials.MicrosoftNeedsSMTPConsentForUser(ctx, owner, account.ID)
		if err != nil {
			log.Printf("Outlook mail access for %s: %v", account.ID, err)
			needs = true
		}
		account.NeedsMailAccess = needs
	}
}

// renderUserAccountCard answers with the owner's account card.
func (h *Handler) renderUserAccountCard(ctx context.Context, w http.ResponseWriter, owner string, account models.Account) {
	accounts := []models.Account{account}
	h.markOutlookMailAccess(ctx, owner, accounts)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsAccountCard(accounts[0]).Render(ctx, w)
}
