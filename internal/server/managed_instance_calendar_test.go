package server

import "time"

// Waiting helpers for the managed instance tests.

func (f *instanceFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// settle gives work that should not start the time it would take to show.
func settle() { time.Sleep(500 * time.Millisecond) }
