// Package netguard guards a server-side fetch of a URL that came from a user (a webhook, an image proxy, a link
// preview) against SSRF: the request may reach only the hosts a Policy allows, and the connection only a public
// address — checked on the address actually dialled, after DNS, for the first request and every redirect.
// Decision 0028; the pattern is in slice-patterns.md. Unused until a slice needs it (decision 0012).
package netguard

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
)

// ErrBlocked is the error, wrapped, of every refused URL or address. A caller answers it as the user's mistake
// (the URL is not allowed), never as a 5xx, and never echoes the resolved address back.
var ErrBlocked = errors.New("netguard: destination not allowed")

// globalUnicast6 is the only IPv6 space allowed at all (IANA global unicast): everything outside it — the
// IPv4-compatible ::/96, SIIT's ::ffff:0:0:0/96, reserved and unassigned space — is refused.
var globalUnicast6 = netip.MustParsePrefix("2000::/3")

// blockedPrefixes are the ranges that netip's own predicates (loopback, private, link-local, multicast,
// unspecified) and the IPv6 global-unicast rule don't cover but that are not a public destination either.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT (also some clouds' metadata, e.g. 100.100.100.200)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast (deprecated)
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, incl. the 255.255.255.255 broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64: embeds an IPv4 address, private ones too
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001::/23"),       // IETF protocol assignments, incl. Teredo (2001::/32)
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4: embeds an IPv4 address, private ones too
	netip.MustParsePrefix("3fff::/20"),       // documentation
}

// Allowed reports whether ip is a public unicast address a server-side fetch may connect to. An IPv4-mapped
// IPv6 address (::ffff:10.0.0.1) is judged as the IPv4 address it carries; any other IPv6 address must be global
// unicast (2000::/3).
func Allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" ||
		ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsMulticast() ||
		(ip.Is6() && !globalUnicast6.Contains(ip)) {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Control is a net.Dialer Control function: it refuses a connection that isn't TCP or whose address isn't
// Allowed. The dialer calls it with the resolved address, once per address tried, so a host name that resolves
// to a private address (DNS rebinding included) is refused at the connection itself.
func Control(network, address string, _ syscall.RawConn) error {
	return control(Allowed)(network, address, nil)
}

func control(allowed func(netip.Addr) bool) func(network, address string, _ syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		if network != "tcp4" && network != "tcp6" {
			return fmt.Errorf("%w: network %q", ErrBlocked, network)
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !allowed(ap.Addr()) {
			return fmt.Errorf("%w: address not public", ErrBlocked)
		}
		return nil
	}
}

// Policy says which URLs a feature may fetch. The zero value allows nothing.
type Policy struct {
	// Schemes allowed, lowercase: normally only "https".
	Schemes []string
	// Hosts allowed, matched exactly (case and a trailing dot ignored): "api.example.com" for the scheme's
	// default port, "api.example.com:8443" for another one. No wildcards. An IPv6 literal is bracketed as in a
	// URL ("[2606:4700::1]", "[2606:4700::1]:8443"); one listed without brackets matches nothing.
	Hosts []string
	// AllowAnyHost lets any host through on the scheme's default port, for a feature whose URLs can't be
	// listed (a user's own webhook). The address check is then the only guard; turn it on on purpose.
	AllowAnyHost bool
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// Check reports whether the policy allows u, before any connection: an allowed scheme (http or https only),
// no user info, and an allowed host and port. A refusal wraps ErrBlocked.
func (p Policy) Check(u *url.URL) error {
	scheme := strings.ToLower(u.Scheme)
	defaultPort, known := defaultPorts[scheme]
	if !known || !contains(p.Schemes, scheme) {
		return fmt.Errorf("%w: scheme %q", ErrBlocked, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("%w: user info in the URL", ErrBlocked)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return fmt.Errorf("%w: no host", ErrBlocked)
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	if p.AllowAnyHost && port == defaultPort {
		return nil
	}
	for _, h := range p.Hosts {
		h = strings.ToLower(h)
		wantHost, wantPort := h, defaultPort
		if i := strings.LastIndex(h, ":"); i >= 0 && !strings.HasSuffix(h, "]") {
			wantHost, wantPort = h[:i], h[i+1:]
		}
		wantHost = strings.TrimSuffix(strings.Trim(wantHost, "[]"), ".")
		if wantHost == host && wantPort == port {
			return nil
		}
	}
	return fmt.Errorf("%w: host not allowed", ErrBlocked)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
