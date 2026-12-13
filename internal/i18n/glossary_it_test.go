package i18n

import (
	"strings"
	"testing"
)

// The admin console's Activity page is a log of what people did, and its Jobs
// page lists long-running work. The Italian catalog calls the first
// "attività", so a job there must have a word of its own, or a stopped job
// reads as a stopped entry of the activity log. A job's text may still name
// the log itself, the "registro delle attività".
func TestItalianJobsAreNotActivity(t *testing.T) {
	it := catalogs["it"]
	if !strings.Contains(strings.ToLower(it["admin.nav.activity_short"]), "attività") {
		t.Fatalf(`admin.nav.activity_short = %q, want "attività"`, it["admin.nav.activity_short"])
	}
	for key, message := range it {
		job := key == "admin.nav.jobs" || strings.HasPrefix(key, "admin.jobs.") || strings.HasPrefix(key, "admin.audit.action.job.")
		text := strings.ReplaceAll(strings.ToLower(message), "registro delle attività", "")
		if job && strings.Contains(text, "attività") {
			t.Errorf("%s = %q: a job is not an activity", key, message)
		}
	}
}
