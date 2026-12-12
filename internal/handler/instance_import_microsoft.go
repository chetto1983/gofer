package handler

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// importMicrosoftAccount moves an Outlook account in with the grant another
// service held for it. Microsoft's id_token names the account, with the id
// Gofer's own sign-in would store for the same app.
func (h *Handler) importMicrosoftAccount(ctx context.Context, owner string, in *instanceImport) (string, error) {
	grant, err := h.userCredentials.RedeemMicrosoftGrant(ctx, in.Provider, in.OAuth.RefreshToken, in.Email)
	if errors.Is(err, mailauth.ErrMicrosoftProfileUnavailable) {
		return "", importRefused(http.StatusBadGateway, "error", "profile-unavailable")
	}
	if err != nil {
		return "", err
	}
	id, granted, err := h.findImportedOutlook(ctx, owner, grant)
	if err != nil || granted {
		return id, err
	}
	created := id == ""
	if created {
		account, err := h.userAccounts.CreateAccount(ctx, owner, providers.OutlookAccountRequest(grant.Address, cmp.Or(in.DisplayName, grant.Name, grant.Address), grant.Subject))
		if err != nil {
			return "", err
		}
		id = account.ID
	}
	return id, h.saveImportedGrant(ctx, owner, id, created, func() error {
		return h.userCredentials.SaveMicrosoftGrant(ctx, owner, id, grant)
	})
}

// findImportedOutlook is the owner's account for grant. One that has a grant
// (granted) is adopted as it is, since the person may have allowed Gofer
// more. One without it is what a run that stopped before saving the grant
// left. The person's own sign-in through another client gave the same
// mailbox another subject, so the address finds that one.
func (h *Handler) findImportedOutlook(ctx context.Context, owner string, grant *mailauth.MovedMicrosoftGrant) (id string, granted bool, err error) {
	id, err = h.userAccounts.FindOAuthAccount(ctx, owner, providers.ProviderOutlook, grant.Subject, grant.Address)
	if err != nil {
		return "", false, err
	}
	if id != "" {
		granted, err = h.userCredentials.HasGrantForUser(ctx, owner, id)
		return id, granted, err
	}
	id, err = h.oauthAccountByAddress(ctx, owner, providers.ProviderOutlook, grant.Address)
	if err != nil || id == "" {
		return "", false, err
	}
	// Without a grant of its own, another subject's account can't take this
	// one, and adopting it would leave the person with no mail.
	if granted, err = h.userCredentials.HasGrantForUser(ctx, owner, id); err != nil || !granted {
		return "", false, err
	}
	return id, true, nil
}
