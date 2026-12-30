package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A message an AI client sends names the address it leaves from, so a person
// asked before the call sees it. Gofer looks that address up among the user's
// own and never picks one in its place.

var errMCPNoAddressAllowed = errors.New("this token may not send from any address here (Settings > Advanced > AI access)")

// mcpAccountAddress finds given among account's own address and its
// identities', and returns it as saved, or "" when the account does not have
// it. usable is false for an identity that is turned off or whose mailbox is no
// longer shared. That address is still the account's, not one to type for a
// single message.
func mcpAccountAddress(account *models.Account, given string) (address string, usable bool) {
	if account.Email != "" && mcpSameAddress(given, account.Email) {
		return account.Email, true
	}
	for _, identity := range account.Identities {
		if mcpSameAddress(given, identity.Email) {
			return identity.Email, identity.Usable()
		}
	}
	return "", false
}

// mcpSendingAddresses lists the addresses the token may send from through
// accounts, in the user's order and once each.
func mcpSendingAddresses(ctx context.Context, accounts []models.Account) []string {
	var addresses []string
	for i := range accounts {
		account := &accounts[i]
		own := []string{account.Email}
		for _, identity := range account.Identities {
			own = append(own, identity.Email)
		}
		for _, address := range own {
			listed := slices.ContainsFunc(addresses, func(other string) bool { return mcpSameAddress(address, other) })
			// Usable as a call naming it would find it.
			_, usable := mcpAccountAddress(account, address)
			if address != "" && !listed && usable && mcpCheckSender(ctx, account, address) == nil {
				addresses = append(addresses, address)
			}
		}
	}
	return addresses
}

func mcpQuotedNames(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = mcpQuotedName(name)
	}
	return strings.Join(quoted, ", ")
}

// mcpCheckAccountSends refuses an account with no address to send from: Local
// folders, or one that only syncs calendars and contacts.
func mcpCheckAccountSends(account *models.Account) error {
	if len(views.SendingAccounts([]models.Account{*account})) == 0 {
		return fmt.Errorf("the account %s has no address to send from (see list_accounts)", account.Name)
	}
	return nil
}

func mcpIdentityOffError(address string) error {
	return fmt.Errorf("the identity %s is turned off or its mailbox is no longer shared", address)
}

// mcpCheckAddress refuses address, one of account's, when the token may not
// send as it or it is not usable (mcpAccountAddress).
func mcpCheckAddress(ctx context.Context, account *models.Account, address string, usable bool) error {
	if err := mcpCheckSender(ctx, account, address); err != nil {
		return err
	}
	if !usable {
		return mcpIdentityOffError(address)
	}
	return nil
}

// mcpMessageSender finds the account that sends a new message from the address
// from, and returns that address as saved. When several accounts have it, the
// one through names sends, or else the first in the user's order, which is the
// one save_draft picks. An address of no account or identity needs through.
func mcpMessageSender(ctx context.Context, accounts []models.Account, from, through string) (accountID, address string, err error) {
	accounts = views.SendingAccounts(accounts)
	if len(accounts) == 0 {
		return "", "", errors.New("there is no account to send from")
	}
	addresses := mcpSendingAddresses(ctx, accounts)
	if len(addresses) == 0 {
		return "", "", errMCPNoAddressAllowed
	}
	choose := errors.New("from must be an address mail can be sent from: " + mcpQuotedNames(addresses))
	if strings.TrimSpace(from) == "" {
		return "", "", choose
	}
	var via *models.Account
	if strings.TrimSpace(through) != "" {
		if via, err = mcpThroughAccount(ctx, accounts, through); err != nil {
			return "", "", err
		}
	}
	// An address some account has is sent by such an account or not at all.
	// The first reason against it is the one told.
	var against error
	for i := range accounts {
		account := &accounts[i]
		saved, usable := mcpAccountAddress(account, from)
		if saved == "" {
			continue
		}
		err := mcpCheckAddress(ctx, account, saved, usable)
		if err == nil && via != nil && via.ID != account.ID {
			err = fmt.Errorf("%s belongs to the account %s, not to the one in through: leave through out", mcpQuotedName(saved), mcpQuotedName(account.Email))
		}
		if err == nil {
			return account.ID, saved, nil
		}
		if against == nil {
			against = err
		}
	}
	switch {
	case against != nil:
		return "", "", fmt.Errorf("%w. %w", against, choose)
	case via == nil:
		return "", "", fmt.Errorf("%w. To send as an address of no account or identity, name in through the address of the account that sends it", choose)
	}
	return via.ID, strings.TrimSpace(from), nil
}

// mcpThroughAccount finds the account whose own address is through, among those
// list_accounts shows the token.
func mcpThroughAccount(ctx context.Context, accounts []models.Account, through string) (*models.Account, error) {
	var found *models.Account
	var addresses []string
	for i := range accounts {
		account := &accounts[i]
		if account.Email == "" || !mcpPolicy(ctx).AllowsAccount(account.ID) {
			continue
		}
		addresses = append(addresses, account.Email)
		if !mcpSameAddress(through, account.Email) {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("two accounts have the address %s, so through does not say which one sends: the user can send this in Gofer", mcpQuotedName(found.Email))
		}
		found = account
	}
	if found == nil {
		return nil, fmt.Errorf("through must be the address of the account that sends: %s. Leave it out when from is an address of an account or identity", mcpQuotedNames(addresses))
	}
	return found, nil
}

// mcpUsualSender is who Gofer sends an answer as by itself, and why it can't
// now, for a message in an Outlook shared mailbox that sends nothing.
type mcpUsualSender struct {
	replySender
	refused error
}

// mcpOutlookMailboxRefusal says why nothing can be sent from mailbox, a shared
// one of an Outlook account, or nil when mail can.
func mcpOutlookMailboxRefusal(ctx context.Context, db *storage.DB, accountID, mailbox string) (refused, err error) {
	_, err = db.OutlookSenderMailbox(ctx, accountID, mailbox)
	switch {
	case errors.Is(err, storage.ErrOutlookUnavailable):
		return fmt.Errorf("this message is in the shared mailbox %s, which is turned off or no longer shared, so nothing can be sent from it: ask the user what to do", mailbox), nil
	case errors.Is(err, storage.ErrOutlookConsent):
		return fmt.Errorf("this message is in the shared mailbox %s, and nothing can be sent from it until the user allows shared mail again (Settings > Accounts)", mailbox), nil
	}
	return nil, err
}

// mcpReplyFrom makes compose, a reply to or a forward of a message of account,
// leave from the address from. usual is who Gofer sends it as by itself: when
// from names that one, the message goes out as it always did, as an identity,
// or under the account's name from an address at a catch-all domain, which no
// tool lists. Another address of the account sends too. Any other is refused
// with the usual one, or, when that one can't send, with the reason alone:
// the person's other addresses are theirs to name, not Gofer's to suggest.
func mcpReplyFrom(ctx context.Context, compose *mcpComposeIn, extra url.Values, account *models.Account, usual mcpUsualSender, from string) error {
	if err := mcpCheckAccountSends(account); err != nil {
		return err
	}
	usualAddress := account.Email
	switch {
	case usual.Identity.ID != "":
		usualAddress = usual.Identity.Email
	case usual.Address != "":
		usualAddress = usual.Address
	}
	if usual.refused != nil {
		saved, usable := mcpAccountAddress(account, from)
		if saved == "" || mcpSameAddress(saved, usualAddress) || mcpCheckAddress(ctx, account, saved, usable) != nil {
			return usual.refused
		}
		compose.From = saved
		return nil
	}
	addresses := mcpSendingAddresses(ctx, []models.Account{*account})
	usualRefused := mcpCheckSender(ctx, account, usualAddress)
	// The address, a catch-all one or a later identity's, can be that of an
	// identity put aside, which a call naming it is refused for.
	if saved, usable := mcpAccountAddress(account, usualAddress); saved != "" && !usable {
		usualRefused = errors.Join(usualRefused, mcpIdentityOffError(usualAddress))
	}
	if len(addresses) == 0 && usualRefused != nil {
		return errMCPNoAddressAllowed
	}
	if usualRefused == nil && mcpSameAddress(from, usualAddress) {
		switch {
		case usual.Identity.ID != "":
			extra.Set("identity_id", usual.Identity.ID)
			if account.Provider == providers.ProviderOutlook && usual.Identity.SharedMailbox != "" {
				extra.Set("shared_from", usual.Identity.SharedMailbox)
			}
		case usual.Address != "":
			compose.From, compose.FromName = usual.Address, account.FromName()
		}
		return nil
	}

	choose := errors.New("from must be an address of the message's account: " + mcpQuotedNames(addresses))
	if usualRefused == nil {
		choose = fmt.Errorf("this message leaves from %s: give that as from", mcpQuotedName(usualAddress))
		others := slices.DeleteFunc(addresses, func(address string) bool { return mcpSameAddress(address, usualAddress) })
		if len(others) > 0 {
			choose = fmt.Errorf("%w, or another address of its account if the user wants one: %s", choose, mcpQuotedNames(others))
		}
	}
	saved, usable := mcpAccountAddress(account, from)
	if saved == "" {
		return choose
	}
	if err := mcpCheckAddress(ctx, account, saved, usable); err != nil {
		return fmt.Errorf("%w. %w", err, choose)
	}
	compose.From = saved
	return nil
}

// mcpCheckSender refuses sending as an address of a mailbox the token may
// not reach: a shared mailbox's From, or the account's own address, its
// other identities and any address typed for one message. Kept from the
// aura fork: upstream replaced its own callers with mcpSenders, but the
// fork's sender naming (this file) still checks through here.
func mcpCheckSender(ctx context.Context, account *models.Account, address string) error {
	p := mcpPolicy(ctx)
	if !p.Limited() {
		return nil
	}
	key := mcpOwnMailboxKey(account.ID)
	for _, identity := range account.Identities {
		if strings.EqualFold(identity.Email, address) {
			key = mcpIdentityMailboxKey(account.ID, identity)
			break
		}
	}
	if !p.Allows(key) {
		return fmt.Errorf("this token may not send as %s: its mailbox is not one it may reach", address)
	}
	return nil
}
