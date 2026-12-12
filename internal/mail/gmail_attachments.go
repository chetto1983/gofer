package mail

import (
	"context"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Gmail leaves the parts of a message out of format=metadata, the format a
// sync reads, so its attachments are unknown there. format=full has them, and
// a fields mask keeps the bodies and files out of the response:
//
//	https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages/get
//	https://developers.google.com/workspace/gmail/api/guides/performance
//
// It costs 60 quota units instead of 20, out of 6,000 a minute per mailbox:
//
//	https://developers.google.com/workspace/gmail/api/reference/quota
//
// New mail is read this way. Mail stored without its parts is checked a few
// messages after each sync, at half of that limit.
const (
	gmailAttachmentChecksPerSync   = 50
	gmailAttachmentChecksPerMinute = 50
	storedAttachmentFlagBatch      = 200
	attachmentFlagsCorrected       = "done"
)

// gmailAPIPartDepth is how many levels of parts inside parts are asked for.
// The mask has no way to say "all of them".
const gmailAPIPartDepth = 8

var gmailAPIMessagePartsFields = func() string {
	part := "mimeType,filename,headers,body(attachmentId,size)"
	payload := part
	for range gmailAPIPartDepth {
		payload = part + ",parts(" + payload + ")"
	}
	return "id,threadId,labelIds,snippet,historyId,internalDate,sizeEstimate,payload(" + payload + ")"
}()

// getGmailAPIMessageParts reads what getGmailAPIMessageMetadata does and which
// parts the message has, without their content.
func getGmailAPIMessageParts(ctx context.Context, token, providerMessageID string) (gmailAPIMessage, error) {
	values := url.Values{}
	values.Set("format", "full")
	values.Set("fields", gmailAPIMessagePartsFields)
	endpoint := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(strings.TrimSpace(providerMessageID)) + "?" + values.Encode()
	var msg gmailAPIMessage
	if err := providerJSON(ctx, http.MethodGet, endpoint, token, nil, nil, &msg); err != nil {
		return gmailAPIMessage{}, err
	}
	msg.PartsKnown = true
	return msg, nil
}

// gmailAPIPartHasAttachment reports whether opening the message will show a
// file, as message.ParseMessage finds them. A forwarded message is one file,
// whatever it has inside.
func gmailAPIPartHasAttachment(part gmailAPIPart) bool {
	contentType := strings.ToLower(strings.TrimSpace(part.MimeType))
	if strings.HasPrefix(contentType, "multipart/") {
		for _, child := range part.Parts {
			if gmailAPIPartHasAttachment(child) {
				return true
			}
		}
		return false
	}
	if contentType == "text/calendar" {
		return true
	}
	disposition, _, _ := mime.ParseMediaType(gmailAPIHeaderValue(part.Headers, "Content-Disposition"))
	if strings.HasPrefix(contentType, "text/") && disposition != "attachment" {
		return false
	}
	contentID := strings.Trim(gmailAPIHeaderValue(part.Headers, "Content-ID"), "<>")
	return message.ShownAsAttachment(part.Filename, contentType, disposition == "inline" && contentID != "")
}

// correctAttachmentFlags goes once through the mail an account has stored and
// sets has_attachments to what opening the message shows. First come the
// messages whose files are stored. Then, for Gmail, those Gmail lists as having
// attachments, newest first; each sync continues where the last one stopped.
func (o *SyncOrchestrator) correctAttachmentFlags(ctx context.Context, accountID string, gmail bool) {
	if gmail && sizeLookupsPaused(accountID) {
		return
	}
	state, err := o.gmailRepository().GetLabelSyncState(ctx, accountID, storage.AttachmentFlagProvider, "messages")
	if err != nil || state.Cursor == attachmentFlagsCorrected {
		return
	}
	if state.Cursor == "" {
		err = o.correctStoredAttachmentFlags(ctx, accountID)
	}
	if err == nil && gmail {
		err = o.checkGmailAttachments(ctx, accountID, state.Cursor)
	} else if err == nil {
		err = o.gmailRepository().SaveAttachmentCheck(ctx, accountID, nil, attachmentFlagsCorrected)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("correct attachment flags account=%s: %v", accountID, err)
		pauseSizeLookups(accountID, err)
	}
}

func (o *SyncOrchestrator) correctStoredAttachmentFlags(ctx context.Context, accountID string) error {
	after := int64(0)
	for {
		last, err := o.gmailRepository().CorrectStoredAttachmentFlags(ctx, accountID, after, storedAttachmentFlagBatch)
		if err != nil || last == 0 {
			return err
		}
		after = last
	}
}

// checkGmailAttachments reads the parts of some messages Gmail lists as having
// attachments. The list alone isn't enough: it has the messages whose only
// file is an image inside the body too.
func (o *SyncOrchestrator) checkGmailAttachments(ctx context.Context, accountID, cursor string) error {
	token, err := o.tokenProvider.GetOAuthTokenForAccount(ctx, accountID)
	if err != nil {
		return err
	}
	listed, err := listGmailAPIMessagesWithAttachments(ctx, token)
	if err != nil {
		return err
	}
	candidates, err := o.gmailRepository().ListAttachmentCandidates(ctx, accountID, listed, cursor, gmailAttachmentChecksPerSync)
	if err != nil {
		return err
	}
	limiter := newGmailAPIMetadataLimiter(gmailAttachmentChecksPerMinute, 1)
	defer limiter.Stop()
	var withAttachment []string
	var checkErr error
	for _, candidate := range candidates {
		if err := limiter.Wait(ctx); err != nil {
			return err
		}
		msg, err := getGmailAPIMessageParts(ctx, token, candidate.ProviderMessageID)
		if err != nil && providerLabelSyncShouldStop(err) {
			checkErr = err
			break
		}
		if err != nil {
			// One message that can't be read, such as one deleted since,
			// doesn't hold up the rest.
			log.Printf("gmail attachments account=%s provider_message=%s: %v", accountID, candidate.ProviderMessageID, err)
		} else if gmailAPIPartHasAttachment(msg.Payload) {
			withAttachment = append(withAttachment, candidate.ProviderMessageID)
		}
		cursor = candidate.Position
	}
	if checkErr == nil && len(candidates) < gmailAttachmentChecksPerSync {
		cursor = attachmentFlagsCorrected
	}
	if err := o.gmailRepository().SaveAttachmentCheck(ctx, accountID, withAttachment, cursor); err != nil {
		return err
	}
	return checkErr
}

func listGmailAPIMessagesWithAttachments(ctx context.Context, token string) ([]string, error) {
	values := url.Values{}
	values.Set("q", "has:attachment")
	values.Set("maxResults", strconv.Itoa(gmailAPIMessagePageSize))
	values.Set("includeSpamTrash", "true")
	var ids []string
	for {
		var page gmailAPIMessageListResponse
		if err := providerJSON(ctx, http.MethodGet, gmailAPIBaseURL+"/users/me/messages?"+values.Encode(), token, nil, nil, &page); err != nil {
			return nil, err
		}
		ids = append(ids, gmailAPIMessageRefIDs(page.Messages)...)
		next := strings.TrimSpace(page.NextPageToken)
		if next == "" {
			return ids, nil
		}
		values.Set("pageToken", next)
	}
}
