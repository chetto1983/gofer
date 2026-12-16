package auth

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

type removedSubjectSet map[string]bool

func (s removedSubjectSet) SubjectRemovedTx(_ context.Context, _ *sql.Tx, subject string) (bool, error) {
	return s[subject], nil
}

type failingRemovedSubjects struct{}

func (failingRemovedSubjects) SubjectRemovedTx(context.Context, *sql.Tx, string) (bool, error) {
	return false, errors.New("store unavailable")
}

// A subject the host removed gets no user, whatever its token says, and
// other subjects are made as before.
func TestEnsureExternalUserRefusesARemovedSubject(t *testing.T) {
	m := newUserLifecycleManager(t)
	if err := m.SetRemovedSubjects(removedSubjectSet{externalTestSubject: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); !errors.Is(err, ErrUserNotActive) {
		t.Fatalf("removed subject = %v, want ErrUserNotActive", err)
	}
	if users, identities := countExternalRows(t, m); users != 0 || identities != 0 {
		t.Fatalf("a removed subject made %d users, %d identities", users, identities)
	}
	const other = "5c1f0e7a-0000-4000-8000-000000000002"
	if user, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, other); err != nil || user.ID != other {
		t.Fatalf("another subject = %#v, %v", user, err)
	}
}

// When the removed subjects cannot be read, no user is made.
func TestEnsureExternalUserFailsClosedOnTheRemovedSubjects(t *testing.T) {
	m := newUserLifecycleManager(t)
	if err := m.SetRemovedSubjects(failingRemovedSubjects{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); err == nil {
		t.Fatal("a subject was made without reading the removed subjects")
	}
	if users, _ := countExternalRows(t, m); users != 0 {
		t.Fatalf("%d users made", users)
	}
}

func TestSetRemovedSubjectsOnce(t *testing.T) {
	m := newUserLifecycleManager(t)
	first := removedSubjectSet{}
	if err := m.SetRemovedSubjects(nil); err == nil {
		t.Fatal("nil store accepted")
	}
	if err := m.SetRemovedSubjects(first); err != nil {
		t.Fatal(err)
	}
	if err := m.SetRemovedSubjects(removedSubjectSet{}); err == nil {
		t.Fatal("a second store replaced the first")
	}
}
