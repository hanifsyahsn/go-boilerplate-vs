# 0021 — `ALLOWED_ORIGINS` is required outside development (`none` for no browser callers)

Status: built (2026-11-26); amended 2026-12-31 (built): `TRUSTED_PROXIES` required outside development (`none` for
no proxy), `COOKIE_SECURE=false` refused outside development (items 4 and 5)

## Decision
1. `Config.Validate()` refuses an empty `ALLOWED_ORIGINS` when `ENVIRONMENT` isn't `development` — the start fails
   with an error naming the variable, like `SMTP_HOST`. Staging counts: every environment but `development`.
2. `ALLOWED_ORIGINS=none` (alone, case-insensitive) is the explicit value for a service with **no browser front
   end** (machine-to-machine, API key): no origin is allowed, but the origin guard stays **on** — every write that
   carries an `Origin` header is a 403, a request without one (a server, curl) passes — and CORS answers no
   origin. `none` mixed with real origins is a config error.
3. In `development` (laptops and the dev server) empty stays allowed, with the existing startup warning, so a
   local try-out needs nothing.

4. **`TRUSTED_PROXIES` is required outside development too** (amended 2026-12-31), the same way: empty refuses to
   start with an error naming the fix (the proxy's address, the `client_ip` of the access log behind it);
   `TRUSTED_PROXIES=none` (alone, case-insensitive, stored as `none`, `platformconstant.NoTrustedProxies`) is the
   explicit value when clients connect directly — no peer is trusted, the client IP is the connection's address, as
   empty did; `none` mixed with proxies, or twice, is a config error. Development may stay empty.
5. **`COOKIE_SECURE=false` is refused outside development** (amended 2026-12-31), with no override: `false` exists
   for plain-HTTP local development only.

## Why
Empty turns both CORS and the origin guard off (decision 0004 / 0009) with only a warning in the log. A derived
project that forgets the variable at deploy runs in production without the guard and nothing tells it: SameSite=Lax
still blocks a cross-site POST, but not a same-site sibling (another subdomain), which is what the guard is for.
Raised by the front-end team integrating an SSR React app. `none` exists so a service without a browser client
never has to invent a fake origin to pass the check — and it ends up stricter than empty (browser writes refused).

Items 4 and 5 (2026-12-31, raised by the tier grade): an empty `TRUSTED_PROXIES` behind nginx was silent — every
client got the proxy's IP, so one bucket of every per-IP limit (300 / 15 min for all logins of all users) and one
`client_ip` in the access log and the security alerts, and nothing said so. Like `ALLOWED_ORIGINS`, the safe value
is now written on purpose. `COOKIE_SECURE=false` copied from a laptop's `.env` would send the access and refresh
cookies over plain HTTP wherever a request goes out without TLS (an `http://` link, a downgraded hop): a stolen
refresh cookie is a session.

## Built (2026-11-26)
- `Config.Validate` → `checkAllowedOrigins`: empty outside development is an error naming the fix; `none` (any
  case, trimmed) stands alone and is stored as `none` (`platformconstant.NoBrowserOrigins`, one constant for
  config and middleware); every other entry is checked by `NormalizeOrigin` as before.
- `none` reaches CORS / the guard as the list `["none"]`: `middleware.newOriginSet` returns the set **and** `on`
  (= the list isn't empty) and never puts `none` in the set, so `Origin: none` sent by hand matches nothing.
  No new field on `server.Security`.
- `main` logs info `ALLOWED_ORIGINS=none: …` for `none`; the warning for empty stays (development only now).
- Tests: `TestLoadConfig_Env_U` (empty outside development, staging, empty in development, `None`, `none` mixed),
  `TestOriginGuard_U` / `TestCORS_U` (`none` cases); both mutation-checked.

## Built (2026-12-31, items 4 and 5)
- `Config.Validate` → `checkTrustedProxies` (empty outside development, `none` alone, every other entry an IP or a
  CIDR) and the `COOKIE_SECURE` check; `LoadConfig` stores `none` lowercase. `server.NewRouter` passes `nil` to
  gin for `none` alone (gin would refuse it as an address); `none` next to a proxy still fails there.
- Tests: `TestLoadConfig_Env_U` (empty outside development with the exact error, staging, development empty,
  ` None `, `none` mixed, `none` twice, `COOKIE_SECURE=false` / `0` outside development refused, `true` accepted,
  `false` in development read), `TestNewRouter_Security_U` (`none` trusts no peer: a forged `X-Forwarded-For`
  doesn't escape the limit), `TestNewRouter_SecurityErrors_U` (`none` next to a proxy refused).

## Adopting it in a derivative
Every derivative: set `ALLOWED_ORIGINS` in each non-development environment (the front end's origins, or `none`)
**before** taking the code, or its next deploy refuses to start. Items 4 and 5 the same way: in each
non-development `.env`, `TRUSTED_PROXIES=<the Docker gateway address nginx's requests arrive from>` (the
`client_ip` of the access log; already set on a server behind nginx) or `TRUSTED_PROXIES=none`, and
`COOKIE_SECURE=true` (or the key left out) **before** taking the code.
