package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	mailautodiscover "github.com/cristianadrielbraun/gofer/internal/mail/autodiscover"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// How the account tools reach an account's servers: the settings a client
// gives, and the add-account wizard's discovery, tests and service setup.

type mcpServerSettings struct {
	IMAPHost     string `json:"imap_host,omitempty"`
	IMAPPort     int    `json:"imap_port,omitempty" jsonschema:"993 by default"`
	IMAPSecurity string `json:"imap_security,omitempty" jsonschema:"tls (SSL/TLS, the default), starttls, or plaintext (no encryption, only for a server an administrator allowed it for)"`
	SMTPHost     string `json:"smtp_host,omitempty"`
	SMTPPort     int    `json:"smtp_port,omitempty" jsonschema:"465 by default"`
	SMTPSecurity string `json:"smtp_security,omitempty" jsonschema:"tls (SSL/TLS, the default), starttls, or plaintext (no encryption, only for a server an administrator allowed it for)"`
	Username     string `json:"username,omitempty" jsonschema:"the sign-in name; the address by default"`
	Password     string `json:"password,omitempty"`
	SMTPUsername string `json:"smtp_username,omitempty" jsonschema:"only when SMTP signs in with another name than IMAP"`
	SMTPPassword string `json:"smtp_password,omitempty"`
}

func mcpTLS(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "starttls":
		return "starttls"
	case "", "tls", "ssl", "ssl/tls", "implicit":
		return "tls"
	default:
		return mode
	}
}

// form is the account form the web app posts for these settings.
func (s mcpServerSettings) form(email string) url.Values {
	username := strings.TrimSpace(s.Username)
	if username == "" {
		username = strings.TrimSpace(email)
	}
	imapPort, smtpPort := s.IMAPPort, s.SMTPPort
	if imapPort == 0 {
		imapPort = 993
	}
	if smtpPort == 0 {
		smtpPort = 465
	}
	return url.Values{
		"email_address": {strings.TrimSpace(email)},
		"imap_host":     {strings.TrimSpace(s.IMAPHost)}, "imap_port": {strconv.Itoa(imapPort)}, "imap_tls_mode": {mcpTLS(s.IMAPSecurity)},
		"smtp_host": {strings.TrimSpace(s.SMTPHost)}, "smtp_port": {strconv.Itoa(smtpPort)}, "smtp_tls_mode": {mcpTLS(s.SMTPSecurity)},
		"username": {username}, "password": {s.Password}, "auth_method": {"plain"},
		"smtp_username": {strings.TrimSpace(s.SMTPUsername)}, "smtp_password": {s.SMTPPassword},
	}
}

// mcpDiscover finds the server settings of an address, as the add-account
// wizard does.
func (h *Handler) mcpDiscover(ctx context.Context, email string) ([]mailautodiscover.Candidate, error) {
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/discover", Form: url.Values{"email_address": {email}}})
	if err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	var out struct {
		Candidates []mailautodiscover.Candidate `json:"candidates"`
	}
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}
	return out.Candidates, nil
}

func (h *Handler) mcpTestConnection(ctx context.Context, email string, s mcpServerSettings) mcpTestConnectionOut {
	f := s.form(email)
	port := func(key string) int { n, _ := strconv.Atoi(f.Get(key)); return n }
	cfg := &models.AccountConfig{
		Provider: "imap", AuthMethod: "plain", Username: f.Get("username"), SmtpUsername: f.Get("smtp_username"),
		IMAPHost: f.Get("imap_host"), IMAPPort: port("imap_port"), SMTPHost: f.Get("smtp_host"), SMTPPort: port("smtp_port"),
	}
	smtpPassword := s.Password
	if s.SMTPUsername != "" {
		smtpPassword = s.SMTPPassword
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out := mcpTestConnectionOut{Results: []models.ConnectionTestResult{
		h.testNewAccountService(ctx, "imap", cfg, f.Get("imap_tls_mode"), s.Password),
		h.testNewAccountService(ctx, "smtp", cfg, f.Get("smtp_tls_mode"), smtpPassword),
	}}
	out.OK = out.Results[0].Success && out.Results[1].Success
	return out
}

// mcpTestJMAPConnection tests a JMAP login as the add-account wizard does.
func (h *Handler) mcpTestJMAPConnection(ctx context.Context, in mcpTestConnectionIn) mcpTestConnectionOut {
	email := strings.TrimSpace(in.Email)
	form := url.Values{"email_address": {email}, "username": {firstNonEmptyString(in.Username, email)}, "password": {in.Password},
		"auth_method": {"plain"}, "provider": {providers.ProviderJMAP}, "mail_service": {providers.ProviderJMAP}, "jmap_server": {in.JMAPServer}}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/test", Form: form})
	if err != nil {
		return mcpTestConnectionOut{Message: err.Error()}
	}
	return mcpTestConnectionOut{
		OK:      resp.OK() && resp.Header.Get(accountConnectionTestResultHeader) == "ok",
		Message: mcpHTMLText(string(resp.Body)),
	}
}

// mcpHTMLText is the text of an HTML fragment on one line.
func mcpHTMLText(fragment string) string {
	return strings.Join(strings.Fields(signatureHTMLToText(fragment)), " ")
}

// mcpAccountEditData reads an account's settings as its edit form does: in
// managed mode from the user's own store, which the routed handler leases;
// it has no central account store.
func (h *Handler) mcpAccountEditData(ctx context.Context, accountID string) (*models.EditAccountData, error) {
	if h.userAccounts != nil {
		return h.userEditData(ctx, h.userID(ctx), accountID)
	}
	if h.accountStore == nil {
		return nil, errors.New("accounts are not managed here")
	}
	return h.accountStore.GetEditData(ctx, accountID)
}

func (h *Handler) mcpSetService(ctx context.Context, accountID, service string, enabled bool) error {
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/services", PathValues: map[string]string{"id": accountID},
		Form: url.Values{"service": {service}, "enabled": {strconv.FormatBool(enabled)}}})
	if err != nil {
		return err
	}
	return resp.Err()
}

// mcpConnectContacts finds the account's address books on its server and
// syncs them all, signing in as the account.
func (h *Handler) mcpConnectContacts(ctx context.Context, accountID, carddavURL string) error {
	form := url.Values{"use_account_credentials": {"1"}}
	if carddavURL = strings.TrimSpace(carddavURL); carddavURL != "" {
		form.Set("base_url", carddavURL)
	} else {
		form.Set("autodiscover", "1")
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/contacts/sync/discover", PathValues: map[string]string{"id": accountID}, Form: form})
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return fmt.Errorf("finding the contacts server: %w", err)
	}
	var found struct {
		AddressBooks []models.ContactAddressBook `json:"address_books"`
	}
	if err := resp.Decode(&found); err != nil || len(found.AddressBooks) == 0 {
		return errors.New("no address books were found; give carddav_url")
	}
	save := url.Values{"use_account_credentials": {"1"}, "base_url": {firstNonEmptyString(carddavURL, found.AddressBooks[0].URL)}}
	for i, book := range found.AddressBooks {
		save.Add("addressbook_url", book.URL)
		save.Add("addressbook_name", book.Name)
		save.Add("addressbook_id", book.ID)
		if i == 0 || book.Default {
			save.Set("default_addressbook_url", book.URL)
		}
	}
	resp, err = h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/contacts/sync", PathValues: map[string]string{"id": accountID}, Form: save})
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return fmt.Errorf("saving the contacts server: %w", err)
	}
	return nil
}

// mcpConnectCalendars finds the account's calendars on its server; the
// ones found are synced once calendars are turned on.
func (h *Handler) mcpConnectCalendars(ctx context.Context, accountID, caldavURL string) error {
	form := url.Values{"use_account_credentials": {"1"}}
	if caldavURL = strings.TrimSpace(caldavURL); caldavURL != "" {
		form.Set("caldav_url", caldavURL)
	} else {
		form.Set("autodiscover", "1")
	}
	resp, err := h.mcpInvoke(ctx, mcpRequest{Path: "/api/accounts/{id}/calendar/discover", PathValues: map[string]string{"id": accountID}, Form: form})
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return fmt.Errorf("finding the calendar server: %w", err)
	}
	data, err := h.mcpAccountEditData(ctx, accountID)
	if err != nil {
		return err
	}
	if data.CalendarSync.SourceCount == 0 {
		return errors.New("no calendars were found; give caldav_url")
	}
	return nil
}
