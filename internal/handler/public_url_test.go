package handler

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Served under a base path, the links Gofer shows people lead to its pages
// under the path, while the MCP server and its metadata stay at the root of
// the origin, where Aura dials them.
func TestLinksFollowTheBasePathAndMCPStaysAtTheRoot(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keepDAVServerPolicy(t)
	t.Setenv("GOFER_BASE_URL", "https://cockpit.example.com/MailClient")
	network, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	h := New(db, nil, nil, nil, auth.NewManager(auth.LoadConfig(network.BaseURL), db), "")
	r := httptest.NewRequest(http.MethodPost, "/admin/users/invitations", nil)
	invitation := &auth.AdministratorUserInvitation{User: auth.AdministratorUserSummary{Username: "ines.varga", UserType: auth.UserTypeManagement}}

	if got := h.adminInvitationResult(r, invitation, false).RedemptionURL; got != "https://cockpit.example.com/admin/enroll" {
		t.Fatalf("without the network settings, RedemptionURL = %q", got)
	}
	h.SetNetworkConfig(network)
	if got := h.adminInvitationResult(r, invitation, false).RedemptionURL; got != "https://cockpit.example.com/MailClient/admin/enroll" {
		t.Fatalf("RedemptionURL = %q, want it under the base path", got)
	}
	if got := h.oauthResource(); got != "https://cockpit.example.com/mcp" {
		t.Fatalf("MCP resource = %q, want it at the origin's root", got)
	}
	if got := h.mcpResourceMetadataURL(); got != "https://cockpit.example.com/.well-known/oauth-protected-resource/mcp" {
		t.Fatalf("MCP resource metadata = %q, want it at the origin's root", got)
	}
}
