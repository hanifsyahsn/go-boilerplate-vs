# go_boilerplate_vs API

HTTP API of the boilerplate: local accounts (bcrypt passwords, ES256 JWTs with rotating refresh
tokens), a personal **notes** CRUD, and a small admin user directory. The whole API speaks
**JSON:API 1.1** — request documents, content negotiation, query parameters and errors.

- **Base path:** `/api` (plus the unauthenticated `GET /healthz` and `GET /readyz`)
- **Host:** value of `SERVER_ADDRESS` (e.g. `http://localhost:8080`)
- **Media type:** `application/vnd.api+json` for every request body and every response — see
  [Content negotiation](#content-negotiation).
- **Request id:** every response carries an `X-Request-ID` header — see [Request ids](#request-ids).
- **Security headers:** every response is `Cache-Control: no-store` and carries the browser security
  headers — see [Security headers](#security-headers).
- **Size limits:** a request body over 1 MiB (the service's `MAX_REQUEST_BODY_BYTES`) is a **413**, headers over
  64 KiB a **431** — see [Request documents](#request-documents).

---

## Endpoints

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| `GET` | `/healthz` | — | Liveness probe + build version |
| `GET` | `/readyz` | — | Readiness probe: the database answers |
| `POST` | `/api/auth/register` | — | [Create an account](#post-apiauthregister) (role `user`); the same `202` for a taken email |
| `POST` | `/api/auth/login` | — | [Log in, step 1](#post-apiauthlogin): the password; emails a 6-digit code |
| `POST` | `/api/auth/login-otp-verifications` | — | [Log in, step 2](#post-apiauthlogin-otp-verifications): the code; sets the auth cookies, or returns the tokens when asked |
| `POST` | `/api/auth/login-otp-resends` | — | [Send the login code again](#post-apiauthlogin-otp-resends) |
| `POST` | `/api/auth/refresh` | refresh token | [Rotate the token pair](#post-apiauthrefresh) |
| `POST` | `/api/auth/logout` | refresh token | [Log out](#post-apiauthlogout): revoke the session, clear the cookies |
| `POST` | `/api/auth/password-reset-requests` | — | [Forgot password](#post-apiauthpassword-reset-requests): email a reset link |
| `POST` | `/api/auth/password-resets` | — | [Set a new password](#post-apiauthpassword-resets) from the link |
| `POST` | `/api/auth/email-verifications` | — | [Verify my email](#post-apiauthemail-verifications) from the link |
| `POST` | `/api/auth/password-changes` | user | [Change my password](#post-apiauthpassword-changes) |
| `GET` | `/api/me` | user | [The caller's own account](#get-apime) |
| `POST` | `/api/me/email-verification-requests` | user | [Send me a new verification link](#post-apimeemail-verification-requests) |
| `GET` | `/api/me/sessions` | user | [My signed-in devices](#get-apimesessions) |
| `DELETE` | `/api/me/sessions/{id}` | user | [Sign a device out](#delete-apimesessionsid) |
| `POST` | `/api/notes` | user | [Create a note](#1-create-note) |
| `GET` | `/api/notes` | user | [List my notes](#2-list-notes) (paginated, searchable, sortable) |
| `GET` | `/api/notes/{id}` | user | [Get one of my notes](#3-get-note) |
| `PATCH` | `/api/notes/{id}` | user | [Partially update one of my notes](#4-update-note) |
| `DELETE` | `/api/notes/{id}` | user | [Soft-delete one of my notes](#5-delete-note) |
| `GET` | `/api/admin/users` | admin | [User directory](#6-list-users-admin) |
| `PATCH` | `/api/admin/users/{userId}` | admin | [Activate / deactivate a user](#7-update-user-admin) |

---

## Running the `curl` examples

Every endpoint below has a copy-pasteable `curl`. They use three shell variables — set them once:

```bash
export BASE="http://localhost:8080"          # or your SERVER_ADDRESS
export CT="Content-Type: application/vnd.api+json"
export TOKEN="<meta.access_token from POST /api/auth/login-otp-verifications with token_delivery body>"   # no "Bearer " prefix
```

Instead of `-H "Authorization: Bearer $TOKEN"` a browser-like client may keep the cookies:
`curl -c jar.txt -b jar.txt …` on login, then `-b jar.txt` everywhere else.

---

## Content negotiation

Checked first on every `/api` route, before authentication.

| Rule | Otherwise |
| --- | --- |
| A request **with a body** sends `Content-Type: application/vnd.api+json`, with no media type parameter except `profile` | **415** `unsupported_media_type` |
| `Accept`, when it lists `application/vnd.api+json`, must list it at least once **without** parameters other than `profile` (`Accept: */*`, `application/json` or no `Accept` at all are fine) | **406** `not_acceptable` |
| No JSON:API extensions (`ext=…`) are supported | 415 / 406 |

Every response carries `Vary: Accept`. `/healthz` and `/readyz` sit outside `/api` and skip these checks.

```json
{
  "jsonapi": { "version": "1.1" },
  "errors": [
    {
      "status": "415", "code": "unsupported_media_type", "title": "Unsupported Media Type",
      "detail": "Send the request body as application/vnd.api+json.",
      "source": { "header": "Content-Type" }
    }
  ]
}
```

---

## Cross-origin requests (CORS)

A browser page on another origin may call the API only when its origin is listed in `ALLOWED_ORIGINS`
(`scheme://host[:port]`, compared ignoring case and a trailing `/`). The list is **required** in every
`ENVIRONMENT` but `development` (the API refuses to start without it). `ALLOWED_ORIGINS=none` is a service
with no browser callers: no origin is listed, every preflight is a 403 and every write carrying an `Origin`
header is refused (requests without one — servers, curl, native apps — pass). In `development` the list may
be empty: CORS and the cross-origin write check below are then off.

**Mobile apps:** a native app (Kotlin, Swift, Flutter, React Native) sends no `Origin` and needs no entry; it
asks for the tokens in the body (`"token_delivery": "body"` at the [login-code
verification](#post-apiauthlogin-otp-verifications)) and uses `Authorization: Bearer`. A hybrid app (Capacitor /
Ionic) runs in a WebView that does send one: on Android usually `http://localhost`, on iOS `capacitor://localhost`
or `ionic://localhost`. List the one your app sends; it picks `body` too when its cookies don't reach the API's
domain.

| Request | Answer |
| --- | --- |
| `Origin` listed (exactly one `Origin` header) | `Access-Control-Allow-Origin: <that origin>` (never `*`), `Access-Control-Allow-Credentials: true` (the auth cookies), `Access-Control-Expose-Headers: Location, Retry-After, X-Request-ID` |
| Preflight (`OPTIONS` + `Access-Control-Request-Method`) from a listed origin | **204** with `Access-Control-Allow-Methods: GET, POST, PATCH, DELETE`, `Access-Control-Allow-Headers: Accept, Authorization, Content-Type, X-Request-ID`, `Access-Control-Max-Age: 600` |
| Preflight from an unlisted origin (an empty `Origin`, or two `Origin` headers, included) | **403** `forbidden`, `detail` `This origin isn't allowed.`, `source.header` `Origin` |
| Any other request from an unlisted origin | no CORS header (the browser won't let the page read the answer) |

With the list set, every response carries `Vary: Origin` (next to `Vary: Accept` on `/api`).

**Cross-origin writes.** With the list set, a `POST` / `PATCH` / `DELETE` (any method but `GET`, `HEAD`,
`OPTIONS`) on `/api` that carries an `Origin` header must carry exactly one listed origin, else **403**
`forbidden`, `detail` `This request didn't come from an allowed origin.`, `source.header` `Origin` — checked
before anything else on `/api` (so before the 406 / 415). A request with no `Origin` (curl, a server, a mobile
app) passes; `Origin: null` doesn't.

---

## Authentication

Every endpoint except `/healthz`, `/readyz` and `/api/auth/*` sits behind the access-token middleware. The
access token comes from [logging in](#post-apiauthlogin) (or [refreshing](#post-apiauthrefresh))
and is sent one of two ways:

| Method | How |
| --- | --- |
| Cookie | `app-access-token=<jwt>` — set by login / refresh, a browser sends it on its own |
| Header | `Authorization: Bearer <jwt>` |

The cookie is checked first; when it is absent the `Authorization` header is used.

The token is verified (ES256 signature, `iss`, `aud` = `CLIENT_ID`, `exp`, `typ` = `access`), then
the user **and the token's session** are **re-read from the database on every request**: a user
deactivated (or deleted), or a session signed out (logout, another device's sign-out) after the token
was issued, gets **401** on the very next call, not when the token expires.

| Failure | Status | `code` | `detail` |
| --- | --- | --- | --- |
| No token, bad signature, expired, a refresh token used as an access token | 401 | `unauthorized` | `You're not authorized to perform this action.` |
| The user is inactive / gone | 401 | `account_inactive` | `Your account is no longer active.` |
| The token's session was signed out | 401 | `session_ended` | `Your session has ended. Please sign in again.` |
| A plain user on `/api/admin/*` (the stored role, read on every request — not the token's) | 403 | `forbidden` | `You don't have access to this.` |

**Branch on `code`, never on `detail`** (the text may change): on `unauthorized`,
[refresh](#post-apiauthrefresh) once and retry the call; on `account_inactive` or `session_ended`, drop the
local state and go to the login screen.
An access token issued before sessions existed (no session claim) is a `401` `unauthorized`; its refresh
fails too, so the user signs in again once.

### Who is the caller?

The access token's payload (decode the JWT; the server verifies it, the client doesn't need to):

| Claim | Type | Use it for |
| --- | --- | --- |
| `sub` | number | the caller's **user id** |
| `name` / `email` | string | display |
| `role` | string | `user` / `admin` ([Enums](#enums)) — **a hint only**: a snapshot from when the token was issued. The server never authorizes on it: every request reads the stored role, so a demoted admin is refused `/api/admin` at once (`403`) and a promoted user gets it at once. Drive the admin menu from `role` in [`GET /api/me`](#get-apime) (live), and treat a `403` on `/api/admin` as "no longer an admin" |
| `typ` | string | always `access` (a refresh token says `refresh`) |
| `exp` / `iat` | number | unix seconds; after `exp` every call is `401` → refresh |
| `iss` / `aud` / `jti` | string | issuer, `CLIENT_ID`, token id |
| `sid` | string | the server's session id — internal, not a contract; don't build on it |

Ids in **responses are strings** (`"id": "42"`) while `sub` is a number — compare with `String(sub)`.

### How a session works

| Piece | Where it lives | Lifetime |
| --- | --- | --- |
| Access token (ES256 JWT) | cookie `app-access-token` (path `/`), **or** `meta.access_token` in the body (see *Cookies or body* below) | the token: `ACCESS_TOKEN_DURATION` (e.g. 15 min). The **cookie** lives as long as the refresh token (below) — see the note under this table |
| Refresh token (ES256 JWT, rotating) | cookie `app-refresh-token` (path `/api/auth`), **or** `meta.refresh_token` in the body | `REFRESH_TOKEN_DURATION` **from its own issue** (default 7 days); on an untrusted device never past the session's end |

Both cookies are **HttpOnly**, `SameSite=Lax`, `Secure` unless `COOKIE_SECURE=false` (plain-HTTP
dev; the API refuses it outside development), scoped to `COOKIE_DOMAIN` when set. A browser client never reads them: it calls the API with
`credentials: "include"`.

**Cookies or body, never both.** A token pair comes back one way only, so a script in a page can never read a
token its HttpOnly cookie hides:

| Who | Login-code verification | Refresh | Answer |
| --- | --- | --- | --- |
| A browser (and an SSR server forwarding its `Cookie`) | no `token_delivery` (or `"cookie"`) | the cookie, no body | both cookies set; `meta` has only `access_token_expires_at` and `refresh_token_expires_at` |
| A native app, a script, another service | `"token_delivery": "body"` | the token in a `sessions` document, no cookie | **no** `Set-Cookie`; `meta` has both tokens and their expiry times |

Refresh answers the way its token came in: the cookie wins when both are sent (the cookie answer). Logout is the
same for both.

**Both cookies expire together, with the refresh token** — the access token *inside* still expires after
`ACCESS_TOKEN_DURATION` and is then a `401` `unauthorized`. So a server-side renderer (which sees the
HttpOnly `app-access-token` but never `app-refresh-token`, scoped to `/api/auth`) can tell the two apart:
no `app-access-token` cookie → a guest; the cookie but `GET /api/me` → `401` `unauthorized` → a signed-in
user whose access token ran out (render "checking", let the browser refresh). A refresh that can never
succeed again (`session_expired`, `session_ended`, `account_inactive`) **clears both cookies** (unless its token
came in a body: that client has no cookies, and gets no `Set-Cookie`); logout does too. A session revoked from **another** device can't clear this one's cookies: its next page load
looks signed in once, the refresh fails and clears them.

- **Every login starts a session** (a refresh-token *family*): one per device / browser — when its emailed
  code is verified ([step 2](#post-apiauthlogin-otp-verifications)); the password alone starts nothing.
- **Refresh rotates**: each `POST /api/auth/refresh` spends the presented refresh token and returns a
  brand-new pair. The new refresh token lives `REFRESH_TOKEN_DURATION` from *now*, so it is an
  **idle timeout** — a user who keeps coming back is never logged out (on a trusted device, below);
  one who's away longer logs in again.
- **Trusted vs untrusted device**: a login with `"trust_device": true` slides as above with no cap.
  Without it (the default) the session ends `UNTRUSTED_SESSION_DURATION` (default 7 days) after the
  login, however often it refreshes: the last refresh token expires exactly then, and a refresh
  after it is a `401`.
- **Reuse detection**: presenting an **already-spent** refresh token revokes the **whole session**
  (it was probably stolen) → `401` `session_expired`, log in again. Exception: within **10 s** of its
  rotation it's treated as two tabs refreshing at once — `401` `refresh_superseded`, the session survives
  (the other request already set the new cookies): retry the original call, don't refresh again.
  **Single-flight** your refresh calls anyway.
- **Logout** revokes the session: its refresh tokens **and** its access tokens, at once (every request
  checks the session).

---

## Login, registration and sessions

All `/api/auth/*` endpoints are **public** (no access token).

**Rate limits** (token buckets — the full allowance is available at once, then it comes back evenly over the
period; counted across every server instance when the deployment shares them through Redis, else per instance).
**Every `429` carries a `Retry-After` header**: the whole seconds, rounded up, until the next try is allowed:

| Limit | Applies to | Past it |
| --- | --- | --- |
| 300 requests / 1 min **per client IP** (IPv6: per /64) | every public route except refresh and logout (a flood guard; refresh and logout are never IP-limited, every open tab calls them) | `429` `too_many_requests` — `Too many attempts. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) |
| 300 requests / 15 min **per client IP** (IPv6: per /64) | register, login (both steps and resends), forgot password, reset password and email verification together, on top of the one above | `429` `too_many_requests` — `Too many attempts. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) |
| 5 **failed** logins / 15 min **per email** (then one more every 3 min) | login: an unknown email and a wrong password both count; a successful login resets it | `429` `too_many_requests` — `Too many wrong attempts. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) — every login for that email, the right password too, until a try comes back |
| 100 **failed** logins / 6 h **per client IP**, across every email (IPv6: per /64; then one more every 3.6 min) | login: an unknown email and a wrong password both count; a successful login doesn't count (but doesn't clear the IP's earlier failures); a login refused for its email doesn't count either | `429` `too_many_requests` — `Too many wrong attempts. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) — every login from that IP, the right password too, until a try comes back |
| 5 sign-in **codes sent** / 15 min **per account** (then one more every 3 min) | login (step 1) with the right password and code resends, together | `429` `too_many_requests` — `We've sent too many sign-in codes. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) |
| 10 **wrong codes** / 1 h **per account**, across every login (then one more every 6 min) | login step 2: a wrong code counts; the right code resets it | `429` `too_many_requests` — `Too many wrong codes. Please wait a few minutes and try again.` — with a `Retry-After` header (seconds) — the right code too, until a try comes back |

Forgot password also sends at most **3 emails / 1 h per address**; past it the answer is the same `202` and
nothing is sent (so the endpoint can't flood an inbox). Register's "you already have an account" email has the
same cap: **3 / 1 h per account**.

The client IP is the connection's address; `X-Forwarded-For` / `X-Real-IP` count only from a proxy listed in
`TRUSTED_PROXIES`. On a 429, show the message (and, if you like, the wait from `Retry-After`) and don't retry
automatically before that wait is over.

**`503` `server_busy`** (register, login, code resends, forgot password, reset password, password change and a new
verification link): the work these hand to the background — hashing a new account's password, sending an email
— waits in a bounded queue. When the queue is full the request is refused **before anything is done**, with a
`Retry-After` header (5 seconds): no account, no code, no token spent, nothing counted against a limit. Retry the
same request after the wait (a login: the same email and password; a reset: the same link). A sign-in code has its
own queue, so a flood of registrations never delays one.

### `POST /api/auth/register`

Starts creating an account. The role is always `user` — there is no way to register an admin.
**Always `202`** with the same body for every request that passes the checks below, and in the same time: a new
email and one that already has an account (any case: `JANE@example.com` = `jane@example.com`) look exactly alike,
so the endpoint never tells which emails have an account (decision 0033). The answer comes before anything is
hashed or written; the rest happens in the background afterwards:

- **a new email**: the account is created and a link to `APP_BASE_URL/verify-email?token=…` (valid **24 hours**)
  is emailed. Signing in isn't blocked until it is opened ([`GET /api/me`](#get-apime) has `email_verified`).
- **an email that already has an account**: nothing changes on that account (name and password stay); if it is
  active, its owner gets a "You already have an account" email pointing to `APP_BASE_URL` to sign in or use
  "Forgot password" (at most **3 / 1 h per account**). A deactivated account gets nothing.
- a server-side failure (the database down while the account is created) also answers `202`; no email arrives,
  and the user registers again.

> **Changed by decision 0033** (breaking): this used to answer `201 Created` with the account, and `409 conflict`
> "That email is already registered." for a taken email. A client shows "check your email" after this `202` and
> never reads an account from it; there is no `409` any more.

**Request document** — `type` `users`, no `id`:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `name` | string | yes | not blank, ≤ 255; trimmed |
| `email` | string | yes | valid email, ≤ 255; trimmed; one account per email ignoring case |
| `password` | string | yes | at least 8 characters and at most **72 bytes** (bcrypt's input limit — see below); no character Unicode hasn't assigned yet |

Any other attribute (`role`, `is_active`, …) is a **403**. No query parameter applies (the answer has no
resource): `fields[users]`, `include` and the like are a **400**.

```bash
curl -X POST "$BASE/api/auth/register" -H "$CT" -d '{
  "data": {
    "type": "users",
    "attributes": { "name": "Jane Doe", "email": "jane@example.com", "password": "Passw0rd!" }
  }
}'
```

**Response — `202 Accepted`**

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": { "message": "Check your email: we've sent the next step to that address." },
  "links": { "self": "/api/auth/register" }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 400 | `bad_request` | a query parameter (`fields[users]`, `include`, …) — `source.parameter` names it |
| 422 | `unprocessable_entity` | `This email can't be used to register.` — `source.pointer` `/data/attributes/email`: an address under the reserved `.test` domain (kept for test accounts) |
| 403 | `forbidden` | an attribute that isn't writable — `"role" can't be set on this endpoint.` |
| 422 | `unprocessable_entity` | a field failed validation — one error per field (see [Validation error](#validation-error)) |
| 429 | `too_many_requests` | the IP used up its register + login budget (see *Rate limits* above) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **nothing was done**, retry after the `Retry-After` header (seconds) |

### `POST /api/auth/login`

**Every login is two steps** (decision 0023): the password here, then the 6-digit code emailed to the
account in [step 2](#post-apiauthlogin-otp-verifications). There is no way around it — a trusted device
asks for the code too. This step sets **no cookie** and returns **no token**.

**Request document** — `type` `sessions`:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `email` | string | yes | valid email, ≤ 255 |
| `password` | string | yes | ≤ 72 bytes: a longer one is a 422 here, whatever made the account (decision 0018) |
| `trust_device` | boolean | no (default `false`) | `true` ("remember this device"): once the code is verified the session slides with no cap; otherwise it ends `UNTRUSTED_SESSION_DURATION` after sign-in. It never skips the code |

```bash
curl -X POST "$BASE/api/auth/login" -H "$CT" -d '{
  "data": {
    "type": "sessions",
    "attributes": { "email": "jane@example.com", "password": "Passw0rd!" }
  }
}'
```

**Response — `202 Accepted`** — a `login-challenges` resource; the code is on its way to the account's
email (**"Your sign-in code"**, valid **5 minutes**):

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "login-challenges", "id": "0d9c6a3e-5b2f-4c1a-9e7d-3f8b2a1c4e6d",
    "attributes": {
      "challenge_token": "q0bX1n…43 characters",
      "email_masked": "j***@example.com",
      "expires_at": "2026-11-29T10:05:00Z",
      "resend_available_at": "2026-11-29T10:01:00Z",
      "resends_left": 3
    }
  },
  "links": { "self": "/api/auth/login" }
}
```

| Attribute | Meaning |
| --- | --- |
| `challenge_token` | send it back with the code in step 2; keep it in memory only (it dies with the challenge) |
| `email_masked` | where the code went, for the code screen ("We sent a code to j***@example.com") |
| `expires_at` | the code stops working then: back to the password step |
| `resend_available_at` / `resends_left` | [a resend of the code](#post-apiauthlogin-otp-resends): not before that time, at most that many |

A new login **ends the earlier pending ones** of the account: only the latest code works. So does a password
reset or change: a code sent before it no longer signs in. Supports `fields[login-challenges]`.

**Test accounts** (QA, an app-store reviewer, monitoring): an account the deployment lists in
`LOGIN_OTP_TEST_ACCOUNTS` gets the same `202` but **no email**; its code is a fixed one the operator hands out.
Such accounts always have an email under `.test` and can't be made through registration.

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 401 | `unauthorized` | `The email or password is incorrect.` — the **same** message for an unknown email and a wrong password, so an account's existence never leaks (also when the password was reset / changed while this login ran) |
| 401 | `account_inactive` | `Your account is no longer active.` — only **after** the password matched |
| 422 | `unprocessable_entity` | a field failed validation |
| 429 | `too_many_requests` | the email or the IP used up its failed logins, the IP its register + login budget, or the account its codes sent (see *Rate limits* above) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **no code was sent and no sign-in opened** (the password was right: the account's code budget is given back), retry after the `Retry-After` header (seconds) |
| 500 | `internal_error` | DB failure |

### `POST /api/auth/login-otp-verifications`

Step 2 of every login: the code from the email turns the challenge into a **session**. The right code also
marks the account's email as **verified** (it proved the inbox).

**Request document** — `type` `login-otp-verifications`, no `id`:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `challenge_token` | string | yes | from step 1, ≤ 64 characters |
| `code` | string | yes | exactly 6 digits (`"042917"` — a string, leading zeros count) |
| `token_delivery` | string | no | `"cookie"` (the default; `null` and `""` count as absent) or `"body"`; any other value is a `422` on `/data/attributes/token_delivery` |

```bash
# a browser (cookies, the default)
curl -X POST "$BASE/api/auth/login-otp-verifications" -H "$CT" -c jar.txt -d '{
  "data": {
    "type": "login-otp-verifications",
    "attributes": { "challenge_token": "q0bX1n…", "code": "042917" }
  }
}'

# a native app / a script (the tokens in the body)
curl -X POST "$BASE/api/auth/login-otp-verifications" -H "$CT" -d '{
  "data": {
    "type": "login-otp-verifications",
    "attributes": { "challenge_token": "q0bX1n…", "code": "042917", "token_delivery": "body" }
  }
}'
```

**Response — `200 OK`** — the **account** as `data`; the token pair as `token_delivery` asks (see
[Cookies or body](#how-a-session-works)).

Cookie mode (no `token_delivery`, or `"cookie"`) — both cookies, and only the expiry times under `meta`:

```
Set-Cookie: app-access-token=eyJhbGciOi…; Path=/; Max-Age=604799; HttpOnly; SameSite=Lax
Set-Cookie: app-refresh-token=eyJhbGciOi…; Path=/api/auth; Max-Age=604799; HttpOnly; SameSite=Lax
```

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "users", "id": "1",
    "attributes": { "email": "jane@example.com", "name": "Jane Doe", "role": "user" }
  },
  "meta": {
    "access_token_expires_at": "2026-10-09T17:27:59.2966735+07:00",
    "refresh_token_expires_at": "2026-10-16T17:12:59.2976996+07:00"
  },
  "links": { "self": "/api/auth/login-otp-verifications" }
}
```

Body mode (`"token_delivery": "body"`) — **no** `Set-Cookie`; both tokens under `meta`:

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "users", "id": "1",
    "attributes": { "email": "jane@example.com", "name": "Jane Doe", "role": "user" }
  },
  "meta": {
    "access_token": "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9…",
    "access_token_expires_at": "2026-10-09T17:27:59.2966735+07:00",
    "refresh_token": "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9…",
    "refresh_token_expires_at": "2026-10-16T17:12:59.2976996+07:00"
  },
  "links": { "self": "/api/auth/login-otp-verifications" }
}
```

> **Changed by decision 0045** (breaking for non-browser clients): this used to set the cookies **and** return the
> tokens under `meta` for every caller. A client that reads `meta.access_token` / `meta.refresh_token` now sends
> `"token_delivery": "body"`.

Supports `fields[users]`. A code works **once**.

**Errors** — branch on `code`:

| Status | `code` | When → what to do |
| --- | --- | --- |
| 422 | `wrong_code` | `That code is incorrect.` — `source.pointer` `/data/attributes/code`; the challenge is still alive → let the user type again |
| 422 | `invalid_challenge` | `This sign-in has expired. Please sign in again.` (unknown, expired, already used, or ended by a newer login or a password reset / change) or `Too many wrong codes. Please sign in again.` (the **5th** wrong code of this challenge) — `source.pointer` `/data/attributes/challenge_token` → back to the password step |
| 401 | `account_inactive` | the account was deactivated meanwhile → back to the login screen |
| 422 | `unprocessable_entity` | a field failed validation (`code` not 6 digits, a missing token, a `token_delivery` other than `cookie` / `body`) |
| 429 | `too_many_requests` | 10 wrong codes / 1 h for the account across logins (see *Rate limits* above); with a `Retry-After` header (seconds) |
| 500 | `internal_error` | token signing / DB failure |

### `POST /api/auth/login-otp-resends`

Sends the code of a pending login again: a **new** code (the earlier one stops working), valid 5 minutes from now.
At most **3 resends** per login, each at least **60 s** after the last send (`resend_available_at`). Wrong codes
typed so far still count (a resend doesn't give the 5 tries back).

**Request document** — `type` `login-otp-resends`, no `id`:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `challenge_token` | string | yes | from step 1, ≤ 64 characters |

```bash
curl -X POST "$BASE/api/auth/login-otp-resends" -H "$CT" -d '{
  "data": { "type": "login-otp-resends", "attributes": { "challenge_token": "q0bX1n…" } }
}'
```

**Response — `200 OK`** — the same `login-challenges` resource as step 1, updated: the same `challenge_token`, a
new `expires_at` and `resend_available_at`, one fewer `resends_left`. A test account gets no email (its code is
the fixed one). Supports `fields[login-challenges]`.

**Errors** — branch on `code`:

| Status | `code` | When → what to do |
| --- | --- | --- |
| 429 | `too_many_requests` | `Please wait a moment before asking for a new code.` — before `resend_available_at`; `Retry-After` says how long. Or `We've sent too many sign-in codes. Please wait a few minutes and try again.` — the account's 5 codes / 15 min (with login) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **no new code** (the one already sent still works; nothing counted), retry after the `Retry-After` header (seconds) |
| 422 | `resend_limit_reached` | `No more codes can be sent for this sign-in. Please sign in again.` — `source.pointer` `/data/attributes/challenge_token`; the code already sent still works until it expires |
| 422 | `invalid_challenge` | the challenge is unknown, expired, used or ended by a newer login or a password reset / change → back to the password step |
| 401 | `account_inactive` | the account was deactivated meanwhile |
| 422 | `unprocessable_entity` | `challenge_token` missing or too long |
| 500 | `internal_error` | DB failure |

### `POST /api/auth/refresh`

Rotates the pair: spends the presented refresh token, issues a **new access + refresh token**, delivered
the way the old one came in: from the cookie → both cookies replaced, only the expiry times in `meta`; from a
`sessions` document → no `Set-Cookie`, both tokens in `meta` (see [Cookies or body](#how-a-session-works)). The
user is re-read, so the new access token carries the **current** role and a deactivated user gets none. A `401`
`session_expired`, `session_ended` or `account_inactive` also **clears both cookies** (`Max-Age=0`) — unless the
token came in a document (no `Set-Cookie` at all); `refresh_superseded` and a `500` leave them as they are.
A refresh whose client hung up before the server committed it is rolled back whole: the old refresh token still
works, so retry with it (no reuse, no sign-out). One that hung up after the commit has rotated: a retry with the old
token within 10 s is `refresh_superseded`, later it counts as reuse — single-flight and don't retry blindly. A token presented again after its rotation still ends its session, hang-up or not.

The refresh token is taken from the `app-refresh-token` cookie; **without the cookie**, send it in
an optional `sessions` document:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `refresh_token` | string | no (when the cookie is sent) | ≤ 4096 |

```bash
# browser-style (cookie jar from the login)
curl -X POST "$BASE/api/auth/refresh" -b jar.txt -c jar.txt

# token in the body
curl -X POST "$BASE/api/auth/refresh" -H "$CT" -d '{
  "data": { "type": "sessions", "attributes": { "refresh_token": "<meta.refresh_token>" } }
}'
```

**Response — `200 OK`** — a **meta-only** document.

From the cookie — the new cookies are set; `meta` has only the expiry times:

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": {
    "access_token_expires_at": "2026-10-09T17:27:59.4334119+07:00",
    "refresh_token_expires_at": "2026-10-16T17:12:59.4339876+07:00"
  },
  "links": { "self": "/api/auth/refresh" }
}
```

From a `sessions` document — no `Set-Cookie`; store **both** new tokens, the old refresh token is spent:

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": {
    "access_token": "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9…",
    "access_token_expires_at": "2026-10-09T17:27:59.4334119+07:00",
    "refresh_token": "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9…",
    "refresh_token_expires_at": "2026-10-16T17:12:59.4339876+07:00"
  },
  "links": { "self": "/api/auth/refresh" }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 401 | `session_expired` | `Your session has expired. Please log in again.` — no / invalid / expired token, an untrusted device past its session cap, an access token sent instead, an unknown token, or a **reused** spent token after the 10 s grace (which also revokes the session — see [How a session works](#how-a-session-works)) |
| 401 | `refresh_superseded` | `Your session was just refreshed by another request. Please try again.` — another request (another tab) rotated this token less than 10 s ago; the session is **alive** and that request already set the new cookies |
| 401 | `session_ended` | `Your session has ended. Please sign in again.` — the token's session was signed out (logout, a sign-out from another device, a password change or reset). Not treated as reuse: nothing else is revoked |
| 401 | `account_inactive` | `Your account is no longer active.` — the account was deactivated or deleted (checked before the session, as on every authenticated call) |
| 500 | `internal_error` | DB / token signing failure |

→ on `refresh_superseded`: retry the original call **once** with the cookies you now hold (a non-browser
client never received the other request's pair, so it signs in again). On any other `401` here: drop the
local state, go to the login screen. **Never retry a refresh in a loop.**

### `POST /api/auth/logout`

Revokes the presented refresh token's whole session (its refresh and access tokens) and clears both cookies. The token comes from
the cookie or the same optional `sessions` document as [refresh](#post-apiauthrefresh). A missing
or invalid token is **still a `204`** — logging out never fails from the client's point of view.

```bash
curl -X POST "$BASE/api/auth/logout" -b jar.txt -c jar.txt
```

**Response — `204 No Content`** (no body)

```
Set-Cookie: app-access-token=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax
Set-Cookie: app-refresh-token=; Path=/api/auth; Max-Age=0; HttpOnly; SameSite=Lax
```

**Errors:** a malformed `sessions` document (`400` / `409` / `422`, see [Request documents](#request-documents)); `500` (DB failure while revoking).

### `POST /api/auth/password-reset-requests`

"Forgot password": emails a link to `APP_BASE_URL/reset-password?token=…` (valid **1 hour**; asking again makes
the earlier links stop working). **Always `202`** with the same body, and in the same time: an unknown email,
a deactivated account, the per-address limit and even a server-side failure look exactly like a sent link, so
the endpoint never tells which emails have an account. The answer comes before anything is looked up; the
lookup, the link and the email all happen in the background afterwards.

```bash
curl -s -X POST "$BASE/api/auth/password-reset-requests" -H "$CT" \
  -d '{"data":{"type":"password-reset-requests","attributes":{"email":"jane@example.com"}}}'
```

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": { "message": "If an account exists for that email, we've sent a link to reset the password." },
  "links": { "self": "/api/auth/password-reset-requests" }
}
```

| Status | `code` | When |
| --- | --- | --- |
| 422 | `unprocessable_entity` | `email` missing or not an email |
| 429 | `too_many_requests` | the IP's budget (see *Rate limits*) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **nothing was done**, retry after the `Retry-After` header (seconds) |

### `POST /api/auth/password-resets`

Sets a new password with the link's `token` (the front end reads it from `?token=`). The link works **once**.
Every session of the account ends (every device signs in again), so does every pending login (a code already sent
stops working: `invalid_challenge`), the email counts as verified (the link proved it), and the owner gets a *"Your password was changed"* email. **`204`**, no body.

```bash
curl -s -X POST "$BASE/api/auth/password-resets" -H "$CT" \
  -d '{"data":{"type":"password-resets","attributes":{"token":"<from the link>","password":"N3w-Passw0rd"}}}'
```

| Status | `code` | When |
| --- | --- | --- |
| 422 | `invalid_token` | `This link is invalid or has expired. Ask for a new one.` — `source.pointer` `/data/attributes/token`: unknown, already used or expired |
| 422 | `unprocessable_entity` | `password` under 8 characters, over 72 bytes or with a character Unicode hasn't assigned yet, `token` missing or over 64 characters |
| 429 | `too_many_requests` | the IP's budget (see *Rate limits*) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **nothing was done** — the link isn't spent, retry after the `Retry-After` header (seconds) |

```json
{
  "jsonapi": { "version": "1.1" },
  "errors": [
    {
      "status": "422", "code": "invalid_token", "title": "Unprocessable Entity",
      "detail": "This link is invalid or has expired. Ask for a new one.",
      "source": { "pointer": "/data/attributes/token" }
    }
  ]
}
```

### `POST /api/auth/password-changes`

Changes the caller's password (an access token is required). Every **other** device is signed out at once; this
one stays signed in. Every pending login of the account ends (a code already sent stops working:
`invalid_challenge`). The owner gets a *"Your password was changed"* email. **`204`**, no body.

```bash
curl -s -X POST "$BASE/api/auth/password-changes" -H "$CT" -H "Authorization: Bearer $TOKEN" \
  -d '{"data":{"type":"password-changes","attributes":{"current_password":"Passw0rd!","password":"N3w-Passw0rd"}}}'
```

| Status | `code` | When |
| --- | --- | --- |
| 422 | `wrong_password` | `The current password is incorrect.` — `source.pointer` `/data/attributes/current_password` |
| 422 | `unprocessable_entity` | a password missing, the new one under 8 characters or with a character Unicode hasn't assigned yet, either over 72 bytes |
| 429 | `too_many_requests` | `Too many wrong attempts. Please wait a few minutes and try again.` — 5 wrong current passwords / 15 min per account (then one more every 3 min), the right one too until a try comes back; with a `Retry-After` header (seconds) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **nothing was done** — the password is unchanged, no attempt counted, retry after the `Retry-After` header (seconds) |

### `POST /api/auth/email-verifications`

Registering emails a link to `APP_BASE_URL/verify-email?token=…` (valid **24 hours**). The front end posts its
`token` here; the account's email then counts as verified (`email_verified` in [`GET /api/me`](#get-apime)).
The link works **once**. **`204`**, no body. Signing in verifies the email too (the login code proves the
inbox), so a signed-in user's email is always verified.

```bash
curl -s -X POST "$BASE/api/auth/email-verifications" -H "$CT" \
  -d '{"data":{"type":"email-verifications","attributes":{"token":"<from the link>"}}}'
```

| Status | `code` | When |
| --- | --- | --- |
| 422 | `invalid_token` | `This link is invalid or has expired. Ask for a new one.` — `source.pointer` `/data/attributes/token` |
| 422 | `unprocessable_entity` | `token` missing or over 64 characters |

### `POST /api/me/email-verification-requests`

Emails the caller a new verification link (the earlier ones stop working). No body is needed; an empty
`{"data":{"type":"email-verification-requests"}}` is accepted. **`202`**:

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": { "message": "We've sent a new verification link." },
  "links": { "self": "/api/me/email-verification-requests" }
}
```

| Status | `code` | When |
| --- | --- | --- |
| 409 | `email_already_verified` | `Your email is already verified.` |
| 429 | `too_many_requests` | `Too many attempts. Please wait a few minutes and try again.` — 3 links / 1 h per account; with a `Retry-After` header (seconds) |
| 503 | `server_busy` | `We're handling a lot of requests right now. Please try again in a few seconds.` — the server's queue for this work is full; **nothing was done**, retry after the `Retry-After` header (seconds) |

### `GET /api/me`

Any authenticated user. The caller's own account, read **live** from the database — `role` here may
be newer than the token's `role` claim.

```bash
curl -X GET "$BASE/api/me" -H "Authorization: Bearer $TOKEN"
```

**Response — `200 OK`**

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "users", "id": "1",
    "attributes": {
      "created_at": "2026-10-09T10:12:58.940147Z",
      "email": "jane@example.com",
      "name": "Jane Doe",
      "role": "user"
    }
  },
  "links": { "self": "/api/me" }
}
```

**Errors:** `401` (no / bad token, inactive account), `404` `Your account was not found.`, `500`.

---

### `GET /api/me/sessions`

The caller's signed-in devices: one `sessions` resource per **live** login (not signed out, and still able to
refresh). The `id` is the session id to sign it out with.

| Attribute | Type | Meaning |
| --- | --- | --- |
| `user_agent` | string | the browser / app of the last login or refresh |
| `client_ip` | string | its IP at that time |
| `trusted` | bool | logged in with `trust_device` |
| `created_at` / `last_used_at` | RFC 3339 | the login / the last refresh |
| `expires_at` | RFC 3339 or `null` | when an untrusted session ends; `null` = trusted, no cap |
| `current` | bool | the session of this request's own access token |

Query: `sort` = `last_used_at` / `created_at` (`-` for descending; default `-last_used_at`),
`fields[sessions]`. No include, filter or pagination (`400`).

```bash
curl -s "$BASE/api/me/sessions" -H "Authorization: Bearer $TOKEN"
```

```json
{
  "jsonapi": { "version": "1.1" },
  "data": [
    {
      "type": "sessions", "id": "6a1f0c9e-3b52-4d8e-9a10-5c2e7f4b8d31",
      "attributes": {
        "user_agent": "Mozilla/5.0 …", "client_ip": "203.0.113.7", "trusted": false,
        "created_at": "2026-11-11T08:00:00Z", "last_used_at": "2026-11-11T09:30:00Z",
        "expires_at": "2026-11-18T08:00:00Z", "current": true
      }
    }
  ],
  "links": { "self": "/api/me/sessions" }
}
```

### `DELETE /api/me/sessions/{id}`

Signs one of the caller's devices out: its refresh token stops working and its access token is a `401`
*"Your session has ended. Please sign in again."* on its next call. **`204`**, no body. Signing out the
**current** session is a logout: the auth cookies are cleared too.

| Status | `code` | When |
| --- | --- | --- |
| 404 | `not_found` | `That session doesn't exist.` — not a UUID, someone else's, or already signed out / expired |

```bash
curl -s -X DELETE "$BASE/api/me/sessions/6a1f0c9e-3b52-4d8e-9a10-5c2e7f4b8d31" -H "Authorization: Bearer $TOKEN"
```

---

## Response conventions

### Success

Every body has `jsonapi.version` and `links.self`; the payload is `data` (one resource or an array),
plus `included` and `meta` when there are any.

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "notes", "id": "1",
    "attributes": { "title": "Groceries", "body": "milk, eggs", "created_at": "…", "updated_at": "…" },
    "relationships": { "created_by": { "data": { "type": "users", "id": "1" } } }
  },
  "included": [
    { "type": "users", "id": "1", "attributes": { "email": "jane@example.com", "name": "Jane Doe" } }
  ],
  "links": { "self": "/api/notes/1" }
}
```

- **Ids are strings.**
- **Timestamps** are RFC 3339; resource timestamps are UTC (`2026-10-09T10:12:59.318351Z`).
- **`included`** carries each related resource **once**, and never one that's also primary data.
- A **create** is `201` with a `Location` header; a **delete** / **logout** is `204` with no body.
- A response with no primary data (refresh, `/healthz`, `/readyz`) is **meta-only**.

### Error

```json
{
  "jsonapi": { "version": "1.1" },
  "errors": [
    {
      "status": "404",
      "code": "not_found",
      "title": "Not Found",
      "detail": "We couldn't find that note. It may have been removed."
    }
  ]
}
```

Every `detail` is **user-safe text** (never a stack trace or SQL) — show it as-is. When the error
is about one part of the request, `source` says which — **exactly one** of:

| `source` member | Points at | Example |
| --- | --- | --- |
| `pointer` | a member of the request document (JSON Pointer) | `/data/attributes/title`, `/data/id` |
| `parameter` | a query parameter | `sort`, `filter[is_active]` |
| `header` | a request header | `Content-Type`, `Accept` |

Several errors share the HTTP status when they have the same one; otherwise the response is `400`
(all `4xx`) or `500`.

**A client that hangs up stops its request** (decision 0046): its queries are cancelled and a write not yet
committed is rolled back whole — committed whole or not at all, never half. Such a request is recorded as `499`
(nginx's "client closed request") in the server's logs and metrics; no client receives it. A client that timed out
can retry: what it abandoned before the commit didn't happen.

### Request ids

**Every response** — success, error, `404` / `405`, even a crash — carries an `X-Request-ID` header,
and every server log line that request writes has the same `request_id`. A well-formed id the client
(or a proxy) sends in `X-Request-ID` is kept (letters, digits and `._:-`, at most 128 characters);
anything else is replaced with a new UUID.

- **Show it next to error messages**, e.g. *"We couldn't save that note. (ref: 3f2a9c1e…)"*. When a
  user reports it, one search of the logs finds everything that request did.
- A **cross-origin** browser client can only read the header if the server (or the proxy in front of
  it) sends `Access-Control-Expose-Headers: X-Request-ID`.

```bash
curl -i "$BASE/api/notes/999" -H "Authorization: Bearer $TOKEN"
# HTTP/1.1 404 Not Found
# X-Request-ID: 3f2a9c1e-7b4d-4e0a-9f1b-2c3d4e5f6a7b
```

### Security headers

**Every response** — success, error, `404` / `405`, a crash, a CORS preflight, `/healthz`, `/readyz` — carries:

| Header | Value |
| --- | --- |
| `Cache-Control` | `no-store` |
| `X-Content-Type-Options` | `nosniff` |
| `X-Frame-Options` | `DENY` |
| `Content-Security-Policy` | `default-src 'none'; frame-ancestors 'none'` |
| `Referrer-Policy` | `no-referrer` |

- **Nothing is cached**, by the browser or a proxy: every `GET` reaches the server. A client that wants to
  avoid repeat calls keeps the data in its own state (or a query cache), not the HTTP cache.
- The API's answers can't be framed, and one opened in a tab runs nothing.
- `Strict-Transport-Security` (HSTS) is sent by the reverse proxy in front of the API, where TLS ends.

### Validation error

A failed rule is **422 Unprocessable Entity**, one error per field, each with its `source.pointer`
(so the form can put the message under the right input):

```json
{
  "jsonapi": { "version": "1.1" },
  "errors": [
    { "status": "422", "code": "unprocessable_entity", "title": "Unprocessable Entity",
      "detail": "Name cannot be blank.", "source": { "pointer": "/data/attributes/name" } },
    { "status": "422", "code": "unprocessable_entity", "title": "Unprocessable Entity",
      "detail": "Email must be a valid email address.", "source": { "pointer": "/data/attributes/email" } },
    { "status": "422", "code": "unprocessable_entity", "title": "Unprocessable Entity",
      "detail": "Password must be at least 8 characters long.", "source": { "pointer": "/data/attributes/password" } }
  ]
}
```

**Password length is in bytes.** bcrypt reads at most 72 bytes. Plain letters, digits and symbols are one byte
each, an accented letter (`é`) two, a Chinese / Japanese character three, an emoji three or more (a combined one —
skin tone, flag, family — is much longer) — so 40 accented letters are 40 characters but 80 bytes.
Passwords are stored in Unicode NFC (decision 0019): an "é" sent as "e" + a combining accent (macOS, some phone
keyboards) is stored as the two-byte "é", so a password set since then signs in from any device whichever form it
sends. A **new** password (register, reset, change's new one) is counted in that NFC form. A password being
**checked** (login, change's current one) passes the limit when it fits either as sent or in NFC. A password set
before 0019 from the decomposed form signs in from that form and is upgraded on that login; until then the
composed form doesn't match it. Over the limit is a
`422` "<Label> must be at most 72 bytes (accented letters, non-Latin scripts and emoji take more than one byte
each)." on the field's own pointer: register, login and password reset → "Password", `/data/attributes/password`;
password change → "Current password" (`/data/attributes/current_password`) or "New password"
(`/data/attributes/password`). A form can count `new TextEncoder().encode(pw.normalize('NFC')).length` to warn
early — the NFC form, as the server counts a new password: a few characters (Devanagari `क़` U+0958 and its
kin) grow when normalized, so the bytes as typed can fit while the stored form doesn't.

**A new password can't hold a character Unicode hasn't assigned yet** (register, reset, change's new one): it is a
`422` "<Label> contains a character that isn't in Unicode yet; remove it." on the same pointers. Unicode keeps the normalized form stable only for
assigned characters, so such a password could stop matching after a server upgrade. "Assigned" means in the
server's Unicode version (**15.0** today; it moves with server upgrades): letters, digits, symbols and emoji up to
15.0 pass, joiners and variation selectors included, but an emoji newer than that (Unicode 16 / 17, which recent
phone and desktop emoji pickers already offer) is refused until the server moves to a newer version. A password
being checked (login, change's current one) is never refused for it.

The `detail` names the field by its **label**, not its JSON name: `title` → "Title", `body` →
"Content", `name` → "Name", `email` → "Email", `password` → "Password" (password change: "New password"),
`current_password` → "Current password", `token` → "Token", `refresh_token` → "Refresh token", `trust_device` → "Trust device", `token_delivery` → "Token delivery",
`is_active` → "Active flag".

### Request documents

Every body is a JSON:API document with **one resource object** under `data`:

```json
{ "data": { "type": "notes", "id": "1", "attributes": { "title": "…" } } }
```

| Problem | Status | `detail` / `source.pointer` |
| --- | --- | --- |
| a body larger than the endpoint accepts (1 MiB unless the endpoint says otherwise) | 413 | `The request body is larger than this endpoint accepts (1048576 bytes).` — no pointer (`request_too_large`) |
| not JSON | 400 | `The request body is not valid JSON.` |
| no `data`, or `data` isn't one object | 400 | `The request body must be a JSON:API document with a data member.` — `/data` |
| wrong `type` | 409 | `This endpoint takes "notes" resources.` — `/data/type` |
| an `id` on a create | 403 | `Client-generated ids aren't supported.` — `/data/id` |
| an update without `id`, or an `id` other than the URL's | 409 | `The id in the body doesn't match the URL.` — `/data/id` |
| any `relationships` | 403 | `Relationships can't be set on this endpoint.` — `/data/relationships` |
| an attribute the endpoint doesn't take (read-only / unknown) | 403 | `"role" can't be set on this endpoint.` — `/data/attributes/role` |
| an attribute of the wrong JSON type (`"title": 5`) | 422 | `/data/attributes/title` |
| a failed rule | 422 | one per field — see [Validation error](#validation-error) |

### Query parameters

Each endpoint accepts only what its section lists. Anything else **reserved by JSON:API** (an
all-lowercase name such as `foo` or `page`) is a **400** with `source.parameter`; a name with any
other character (`_t`, `cacheBust`) is implementation-specific and **ignored**.

| Parameter | Meaning |
| --- | --- |
| `include` | comma list of relationships to expand into `included`. Each endpoint has a **default** (notes: `created_by`); `include=` (empty) expands nothing |
| `fields[TYPE]` | sparse fieldsets: comma list of the attributes / relationships of `TYPE` to return, e.g. `fields[notes]=title&fields[users]=name` |
| `sort` | **one** field, `-` prefix for descending, e.g. `-created_at` |
| `page[number]` / `page[size]` | 1-based page / size. Clamped, never rejected: number < 1 → 1, number > 21474837 → 21474837 (any page past the data is empty), size < 1 → 20, size > 100 → 100 |
| `filter[NAME]` | the endpoint's filters |

A paginated list answers with `meta` and four pagination links (`null` when there's no such page):

```json
"meta": { "page": 1, "page_size": 1, "total": 2, "total_page": 2 },
"links": {
  "self":  "/api/notes?page[size]=1",
  "first": "/api/notes?page%5Bnumber%5D=1&page%5Bsize%5D=1",
  "last":  "/api/notes?page%5Bnumber%5D=2&page%5Bsize%5D=1",
  "prev":  null,
  "next":  "/api/notes?page%5Bnumber%5D=2&page%5Bsize%5D=1"
}
```

The links keep the request's other parameters (filters, sort, fields) — follow them as-is.

### Error code reference

| `code` | HTTP | Meaning |
| --- | --- | --- |
| `bad_request` | 400 | Malformed body / unsupported or invalid query parameter |
| `unauthorized` | 401 | Missing / invalid / expired access token (→ refresh once, retry); wrong login credentials; a missing / wrong API key |
| `session_expired` | 401 | Refresh: no usable refresh token (missing, invalid, expired, unknown, past the session cap, reused) → log in again |
| `refresh_superseded` | 401 | Refresh: another request rotated this token a moment ago; the session is alive → retry the original call |
| `session_ended` | 401 | The session was signed out (logout, another device, password change / reset) → log in again |
| `account_inactive` | 401 | The account is deactivated or deleted → log in again |
| `wrong_code` | 422 | Login step 2: a wrong code on a live challenge → type it again |
| `invalid_challenge` | 422 | Login step 2 / resend: the challenge can't take a code any more (expired, used, ended by a newer login or a password reset / change, 5 wrong codes) → back to the password step |
| `resend_limit_reached` | 422 | Login code resend: the 3 resends of this login are used; the last code still works until it expires |
| `forbidden` | 403 | Not an admin on `/api/admin`; a client-generated id, a relationship or a read-only attribute in the body |
| `not_found` | 404 | Unknown route — a path with an extra or missing trailing `/` included (`/api/notes/`): never redirected; a missing / deleted / **someone else's** note; a non-numeric path id |
| `method_not_allowed` | 405 | e.g. `PUT /api/notes/1` (updates are `PATCH`) |
| `not_acceptable` | 406 | See [Content negotiation](#content-negotiation) |
| `conflict` | 409 | Wrong resource `type`; body `id` ≠ URL id; an admin deactivating themselves |
| `request_too_large` | 413 | The request body is over the endpoint's limit (1 MiB unless the endpoint says otherwise; the `detail` names it). Headers over 64 KiB are refused by the server itself with a bare **431**, before the API runs |
| `unsupported_media_type` | 415 | See [Content negotiation](#content-negotiation) |
| `unprocessable_entity` | 422 | A field failed validation / has the wrong JSON type |
| `too_many_requests` | 429 | A rate limit (per IP, failed logins per email / per IP, sign-in codes sent / wrong codes per account, wrong current passwords, verification links); always with a `Retry-After` header (seconds) |
| `internal_error` | 500 | Unexpected server error (`Something went wrong, please try again.`) — also a panic |
| `server_busy` | 503 | The background queue for the endpoint's work is full (register, login, code resends, forgot / reset / change password, a new verification link): nothing was done; always with a `Retry-After` header (seconds) — retry the same request after it |
| `not_ready` | 503 | `GET /readyz` only: the instance can't reach its database (`The service can't reach its database.`) → take it out of rotation, retry later |

---

## Enums

| Field | Value | Description |
| --- | --- | --- |
| `role` | `user` | default — notes only; what [register](#post-apiauthregister) always creates |
| `role` | `admin` | may also call `/api/admin/*`. Granted directly in the database (no endpoint) |

---

## Notes

A note belongs to the user who created it. **Not-yours reads as not-found**: another user's note
answers exactly like a missing or deleted one (`404`, same message), so its existence never leaks.
Deleting is a **soft delete** — the row stays, the note disappears from every endpoint.

### The `notes` resource

| Member | Type | Description |
| --- | --- | --- |
| `id` | string | Note primary key |
| `title` | string | ≤ 255, not blank |
| `body` | string | ≤ 10 000, may be `""` |
| `created_at` / `updated_at` | string | RFC 3339, UTC; `updated_at` moves on every update |
| `relationships.created_by` | → `users` | the creator (always the caller) |

`included` `users` resource: `name`, `email`.

Every note endpoint supports `include` (allowed: `created_by`, **default** `created_by`) and
`fields[notes]` / `fields[users]`.

### 1. Create note

```
POST /api/notes
```

**Request document** — `type` `notes`, no `id`:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `title` | string | yes | not blank, ≤ 255; trimmed |
| `body` | string | no | ≤ 10 000; omitted ⇒ `""` |

```bash
curl -X POST "$BASE/api/notes" -H "Authorization: Bearer $TOKEN" -H "$CT" -d '{
  "data": { "type": "notes", "attributes": { "title": "Groceries", "body": "milk, eggs" } }
}'
```

**Response — `201 Created`**, `Location: /api/notes/1`

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "notes", "id": "1",
    "attributes": {
      "body": "milk, eggs",
      "created_at": "2026-10-09T10:12:59.318351Z",
      "title": "Groceries",
      "updated_at": "2026-10-09T10:12:59.318351Z"
    },
    "relationships": { "created_by": { "data": { "type": "users", "id": "1" } } }
  },
  "included": [
    { "type": "users", "id": "1", "attributes": { "email": "jane@example.com", "name": "Jane Doe" } }
  ],
  "links": { "self": "/api/notes" }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 403 | `forbidden` | an `id` in the body (`Client-generated ids aren't supported.`), a `relationships` member, an unknown attribute |
| 409 | `conflict` | `type` isn't `notes` |
| 422 | `unprocessable_entity` | `Title is required.` / `Title cannot be blank.` / `Title must be at most 255 characters long.` / `Content must be at most 10000 characters long.` |
| 401 / 500 | | |

### 2. List notes

```
GET /api/notes
```

The caller's live notes.

**Query parameters** — all optional:

| Param | Rules | Default |
| --- | --- | --- |
| `filter[q]` | case-insensitive substring of `title` **or** `body`, matched literally (`%`, `_` and `\` are plain characters); surrounding spaces trimmed, blank = no filter | — |
| `sort` | one of `created_at`, `updated_at`, `title`, each optionally `-`-prefixed | `-created_at` (newest first) |
| `page[number]` / `page[size]` | see [Query parameters](#query-parameters) | `1` / `20` (max `100`) |
| `include` | `created_by` | `created_by` |
| `fields[notes]` / `fields[users]` | sparse fieldsets | all |

```bash
# default — newest first, creator included
curl -g "$BASE/api/notes" -H "Authorization: Bearer $TOKEN"

# search "egg", A→Z by title, titles only, no included
curl -g "$BASE/api/notes?filter[q]=egg&sort=title&fields[notes]=title&include=" -H "Authorization: Bearer $TOKEN"

# second page of 10, oldest first
curl -g "$BASE/api/notes?sort=created_at&page[number]=2&page[size]=10" -H "Authorization: Bearer $TOKEN"
```

(`-g` stops curl from treating `[` `]` as a URL glob.)

**Response — `200 OK`** (`?page[size]=1`)

```json
{
  "jsonapi": { "version": "1.1" },
  "data": [
    {
      "type": "notes", "id": "2",
      "attributes": {
        "body": "",
        "created_at": "2026-10-09T10:12:59.330201Z",
        "title": "Ideas",
        "updated_at": "2026-10-09T10:12:59.330201Z"
      },
      "relationships": { "created_by": { "data": { "type": "users", "id": "1" } } }
    }
  ],
  "included": [
    { "type": "users", "id": "1", "attributes": { "email": "jane@example.com", "name": "Jane Doe" } }
  ],
  "meta": { "page": 1, "page_size": 1, "total": 2, "total_page": 2 },
  "links": {
    "self": "/api/notes?page[size]=1",
    "first": "/api/notes?page%5Bnumber%5D=1&page%5Bsize%5D=1",
    "last": "/api/notes?page%5Bnumber%5D=2&page%5Bsize%5D=1",
    "prev": null,
    "next": "/api/notes?page%5Bnumber%5D=2&page%5Bsize%5D=1"
  }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 400 | `bad_request` | `Can't sort by "body". Allowed values: created_at, updated_at, title.` (`source.parameter` `sort`); `Sort by one field at a time.`; `Can't include "x". Allowed values: created_by.`; `fields[x]` for a type the response doesn't carry; any other lowercase parameter — `"foo" is not a supported query parameter.` |
| 401 / 500 | | |

### 3. Get note

```
GET /api/notes/{id}
```

```bash
curl -g "$BASE/api/notes/1" -H "Authorization: Bearer $TOKEN"

# title + creator name only
curl -g "$BASE/api/notes/1?fields[notes]=title,created_by&fields[users]=name" -H "Authorization: Bearer $TOKEN"
```

**Response — `200 OK`** — the [`notes` resource](#the-notes-resource), same shape as
[create](#1-create-note), `links.self` = `/api/notes/1`. With the sparse fieldsets above:

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "notes", "id": "1",
    "attributes": { "title": "Groceries" },
    "relationships": { "created_by": { "data": { "type": "users", "id": "1" } } }
  },
  "included": [ { "type": "users", "id": "1", "attributes": { "name": "Jane Doe" } } ],
  "links": { "self": "/api/notes/1?fields[notes]=title,created_by&fields[users]=name" }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 404 | `not_found` | missing, deleted or someone else's note — `We couldn't find that note. It may have been removed.`; a non-numeric id (`/api/notes/abc`) — `That note was not found.` |
| 400 | `bad_request` | an unsupported query parameter |
| 401 / 500 | | |

### 4. Update note

```
PATCH /api/notes/{id}
```

**Partial**: an attribute left out keeps its current value. The note is locked (`FOR UPDATE`)
for the update, then read back.

**Request document** — `type` `notes`, `id` **required** and equal to the URL's:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `title` | string | no | not blank, ≤ 255; trimmed |
| `body` | string | no | ≤ 10 000; `""` clears it |

```bash
curl -X PATCH "$BASE/api/notes/1" -H "Authorization: Bearer $TOKEN" -H "$CT" -d '{
  "data": { "type": "notes", "id": "1", "attributes": { "title": "Groceries (week 2)" } }
}'
```

**Response — `200 OK`** — the updated note (`body` unchanged, `updated_at` moved):

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "notes", "id": "1",
    "attributes": {
      "body": "milk, eggs",
      "created_at": "2026-10-09T10:12:59.318351Z",
      "title": "Groceries (week 2)",
      "updated_at": "2026-10-09T10:12:59.388563Z"
    },
    "relationships": { "created_by": { "data": { "type": "users", "id": "1" } } }
  },
  "included": [
    { "type": "users", "id": "1", "attributes": { "email": "jane@example.com", "name": "Jane Doe" } }
  ],
  "links": { "self": "/api/notes/1" }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 404 | `not_found` | missing, deleted or someone else's note (nothing is changed) |
| 409 | `conflict` | no `id`, or `The id in the body doesn't match the URL.`; `type` isn't `notes` |
| 403 | `forbidden` | a `relationships` member, an unknown attribute |
| 422 | `unprocessable_entity` | `Title cannot be blank.`, length limits, a wrong JSON type |
| 405 | `method_not_allowed` | `PUT` instead of `PATCH` |
| 401 / 500 | | |

### 5. Delete note

```
DELETE /api/notes/{id}
```

Soft-deletes the note (`deleted_at` / `deleted_by` are set). Takes no query parameters.

```bash
curl -X DELETE "$BASE/api/notes/2" -H "Authorization: Bearer $TOKEN"
```

**Response — `204 No Content`** (no body)

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 404 | `not_found` | missing, **already deleted**, or someone else's note — deleting twice is a `404` the second time |
| 401 / 500 | | |

---

## Administration

Every `/api/admin/*` endpoint requires a caller whose **stored** role is `admin`, read on every request (not
the token's `role` claim); a plain user — or an admin demoted since the token was issued — gets `403`
`You don't have access to this.`

### The `users` resource (admin)

| Attribute | Type | Description |
| --- | --- | --- |
| `id` | string | User primary key |
| `name` / `email` | string | |
| `role` | string | `user` / `admin` ([Enums](#enums)) |
| `is_active` | boolean | `false` ⇒ can't log in or refresh, and every access token they hold is rejected on its next call |
| `created_at` / `updated_at` | string | RFC 3339, UTC |

Supports `fields[users]`.

### 6. List users (admin)

```
GET /api/admin/users
```

Every user, active or not.

| Param | Rules | Default |
| --- | --- | --- |
| `filter[q]` | case-insensitive substring of `name` **or** `email`, matched literally (`%`, `_` and `\` are plain characters); surrounding spaces trimmed, blank = no filter | — |
| `filter[is_active]` | `true` / `false` (also `1` / `0`); anything else → 400 | — (both) |
| `sort` | one of `created_at`, `name`, `email`, each optionally `-`-prefixed | `-created_at` |
| `page[number]` / `page[size]` | see [Query parameters](#query-parameters) | `1` / `20` (max `100`) |
| `fields[users]` | sparse fieldset | all |

```bash
curl -g "$BASE/api/admin/users?filter[is_active]=true&sort=name&page[size]=1" -H "Authorization: Bearer $TOKEN"
```

**Response — `200 OK`**

```json
{
  "jsonapi": { "version": "1.1" },
  "data": [
    {
      "type": "users", "id": "3",
      "attributes": {
        "created_at": "2026-10-09T10:12:59.444668Z",
        "email": "admin@example.com",
        "is_active": true,
        "name": "Admin",
        "role": "admin",
        "updated_at": "2026-10-09T10:12:59.444668Z"
      }
    }
  ],
  "meta": { "page": 1, "page_size": 1, "total": 2, "total_page": 2 },
  "links": {
    "self": "/api/admin/users?page[size]=1&filter[is_active]=true&sort=name",
    "first": "/api/admin/users?filter%5Bis_active%5D=true&page%5Bnumber%5D=1&page%5Bsize%5D=1&sort=name",
    "last": "/api/admin/users?filter%5Bis_active%5D=true&page%5Bnumber%5D=2&page%5Bsize%5D=1&sort=name",
    "prev": null,
    "next": "/api/admin/users?filter%5Bis_active%5D=true&page%5Bnumber%5D=2&page%5Bsize%5D=1&sort=name"
  }
}
```

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 400 | `bad_request` | `filter[is_active] must be true or false.` (`source.parameter` `filter[is_active]`); a bad `sort`; an unsupported parameter |
| 403 | `forbidden` | not an admin |
| 401 / 500 | | |

### 7. Update user (admin)

```
PATCH /api/admin/users/{userId}
```

Activates or deactivates a user. Only `is_active` is writable — `name`, `email` and `role` are a
`403`. A document with no attributes changes nothing and just returns the user.

**Request document** — `type` `users`, `id` required and equal to the URL's:

| Attribute | Type | Required | Rules |
| --- | --- | --- | --- |
| `is_active` | boolean | no | an admin can't set **their own** to `false` |

```bash
curl -X PATCH "$BASE/api/admin/users/1" -H "Authorization: Bearer $TOKEN" -H "$CT" -d '{
  "data": { "type": "users", "id": "1", "attributes": { "is_active": false } }
}'
```

**Response — `200 OK`**

```json
{
  "jsonapi": { "version": "1.1" },
  "data": {
    "type": "users", "id": "1",
    "attributes": {
      "created_at": "2026-10-09T10:12:58.940147Z",
      "email": "jane@example.com",
      "is_active": false,
      "name": "Jane Doe",
      "role": "user",
      "updated_at": "2026-10-09T10:12:59.477105Z"
    }
  },
  "links": { "self": "/api/admin/users/1" }
}
```

The deactivated user is cut off on their **next request** (`401` `Your account is no longer
active.`), and their refresh tokens stop working.

**Errors**

| Status | `code` | When |
| --- | --- | --- |
| 404 | `not_found` | `That user was not found.` (also a non-numeric `userId`) |
| 409 | `conflict` | `You can't deactivate your own account.`; body `id` ≠ URL id; `type` isn't `users` |
| 403 | `forbidden` | not an admin; a non-writable attribute (`"role" can't be set on this endpoint.`) |
| 422 | `unprocessable_entity` | `is_active` isn't a boolean |
| 401 / 500 | | |

---

## Health

### `GET /healthz`

Unauthenticated liveness probe, outside `/api` (no content negotiation). `version` is the build's
`main.Version`, baked in from the `VERSION` file by `build.sh` (`dev` under `make run`).

```bash
curl "$BASE/healthz"
```

**Response — `200 OK`**

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": { "status": "up", "version": "1.0.0" },
  "links": { "self": "/healthz" }
}
```

It checks nothing but the process: it stays `200` while the database is down (restarting the app wouldn't fix
that). Ask `/readyz` whether the instance can serve.

### `GET /readyz`

Unauthenticated readiness probe, outside `/api` (no content negotiation, no rate limit): can this instance serve
requests now? It runs a `SELECT 1` through the app's own pool and answers within 2 s. One check runs at a time and
its result answers every probe for 1 s, so polling it often (or a flood of it) costs the database one query a
second at most; a status can therefore be up to 1 s old. For a load balancer or an orchestrator taking an instance
out of rotation, and for a person checking a host.

```bash
curl "$BASE/readyz"
```

**Response — `200 OK`**

```json
{
  "jsonapi": { "version": "1.1" },
  "meta": { "status": "ready" },
  "links": { "self": "/readyz" }
}
```

**Errors**

| Status | `code` | When |
|---|---|---|
| 503 | `not_ready` | The database can't be reached, or didn't answer within 2 s. Detail: "The service can't reach its database." Why is in the server log only. |

---

## Client guide

### A typical browser session

1. Sign in in two steps, with `credentials: "include"`: `POST /api/auth/login` → `202` `login-challenges` (keep
   `challenge_token` in memory, show the code screen with `email_masked`; offer
   `POST /api/auth/login-otp-resends` from `resend_available_at`), then `POST /api/auth/login-otp-verifications`
   with the code → cookies are set; keep `data` (the account). `invalid_challenge` → back to the password step.
2. `GET /api/me` for the live role → show / hide the admin menu.
3. Call the API with `credentials: "include"` — no `Authorization` header needed.
4. On a `401` `unauthorized`: call `POST /api/auth/refresh` **once** (single-flight across tabs), then
   retry the original call. Refresh `refresh_superseded` → retry the original call once (another tab
   already refreshed).
5. Any other `401` (`session_expired`, `session_ended`, `account_inactive`, from refresh or any call) →
   go to the login screen. Branch on `code`, never on `detail`.
6. `POST /api/auth/logout` on sign-out.
7. On any error, show `errors[].detail` with the response's `X-Request-ID` as a *"ref: …"* the user
   can quote to support ([Request ids](#request-ids)).

### A non-browser client (mobile, service)

Same flow, but send `"token_delivery": "body"` with the login-code verification (step 2) and store
`meta.access_token` / `meta.refresh_token` from its answer (no cookie is set), send
`Authorization: Bearer <access_token>`, and refresh with the token in a `sessions` document (the answer carries
the new pair in `meta`, again without a cookie). After
every refresh **replace both** stored tokens — the old refresh token is spent, and presenting it
again later logs the session out.

### Current limitations

- No way to change a user's role over the API.
