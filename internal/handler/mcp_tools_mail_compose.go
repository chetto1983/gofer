package handler

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func mcpFormatAddress(c models.Contact) string {
	if strings.TrimSpace(c.Name) == "" || strings.EqualFold(c.Name, c.Email) {
		return c.Email
	}
	return (&mail.Address{Name: c.Name, Address: c.Email}).String()
}

func mcpPrefixedSubject(prefix, subject string) string {
	trimmed := strings.TrimSpace(subject)
	if strings.HasPrefix(strings.ToLower(trimmed), strings.ToLower(prefix)) {
		return trimmed
	}
	return prefix + " " + trimmed
}

func mcpOriginalText(e *models.Email) string {
	if strings.TrimSpace(e.TextBody) != "" {
		return e.TextBody
	}
	return message.TextFromHTML([]byte(e.HTMLBody))
}

func mcpQuote(ctx context.Context, e *models.Email) string {
	var b strings.Builder
	fmt.Fprintf(&b, "On %s, %s wrote:\n", e.DateFull, mcpFormatAddress(e.From))
	for _, line := range strings.Split(strings.TrimRight(mcpOriginalText(e), "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}

func mcpForwardHeader(ctx context.Context, e *models.Email) string {
	var to []string
	for _, c := range e.To {
		to = append(to, mcpFormatAddress(c))
	}
	return fmt.Sprintf("---------- Forwarded message ----------\nFrom: %s\nDate: %s\nSubject: %s\nTo: %s", mcpFormatAddress(e.From), e.DateFull, e.Subject, strings.Join(to, ", "))
}

// mcpOriginalMessage is a message being answered or passed on, with its
// account, that account's From addresses, and the identity a reply goes
// out as by default (replyIdentity).
type mcpOriginalMessage struct {
	Email      *models.Email
	Account    *models.Account
	Identities []models.Identity
	IdentityID string
}

// mcpOriginal loads a message being answered or passed on. A body Gofer
// holds but can't read is an error: the answer would quote the preview as
// if it were the message.
func (h *Handler) mcpOriginal(ctx context.Context, userID, messageID string) (mcpOriginalMessage, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(messageID), 10, 64)
	if err != nil || id <= 0 {
		return mcpOriginalMessage{}, errors.New("message_id is a message ID from list_messages or search_messages")
	}
	if err := h.mcpEnsureBody(ctx, userID, id); err != nil {
		return mcpOriginalMessage{}, err
	}
	var original mcpOriginalMessage
	folderMailbox := ""
	err = h.withMCPFiles(ctx, func(db *storage.DB) error {
		email, err := db.GetEmailByIDForUser(ctx, strconv.FormatInt(id, 10), userID)
		if err != nil || email == nil {
			return err
		}
		original.Email = email
		if strings.TrimSpace(email.TextBody) == "" || email.TextBody == email.Preview {
			raw, err := db.GetEmailBodyForUser(ctx, email.ID, userID)
			if err != nil {
				return err
			}
			if len(raw) > 0 {
				email.HTMLBody = string(raw)
				email.TextBody = ""
			}
		}
		if original.Identities, err = db.ListAccountIdentities(ctx, userID, email.AccountID); err != nil {
			return err
		}
		folderMailbox, err = db.FolderSharedMailbox(ctx, email.FolderID)
		return err
	})
	if err != nil {
		return mcpOriginalMessage{}, err
	}
	if original.Email == nil {
		return mcpOriginalMessage{}, errors.New("no message with that ID")
	}
	if err := h.mcpCheckMessage(ctx, userID, id); err != nil {
		return mcpOriginalMessage{}, err
	}
	if original.Account, err = h.mcpAccountByID(ctx, userID, original.Email.AccountID); err != nil {
		return mcpOriginalMessage{}, errors.New("the message's account is not available")
	}
	if identity, ok := replyIdentity(original.Account, original.Identities, original.Email, folderMailbox); ok {
		original.IdentityID = identity.ID
	}
	return original, nil
}

// mcpCompose sends, schedules or saves a message as the web app's compose
// form does. extra adds form values (threading, a chosen identity,
// forwarded attachments).
func (h *Handler) mcpCompose(ctx context.Context, userID string, in mcpComposeIn, extra url.Values, sendAt string, draft bool) (mcpSendOut, error) {
	form := url.Values{}
	accounts, err := h.mcpAccounts(ctx, userID, "")
	if err != nil {
		return mcpSendOut{}, err
	}
	from := strings.ToLower(strings.TrimSpace(in.From))
	var account *models.Account
	for i := range accounts {
		a := &accounts[i]
		if in.AccountID != "" && a.ID != in.AccountID {
			continue
		}
		if in.AccountID != "" || from == "" || strings.EqualFold(a.Email, from) {
			account = a
			break
		}
		for _, identity := range a.Identities {
			if strings.EqualFold(identity.Email, from) {
				account = a
				break
			}
		}
		if account != nil {
			break
		}
	}
	if account == nil {
		if in.AccountID != "" {
			return mcpSendOut{}, errors.New("no account with that ID (see list_accounts)")
		}
		if len(accounts) == 0 {
			return mcpSendOut{}, errors.New("there is no account to send from")
		}
		account = &accounts[0]
	}
	// A limited token sends by default from the first account whose own
	// mailbox it may reach.
	if policy := mcpPolicy(ctx); policy.Limited() && in.AccountID == "" && from == "" && len(extra["identity_id"]) == 0 && !policy.Allows(mcpOwnMailboxKey(account.ID)) {
		account = nil
		for i := range accounts {
			if policy.Allows(mcpOwnMailboxKey(accounts[i].ID)) {
				account = &accounts[i]
				break
			}
		}
		if account == nil {
			return mcpSendOut{}, errors.New("say which address to send from (from): this token may send only as its shared mailboxes")
		}
	}
	form.Set("account_id", account.ID)
	sender := account.Email
	switch {
	case from == "" || strings.EqualFold(account.Email, from):
	default:
		matched := false
		for _, identity := range account.Identities {
			if strings.EqualFold(identity.Email, from) {
				if !identity.Usable() {
					return mcpSendOut{}, fmt.Errorf("the identity %s is turned off or its mailbox is no longer shared", identity.Email)
				}
				form.Set("identity_id", identity.ID)
				matched = true
				break
			}
		}
		if !matched {
			form.Set("from_email", in.From)
			form.Set("from_name", in.FromName)
		}
		sender = in.From
	}
	for key, values := range extra {
		if key == "identity_id" && form.Get("identity_id") == "" && form.Get("from_email") == "" {
			form.Set(key, values[0])
			for _, identity := range account.Identities {
				if identity.ID == values[0] {
					sender = identity.Email
				}
			}
			continue
		}
		if key != "identity_id" {
			form[key] = append(form[key], values...)
		}
	}
	if err := mcpCheckSender(ctx, account, sender); err != nil {
		return mcpSendOut{}, err
	}
	form.Set("to", strings.Join(in.To, ", "))
	form.Set("cc", strings.Join(in.CC, ", "))
	form.Set("bcc", strings.Join(in.BCC, ", "))
	form.Set("subject", in.Subject)
	form.Set("body", in.Body)
	if strings.TrimSpace(in.HTMLBody) != "" {
		form.Set("html_body", in.HTMLBody)
	} else {
		form.Set("compose_format", "plain")
	}
	if in.DraftID != "" {
		form.Set("draft_id", in.DraftID)
	}
	if draft {
		ctx = withMCPDraftSave(ctx)
	}
	for _, a := range in.Attachments {
		id, err := h.mcpUploadAttachment(ctx, a)
		if err != nil {
			return mcpSendOut{}, err
		}
		form.Add("attachment_id", id.ID)
		form.Add("attachment_filename", id.Filename)
		form.Add("attachment_content_type", id.ContentType)
		form.Add("attachment_size", strconv.Itoa(id.Size))
	}
	out := mcpSendOut{From: sender, To: form.Get("to"), Subject: in.Subject}

	if !draft && len(in.To)+len(in.CC)+len(in.BCC) == 0 {
		return out, errors.New("give at least one recipient")
	}
	path := "/compose"
	switch {
	case draft:
		path = "/compose/draft"
	case strings.TrimSpace(sendAt) != "":
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(sendAt))
		if err != nil {
			return out, errors.New("send_at is an RFC 3339 time, such as 2026-12-01T09:00:00+08:00")
		}
		at = at.UTC()
		form.Set("schedule_timezone", "UTC")
		form.Set("schedule_date", at.Format("2006-01-02"))
		form.Set("schedule_hour", strconv.Itoa(at.Hour()))
		form.Set("schedule_minute", strconv.Itoa(at.Minute()))
		path = "/compose/schedule"
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: path, Form: form})
	if err != nil {
		return out, err
	}
	if err := resp.Err(); err != nil {
		return out, err
	}
	var result map[string]any
	_ = resp.Decode(&result)
	out.Status, _ = result["status"].(string)
	out.SendID, _ = result["send_id"].(string)
	if out.SendID == "" {
		out.SendID, _ = result["id"].(string)
	}
	out.DraftID, _ = result["draft_id"].(string)
	switch {
	case draft:
		out.Status = "saved"
	case sendAt != "":
		out.Status = "scheduled"
	case out.Status == "":
		out.Status = "sending"
	}
	return out, nil
}

type mcpUploaded struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
}

func (h *Handler) mcpUploadAttachment(ctx context.Context, a mcpAttachmentIn) (mcpUploaded, error) {
	name := strings.TrimSpace(a.Filename)
	if name == "" {
		return mcpUploaded{}, errors.New("an attachment needs a filename")
	}
	content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.ContentBase64))
	if err != nil {
		return mcpUploaded{}, fmt.Errorf("attachment %s: content_base64 is not base64", name)
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/compose/attachments", Multipart: &mcpMultipart{Field: "attachment", FileName: name, Content: content}})
	if err != nil {
		return mcpUploaded{}, err
	}
	if err := resp.Err(); err != nil {
		return mcpUploaded{}, fmt.Errorf("attachment %s: %w", name, err)
	}
	var up mcpUploaded
	if err := resp.Decode(&up); err != nil || up.ID == "" {
		return mcpUploaded{}, fmt.Errorf("attachment %s was not stored", name)
	}
	if a.ContentType != "" {
		up.ContentType = a.ContentType
	}
	return up, nil
}
