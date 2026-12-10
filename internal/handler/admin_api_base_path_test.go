package handler

import (
	"net/http"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// Served under a base path, the invitation and reset links the admin API
// hands out lead under the path, like the console's own. The sign-in
// settings' address is only the origin.
func TestAdminAPILinksKeepTheBasePath(t *testing.T) {
	manager, db, _, sessionCookie, _ := completedSecuritySettingsStack(t)
	h := &Handler{db: db, auth: manager, network: testNetworkConfig(t, "https://gofer.example/MailClient"), jobs: newAdminJobs(nil)}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	stack := manager.Middleware(mux)
	addBulkPeople(t, db, "active", "alex.rowe")
	givePassword(t, db, "alex.rowe")
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)

	response, body := apiSend(t, stack, http.MethodPost, "/users", token, `{"username":"blake.hart","name":"Blake Hart"}`)
	invitation, _ := body["invitation"].(map[string]any)
	if response.Code != http.StatusCreated || invitation["url"] != "https://gofer.example/MailClient"+invitationEnrollmentPath {
		t.Fatalf("invite = %d %v", response.Code, body)
	}
	response, body = apiSend(t, stack, http.MethodPost, "/users/alex.rowe/reset-token", token, "")
	reset, _ := body["reset"].(map[string]any)
	if response.Code != http.StatusCreated || reset["url"] != "https://gofer.example/MailClient"+credentialRedemptionPath {
		t.Fatalf("reset token = %d %v", response.Code, body)
	}
}
