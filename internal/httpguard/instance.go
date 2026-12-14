package httpguard

import (
	"net/http"
	"path"
	"strings"
)

// InstancePath is where the host of a managed Gofer calls the instance
// routes (handler.RegisterInstanceRoutes) over its private network, with a
// shared secret and never a person's session or edge assertion. The proxy in
// front of Gofer answers 404 for it, so no browser reaches it.
const InstancePath = "/instance/"

// InstanceRequest reports whether r is one of the three instance routes, by
// method and clean path: PUT /instance/providers/{provider}, POST
// /instance/users/{subject}/imports and DELETE /instance/users/{subject}.
// Nothing else under InstancePath is.
func InstanceRequest(r *http.Request) bool {
	p := r.URL.Path
	rest, ok := strings.CutPrefix(p, InstancePath)
	if !ok || path.Clean(p) != p {
		return false
	}
	parts := strings.Split(rest, "/")
	switch r.Method {
	case http.MethodPut:
		return len(parts) == 2 && parts[0] == "providers" && parts[1] != ""
	case http.MethodPost:
		return len(parts) == 3 && parts[0] == "users" && parts[1] != "" && parts[2] == "imports"
	case http.MethodDelete:
		return len(parts) == 2 && parts[0] == "users" && parts[1] != ""
	}
	return false
}
