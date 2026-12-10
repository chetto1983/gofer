package httpguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// Behind an edge, a proxy in front of Gofer signs each person in and hands
// Gofer a signed assertion of who they are (handler.EdgeIdentity), as the
// assistant hosting Gofer does under GOFER_EDGE_IDENTITY_HEADER. The edge
// is reached at addresses no list can name in advance (a bare IP, a tunnel
// host name), so in edge mode Gofer's public address follows the request:
// the base URL's scheme with the request's Host. A foreign Host carries no
// session of the edge's, so the edge itself refuses it; DNS rebinding is
// contained there. Loopback names without an assertion are the admin door,
// reached through an SSH tunnel to the published port, over plain HTTP.

// setEdgeIdentity reads GOFER_EDGE_IDENTITY_HEADER and
// GOFER_EDGE_IDENTITY_AUDIENCE: both set, or neither.
func (c *Config) setEdgeIdentity(header, audience string) error {
	header, audience = strings.TrimSpace(header), strings.TrimSpace(audience)
	if header == "" && audience == "" {
		return nil
	}
	if header == "" {
		return fmt.Errorf("GOFER_EDGE_IDENTITY_AUDIENCE is set without GOFER_EDGE_IDENTITY_HEADER")
	}
	if !httpguts.ValidHeaderFieldName(header) {
		return fmt.Errorf("invalid GOFER_EDGE_IDENTITY_HEADER %q: not a header name", header)
	}
	if _, err := originFromURL(audience, true); err != nil {
		return fmt.Errorf("GOFER_EDGE_IDENTITY_AUDIENCE must be the http or https address the edge's assertions name when GOFER_EDGE_IDENTITY_HEADER is set")
	}
	c.edgeHeader, c.edgeAudience = http.CanonicalHeaderKey(header), audience
	return nil
}

// ValidateEdge refuses edge mode outside managed mode, which the edge's
// users are made in, and without the trusted issuer whose keys check the
// assertions (GOFER_MCP_ISSUER).
func (c *Config) ValidateEdge(managed, trustedIssuer bool) error {
	switch {
	case c.edgeHeader == "":
		return nil
	case !managed:
		return fmt.Errorf("GOFER_EDGE_IDENTITY_HEADER needs GOFER_AUTH_MODE=managed")
	case !trustedIssuer:
		return fmt.Errorf("GOFER_EDGE_IDENTITY_HEADER needs GOFER_MCP_ISSUER, whose keys check the edge's assertions")
	}
	return nil
}

// EdgeIdentityHeader is the header the edge's assertion arrives in, or ""
// when Gofer is not behind an edge.
func (c *Config) EdgeIdentityHeader() string { return c.edgeHeader }

// EdgeIdentityAudience is the audience an edge assertion must name, alone.
func (c *Config) EdgeIdentityAudience() string { return c.edgeAudience }

type edgeAssertedKey struct{}

// WithEdgeAsserted marks r as carrying a verified edge assertion.
func WithEdgeAsserted(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), edgeAssertedKey{}, true))
}

// EdgeAsserted reports whether r carries a verified edge assertion.
func EdgeAsserted(r *http.Request) bool {
	asserted, _ := r.Context().Value(edgeAssertedKey{}).(bool)
	return asserted
}

// RootExempt reports whether path is one of the addresses that stay at the
// root under a base path: the MCP server, its metadata and the health check.
// Only the servers hosting Gofer dial them, with their own credentials.
func RootExempt(path string) bool { return rootExempt(path) }

// MessageFilePath is where signed message-file links answer
// (handler.signMessageFileLinks).
const MessageFilePath = "/api/message-file/"

// SignedFileRequest reports whether r reads a signed message-file link. The
// message frame counts as another site and sends no cookie, so the edge lets
// these through without an assertion: the link itself names its owner,
// session and expiry. The path must already be clean, so no "../" walks
// out of the route.
func SignedFileRequest(r *http.Request) bool {
	p := r.URL.Path
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.HasPrefix(p, MessageFilePath) && path.Clean(p) == p
}

// EventStream reports whether r opens a server-sent event stream, which in
// edge mode must end when its assertion does.
func EventStream(r *http.Request) bool {
	return isEventStreamPath(r.URL.Path) || strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

func isEventStreamPath(p string) bool {
	return p == "/api/events" || p == "/api/admin/events"
}

// LoopbackHost reports whether a Host header names this machine.
func LoopbackHost(rawHost string) bool {
	origin, err := originFromHost(rawHost, "http")
	return err == nil && isLoopbackHost(origin.host)
}

// PublicOrigin is the scheme, host and port people reach Gofer at for r:
// GOFER_BASE_URL's, except in edge mode, where it is the request's own
// Host, with the base URL's scheme when the edge asserted r and http at the
// admin door.
func (c *Config) PublicOrigin(r *http.Request) string {
	origin := c.publicOrigin(r)
	port := origin.port
	if port == effectivePort(origin.scheme, "") {
		port = ""
	}
	return origin.scheme + "://" + formatHostPort(origin.host, port)
}

func (c *Config) publicOrigin(r *http.Request) requestOrigin {
	if c.edgeHeader == "" || r == nil {
		return c.baseOrigin
	}
	if EdgeAsserted(r) {
		if origin, ok := assertedOrigin(r.Host, c.baseOrigin.scheme); ok {
			return origin
		}
	} else if LoopbackHost(r.Host) {
		if origin, err := originFromHost(r.Host, "http"); err == nil {
			return origin
		}
	}
	return c.baseOrigin
}

var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// assertedOrigin is the origin of an asserted request's Host, which must be
// an IP address or a DNS name: it ends up in links and in Google's state.
func assertedOrigin(rawHost, scheme string) (requestOrigin, bool) {
	origin, err := originFromHost(rawHost, scheme)
	if err != nil || (net.ParseIP(origin.host) == nil && !dnsName.MatchString(origin.host)) {
		return requestOrigin{}, false
	}
	return origin, true
}

// trustsRequestHost is the Host check. In edge mode an asserted request, or
// a signed file the edge passed on, is trusted on any well-formed host, and
// loopback names on any port.
func (c *Config) trustsRequestHost(r *http.Request) bool {
	if c.edgeHeader != "" {
		if EdgeAsserted(r) || SignedFileRequest(r) {
			_, ok := assertedOrigin(r.Host, c.baseOrigin.scheme)
			return ok
		}
		if LoopbackHost(r.Host) {
			return true
		}
	}
	return c.trustsHost(r.Host)
}

// trustsRequestOrigin checks an Origin, or with allowPath a Referer: in edge
// mode it must be r's public origin, otherwise one of the trusted origins.
func (c *Config) trustsRequestOrigin(r *http.Request, raw string, allowPath bool) bool {
	origin, err := originFromURL(raw, allowPath)
	if err != nil {
		return false
	}
	if c.edgeHeader != "" {
		return origin == c.publicOrigin(r)
	}
	_, ok := c.trustedOrigins[origin]
	return ok
}
