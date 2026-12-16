package mailauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"golang.org/x/oauth2"
)

// The import ledger keys each account an instance import created or adopted
// by the importer's own id for it. It has no foreign key: a row outlives the
// account, so an account the person deleted is never imported again.
const instanceImportSchema = `
		CREATE TABLE IF NOT EXISTS instance_imports (
			subject TEXT NOT NULL CHECK(subject<>''),
			source_id TEXT NOT NULL CHECK(source_id<>''),
			account_id TEXT NOT NULL CHECK(account_id<>''),
			imported_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY(subject, source_id)
		);`

// instanceRemovedSubjectSchema keeps the subjects the host removed, so the
// accounts its previous mail service still holds for them are never imported
// again.
const instanceRemovedSubjectSchema = `
		CREATE TABLE IF NOT EXISTS instance_removed_subjects (
			subject TEXT PRIMARY KEY CHECK(subject<>''),
			removed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

// MarkSubjectRemoved records that the host removed subject. Marking it
// again changes nothing.
func (s *UserCredentials) MarkSubjectRemoved(ctx context.Context, subject string) error {
	if _, err := s.routing.System().Write().ExecContext(ctx, `INSERT INTO instance_removed_subjects(subject) VALUES(?) ON CONFLICT(subject) DO NOTHING`, subject); err != nil {
		return fmt.Errorf("record the removed subject: %w", err)
	}
	return nil
}

// SubjectRemoved reports whether the host removed subject.
func (s *UserCredentials) SubjectRemoved(ctx context.Context, subject string) (bool, error) {
	return subjectRemoved(ctx, s.routing.System().Read(), subject)
}

// SubjectRemovedTx is SubjectRemoved inside tx, a transaction on the system
// database (auth.RemovedSubjects).
func (s *UserCredentials) SubjectRemovedTx(ctx context.Context, tx *sql.Tx, subject string) (bool, error) {
	return subjectRemoved(ctx, tx, subject)
}

func subjectRemoved(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, subject string) (bool, error) {
	var removed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_removed_subjects WHERE subject=?)`, subject).Scan(&removed); err != nil {
		return false, fmt.Errorf("read the removed subjects: %w", err)
	}
	return removed, nil
}

// ErrProviderAppMissing is an import for a provider no app was pushed for.
var ErrProviderAppMissing = errors.New("no provider app was pushed")

// ImportedAccount is the account recorded for (subject, sourceID), if any.
func (s *UserCredentials) ImportedAccount(ctx context.Context, subject, sourceID string) (string, bool, error) {
	var account string
	err := s.routing.System().Read().QueryRowContext(ctx, `SELECT account_id FROM instance_imports WHERE subject=? AND source_id=?`, subject, sourceID).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the import ledger: %w", err)
	}
	return account, true, nil
}

// RecordImport writes the ledger row for (subject, sourceID). When another
// import wrote it first, it returns that row's account and false.
func (s *UserCredentials) RecordImport(ctx context.Context, subject, sourceID, accountID string) (string, bool, error) {
	result, err := s.routing.System().Write().ExecContext(ctx, `INSERT INTO instance_imports(subject,source_id,account_id) VALUES(?,?,?) ON CONFLICT(subject,source_id) DO NOTHING`, subject, sourceID, accountID)
	if err != nil {
		return "", false, fmt.Errorf("write the import ledger: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", false, err
	} else if n == 1 {
		return accountID, true, nil
	}
	winner, _, err := s.ImportedAccount(ctx, subject, sourceID)
	return winner, false, err
}

// RedeemGoogleGrant redeems a refresh token another app holds, once, with the
// pushed Google app, the client that issued it. A provider refusal is an
// *OAuthTokenError; no pushed app is ErrProviderAppMissing. The token keeps
// the refresh token it was redeemed with when Google sends none back.
func (s *UserCredentials) RedeemGoogleGrant(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	cfg := s.codec.config.GoogleOAuthClient()
	if !s.HasProviderApp(ProviderAppGoogle) || cfg == nil {
		return nil, ErrProviderAppMissing
	}
	token, err := cfg.TokenSource(withOAuthProxy(ctx, nil), &oauth2.Token{RefreshToken: refreshToken, TokenType: "Bearer"}).Token()
	var response *oauth2.RetrieveError
	if errors.As(err, &response) {
		status := 0
		if response.Response != nil {
			status = response.Response.StatusCode
		}
		return nil, &OAuthTokenError{Status: status, Code: response.ErrorCode}
	}
	if err != nil {
		return nil, fmt.Errorf("redeem the Google grant: %w", err)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, errors.New("google returned an empty access token")
	}
	if token.RefreshToken == "" {
		token.RefreshToken = refreshToken
	}
	return token, nil
}

// gmailProfileURL is Gmail's users.getProfile for the token's own mailbox. Any
// Gmail scope allows it, gmail.readonly included, and its emailAddress is the
// mailbox's address:
// https://developers.google.com/workspace/gmail/api/reference/rest/v1/users/getProfile
const gmailProfileURL = "https://gmail.googleapis.com/gmail/v1/users/me/profile"

// GmailAddress is the address of the mailbox accessToken reaches. A grant
// without openid or email has no other way to name it.
func GmailAddress(ctx context.Context, accessToken string) (string, error) {
	request, err := http.NewRequestWithContext(netguard.WithProxy(ctx, nil), http.MethodGet, gmailProfileURL, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	response, err := netguard.APIClient(30 * time.Second).Do(request)
	if err != nil {
		return "", fmt.Errorf("read the Gmail profile: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gmail profile returned %d", response.StatusCode)
	}
	var profile struct {
		EmailAddress string `json:"emailAddress"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&profile); err != nil {
		return "", fmt.Errorf("decode the Gmail profile: %w", err)
	}
	address := strings.TrimSpace(profile.EmailAddress)
	if !strings.Contains(address, "@") {
		return "", errors.New("gmail profile names no address")
	}
	return address, nil
}
