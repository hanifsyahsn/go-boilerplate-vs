package constant

import "strings"

// NoTrustedProxies is the TRUSTED_PROXIES value of a service that clients
// reach directly, with no reverse proxy in front (decision 0021, amended
// 2026-12-31): no peer's X-Forwarded-For / X-Real-IP is believed, the client
// IP is the connection's address. Config reads it case-insensitively, alone;
// the router never hands it to gin as a proxy.
const NoTrustedProxies = "none"

// IsNoTrustedProxies reports whether a TRUSTED_PROXIES entry is
// NoTrustedProxies, as config and the router read it: trimmed, any case.
func IsNoTrustedProxies(entry string) bool {
	return strings.EqualFold(strings.TrimSpace(entry), NoTrustedProxies)
}
