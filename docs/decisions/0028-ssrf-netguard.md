# 0028 — Fetching or rendering user input on the server: SSRF guard (`netguard`)

Status: built (2026-12-22) — `internal/platform/netguard`, unused until a slice needs it (decision 0012); the
pattern is `slice-patterns.md` §9

## Decision
A feature that makes the server fetch a URL a user supplied — a webhook, an image or file proxy, a link preview,
an import from a URL — or render user HTML on the server (a headless browser for a PDF or a screenshot) follows
these rules:

1. **An allowlist of schemes and hosts.** `https` only unless there is a reason; hosts matched exactly (no
   wildcards, no suffix match), on the scheme's default port unless a port is listed. A feature whose URLs can't be
   listed (a user's own webhook) opts into any host on purpose (`AllowAnyHost`), on default ports only; the address
   check is then its only guard. No user info in the URL.
2. **Only public addresses, checked after DNS and after every redirect.** The connection is refused when the
   address actually dialled is loopback, private, link-local (the cloud metadata address `169.254.169.254`
   included), carrier-grade NAT, unspecified, multicast, a documentation / benchmark / reserved range, an IPv6
   unique-local or site-local address, an IPv6 range that embeds an IPv4 address (NAT64, 6to4, Teredo, the
   IPv4-compatible `::/96`, SIIT's `::ffff:0:0:0/96`) — any IPv6 address outside global unicast `2000::/3` is
   refused, and the special ranges inside it too.
   Checking the URL's host name before the request is not enough: the name can resolve to a private address, or
   resolve differently at connection time (DNS rebinding), and a public server can redirect to a private one.
3. **No `file://`** or any scheme other than `http` / `https`, also as a redirect target.
4. **No proxy from the environment.** A `HTTP(S)_PROXY` would dial the target for us, past the address check.
5. **Bounded:** a redirect cap, a timeout over the whole exchange, and the body read through `io.LimitReader`.
6. **A server-side renderer** (headless Chrome or similar) runs in its own container on a network with **no route
   to the database, the cache, the host or the other services**, and intercepts every request the page makes:
   anything not on the allowlist (and every non-public address) fails. Never point it at user HTML with
   JavaScript on, or at a user URL, without both.
7. A refusal is the caller's 4xx (the URL is not allowed), logged without the resolved address; it is never
   echoed back to the user. `NewClient`'s refusal carries no resolved address (the dialer's error, which names
   it, is replaced by a plain `ErrBlocked`); the caller hands `ErrBlocked` itself, not the client's error, to
   `apperror.New`, since that error names the redirect target.

**Build here:** `netguard.Policy` (`Check(*url.URL)`, items 1 and 3), `netguard.Allowed(netip.Addr)` +
`netguard.Control` (a `net.Dialer` `Control` function, item 2: it runs on the resolved address of every connection,
redirects included), and `netguard.NewClient(policy, timeout)` — an `*http.Client` that checks the policy on every
request and redirect, dials through `Control` (a refusal without the resolved address), ignores the environment's proxy, follows at most
`netguard.MaxRedirects` (5) redirects and times out. Every refusal wraps `netguard.ErrBlocked`. No headless browser
in the boilerplate (item 6 is the deployment's rule).

## Why
The boilerplate had no guidance and no helper for a fetch of user input. A URL from a user is an instruction to make a request from inside the network: the metadata endpoint hands out
cloud credentials, and the database, Redis or an admin port listen on addresses only the server can reach.
Checking the URL string alone misses DNS that resolves to a private address and redirects; the dialer check
closes both, at the one place every connection passes. Kept small and unused so a slice that needs it starts from
reviewed code rather than a fresh guess.

## Tests
`TestAllowed_U` (every blocked range, IPv4-mapped / -compatible / SIIT forms, IPv6 outside `2000::/3`, zones,
public addresses allowed), `TestControl_U` (TCP to
a public address passes; loopback, metadata, private IPv6, UDP, an unresolved name refused, the address never in the
error), `TestPolicy_Check_U` (exact hosts, ports, case and trailing dot, no wildcard or suffix match, user info,
`file://` / `gopher://`, the zero policy, `AllowAnyHost` on default ports only),
`TestNewClient_RefusesNonPublicServer_U` (the real client never reaches a local server allowed by the policy, by
IP or by `localhost`, and the error never names the resolved address), `TestNewClient_ChecksEveryRequest_U` (a refused URL is never sent; a redirect to the
metadata address, an unlisted host or `file://` is refused before it is sent; `MaxRedirects` followed, one more
stops), `TestNewTransport_U` / `TestNewClient_Settings_U` (no proxy, the timeouts).

## Adopting it in a derivative
Copy `internal/platform/netguard` with its tests. Then look for every place the service makes an outbound request
whose URL (or part of it: a host, a path, a redirect it follows) comes from a request, the database or a file a
user uploaded — webhooks, image or file fetches, PDF / HTML renderers, imports — and route it through
`netguard.NewClient` with a policy as narrow as the feature allows. Calls to fixed third-party hosts from config
(the mailer, the notifier) don't need it. A headless renderer: move it onto a network with no route to the DB /
cache / host and add request interception (item 6) before it renders anything a user controls.
