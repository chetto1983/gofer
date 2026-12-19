package auth

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

const (
	externalTestIssuer  = "http://127.0.0.1:9080"
	externalTestSubject = "5c1f0e7a-0000-4000-8000-000000000001"
)

func countExternalRows(t *testing.T, m *Manager) (users, identities int) {
	t.Helper()
	if err := m.db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM auth_identities)`).Scan(&users, &identities); err != nil {
		t.Fatal(err)
	}
	return users, identities
}

func TestEnsureExternalUserCreatesOnceAndReturnsTheSameUser(t *testing.T) {
	m := newUserLifecycleManager(t)
	first, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != externalTestSubject || first.Username != "5c1f0e7a000040008000000000000001" ||
		first.UserType != UserTypeWebmail || first.IsAdmin || first.Status != UserStatusActive {
		t.Fatalf("first sight = %#v", first)
	}
	second, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil || second.ID != first.ID {
		t.Fatalf("second sight = %#v, %v", second, err)
	}
	// A restart between the user's creation and its first mailbox finds the
	// same user again.
	restarted := NewManager(&Config{Enabled: true, Mode: ModeManaged, BaseURL: "https://gofer.example"}, m.db)
	again, err := restarted.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil || again.ID != first.ID {
		t.Fatalf("after restart = %#v, %v", again, err)
	}
	var provider, issuer string
	if err := m.db.Read().QueryRow(`SELECT provider, issuer FROM auth_identities WHERE user_id = ?`, first.ID).Scan(&provider, &issuer); err != nil || provider != "oidc" || issuer != externalTestIssuer {
		t.Fatalf("identity = %q %q, %v", provider, issuer, err)
	}
	if users, identities := countExternalRows(t, m); users != 1 || identities != 1 {
		t.Fatalf("%d users and %d identities, want one of each", users, identities)
	}
}

// The first user Gofer sees from the issuer is not an administrator, even
// when it is the first user of all.
func TestEnsureExternalUserNeverMakesAnAdministrator(t *testing.T) {
	m := newUserLifecycleManager(t)
	user, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil || user.IsAdmin || user.UserType != UserTypeWebmail {
		t.Fatalf("first user = %#v, %v", user, err)
	}
}

func TestEnsureExternalUserConcurrentFirstSight(t *testing.T) {
	m := newUserLifecycleManager(t)
	const calls = 8
	ids := make([]string, calls)
	errs := make([]error, calls)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range calls {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			user, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject)
			errs[i] = err
			if user != nil {
				ids[i] = user.ID
			}
		}()
	}
	start.Done()
	done.Wait()
	for i := range calls {
		if errs[i] != nil || ids[i] != externalTestSubject {
			t.Fatalf("call %d = %q, %v", i, ids[i], errs[i])
		}
	}
	if users, identities := countExternalRows(t, m); users != 1 || identities != 1 {
		t.Fatalf("%d users and %d identities, want one of each", users, identities)
	}
}

func TestEnsureExternalUserRejectsNonUUIDSubject(t *testing.T) {
	m := newUserLifecycleManager(t)
	for _, subject := range []string{
		"alex", "",
		"5C1F0E7A-0000-4000-8000-000000000001",
		"{5c1f0e7a-0000-4000-8000-000000000001}",
		"urn:uuid:5c1f0e7a-0000-4000-8000-000000000001",
		"5c1f0e7a000040008000000000000001",
	} {
		if user, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, subject); !errors.Is(err, ErrExternalSubject) || user != nil {
			t.Errorf("subject %q = %#v, %v; want ErrExternalSubject", subject, user, err)
		}
	}
	if user, err := m.EnsureExternalUser(t.Context(), " ", externalTestSubject); err == nil || user != nil {
		t.Errorf("empty issuer = %#v, %v", user, err)
	}
	if users, identities := countExternalRows(t, m); users != 0 || identities != 0 {
		t.Fatalf("%d users and %d identities, want none", users, identities)
	}
}

func TestEnsureExternalUserRefusesInactiveUser(t *testing.T) {
	// The schema's triggers already keep a user with a sign-in identity from
	// becoming an administrator or a management user; those cases drop the
	// triggers to check that EnsureExternalUser refuses such a user too.
	for name, update := range map[string][]string{
		"disabled":         {`UPDATE users SET status = 'disabled' WHERE id = ?`},
		"pending":          {`UPDATE users SET status = 'pending' WHERE id = ?`},
		"deletion pending": {`UPDATE users SET status = 'disabled', deletion_pending = 1 WHERE id = ?`},
		"administrator": {
			`DROP TRIGGER users_management_type_update`,
			`UPDATE users SET is_admin = 1 WHERE id = ?`,
		},
		"management user": {
			`DROP TRIGGER users_management_identity_update`,
			`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = ?`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newUserLifecycleManager(t)
			if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); err != nil {
				t.Fatal(err)
			}
			for _, statement := range update {
				var args []any
				if strings.Contains(statement, "?") {
					args = []any{externalTestSubject}
				}
				if _, err := m.db.Write().Exec(statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			if user, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); !errors.Is(err, ErrUserNotActive) || user != nil {
				t.Fatalf("inactive user = %#v, %v; want ErrUserNotActive", user, err)
			}
			if users, identities := countExternalRows(t, m); users != 1 || identities != 1 {
				t.Fatalf("%d users and %d identities, want one of each", users, identities)
			}
		})
	}
}

// Another issuer's identical subject is another identity: it cannot take
// over the user, whose ID it would collide with.
func TestEnsureExternalUserKeepsIssuersApart(t *testing.T) {
	m := newUserLifecycleManager(t)
	if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); err != nil {
		t.Fatal(err)
	}
	if user, err := m.EnsureExternalUser(t.Context(), "https://other.example", externalTestSubject); err == nil || user != nil {
		t.Fatalf("other issuer = %#v, %v", user, err)
	}
	if users, identities := countExternalRows(t, m); users != 1 || identities != 1 {
		t.Fatalf("%d users and %d identities, want one of each", users, identities)
	}
}
