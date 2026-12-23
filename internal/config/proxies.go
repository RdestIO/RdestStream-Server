package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// DefaultTrustedProxies is TRUSTED_PROXIES when the variable is unset: the
// compose service name of the bundled Caddy. Set but empty trusts no peer.
const DefaultTrustedProxies = "caddy"

// hostLabelRe is one DNS label.
var hostLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?$`)

// ParseTrustedProxies splits a TRUSTED_PROXIES value into address prefixes
// (an address is a prefix of its full length) and host names (without a
// trailing dot). Empty entries are skipped. The error names the entry by
// its position, never by its value.
func ParseTrustedProxies(v string) (prefixes []netip.Prefix, hosts []string, err error) {
	for i, raw := range strings.Split(v, ",") {
		e := strings.TrimSpace(raw)
		switch {
		case e == "":
			continue
		case strings.Contains(e, "/"):
			p, err := netip.ParsePrefix(e)
			if err != nil {
				return nil, nil, fmt.Errorf("entry %d is not a valid CIDR prefix", i+1)
			}
			prefixes = append(prefixes, p.Masked())
		default:
			if a, err := netip.ParseAddr(e); err == nil {
				a = a.Unmap()
				prefixes = append(prefixes, netip.PrefixFrom(a, a.BitLen()))
				continue
			}
			if !validHostName(e) {
				return nil, nil, fmt.Errorf("entry %d is neither an IP address, a CIDR prefix nor a host name", i+1)
			}
			hosts = append(hosts, strings.TrimSuffix(e, "."))
		}
	}
	return prefixes, hosts, nil
}

// validHostName reports whether s is a syntactically valid DNS name that
// cannot be an IP address.
func validHostName(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if !hostLabelRe.MatchString(l) {
			return false
		}
	}
	// All-numeric last label: an unparsable IPv4 literal, not a name.
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}
