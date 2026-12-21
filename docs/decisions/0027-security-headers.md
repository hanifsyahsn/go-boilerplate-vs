# 0027 — Security response headers on every answer

Status: built (2026-12-20) — `middleware.SecurityHeaders`, mounted in `server.NewRouter`

## Decision
1. **Every answer of the API** — `/api` and `/healthz`, success or error, 404 / 405, a panic's 500, a CORS
   preflight — carries:

   | Header | Value | Stops |
   |---|---|---|
   | `X-Content-Type-Options` | `nosniff` | a browser sniffing a JSON answer (that echoes user input) as HTML or a script |
   | `X-Frame-Options` | `DENY` | another page framing an answer (older browsers) |
   | `Content-Security-Policy` | `default-src 'none'; frame-ancestors 'none'` | an answer opened as a document loading or running anything; framing (current browsers) |
   | `Referrer-Policy` | `no-referrer` | the answer's URL (ids, a query) sent on as a `Referer` |
   | `Cache-Control` | `no-store` | a browser, a back / forward cache or a shared proxy keeping an answer |

2. `middleware.SecurityHeaders()` sets them on the engine **right after `RequestID`**, before the handlers run,
   so every path — including those that never reach a route — has them. A handler that must answer otherwise
   (a cacheable public file, a download with its own policy) sets its own value, which replaces this one; do it on
   purpose and say why in the code.
3. **`Cache-Control: no-store` on every answer**, not only authenticated ones: the public answers carry tokens and
   cookies too (login code verification, refresh), the API serves no static content, and a JSON answer is cheap
   to ask again. A future cacheable public endpoint opts out per handler (item 2).
4. **HSTS is the reverse proxy's job**: TLS ends there, and the API behind it sees plain HTTP. In the nginx
   `server` block that listens on 443:

   ```nginx
   add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
   ```

   `includeSubDomains` only once every subdomain serves HTTPS. Don't add `preload` without meaning it (it is hard
   to undo).
5. **Out of scope:** a web front end's own CSP (its inline SSR scripts, service worker, fonts) is decided in the
   front end, not here. These headers cover the API's answers only.

## Why
The API had no security response headers. Its answers are JSON for scripts, but a browser can still be pointed at
one: without `nosniff` an answer that echoes input can be sniffed as HTML, without the frame headers it can be
framed, and without `no-store` an authenticated answer (personal data, the token pair in `meta`) can stay in a
shared computer's cache or a proxy. Each header is one line and costs nothing; set once on the engine, no new
route can forget them.

## Tests
`TestSecurityHeaders_U` (each header with its exact value, once: on a success, an aborted error, an unknown route,
a panic; a handler's own `Cache-Control` replaces `no-store`), `TestNewRouter_U` (every case — public,
authenticated, admin, 404, 405, 415, panic, `/healthz` — asserts all five), `TestNewRouter_CORS_U` (a preflight
carries them).

## Adopting it in a derivative
Copy `middleware/security_headers.go` (+ its unit test) and mount it right after `RequestID` on the engine. Check
first for an endpoint that relies on caching (a public file, an image proxy) or is meant to be framed, and give it
its own value in its handler. Add the HSTS line to the server's nginx if it isn't there yet (step 2 of the deploy
order).
