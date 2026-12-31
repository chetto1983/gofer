package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The deletions, and the other changes that are not undone, name what they act
// on beside its ID (mcp_named.go). Each check reads the real name as the tool
// that lists it shows it, and only once the object is known to be the caller's
// to see, so that a refusal can repeat it.

// mcpFolderNameIn names the folder of a call, beside its folder_id, by its
// place: several folders of one account can have the same name.
type mcpFolderNameIn struct {
	Folder  string `json:"folder" jsonschema:"the folder's place, as list_folders shows it in path: its name alone at the top of the user's own mailbox, else after the folders or the shared mailbox it is in. The call is refused if it differs"`
	Account string `json:"account" jsonschema:"the address of the folder's account, as list_accounts shows it, or its name when it has no address. The call is refused if it differs"`
}

type mcpFolderIn struct {
	FolderID string `json:"folder_id"`
	mcpFolderNameIn
}

type mcpDeleteFolderIn struct {
	FolderID string `json:"folder_id"`
	mcpFolderNameIn
	Permanent  bool     `json:"permanent,omitempty" jsonschema:"delete it and its mail for good instead of moving it to Trash"`
	Subfolders []string `json:"subfolders,omitempty" jsonschema:"the path of every folder inside it, as list_folders shows it. Needed when they are deleted for good; the call is refused if one is missing or wrong"`
	Confirm    bool     `json:"confirm,omitempty" jsonschema:"must be true"`
}

type mcpEmptyFolderIn struct {
	FolderID string `json:"folder_id" jsonschema:"a Trash or Spam folder"`
	mcpFolderNameIn
	Confirm bool `json:"confirm,omitempty" jsonschema:"must be true: a Trash's mail is deleted for good, a Spam's goes to Trash"`
}

type mcpDeleteTagIn struct {
	TagID   string `json:"tag_id"`
	Name    string `json:"name" jsonschema:"the tag's name, as list_tags shows it. The call is refused if it differs"`
	Account string `json:"account" jsonschema:"the address of the tag's account, as list_accounts shows it: two accounts can each have a tag of one name. The call is refused if it differs"`
	Confirm bool   `json:"confirm,omitempty"`
	// Deleting a Gmail label takes the labels nested in it.
	Nested []string `json:"nested,omitempty" jsonschema:"the name of every label nested in it, as list_tags shows it. The call is refused if one is missing or wrong"`
}

type mcpDeleteIdentityIn struct {
	AccountID  string `json:"account_id"`
	IdentityID string `json:"identity_id"`
	Email      string `json:"email" jsonschema:"the From address to delete, as list_identities shows it in email. The call is refused if it differs"`
	Account    string `json:"account" jsonschema:"the account's address, as list_accounts shows it, or its name when it has no address. The call is refused if it differs"`
}

type mcpDeleteSignatureIn struct {
	SignatureID string `json:"signature_id"`
	Name        string `json:"name" jsonschema:"the signature's name, as list_signatures shows it. The call is refused if it differs"`
}

type mcpDeleteAccountIn struct {
	AccountID string `json:"account_id"`
	Account   string `json:"account" jsonschema:"the account's address, as list_accounts shows it, or its name when it has no address. The call is refused if it differs"`
	Confirm   bool   `json:"confirm,omitempty" jsonschema:"must be true: the account and all its mail in Gofer go away (the mail on the server stays)"`
}

type mcpDiscardDraftIn struct {
	AccountID string `json:"account_id"`
	DraftID   string `json:"draft_id" jsonschema:"the draft ID that save_draft returned, or the draft's internet_message_id as read_message shows it, not a message's ID"`
	Subject   string `json:"subject" jsonschema:"the draft's subject, as list_messages or read_message shows it; (no subject) for a draft without one. The call is refused if it differs"`
	Account   string `json:"account" jsonschema:"the account's address, as list_accounts shows it, or its name when it has no address. The call is refused if it differs"`
}

// The listing tools give a draft's message ID, which is not its draft ID, so a
// client that only listed it is told where to read that one.
const mcpDraftIDHint = "draft_id is the one save_draft gave, or the draft's internet_message_id as read_message shows it, not a message's ID"

var errMCPNoDraft = errors.New("no draft with that ID in the account: " + mcpDraftIDHint)

// mcpCheckName refuses given unless it names real, what argument says of what.
func mcpCheckName(argument, what, given, real string) error {
	if mcpSameName(given, real) {
		return nil
	}
	return fmt.Errorf("%s must be %s, which is %s", argument, what, mcpQuotedName(real))
}

func mcpCheckGivenAddress(argument, what, given, real string) error {
	if mcpSameAddress(given, real) {
		return nil
	}
	return fmt.Errorf("%s must be %s, which is %s", argument, what, mcpQuotedName(real))
}

// mcpCheckAccountName refuses given unless it names account: by its address,
// or by its name when it has none, as Local folders do.
func mcpCheckAccountName(account models.Account, given string) error {
	if account.Email == "" {
		return mcpCheckName("account", "the account's name", given, account.Name)
	}
	return mcpCheckGivenAddress("account", "the account's address", given, account.Email)
}

// mcpCheckFolderName refuses in unless it names the folder folderID and its
// account, and refuses a folder that is not the caller's to see. It returns the
// account's folders as list_folders shows them.
func (h *Handler) mcpCheckFolderName(ctx context.Context, userID, folderID string, in mcpFolderNameIn) ([]mcpFolder, error) {
	accountID, err := h.mcpFolderAccount(ctx, userID, folderID)
	if err != nil {
		return nil, err
	}
	account, err := h.mcpOneAccount(ctx, userID, accountID)
	if err != nil {
		return nil, err
	}
	var folders []mcpFolder
	mcpFlattenFolders(account.ID, account.Folders, "", "", &folders)
	i := slices.IndexFunc(folders, func(f mcpFolder) bool { return f.ID == strings.TrimSpace(folderID) })
	if i < 0 {
		return nil, errors.New("no folder with that ID (see list_folders)")
	}
	return folders, errors.Join(mcpCheckName("folder", "the folder's path", in.Folder, folders[i].Path), mcpCheckAccountName(account, in.Account))
}

// mcpDraftSubject is the message ID of the draft draftID in the caller's account
// accountID, and its subject as it is saved now.
func (h *Handler) mcpDraftSubject(ctx context.Context, userID, accountID, draftID string) (messageID int64, subject string, err error) {
	if err := h.mcpCheckDraft(ctx, accountID, draftID); err != nil {
		return 0, "", fmt.Errorf("%w: %s", err, mcpDraftIDHint)
	}
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		draft, err := db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
		if err != nil {
			return err
		}
		if draft == nil {
			return errMCPNoDraft
		}
		messageID = draft.MessageID
		subject, err = db.MessageSubjectForUser(ctx, messageID, userID)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = errMCPNoDraft
	}
	return messageID, mcpShownSubject(subject), err
}

// mcpCheckDraftName refuses in unless it names the draft of its draft_id and
// the draft's account, which has to be the caller's.
func (h *Handler) mcpCheckDraftName(ctx context.Context, userID string, in mcpDiscardDraftIn) error {
	// The draft is looked up by account alone, so the account comes first.
	account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
	if err != nil {
		return err
	}
	messageID, subject, err := h.mcpDraftSubject(ctx, userID, account.ID, in.DraftID)
	if err != nil {
		return err
	}
	if err := errors.Join(mcpCheckName("subject", "the draft's subject", in.Subject, subject), mcpCheckAccountName(account, in.Account)); err != nil {
		return err
	}
	var send string
	if err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		send, err = db.MessageSendUnderWay(ctx, messageID)
		return err
	}); err != nil {
		return err
	}
	// Discarding would remove the draft and leave the send to go out.
	if send == storage.OutgoingSendSending {
		return errors.New("nothing was discarded: this message is being sent now, and that cannot be stopped")
	}
	return nil
}

// mcpCheckSentDraft refuses in unless its draft names the draft of its
// draft_id, in the account that sends. Without a draft_id it names nothing.
func (h *Handler) mcpCheckSentDraft(ctx context.Context, userID, accountID string, in mcpSendIn) error {
	if in.DraftID == "" {
		if in.Draft != "" {
			return errors.New("draft names the draft in draft_id: leave it out when there is no draft_id")
		}
		return nil
	}
	_, subject, err := h.mcpDraftSubject(ctx, userID, accountID, in.DraftID)
	if err != nil {
		return err
	}
	return mcpCheckName("draft", "the draft's subject", in.Draft, subject)
}

// mcpCheckTag refuses name and account unless they are those of the caller's
// tag tagID, which has to be one of a mail provider's: the only ones that can
// be deleted.
func (h *Handler) mcpCheckTag(ctx context.Context, userID, tagID, name, account string) error {
	var tag models.Label
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		tag, err = db.ProviderLabelForUser(ctx, userID, tagID)
		return err
	})
	if errors.Is(err, storage.ErrFolderNotManaged) {
		return errors.New("no such Gmail label (see list_tags): only Gmail's can be deleted")
	}
	if err != nil {
		return err
	}
	owner, err := h.mcpOneAccount(ctx, userID, tag.AccountID)
	if err != nil {
		return err
	}
	return errors.Join(mcpCheckName("name", "the tag's name", name, tag.Name), mcpCheckAccountName(owner, account))
}

// mcpCheckIdentity refuses in unless it names the From address of its
// identity_id and that address's account, which has to be the caller's.
func (h *Handler) mcpCheckIdentity(ctx context.Context, userID string, in mcpDeleteIdentityIn) error {
	account, err := h.mcpOneAccount(ctx, userID, in.AccountID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(account.Identities, func(identity models.Identity) bool { return identity.ID == in.IdentityID })
	if i < 0 {
		return errors.New("no From address with that ID in the account (see list_identities)")
	}
	return errors.Join(mcpCheckGivenAddress("email", "the address to delete", in.Email, account.Identities[i].Email), mcpCheckAccountName(account, in.Account))
}

// mcpCheckSignatureName refuses name unless it is that of the caller's
// signature signatureID.
func (h *Handler) mcpCheckSignatureName(ctx context.Context, userID, signatureID, name string) error {
	var signatures []models.Signature
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		signatures, err = db.ListSignatures(ctx, userID)
		return err
	})
	if err != nil {
		return err
	}
	i := slices.IndexFunc(signatures, func(signature models.Signature) bool { return signature.ID == signatureID })
	if i < 0 {
		return errors.New("no signature with that ID (see list_signatures)")
	}
	return mcpCheckName("name", "the signature's name", name, signatures[i].Name)
}
