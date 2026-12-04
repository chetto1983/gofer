package handler

import (
	"context"
	"errors"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpPanelError finds the error a handler rendered into an HTML panel, the
// element carrying marker, so a panel answered with 200 still fails.
func mcpPanelError(body []byte, marker string) error {
	re := regexp.MustCompile(`(?s)<[^>]*` + regexp.QuoteMeta(marker) + `[^>]*>(.*?)</`)
	if m := re.FindSubmatch(body); m != nil {
		return errors.New(strings.TrimSpace(html.UnescapeString(string(m[1]))))
	}
	return nil
}

func (h *Handler) mcpSimple(ctx context.Context, in mcpRequest) (map[string]any, error) {
	resp, err := h.mcpInvoke(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	out := map[string]any{}
	_ = resp.Decode(&out)
	return out, nil
}

type mcpFolderIn struct {
	FolderID string `json:"folder_id"`
}

type mcpCreateFolderIn struct {
	AccountID      string `json:"account_id"`
	Name           string `json:"name"`
	ParentFolderID string `json:"parent_folder_id,omitempty" jsonschema:"make it inside this folder; at the top when empty"`
}

type mcpRenameFolderIn struct {
	FolderID string `json:"folder_id"`
	Name     string `json:"name"`
}

type mcpMoveFolderIn struct {
	FolderID       string `json:"folder_id"`
	ParentFolderID string `json:"parent_folder_id,omitempty" jsonschema:"the folder to put it in; at the top when empty"`
}

type mcpDeleteFolderIn struct {
	FolderID  string `json:"folder_id"`
	Permanent bool   `json:"permanent,omitempty" jsonschema:"delete it and its mail for good instead of moving it to Trash"`
	Confirm   bool   `json:"confirm,omitempty" jsonschema:"must be true"`
}

type mcpEmptyFolderIn struct {
	FolderID string `json:"folder_id" jsonschema:"a Trash or Spam folder"`
	Confirm  bool   `json:"confirm,omitempty" jsonschema:"must be true: its mail is deleted for good"`
}

type mcpAppearanceIn struct {
	FolderID string `json:"folder_id,omitempty"`
	TagID    string `json:"tag_id,omitempty"`
	Color    string `json:"color,omitempty" jsonschema:"#rrggbb, or empty for none"`
	Icon     string `json:"icon,omitempty" jsonschema:"one of the icon names in the tool's description, for a folder of your own; empty for the default"`
	Style    string `json:"style,omitempty" jsonschema:"outline or filled"`
}

type mcpFolderOrderIn struct {
	AccountID string   `json:"account_id"`
	FolderIDs []string `json:"folder_ids" jsonschema:"folders next to each other (same parent), in the order wanted"`
}

type mcpFolderRolesIn struct {
	AccountID string            `json:"account_id"`
	Roles     map[string]string `json:"roles" jsonschema:"role (sent, drafts, trash, junk, archive) to folder ID"`
}

type mcpTagIn2 struct {
	TagID   string `json:"tag_id"`
	Name    string `json:"name,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
}

type mcpTagsOut struct {
	Tags []mcpTag `json:"tags"`
}

type mcpTag struct {
	ID        string `json:"id"`
	AccountID string `json:"account_id,omitempty"`
	Name      string `json:"name"`
	Color     string `json:"color,omitempty"`
}

type mcpIdentity struct {
	ID            string `json:"id"`
	AccountID     string `json:"account_id"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	ReplyTo       string `json:"reply_to,omitempty"`
	SignatureID   string `json:"signature_id,omitempty"`
	Default       bool   `json:"default,omitempty"`
	FromProvider  bool   `json:"from_provider,omitempty"`
	SharedMailbox string `json:"shared_mailbox,omitempty"`
	State         string `json:"state,omitempty" jsonschema:"for a shared mailbox's identity: active, inactive (mailbox no longer shared) or disabled"`
	SenderCheck   string `json:"sender_check,omitempty" jsonschema:"accepted, rejected or unknown: what the server said about sending from it"`
	SenderMessage string `json:"sender_message,omitempty"`
}

type mcpIdentitiesOut struct {
	Identities []mcpIdentity `json:"identities"`
}

type mcpSaveIdentityIn struct {
	AccountID   string `json:"account_id"`
	IdentityID  string `json:"identity_id,omitempty" jsonschema:"to change an identity; a new one is made when empty"`
	Name        string `json:"name,omitempty"`
	Email       string `json:"email"`
	ReplyTo     string `json:"reply_to,omitempty"`
	SignatureID string `json:"signature_id,omitempty"`
}

type mcpIdentityIn struct {
	AccountID  string `json:"account_id"`
	IdentityID string `json:"identity_id"`
}

type mcpDefaultIdentityIn struct {
	AccountID  string `json:"account_id"`
	IdentityID string `json:"identity_id,omitempty" jsonschema:"empty for the account's own address"`
}

type mcpSharedIdentityIn struct {
	AccountID  string `json:"account_id"`
	IdentityID string `json:"identity_id"`
	Enabled    bool   `json:"enabled"`
}

type mcpSignature struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	TextBody string `json:"text_body,omitempty"`
	HTMLBody string `json:"html_body,omitempty"`
}

type mcpSignaturesOut struct {
	Signatures []mcpSignature `json:"signatures"`
}

type mcpSaveSignatureIn struct {
	SignatureID string `json:"signature_id,omitempty" jsonschema:"to change a signature; a new one is made when empty"`
	Name        string `json:"name"`
	TextBody    string `json:"text_body,omitempty"`
	HTMLBody    string `json:"html_body,omitempty"`
}

type mcpSignatureIn struct {
	SignatureID string `json:"signature_id"`
}

type mcpSignatureSettingsIn struct {
	AccountID          string `json:"account_id"`
	NewSignatureID     string `json:"new_signature_id,omitempty" jsonschema:"signature for new messages; empty for none"`
	ReplySignatureID   string `json:"reply_signature_id,omitempty"`
	ForwardSignatureID string `json:"forward_signature_id,omitempty"`
	ReplyPlacement     string `json:"reply_placement,omitempty" jsonschema:"above or below the quoted message"`
	ForwardPlacement   string `json:"forward_placement,omitempty"`
}

type mcpSettingsOut struct {
	Settings        map[string]string      `json:"settings" jsonschema:"the user's interface settings"`
	SharedMailboxes sharedmailbox.Settings `json:"shared_mailboxes"`
	SyncMinutes     int                    `json:"sync_interval_minutes"`
}

type mcpUpdateSettingsIn struct {
	Settings            map[string]string `json:"settings,omitempty" jsonschema:"interface settings to change, by key (see get_settings), such as theme, language, timezone, shared_mailboxes_auto_identities"`
	SyncIntervalMinutes int               `json:"sync_interval_minutes,omitempty" jsonschema:"how often mail is checked, in minutes"`
}

type mcpCalendarsOut struct {
	Calendars []mcpCalendar `json:"calendars"`
}

type mcpCalendar struct {
	ID        string `json:"id"`
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
	Color     string `json:"color,omitempty"`
}

type mcpSubscribeIn struct {
	URL            string `json:"url" jsonschema:"the calendar's .ics or webcal link"`
	Name           string `json:"name,omitempty"`
	Color          string `json:"color,omitempty"`
	RefreshMinutes int    `json:"refresh_minutes,omitempty" jsonschema:"15, 30, 60, 180, 360, 720 or 1440; 60 by default"`
}

type mcpSyncContactsIn struct {
	AccountID string `json:"account_id"`
}

func (h *Handler) mcpFolderAccount(ctx context.Context, userID, folderID string) (string, error) {
	var accountID string
	err := h.withMCPStore(ctx, func(db *storage.DB) error {
		var err error
		accountID, err = db.GetFolderAccountID(ctx, folderID)
		return err
	})
	if err != nil {
		return "", err
	}
	if accountID == "" {
		return "", errors.New("no folder with that ID (see list_folders)")
	}
	if _, err := h.mcpAccounts(ctx, userID, accountID); err != nil {
		return "", errors.New("no folder with that ID (see list_folders)")
	}
	return accountID, nil
}

// mcpSettings are the caller's settings, as get_settings shows them.
func (h *Handler) mcpSettings(ctx context.Context, userID string) (out mcpSettingsOut, err error) {
	err = h.withMCPStore(ctx, func(db *storage.DB) error {
		out.Settings = db.GetUISettings(ctx, userID)
		out.SharedMailboxes = sharedmailbox.SettingsFrom(out.Settings)
		out.SyncMinutes = db.GetSyncInterval(ctx, userID)
		return nil
	})
	return out, err
}

// mcpSetSyncInterval changes how often the caller's mail is checked, and
// nothing else the sync settings form sets, such as the folders watched.
// In managed mode that is the user's own setting, saved by its route,
// which also wakes the user's workers; elsewhere it is the one syncer's.
func (h *Handler) mcpSetSyncInterval(ctx context.Context, userID string, minutes int) error {
	if h.userStorage != nil {
		_, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/settings/sync", Form: url.Values{"sync_interval_minutes": {strconv.Itoa(minutes)}}})
		return err
	}
	if err := h.withMCPStore(ctx, func(db *storage.DB) error {
		return db.SetSetting(ctx, userID, "sync_interval_minutes", strconv.Itoa(minutes))
	}); err != nil {
		return err
	}
	if h.syncer != nil {
		h.syncer.UpdateInterval(minutes)
	}
	return nil
}

// mcpManageAnnotations are the hints of the tools that manage Gofer's own
// folders, tags and settings: none reaches beyond Gofer and its servers.
func mcpManageAnnotations() (reads, changes, destructive *mcp.ToolAnnotations) {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)},
		&mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false)},
		&mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(true)}
}

func mcpChanged(m map[string]any) mcpChangeOut { return mcpChangeOut{Result: m} }

func (h *Handler) addMCPManageTools(server *mcp.Server) {
	reads, changes, destructive := mcpManageAnnotations()

	// Folders.
	mcp.AddTool(server, &mcp.Tool{Name: "create_folder", Title: "Make a folder", Annotations: changes,
		Description: "Make a folder in an account, on its server too, at the top or inside another folder."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpCreateFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpAccountByID(ctx, userID, in.AccountID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/accounts/{id}/folders", PathValues: map[string]string{"id": in.AccountID}, Form: url.Values{"name": {in.Name}, "parent": {in.ParentFolderID}}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "rename_folder", Title: "Rename a folder", Annotations: changes,
		Description: "Rename a folder, on its server too."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpRenameFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": in.FolderID}, Form: url.Values{"name": {in.Name}}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "move_folder", Title: "Move a folder", Annotations: changes,
		Description: "Put a folder inside another folder of the same account, or at the top."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpMoveFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/folders/{id}/move", PathValues: map[string]string{"id": in.FolderID}, Form: url.Values{"parent": {in.ParentFolderID}}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_folder", Title: "Delete a folder", Annotations: destructive,
		Description: "Delete a folder: to Trash with its mail, or for good with permanent. Needs confirm: true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDeleteFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("deleting a folder takes its mail with it: ask the user, then call again with confirm: true")
			}
			form := url.Values{}
			if in.Permanent {
				form.Set("permanent", "1")
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/folders/{id}/delete", PathValues: map[string]string{"id": in.FolderID}, Form: form})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "empty_folder", Title: "Empty Trash or Spam", Annotations: destructive,
		Description: "Delete for good every message in a Trash or Spam folder. Needs confirm: true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpEmptyFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpCheckFolder(ctx, userID, in.FolderID, ""); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("emptying deletes its mail for good: ask the user, then call again with confirm: true")
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/folders/{id}/empty", PathValues: map[string]string{"id": in.FolderID}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "mark_folder_read", Title: "Mark a folder read", Annotations: changes,
		Description: "Mark every message in a folder read."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpFolderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailOrganize)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := h.mcpCheckFolder(ctx, userID, in.FolderID, ""); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/folders/{id}/mark-read", PathValues: map[string]string{"id": in.FolderID}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_appearance", Title: "Color and icon", Annotations: changes,
		Description: "Set the color, icon and icon style of a folder (folder_id) or a tag (tag_id) in the sidebar. Only Gofer shows it; the server is not changed. Icons: " + mcpFolderIconNames() + "."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpAppearanceIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			form := url.Values{"color": {in.Color}}
			if in.Icon != "" {
				form.Set("icon", in.Icon)
			}
			if in.Style != "" {
				form.Set("style", in.Style)
			}
			var resp mcpResponse
			switch {
			case in.FolderID != "":
				if _, err := h.mcpFolderAccount(ctx, userID, in.FolderID); err != nil {
					return nil, mcpChangeOut{}, err
				}
				resp, err = h.mcpInvoke(ctx, mcpRequest{Path: "/api/folders/{id}/appearance", PathValues: map[string]string{"id": in.FolderID}, Form: form})
			case in.TagID != "":
				resp, err = h.mcpInvoke(ctx, mcpRequest{Path: "/api/tags/{id}/appearance", PathValues: map[string]string{"id": in.TagID}, Form: form})
			default:
				return nil, mcpChangeOut{}, errors.New("give folder_id or tag_id")
			}
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := resp.Err(); err != nil {
				return nil, mcpChangeOut{}, err
			}
			return nil, mcpChanged(map[string]any{"color": in.Color, "icon": in.Icon, "style": in.Style}), nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "reorder_folders", Title: "Order folders", Annotations: changes,
		Description: "Put folders that sit next to each other (same parent, same account) in this order in the sidebar."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpFolderOrderIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpAccountByID(ctx, userID, in.AccountID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/accounts/{id}/folders/order", PathValues: map[string]string{"id": in.AccountID}, Form: url.Values{"folder_id": in.FolderIDs}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_folder_roles", Title: "Choose special folders", Annotations: changes,
		Description: "Choose which of an IMAP account's folders is its Sent, Drafts, Trash, Junk or Archive, when the server does not say."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpFolderRolesIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpAccountByID(ctx, userID, in.AccountID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			form := url.Values{}
			for role, folderID := range in.Roles {
				form.Set("role_"+strings.ToLower(strings.TrimSpace(role)), folderID)
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/folder-roles", PathValues: map[string]string{"id": in.AccountID}, Form: form})
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if err := resp.Err(); err != nil {
				return nil, mcpChangeOut{}, err
			}
			return nil, mcpChanged(map[string]any{"saved": true}), nil
		})

	// Tags.
	mcp.AddTool(server, &mcp.Tool{Name: "list_tags", Title: "List tags", Annotations: reads,
		Description: "The tags (labels) of the user's accounts, with their IDs for the other tag tools."},
		func(ctx context.Context, req *mcp.CallToolRequest, _ mcpListAccountsIn) (*mcp.CallToolResult, mcpTagsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpTagsOut{}, err
			}
			accounts, err := h.mcpAccounts(ctx, userID, "")
			out := mcpTagsOut{Tags: []mcpTag{}}
			for _, a := range accounts {
				if !mcpPolicy(ctx).AllowsAccount(a.ID) {
					continue
				}
				for _, l := range a.Labels {
					out.Tags = append(out.Tags, mcpTag{ID: l.ID, AccountID: a.ID, Name: l.Name, Color: l.Color})
				}
			}
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "rename_tag", Title: "Rename a tag", Annotations: changes,
		Description: "Rename a tag, on its messages too."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpTagIn2) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/labels/{id}/rename", PathValues: map[string]string{"id": in.TagID}, Form: url.Values{"name": {in.Name}}})
			return nil, mcpChanged(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_tag", Title: "Delete a tag", Annotations: destructive,
		Description: "Delete a tag; its messages stay, without it. Needs confirm: true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpTagIn2) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if !in.Confirm {
				return nil, mcpChangeOut{}, errors.New("ask the user, then call again with confirm: true")
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/labels/{id}/delete", PathValues: map[string]string{"id": in.TagID}})
			return nil, mcpChanged(out), err
		})
}

func mcpFolderIconNames() string {
	names := make([]string, 0, len(models.FolderIconChoices))
	for _, choice := range models.FolderIconChoices {
		names = append(names, choice.Icon)
	}
	return strings.Join(names, ", ")
}
