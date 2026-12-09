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
	var entries []string
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	if len(entries) > maximumNetworkEntries {
		return nil, fmt.Errorf("GOFER_TRUSTED_HOSTS accepts at most %d hosts", maximumNetworkEntries)
	}
	hosts := make(map[requestOrigin]struct{}, len(entries))
	for _, entry := range entries {
		invalid := fmt.Errorf("GOFER_TRUSTED_HOSTS must contain comma-separated host:port values, such as gofer:8090; invalid entry %q", entry)
		// originFromHost takes any characters in a host name, a space or
		// an @ included, so the ones no host:port holds are refused here.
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
