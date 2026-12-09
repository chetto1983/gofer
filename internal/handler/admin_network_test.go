package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Network page shows the address and network settings Gofer started
// with, and a warning for a risky one saying what to change.
func TestAdminNetworkPage(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if response := f.request(views.AdminNetworkPath); response.Code != http.StatusNotFound {
		t.Fatalf("Network page without the server's settings = %d", response.Code)
	}

	for name, value := range map[string]string{"GOFER_ADDR": "0.0.0.0:8090", "GOFER_BASE_URL": "https://mail.example.test", "GOFER_ALLOW_UNAUTHENTICATED_REMOTE": "",
		"GOFER_ALLOW_INSECURE_LAN": "", "GOFER_ALLOWED_CIDRS": "", "GOFER_TRUSTED_PROXY_CIDRS": "10.0.0.5/32", "GOFER_OUTLOOK_WEBHOOKS": "",
		"GOFER_OUTLOOK_WEBHOOK_URL": "", "GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS": ""} {
		t.Setenv(name, value)
	}
	network, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	f.admin.SetNetworkConfig(network)
	response := f.request(views.AdminNetworkPath)
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	if response.Code != http.StatusOK {
		t.Fatalf("Network page = %d", response.Code)
	}
	for _, want := range []string{
		`data-admin-navigation-label="Network"`,
		`data-admin-network-base-url>https://mail.example.test</code>`, "https: connections are encrypted",
		"0.0.0.0:8090", "Other computers on the network can connect directly.",
		"Any network", "10.0.0.5/32", "GOFER_TRUSTED_PROXY_CIDRS",
		`data-admin-network-warning="direct_behind_proxy"`, "Gofer can be reached around your reverse proxy",
		"Outlook mailboxes are checked for changes regularly instead.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the Network page is missing %s", want)
		}
	}
	if strings.Contains(body, "data-admin-network-webhook-url") {
		t.Error("the Network page shows an announcement address with announcements off")
	}
}

// The Network page also lists the fork's extra trust: the other names
// Gofer answers to, and the issuer whose MCP tokens it accepts.
func TestAdminNetworkPageListsTrustedHostsAndMCPIssuer(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	for name, value := range map[string]string{"GOFER_ADDR": "0.0.0.0:8090", "GOFER_BASE_URL": "https://mail.example.test", "GOFER_ALLOW_UNAUTHENTICATED_REMOTE": "",
		"GOFER_ALLOWED_CIDRS": "", "GOFER_TRUSTED_PROXY_CIDRS": "", "GOFER_TRUSTED_HOSTS": "aura-gofer:8090,[::1]:8090", "GOFER_OUTLOOK_WEBHOOKS": ""} {
		t.Setenv(name, value)
	}
	network, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	f.admin.SetNetworkConfig(network)
	body := strings.Join(strings.Fields(f.request(views.AdminNetworkPath).Body.String()), " ")
	for _, want := range []string{"GOFER_TRUSTED_HOSTS", "aura-gofer:8090", "[::1]:8090", "GOFER_MCP_ISSUER", `data-admin-network-mcp-issuer=""`} {
		if !strings.Contains(body, want) {
			t.Errorf("the Network page is missing %s", want)
		}
	}

	f.h.mcpExternal = &mcpExternalVerifier{issuer: "https://aura.example.test"}
	body = f.request(views.AdminNetworkPath).Body.String()
	if !strings.Contains(body, `data-admin-network-mcp-issuer="https://aura.example.test"`) {
		t.Error("the Network page does not name the trusted MCP issuer")
	}
}
