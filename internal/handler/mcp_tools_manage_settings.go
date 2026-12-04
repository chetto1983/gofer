package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func (h *Handler) addMCPManageSettingsTools(server *mcp.Server) {
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
	changes := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(false)}
	destructive := &mcp.ToolAnnotations{OpenWorldHint: boolPtr(false), DestructiveHint: boolPtr(true)}
	result := func(m map[string]any) mcpChangeOut { return mcpChangeOut{Result: m} }

	// Identities.
	listIdentities := func(ctx context.Context, userID, accountID string) (mcpIdentitiesOut, error) {
		accounts, err := h.mcpAccounts(ctx, userID, accountID)
		out := mcpIdentitiesOut{Identities: []mcpIdentity{}}
		for _, a := range accounts {
			for _, i := range a.Identities {
				if !mcpPolicy(ctx).Allows(mcpIdentityMailboxKey(a.ID, i)) {
					continue
				}
				out.Identities = append(out.Identities, mcpIdentity{
					ID: i.ID, AccountID: a.ID, Name: i.Name, Email: i.Email, ReplyTo: i.ReplyTo, SignatureID: i.SignatureID,
					Default: a.DefaultIdentityID == i.ID, FromProvider: i.Source == models.IdentitySourceProvider,
					SharedMailbox: i.SharedMailbox, State: i.SharedState, SenderCheck: i.SenderCheck, SenderMessage: i.SenderCheckMessage,
				})
			}
		}
		return out, err
	}
	mcp.AddTool(server, &mcp.Tool{Name: "list_identities", Title: "List From addresses", Annotations: reads,
		Description: "The From addresses (identities) of the user's accounts, or of one, shared mailboxes' included, with what the server said about sending from each."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpListFoldersIn) (*mcp.CallToolResult, mcpIdentitiesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpIdentitiesOut{}, err
			}
			out, err := listIdentities(ctx, userID, in.AccountID)
			return nil, out, err
		})

	identityPanel := func(ctx context.Context, userID, accountID string, in mcpRequest) (mcpIdentitiesOut, error) {
		resp, err := h.mcpInvoke(ctx, in)
		if err != nil {
			return mcpIdentitiesOut{}, err
		}
		if err := resp.Err(); err != nil {
			return mcpIdentitiesOut{}, err
		}
		if err := mcpPanelError(resp.Body, "data-account-identity-error"); err != nil {
			return mcpIdentitiesOut{}, err
		}
		return listIdentities(ctx, userID, accountID)
	}
	mcp.AddTool(server, &mcp.Tool{Name: "save_identity", Title: "Add or change a From address", Annotations: changes,
		Description: "Add a From address to an account, or change one: its name, address, Reply-To and signature. It sends through the account's own server."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSaveIdentityIn) (*mcp.CallToolResult, mcpIdentitiesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpIdentitiesOut{}, err
			}
			form := url.Values{"id": {in.IdentityID}, "name": {in.Name}, "email": {in.Email}, "reply_to": {in.ReplyTo}, "signature_id": {in.SignatureID}}
			out, err := identityPanel(ctx, userID, in.AccountID, mcpRequest{Path: "/api/accounts/{id}/identities", PathValues: map[string]string{"id": in.AccountID}, Form: form})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_identity", Title: "Delete a From address", Annotations: destructive,
		Description: "Delete a From address. One Gofer made for a shared mailbox is not made again."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpIdentityIn) (*mcp.CallToolResult, mcpIdentitiesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpIdentitiesOut{}, err
			}
			out, err := identityPanel(ctx, userID, in.AccountID, mcpRequest{Method: http.MethodDelete, Path: "/api/accounts/{id}/identities/{identity}", PathValues: map[string]string{"id": in.AccountID, "identity": in.IdentityID}})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_default_identity", Title: "Choose the default From", Annotations: changes,
		Description: "Choose the From address new messages of an account start with; empty identity_id for the account's own address."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpDefaultIdentityIn) (*mcp.CallToolResult, mcpIdentitiesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpIdentitiesOut{}, err
			}
			out, err := identityPanel(ctx, userID, in.AccountID, mcpRequest{Path: "/api/accounts/{id}/identities/default", PathValues: map[string]string{"id": in.AccountID}, Form: url.Values{"identity_id": {in.IdentityID}}})
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_shared_identity_enabled", Title: "Turn a shared mailbox's From on or off", Annotations: changes,
		Description: "Turn off, or back on, the From address Gofer made for a shared mailbox. Off, it is not offered when writing."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSharedIdentityIn) (*mcp.CallToolResult, mcpIdentitiesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpIdentitiesOut{}, err
			}
			out, err := identityPanel(ctx, userID, in.AccountID, mcpRequest{Path: "/api/accounts/{id}/identities/{identity}/shared", PathValues: map[string]string{"id": in.AccountID, "identity": in.IdentityID}, Form: url.Values{"active": {strconv.FormatBool(in.Enabled)}}})
			return nil, out, err
		})

	// Signatures.
	mcp.AddTool(server, &mcp.Tool{Name: "list_signatures", Title: "List signatures", Annotations: reads,
		Description: "The user's signatures."},
		func(ctx context.Context, req *mcp.CallToolRequest, _ mcpListAccountsIn) (*mcp.CallToolResult, mcpSignaturesOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpSignaturesOut{}, err
			}
			var signatures []models.Signature
			err = h.withMCPStore(ctx, func(db *storage.DB) error {
				var err error
				signatures, err = db.ListSignatures(ctx, userID)
				return err
			})
			out := mcpSignaturesOut{Signatures: []mcpSignature{}}
			for _, s := range signatures {
				out.Signatures = append(out.Signatures, mcpSignature{ID: s.ID, Name: s.Name, TextBody: s.TextBody, HTMLBody: s.HTMLBody})
			}
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "save_signature", Title: "Add or change a signature", Annotations: changes,
		Description: "Add a signature, or change one, as text, HTML or both."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSaveSignatureIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/signatures", Form: url.Values{"id": {in.SignatureID}, "name": {in.Name}, "text_body": {in.TextBody}, "html_body": {in.HTMLBody}}})
			return nil, result(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "delete_signature", Title: "Delete a signature", Annotations: destructive,
		Description: "Delete a signature; accounts and identities using it go without."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSignatureIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Method: http.MethodDelete, Path: "/api/signatures/{id}", PathValues: map[string]string{"id": in.SignatureID}})
			return nil, result(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "set_account_signatures", Title: "Choose an account's signatures", Annotations: changes,
		Description: "Choose the signature an account's new messages, replies and forwards get, and where it goes in replies and forwards."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSignatureSettingsIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			if _, err := h.mcpAccountByID(ctx, userID, in.AccountID); err != nil {
				return nil, mcpChangeOut{}, err
			}
			form := url.Values{"new_signature_id": {in.NewSignatureID}, "reply_signature_id": {in.ReplySignatureID}, "forward_signature_id": {in.ForwardSignatureID},
				"reply_placement": {firstNonEmptyString(in.ReplyPlacement, "above")}, "forward_placement": {firstNonEmptyString(in.ForwardPlacement, "above")}}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/accounts/{id}/signature-settings", PathValues: map[string]string{"id": in.AccountID}, Form: form})
			return nil, result(out), err
		})

	// Settings.
	mcp.AddTool(server, &mcp.Tool{Name: "get_settings", Title: "Read settings", Annotations: reads,
		Description: "The user's Gofer settings: interface (theme, language, layout…), shared mailboxes, and how often mail is checked."},
		func(ctx context.Context, req *mcp.CallToolRequest, _ mcpListAccountsIn) (*mcp.CallToolResult, mcpSettingsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpSettingsOut{}, err
			}
			out, err := h.mcpSettings(ctx, userID)
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "update_settings", Title: "Change settings", Annotations: changes,
		Description: "Change interface settings by key (see get_settings), such as theme, theme_style, language or the shared_mailboxes_ ones, and how often mail is checked."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpUpdateSettingsIn) (*mcp.CallToolResult, mcpSettingsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpSettingsOut{}, err
			}
			if len(in.Settings) > 0 {
				resp, err := h.mcpInvoke(ctx, mcpRequest{Method: http.MethodPatch, Path: "/api/settings/ui", JSON: in.Settings})
				if err != nil {
					return nil, mcpSettingsOut{}, err
				}
				if err := resp.Err(); err != nil {
					return nil, mcpSettingsOut{}, err
				}
			}
			if in.SyncIntervalMinutes > 0 {
				// Only the interval: the sync settings form also sets which
				// folders are watched, which this leaves as it is.
				if in.SyncIntervalMinutes > 1440 {
					return nil, mcpSettingsOut{}, errors.New("sync_interval_minutes is at most 1440")
				}
				if err := h.mcpSetSyncInterval(ctx, userID, in.SyncIntervalMinutes); err != nil {
					return nil, mcpSettingsOut{}, fmt.Errorf("sync interval: %w", err)
				}
			}
			out, err := h.mcpSettings(ctx, userID)
			return nil, out, err
		})

	// Contacts and calendars.
	mcp.AddTool(server, &mcp.Tool{Name: "list_calendars", Title: "List calendars", Annotations: reads,
		Description: "The calendars of the user's accounts and their subscriptions."},
		func(ctx context.Context, req *mcp.CallToolRequest, _ mcpListAccountsIn) (*mcp.CallToolResult, mcpCalendarsOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeMailRead)
			if err != nil {
				return nil, mcpCalendarsOut{}, err
			}
			accounts, err := h.mcpAccounts(ctx, userID, "")
			out := mcpCalendarsOut{Calendars: []mcpCalendar{}}
			for _, a := range accounts {
				// Calendars belong to the account's own mailbox.
				if !mcpPolicy(ctx).Allows(mcpOwnMailboxKey(a.ID)) {
					continue
				}
				for _, c := range append(a.CalendarSources, a.OtherCalendarSources...) {
					out.Calendars = append(out.Calendars, mcpCalendar{ID: c.ID, AccountID: a.ID, Name: c.Name, Color: c.Color})
				}
			}
			return nil, out, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "subscribe_calendar", Title: "Subscribe to a calendar", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), DestructiveHint: boolPtr(false)},
		Description: "Subscribe to a calendar by its .ics link; it is read-only and refreshed on its own."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSubscribeIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, _, err := h.mcpBegin(ctx, req, MCPScopeSettings)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			refresh := in.RefreshMinutes
			if refresh == 0 {
				refresh = 60
			}
			out, err := h.mcpSimple(ctx, mcpRequest{Path: "/api/calendar/subscriptions", JSON: calendarSubscriptionRequest{URL: in.URL, Name: in.Name, Color: in.Color, RefreshMinutes: refresh}})
			return nil, result(out), err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "sync_contacts_and_calendars", Title: "Sync contacts and calendars now", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolPtr(true), IdempotentHint: true, DestructiveHint: boolPtr(false)},
		Description: "Fetch an account's contacts now, and every calendar."},
		func(ctx context.Context, req *mcp.CallToolRequest, in mcpSyncContactsIn) (*mcp.CallToolResult, mcpChangeOut, error) {
			ctx, userID, err := h.mcpBegin(ctx, req, MCPScopeAccounts)
			if err != nil {
				return nil, mcpChangeOut{}, err
			}
			out := map[string]any{}
			if in.AccountID != "" {
				if _, err := h.mcpAccounts(ctx, userID, in.AccountID); err != nil {
					return nil, mcpChangeOut{}, err
				}
				// The account's own address books, as Settings > Contacts syncs them;
				// /api/contacts/{id}/sync-now is one contact's, and took this
				// account's ID for a contact's.
				resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/settings/contacts/accounts/sync", Form: url.Values{"account_id": {in.AccountID}}})
				if err == nil {
					err = resp.Err()
				}
				if err != nil {
					out["contacts_error"] = err.Error()
				} else {
					out["contacts"] = resp.Text()
				}
			}
			resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/calendar/sync"})
			if err == nil {
				err = resp.Err()
			}
			if err != nil {
				out["calendar_error"] = err.Error()
			} else {
				out["calendars"] = "syncing"
			}
			return nil, result(out), nil
		})
}
