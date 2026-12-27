package netguard

import (
	"net/netip"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAllowed_U(t *testing.T) {
	testCases := []struct {
		name string
		ip   string
		want bool
	}{
		{name: "a public IPv4 address is allowed", ip: "93.184.216.34", want: true},
		{name: "a public IPv6 address is allowed", ip: "2606:4700:4700::1111", want: true},
		{name: "an IPv4-mapped public address is allowed", ip: "::ffff:93.184.216.34", want: true},
		{name: "loopback IPv4 is refused", ip: "127.0.0.1", want: false},
		{name: "loopback anywhere in 127/8 is refused", ip: "127.255.0.9", want: false},
		{name: "loopback IPv6 is refused", ip: "::1", want: false},
		{name: "10/8 is refused", ip: "10.1.2.3", want: false},
		{name: "172.16/12 is refused", ip: "172.31.255.1", want: false},
		{name: "192.168/16 is refused", ip: "192.168.0.10", want: false},
		{name: "the cloud metadata address is refused", ip: "169.254.169.254", want: false},
		{name: "an IPv6 unique-local address (incl. a metadata one) is refused", ip: "fd00:ec2::254", want: false},
		{name: "IPv6 link-local is refused", ip: "fe80::1", want: false},
		{name: "the unspecified IPv4 address is refused", ip: "0.0.0.0", want: false},
		{name: "the unspecified IPv6 address is refused", ip: "::", want: false},
		{name: "0/8 is refused", ip: "0.1.2.3", want: false},
		{name: "carrier-grade NAT is refused", ip: "100.100.100.200", want: false},
		{name: "IETF protocol assignments are refused", ip: "192.0.0.8", want: false},
		{name: "documentation 192.0.2/24 is refused", ip: "192.0.2.1", want: false},
		{name: "benchmarking 198.18/15 is refused", ip: "198.19.0.1", want: false},
		{name: "documentation 198.51.100/24 is refused", ip: "198.51.100.7", want: false},
		{name: "documentation 203.0.113/24 is refused", ip: "203.0.113.7", want: false},
		{name: "reserved 240/4 is refused", ip: "250.0.0.1", want: false},
		{name: "the broadcast address is refused", ip: "255.255.255.255", want: false},
		{name: "IPv4 multicast is refused", ip: "224.0.0.1", want: false},
		{name: "IPv6 multicast is refused", ip: "ff02::1", want: false},
		{name: "an IPv4-mapped loopback is refused", ip: "::ffff:127.0.0.1", want: false},
		{name: "an IPv4-mapped metadata address is refused", ip: "::ffff:169.254.169.254", want: false},
		{name: "an IPv4-mapped carrier-grade NAT address is refused (the ranges list holds IPv4 prefixes)", ip: "::ffff:100.100.100.200", want: false},
		{name: "NAT64 is refused (it can carry a private IPv4)", ip: "64:ff9b::a00:1", want: false},
		{name: "local-use NAT64 is refused", ip: "64:ff9b:1::1", want: false},
		{name: "discard-only 100::/64 is refused", ip: "100::1", want: false},
		{name: "Teredo is refused", ip: "2001:0:4136:e378::1", want: false},
		{name: "IPv6 documentation is refused", ip: "2001:db8::1", want: false},
		{name: "6to4 is refused (it can carry a private IPv4)", ip: "2002:a00:1::1", want: false},
		{name: "IPv6 site-local is refused", ip: "fec0::1", want: false},
		{name: "an IPv4-compatible loopback is refused", ip: "::127.0.0.1", want: false},
		{name: "an IPv4-compatible metadata address is refused", ip: "::169.254.169.254", want: false},
		{name: "an SIIT IPv4-translated metadata address is refused", ip: "::ffff:0:169.254.169.254", want: false},
		{name: "IPv6 outside global unicast (SRv6 5f00::/16) is refused", ip: "5f00::1", want: false},
		{name: "IPv6 documentation 3fff::/20 is refused", ip: "3fff::1", want: false},
		{name: "the 6to4 relay anycast range is refused", ip: "192.88.99.1", want: false},
		{name: "an address with a zone is refused", ip: "fe80::1%eth0", want: false},
		{name: "a public IPv6 address with a zone is refused", ip: "2606:4700::1%eth0", want: false},
		{name: "the zero (invalid) address is refused", ip: "", want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var ip netip.Addr // the zero value when tc.ip is empty
			if tc.ip != "" {
				ip = netip.MustParseAddr(tc.ip)
			}
			require.Equal(t, tc.want, Allowed(ip))
		})
	}
}

func TestControl_U(t *testing.T) {
	testCases := []struct {
		name    string
		network string
		address string
		wantErr bool
	}{
		{name: "TCP to a public IPv4 address connects", network: "tcp4", address: "93.184.216.34:443"},
		{name: "TCP to a public IPv6 address connects", network: "tcp6", address: "[2606:4700:4700::1111]:443"},
		{name: "TCP to loopback is refused", network: "tcp4", address: "127.0.0.1:5432", wantErr: true},
		{name: "TCP to the metadata address is refused", network: "tcp4", address: "169.254.169.254:80", wantErr: true},
		{name: "TCP to a private IPv6 address is refused", network: "tcp6", address: "[fd00::1]:6379", wantErr: true},
		{name: "UDP is refused", network: "udp4", address: "93.184.216.34:53", wantErr: true},
		{name: "an address that isn't ip:port is refused", network: "tcp4", address: "example.com:443", wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := Control(tc.network, tc.address, nil)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrBlocked)
				require.NotContains(t, err.Error(), tc.address, "the refusal never echoes the address")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestPolicy_Check_U(t *testing.T) {
	listed := Policy{Schemes: []string{"https"}, Hosts: []string{"api.example.com", "Files.Example.com.", "alt.example.com:8443", "[2606:4700::1]", "[2606:4700::1]:8443"}}
	unbracketed := Policy{Schemes: []string{"https"}, Hosts: []string{"2606:4700::2"}}
	anyHost := Policy{Schemes: []string{"https", "http"}, AllowAnyHost: true}

	testCases := []struct {
		name    string
		policy  Policy
		url     string
		wantErr bool
	}{
		{name: "a listed host on the default port is allowed", policy: listed, url: "https://api.example.com/x?y=1"},
		{name: "the default port written out is allowed", policy: listed, url: "https://api.example.com:443/x"},
		{name: "host case and a trailing dot are ignored", policy: listed, url: "https://FILES.example.com/a"},
		{name: "a trailing dot on the URL's host is ignored", policy: listed, url: "https://api.example.com./a"},
		{name: "a listed host with its listed port is allowed", policy: listed, url: "https://alt.example.com:8443/"},
		{name: "a listed IPv6 literal is allowed", policy: listed, url: "https://[2606:4700::1]/"},
		{name: "a listed IPv6 literal with its listed port is allowed", policy: listed, url: "https://[2606:4700::1]:8443/"},
		{name: "a listed IPv6 literal on a port not listed is refused", policy: listed, url: "https://[2606:4700::1]:9443/", wantErr: true},
		{name: "an IPv6 literal listed without brackets matches nothing (fails closed)", policy: unbracketed, url: "https://[2606:4700::2]/", wantErr: true},
		{name: "the scheme is matched case-insensitively", policy: listed, url: "HTTPS://api.example.com/"},
		{name: "a listed host on another port is refused", policy: listed, url: "https://api.example.com:8443/", wantErr: true},
		{name: "a listed-with-port host on the default port is refused", policy: listed, url: "https://alt.example.com/", wantErr: true},
		{name: "a host not listed is refused", policy: listed, url: "https://evil.example.net/", wantErr: true},
		{name: "a subdomain of a listed host is refused (no wildcards)", policy: listed, url: "https://x.api.example.com/", wantErr: true},
		{name: "a host that ends like a listed one is refused", policy: listed, url: "https://evilapi.example.com/", wantErr: true},
		{name: "a scheme the policy doesn't list is refused", policy: listed, url: "http://api.example.com/", wantErr: true},
		{name: "file:// is refused", policy: Policy{Schemes: []string{"file"}, AllowAnyHost: true}, url: "file:///etc/passwd", wantErr: true},
		{name: "gopher:// is refused even when listed", policy: Policy{Schemes: []string{"gopher"}, AllowAnyHost: true}, url: "gopher://example.com/", wantErr: true},
		{name: "user info is refused", policy: listed, url: "https://user:pass@api.example.com/", wantErr: true},
		{name: "user info before a listed-looking host is refused", policy: listed, url: "https://api.example.com@evil.example.net/", wantErr: true},
		{name: "a URL with no host is refused", policy: anyHost, url: "https:///path", wantErr: true},
		{name: "the zero policy allows nothing", policy: Policy{}, url: "https://api.example.com/", wantErr: true},
		{name: "any host on the default port passes with AllowAnyHost", policy: anyHost, url: "https://hooks.example.org/in"},
		{name: "AllowAnyHost keeps http's own default port", policy: anyHost, url: "http://hooks.example.org/in"},
		{name: "an IP literal passes Check with AllowAnyHost (Control judges the address)", policy: anyHost, url: "https://10.0.0.1/"},
		{name: "AllowAnyHost still refuses another port", policy: anyHost, url: "https://hooks.example.org:6379/", wantErr: true},
		{name: "AllowAnyHost still refuses a port meant for the other scheme", policy: anyHost, url: "http://hooks.example.org:443/", wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.url)
			require.NoError(t, err)
			err = tc.policy.Check(u)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrBlocked)
				return
			}
			require.NoError(t, err)
		})
	}
}
