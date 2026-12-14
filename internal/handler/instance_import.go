package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// instanceImport is one account the host's previous mail service held, with
// the credential it used. Exactly one of OAuth and IMAP is set.
type instanceImport struct {
	SourceID    string `json:"source_id"`
	Provider    string `json:"provider"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	OAuth       *struct {
		RefreshToken string `json:"refresh_token"`
	} `json:"oauth"`
	IMAP *struct {
		IMAPHost string `json:"imap_host"`
		IMAPPort int    `json:"imap_port"`
		IMAPTLS  string `json:"imap_tls"`
		SMTPHost string `json:"smtp_host"`
		SMTPPort int    `json:"smtp_port"`
		SMTPTLS  string `json:"smtp_tls"`
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"imap"`
}

// Import providers, by the names of the service the accounts come from.
const (
	importGmail        = "gmail"
	importMicrosoft365 = "microsoft365"
	importOutlookCom   = "outlook.com"
	importIMAP         = "imap"
)

// importedGmailSubjectPrefix names a Gmail account by the import that made
// it. The grant the import redeems has no openid scope, and Google documents
// the account's own id (sub) only for tokens that do, so the real id arrives
// with the Gmail consent that adds mail access (plan 2, Task 5).
const importedGmailSubjectPrefix = "aura-import:"

// errImportRefused carries the status and answer an import ends with.
type errImportRefused struct {
	status int
	body   map[string]string
}

func (e *errImportRefused) Error() string { return fmt.Sprintf("import refused with %d", e.status) }

func importRefused(status int, field, value string) error {
	return &errImportRefused{status: status, body: map[string]string{field: value}}
}

// providerApp is the pushed app the account's grant is redeemed with, none
// for a password.
func (in *instanceImport) providerApp() string {
	switch in.Provider {
	case importGmail:
		return mailauth.ProviderAppGoogle
	case importMicrosoft365:
		return mailauth.ProviderAppMicrosoft365
	case importOutlookCom:
		return mailauth.ProviderAppOutlookCom
	}
	return ""
}

func (in *instanceImport) valid() bool {
	if in.SourceID == "" || len(in.SourceID) > 256 || strings.TrimSpace(in.SourceID) != in.SourceID || (in.OAuth == nil) == (in.IMAP == nil) {
		return false
	}
	switch in.Provider {
	case importGmail, importMicrosoft365, importOutlookCom:
		return in.OAuth != nil && in.OAuth.RefreshToken != ""
	case importIMAP:
		m := in.IMAP
		return m != nil && m.IMAPHost != "" && m.SMTPHost != "" && m.Username != "" && m.Password != "" && strings.Contains(in.Email, "@")
	}
	return false
}

// handleInstanceImport moves one account in, for the person the edge's
// issuer knows as {subject}. The import ledger makes it idempotent: a pair
// already imported answers 200 and does nothing, even when the account has
// been deleted since. A subject the host removed answers 410 for any other
// account. The ledger row is written last, so a rerun after a crash finds
// and adopts what the first run created.
func (h *Handler) handleInstanceImport(w http.ResponseWriter, r *http.Request) {
	subject := r.PathValue("subject")
	if !canonicalSubject(subject) {
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-subject"})
		return
	}
	var in instanceImport
	if err := decodeInstanceBody(r, &in); err != nil || !in.valid() {
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-body"})
		return
	}
	ctx := r.Context()
	if account, done, err := h.userCredentials.ImportedAccount(ctx, subject, in.SourceID); err != nil {
		h.failInstanceImport(w, in.Provider, err)
		return
	} else if done {
		h.answerInstanceImport(ctx, w, &in, http.StatusOK, map[string]string{"account_id": account, "status": "already-imported"})
		return
	}
	if removed, err := h.userCredentials.SubjectRemoved(ctx, subject); err != nil {
		h.failInstanceImport(w, in.Provider, err)
		return
	} else if removed {
		writeInstanceJSON(w, http.StatusGone, map[string]string{"error": "subject-removed"})
		return
	}
	if app := in.providerApp(); app != "" && !h.userCredentials.HasProviderApp(app) {
		h.failInstanceImport(w, in.Provider, mailauth.ErrProviderAppMissing)
		return
	}
	verifier := h.edgeVerifier()
	if verifier == nil {
		h.failInstanceImport(w, in.Provider, errors.New("no trusted issuer to make the person under"))
		return
	}
	user, err := h.auth.EnsureExternalUser(ctx, verifier.issuer, subject)
	if err != nil {
		h.failInstanceImport(w, in.Provider, err)
		return
	}
	var status int
	var answer map[string]string
	err = h.userCredentials.WithMailboxSetup(ctx, user.ID, func(ctx context.Context) error {
		// A twin import that waited for this owner finds the ledger written.
		if account, done, err := h.userCredentials.ImportedAccount(ctx, subject, in.SourceID); err != nil || done {
			status, answer = http.StatusOK, map[string]string{"account_id": account, "status": "already-imported"}
			return err
		}
		account, err := h.importAccount(ctx, user.ID, &in)
		if err != nil {
			return err
		}
		winner, recorded, err := h.userCredentials.RecordImport(ctx, subject, in.SourceID, account)
		if err != nil {
			return err
		}
		status, answer = http.StatusCreated, map[string]string{"account_id": winner, "status": "imported"}
		if !recorded {
			status, answer["status"] = http.StatusOK, "already-imported"
		}
		return nil
	})
	if err != nil {
		h.failInstanceImport(w, in.Provider, err)
		return
	}
	h.answerInstanceImport(ctx, w, &in, status, answer)
}

// answerInstanceImport answers an import that is done. A Gmail or Outlook
// account has its calendars read; on a rerun that also heals an account
// whose calendars were never listed, since the ledger alone would never
// revisit it.
func (h *Handler) answerInstanceImport(ctx context.Context, w http.ResponseWriter, in *instanceImport, status int, answer map[string]string) {
	if in.OAuth != nil && answer["account_id"] != "" {
		h.startUserCalendars(ctx, answer["account_id"])
	}
	writeInstanceJSON(w, status, answer)
}

// failInstanceImport answers a failed import. The log names the provider
// and the error, never the credential or the address.
func (h *Handler) failInstanceImport(w http.ResponseWriter, provider string, err error) {
	var refused *errImportRefused
	var token *mailauth.OAuthTokenError
	switch {
	case errors.As(err, &refused):
		writeInstanceJSON(w, refused.status, refused.body)
	case errors.Is(err, mailauth.ErrProviderAppMissing):
		writeInstanceJSON(w, http.StatusConflict, map[string]string{"error": "provider-app-missing"})
	case errors.As(err, &token):
		code := token.OAuthErrorCode()
		if code == "" {
			code = "provider-refused"
		}
		writeInstanceJSON(w, http.StatusBadGateway, map[string]string{"error": code})
	case errors.Is(err, auth.ErrExternalSubject):
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-subject"})
	case errors.Is(err, auth.ErrUserNotActive):
		writeInstanceJSON(w, http.StatusConflict, map[string]string{"error": "user-not-active"})
	case config.IsAccountLimitError(err):
		writeInstanceJSON(w, http.StatusConflict, map[string]string{"error": "account-limit"})
	default:
		log.Printf("instance import (%s): %v", provider, err)
		writeInstanceJSON(w, http.StatusInternalServerError, map[string]string{"error": "import-failed"})
	}
}

// importAccount finds or creates the owner's account for in and saves its
// credential, returning the account's id.
func (h *Handler) importAccount(ctx context.Context, owner string, in *instanceImport) (string, error) {
	switch in.Provider {
	case importIMAP:
		return h.importIMAPAccount(ctx, owner, in)
	case importGmail:
		return h.importGmailAccount(ctx, owner, in)
	}
	return h.importMicrosoftAccount(ctx, owner, in)
}

func (h *Handler) importGmailAccount(ctx context.Context, owner string, in *instanceImport) (string, error) {
	token, err := h.userCredentials.RedeemGoogleGrant(ctx, in.OAuth.RefreshToken)
	if err != nil {
		return "", err
	}
	address, err := mailauth.GmailAddress(ctx, token.AccessToken)
	if err != nil {
		return "", importRefused(http.StatusBadGateway, "error", "profile-unavailable")
	}
	subject := importedGmailSubjectPrefix + in.SourceID
	// The person may have connected the same Gmail account in Gofer first,
	// under Google's own id and a wider grant: it is adopted as it is, since
	// the narrower grant would take mail access away from it.
	id, ours, err := h.findImportedGmail(ctx, owner, subject, address)
	if err != nil || (id != "" && !ours) {
		return id, err
	}
	created := id == ""
	if created {
		req := providers.GmailAccountRequest(address, in.DisplayName, subject)
		if req.DisplayName == "" {
			req.DisplayName = address
		}
		account, err := h.userAccounts.CreateAccount(ctx, owner, req)
		if err != nil {
			return "", err
		}
		id = account.ID
	}
	return id, h.saveImportedGrant(ctx, owner, id, created, func() error {
		var expires *time.Time
		if !token.Expiry.IsZero() {
			expires = &token.Expiry
		}
		scopes, _ := token.Extra("scope").(string)
		return h.userCredentials.UpsertForUser(ctx, owner, id, providers.OAuthGoogle, subject, token.AccessToken, token.RefreshToken, token.TokenType, expires, scopes)
	})
}

// saveImportedGrant saves an imported account's grant, then starts or wakes
// the account's workers.
func (h *Handler) saveImportedGrant(ctx context.Context, owner, id string, created bool, save func() error) error {
	return h.userStorage.WithAccountActivityForUser(ctx, owner, id, func() error {
		if err := save(); err != nil {
			return err
		}
		if created {
			return h.userAccountHooks.Created(ctx, id)
		}
		return h.userAccountHooks.Updated(ctx, id)
	})
}

// findImportedGmail is the owner's Gmail account this import made before
// (ours), or one the person connected to the same address themselves.
func (h *Handler) findImportedGmail(ctx context.Context, owner, subject, address string) (id string, ours bool, err error) {
	id, err = h.userAccounts.FindOAuthAccount(ctx, owner, providers.ProviderGmail, subject, address)
	if err != nil || id != "" {
		return id, id != "", err
	}
	id, err = h.oauthAccountByAddress(ctx, owner, providers.ProviderGmail, address)
	return id, false, err
}

// oauthAccountByAddress is the owner's first account of provider signed in to
// address, "" for none.
func (h *Handler) oauthAccountByAddress(ctx context.Context, owner, provider, address string) (id string, err error) {
	err = h.userAccounts.WithUser(ctx, owner, func(_ *config.AccountStore, db *storage.DB) error {
		err := db.Read().QueryRowContext(ctx, `SELECT id FROM accounts WHERE user_id=? AND provider=? AND auth_method='oauth2' AND email_address=? COLLATE NOCASE AND COALESCE(is_deleting,0)=0 ORDER BY created_at LIMIT 1`,
			owner, provider, address).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return id, err
}

// importIMAPAccount adopts the owner's IMAP account on the same server with
// the same username, which a run that stopped before the ledger made, or
// creates it with the password.
func (h *Handler) importIMAPAccount(ctx context.Context, owner string, in *instanceImport) (string, error) {
	var id string
	err := h.userAccounts.WithUser(ctx, owner, func(_ *config.AccountStore, db *storage.DB) error {
		err := db.Read().QueryRowContext(ctx, `SELECT id FROM accounts WHERE user_id=? AND provider='imap' AND username=? AND imap_host=? COLLATE NOCASE AND COALESCE(is_deleting,0)=0 ORDER BY created_at LIMIT 1`,
			owner, in.IMAP.Username, in.IMAP.IMAPHost).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || id != "" {
		return id, err
	}
	name := in.DisplayName
	if name == "" {
		name = in.Email
	}
	account, err := h.userAccounts.CreateAccount(ctx, owner, &models.CreateAccountRequest{
		Provider: importIMAP, EmailAddress: in.Email, DisplayName: name, AuthMethod: "plain",
		IMAPHost: in.IMAP.IMAPHost, IMAPPort: in.IMAP.IMAPPort, IMAPTLSMode: in.IMAP.IMAPTLS,
		SMTPHost: in.IMAP.SMTPHost, SMTPPort: in.IMAP.SMTPPort, SMTPTLSMode: in.IMAP.SMTPTLS,
		Username: in.IMAP.Username, Password: in.IMAP.Password,
	})
	if err != nil {
		return "", err
	}
	return account.ID, h.userStorage.WithAccountActivityForUser(ctx, owner, account.ID, func() error {
		return h.userAccountHooks.Created(ctx, account.ID)
	})
}
