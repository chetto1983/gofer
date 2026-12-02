package httpguard

import (
	"fmt"
	"net"
	"strings"
)

// parseTrustedHosts reads GOFER_TRUSTED_HOSTS: comma-separated host:port
// names that other services on the same network use to reach Gofer, such
// as a container's service name. Each is trusted with the base URL's
// scheme. Empty entries are skipped.
func parseTrustedHosts(raw, scheme string) (map[requestOrigin]struct{}, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	entries := strings.Split(raw, ",")
	if len(entries) > maximumNetworkEntries {
		return nil, fmt.Errorf("GOFER_TRUSTED_HOSTS accepts at most %d hosts", maximumNetworkEntries)
	}
	hosts := make(map[requestOrigin]struct{}, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		invalid := fmt.Errorf("GOFER_TRUSTED_HOSTS must contain comma-separated host:port values, such as gofer:8090; invalid entry %q", entry)
		if strings.ContainsAny(entry, "/\\@?# \t") {
			return nil, invalid
		}
		if _, _, err := net.SplitHostPort(entry); err != nil {
			return nil, invalid
		}
		origin, err := originFromHost(entry, scheme)
		if err != nil {
			return nil, invalid
		}
		hosts[origin] = struct{}{}
	}
	return hosts, nil
}
