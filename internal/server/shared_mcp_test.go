package server

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The open and personal modes run MCP tools through the routes they mount:
// a tool's request reaches the shared route, whose refusal comes back as
// the tool's error.
func TestSharedRoutesRunMCPTools(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager := auth.NewManager(&auth.Config{BaseURL: "http://127.0.0.1:8090"}, db)
	if err := manager.EnsureDefaultUser(); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: manager.GetDefaultUser().ID, Scopes: []string{handler.MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSharedRoutes(mux, handler.New(db, nil, nil, nil, manager, ""), nil)
	const syncAccounts = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_accounts","arguments":{}}}`
	if response := mcpRequestTo(mux, "127.0.0.1:8090", secret, syncAccounts); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"isError":true`) ||
		!strings.Contains(response.Body.String(), "Connect an email account before syncing mail.") {
		t.Fatal("sync_accounts", response.Code, response.Body.String())
	}
}
