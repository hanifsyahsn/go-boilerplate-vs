# 0045 — Tokens in a response body only for a client that asks for them

Status: **built** (2026-12-31; proposed and accepted the same day) — `authshared.DeliverTokens`, the handlers of `auth/loginotpverification` and `auth/refresh`. Breaking for non-browser clients (they add
one attribute); the browser front end is not affected. The owner's answers are in *Decided* at the end.

## Context
The login-code verification (`POST /api/auth/login-otp-verifications`) and the refresh (`POST /api/auth/refresh`)
answer every caller twice over: both tokens as HttpOnly cookies **and** both tokens under the response's `meta`.
The cookies are HttpOnly so that a script in the page can never read the refresh token; the `meta` copy hands it to
that same script anyway. A cross-site scripting bug anywhere in the front end can then call refresh (the cookie
goes along by itself), read `meta.refresh_token` and keep the session alive from elsewhere for as long as it keeps
refreshing — the very thing HttpOnly is there to stop.

The browser front end (the SSR boilerplate) never reads `meta.access_token` / `meta.refresh_token`: the browser
sends refresh with no body, the SSR server forwards the visitor's `Cookie` header and passes the `Set-Cookie` on,
and the login-code verification relies on the cookies. Only a non-browser client (a mobile app, a script, another
service) needs the tokens in the body.

## Proposal
1. **Refresh mirrors how the token came in.**
   - The refresh cookie was sent → the new pair goes into the cookies only; `meta` carries the two expiry times
     (`access_token_expires_at`, `refresh_token_expires_at`), never a token.
   - No cookie, the token in the optional `sessions` document → the new pair goes into `meta` only (as today), and
     no `Set-Cookie`.
   - Both sent → the cookie wins, as today (so a page that also posts a body is still treated as a browser).
   A script in the page can't read the refresh cookie, so it can't send the token in a body either: the body path
   gives it nothing it didn't already have.
2. **The login-code verification takes an explicit choice**: an optional attribute `token_delivery` on the
   `login-otp-verifications` document, `cookie` (the default) or `body`.
   - `cookie` / absent → both cookies, `data` = the account, `meta` = the two expiry times.
   - `body` → no `Set-Cookie`, `data` = the account, `meta` = both tokens and their expiry times (as today).
   - Any other value → 422 on `/data/attributes/token_delivery`.
   The choice is made at step 2, not at login (step 1): nothing new is stored on the challenge, no migration.
3. **Logout is unchanged** (cookie, else the `sessions` document; it returns no token).
4. **Nothing else returns a token.** A new endpoint that issues tokens follows the same rule: cookies by default,
   the body only on an explicit `token_delivery: "body"` (or, for a rotation, a token that came in the body).
5. **Tests** (behaviour): refresh by cookie → `Set-Cookie` both, `meta` has no token; refresh by body → `meta` has
   both tokens, no `Set-Cookie`; both sent → the cookie answer; verify default → cookies, no token in `meta`; verify
   `body` → tokens in `meta`, no `Set-Cookie`; a bad `token_delivery` → 422 with its pointer; the end-to-end router
   test runs a mobile flow (verify `body` → bearer → refresh by body → logout by body) next to the browser flow.

## Why
It closes the one place where an HttpOnly cookie's token is still readable by the page, without asking a client to
describe itself: refresh needs no new input at all, and the login verification needs a word only from the clients
that really want the tokens. Guessing "browser or not" from a header (`Origin`, `User-Agent`, `Sec-Fetch-*`) would
be wrong both ways: a hybrid app (`capacitor://`, `ionic://`, already allowed origins) sends an `Origin` and may
want the body; a script can send any header.

What it doesn't do: a script in the page during a login could still post the code with `token_delivery: "body"`
— but it then needs the code from the user's email, at which point it already controls that login. The refresh
path, which works on every page and at any time, is the one that matters, and that one is closed.

## Breaking change
- A non-browser client that reads the tokens from the login-code verification adds `"token_delivery": "body"`.
- A client that refreshes with the token in a body and also relied on the `Set-Cookie` of that answer: none known;
  it would send the cookie instead.
- `docs/API.md`: the token table (cookie / `meta`), the verification's attributes and both examples, the refresh's
  answers, the mobile walk-through; the README's auth summary.

## Open points for the owner
1. The attribute's name and values: `token_delivery: "cookie" | "body"` (proposed) or a boolean
   (`tokens_in_body: true`).
2. In cookie mode, `meta` carries the two expiry times (proposed: the front end can schedule a refresh without
   decoding a token) — or nothing but a message.
3. Body mode sets no cookie at all (proposed) — or cookies too, as today.

## Decided (owner, 2026-12-31)
The three proposed answers, as written above:
1. The attribute is `token_delivery: "cookie" | "body"` (default `cookie`; any other value a 422).
2. In cookie mode `meta` carries the two expiry times (`access_token_expires_at`, `refresh_token_expires_at`), never a
   token.
3. Body mode sets no cookie at all (verification and refresh alike).

Web, mobile and hybrid clients on one backend: a browser (and the SSR server forwarding its `Cookie`) sends nothing
new; a native app sends `token_delivery: "body"` once, at the code verification, keeps the tokens in its secure
storage, calls with `Authorization: Bearer` and refreshes with the token in a body; a hybrid app (WebView) picks
`body` too when its cookies don't reach the API's domain.

## Built
- One helper hands a pair out: `authshared.DeliverTokens` (cookie → both cookies + `ExpiryMeta`; body → `TokenMeta`, no
  `Set-Cookie`; any other value → the cookie side). `RefreshTokenFromRequest` also says where the token came from: only a
  non-empty token from the `sessions` document is the body side; no token at all is the cookie side, so a browser
  whose refresh cookie is gone still gets its cookies cleared on a 401.
- Follows from item 3 of *Decided*: a refresh whose token came in a body that ends in `session_expired` /
  `session_ended` / `account_inactive` clears no cookie either (that client has none).
- An unknown `token_delivery` is a 422 (`oneof`, detail `Token delivery must be one of: cookie, body.`); `null` and `""`
  count as absent (the cookie side, never the body).
