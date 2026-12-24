package handler

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Deleting a label or a folder takes what is nested in it, which its name does
// not say, so the call names that too. The names are checked by the route that
// deletes, against what it read to delete: one made a moment ago is not deleted
// unnamed.

// mcpInside is a label or a folder that goes with the one deleted.
type mcpInside struct{ id, parentID, name string }

type mcpInsideKey struct{}

// mcpInsideCheck refuses a deletion that takes inside with it, for good unless
// forGood is false, when the MCP call did not name them.
type mcpInsideCheck func(inside []mcpInside, forGood bool) error

func withMCPInside(ctx context.Context, check mcpInsideCheck) context.Context {
	return context.WithValue(ctx, mcpInsideKey{}, check)
}

// checkMCPInside runs the check of an MCP call; the web app asks its own
// question before it calls the route.
func checkMCPInside(ctx context.Context, inside []mcpInside, forGood bool) error {
	if check, ok := ctx.Value(mcpInsideKey{}).(mcpInsideCheck); ok {
		return check(inside, forGood)
	}
	return nil
}

func mcpInsideLabels(labels []models.Label) []mcpInside {
	inside := make([]mcpInside, 0, len(labels))
	for _, label := range labels {
		inside = append(inside, mcpInside{id: label.ID, name: label.Name})
	}
	return inside
}

func mcpInsideFolders(folders []storage.ManagedFolder) []mcpInside {
	inside := make([]mcpInside, 0, len(folders))
	for _, folder := range folders {
		inside = append(inside, mcpInside{id: folder.ID, parentID: folder.ParentID, name: folder.Name})
	}
	return inside
}

// mcpInsidePaths names the folders inside folderID by their paths, as
// list_folders gives them in listed. One it leaves out is named after the
// folder it is in.
func mcpInsidePaths(listed []mcpFolder, folderID string, inside []mcpInside) []string {
	paths := map[string]string{}
	for _, f := range listed {
		paths[f.ID] = f.Path
	}
	byID := map[string]mcpInside{}
	for _, f := range inside {
		byID[f.id] = f
	}
	var path func(id string) string
	path = func(id string) string {
		if known, ok := paths[id]; ok || id == folderID {
			return known
		}
		return path(byID[id].parentID) + "/" + byID[id].name
	}
	names := make([]string, 0, len(inside))
	for _, f := range inside {
		names = append(names, path(f.id))
	}
	return names
}

// mcpRefusalBytes is what a client shows of an error.
const mcpRefusalBytes = 2048

// mcpCheckInside refuses given unless it holds each name of real once, in any
// order. what is a label or a folder, and lister the tool that shows them.
func mcpCheckInside(argument, what, lister string, given, real []string) error {
	sorted := func(names []string) []string {
		out := make([]string, len(names))
		for i, name := range names {
			out[i] = mcpOneSpacing(name)
		}
		slices.Sort(out)
		return out
	}
	if slices.Equal(sorted(given), sorted(real)) {
		return nil
	}
	if len(real) == 0 {
		return fmt.Errorf("nothing was deleted: leave %s out, as there is no %s inside this one", argument, what)
	}
	text := fmt.Sprintf("nothing was deleted: %s must name every %s inside this one, once each. There are %d: ", argument, what, len(real))
	cut := fmt.Sprintf(" and more: %s shows them all", lister)
	for i, name := range sorted(real) {
		next := mcpQuotedName(name)
		if i > 0 {
			next = ", " + next
		}
		if len(text)+len(next)+len(cut) > mcpRefusalBytes {
			text += cut
			break
		}
		text += next
	}
	return fmt.Errorf("%s", strings.TrimSpace(text))
}
