package handler

import (
	"context"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// settingsIn is the settings the first page of owner is drawn from, in a
// request that runs in mode.
func settingsIn(t *testing.T, h *Handler, mode auth.Mode) (context.Context, map[string]string) {
	t.Helper()
	ctx := auth.ContextWithMode(t.Context(), mode)
	ctx = storage.ContextWithPreferencePolicy(ctx, func() storage.PreferencePolicy { return h.preferencePolicy(ctx, "owner") })
	return ctx, h.db.GetUISettings(ctx, "owner")
}

// Behind Aura's edge, the first page is drawn in the Aura style, and a
// person's own choice of style still wins.
func TestManagedModeDefaultsToAuraStyle(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	ctx, settings := settingsIn(t, h, auth.ModeManaged)
	if settings["theme_style"] != "aura" {
		t.Fatalf("a first page in managed mode is drawn in %q", settings["theme_style"])
	}

	if err := h.db.MergeUISettings(ctx, "owner", map[string]string{"theme_style": "classic"}); err != nil {
		t.Fatal(err)
	}
	if _, settings = settingsIn(t, h, auth.ModeManaged); settings["theme_style"] != "classic" {
		t.Fatalf("a person who chose classic is drawn in %q", settings["theme_style"])
	}
}

// An administrator's own default or lock for the style is kept.
func TestManagedModeKeepsAnAdministratorsStyle(t *testing.T) {
	for _, locked := range []int{0, 1} {
		h, _ := newAccountOwnershipTestHandler(t)
		if _, err := h.db.Write().ExecContext(t.Context(), `INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, policy.DefaultID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.db.Write().ExecContext(t.Context(), `INSERT INTO policy_values (policy_id, setting_key, value_json, locked, updated_at) VALUES (?, ?, '"minimal"', ?, CURRENT_TIMESTAMP)`, policy.DefaultID, policy.ThemeStyle.Key, locked); err != nil {
			t.Fatal(err)
		}
		if _, settings := settingsIn(t, h, auth.ModeManaged); settings["theme_style"] != "minimal" {
			t.Fatalf("locked=%d: the administrator's minimal became %q", locked, settings["theme_style"])
		}
	}
}

// Without an edge, nothing changes: the default stays Classic.
func TestStandaloneDefaultStyleUnchanged(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	for _, mode := range []auth.Mode{auth.ModeOpen, auth.ModePersonal, ""} {
		if _, settings := settingsIn(t, h, mode); settings["theme_style"] != "classic" {
			t.Fatalf("mode %q is drawn in %q", mode, settings["theme_style"])
		}
	}
}
