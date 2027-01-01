---
paths:
  - "internal/features/**/handler*.go"
  - "internal/features/**/route.go"
  - "internal/features/**/dto.go"
  - "internal/features/**/service.go"
  - "internal/shared/jsonapi/**"
  - "internal/shared/handlerutil/**"
  - "internal/shared/apperror/**"
  - "internal/shared/pagination/**"
  - "internal/shared/validation/**"
  - "internal/platform/middleware/**"
  - "internal/platform/server/**"
---
# Request flow and JSON:API

Moved verbatim from CLAUDE.md on 2026-11-04. Related rules: logging.md (how errors and requests are logged),
auth.md (`AccessTokenMiddleware`, the auth documents). What applies everywhere is in the root CLAUDE.md.

### Request flow

0. Every route (404 / 405 / panic included) runs `RequestID` → `Tracing` (only when tracing is on, decision 0049; see
   logging.md *Tracing*) → `SecurityHeaders` → `MaxBody` → `AccessLog` →
   `Metrics` (decision 0038, see logging.md *Metrics*) → `ActivityLog` (see logging.md) → `Recovery` (ours, never gin's:
   gin's dumps the request headers — the session cookies — in debug mode and on a broken pipe; one `panic recovered`
   record with the stack, the panic hook, the JSON:API 500 unless the response started — a 500 even when the client
   hung up, never 499 (decision 0046); a broken pipe is a warning, decision 0040) → `CORS`; the engine trusts only
   `TRUSTED_PROXIES` for the client IP (see auth.md *Rate limits and the client IP*). `RequestID` keeps an
   incoming `X-Request-ID` matching `^[A-Za-z0-9._:-]{1,128}$`, else makes a UUID, and sets it on the response
   header (before the handlers), in the gin context (`requestid.Key`) and in the request context.
   `SecurityHeaders` (decision 0027) sets `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
   `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`, `Referrer-Policy: no-referrer` and
   `Cache-Control: no-store` before the handlers, on every answer; a handler that must differ (a cacheable public
   file) sets its own value on purpose. HSTS is the reverse proxy's. `MaxBody(MAX_REQUEST_BODY_BYTES)` (decision
   0031) wraps the body so reading past the limit fails with `*http.MaxBytesError` (a declared `Content-Length` over
   it on the first read, before any byte is taken); `BindResource` and `WriteError` turn it into a 413
   `request_too_large` (no pointer, the limit in the detail). A route that takes bigger bodies mounts
   `middleware.MaxBody(n)` again on itself: it rewraps the original body, replacing the engine's limit. `AccessLog`
   writes one `request` record (method, path, status, latency_ms, client_ip, bytes; `user_id` comes from the
   handler once auth has put the caller on the request context): warn with `cancelled=true` when the client went away (request context cancelled), else error
   for a 5xx, info for the rest; a probe that passed (`/healthz`, `/readyz`: polled every few seconds) writes none.
   `/healthz` is liveness (process + build version, nothing else); `/readyz` readiness: it pings the DB through
   `Handlers.Ready` (required by `NewRouter`, main passes `server.DBReady(conn)`: a `SELECT 1` retried past dead idle
   connections, kept with pgx (decision 0048); one check at a time on its own ctx, its result shared for 1 s, the answer within 2 s) → 200 or a 503
   `not_ready`, the cause in the log only (decision 0042). Both sit outside `/api`.
   `CORS(ALLOWED_ORIGINS)` is on the engine (not `/api`) so a browser preflight, an `OPTIONS` no route declares,
   gets its 204 / 403 instead of the 405: exactly one listed origin is echoed with credentials (never `*`), an
   unlisted one (empty, two `Origin` headers) gets no CORS header (its preflight a 403 on `source.header` `Origin`); empty list = off (development only), `none` = on with no
   origin listed (decision 0021). `Vary` is added
   to, never set, so `Origin` and `Accept` both stay.
1. `middleware.OriginGuard(ALLOWED_ORIGINS)` runs first on `/api`: a method other than GET / HEAD / OPTIONS whose
   `Origin` header is present and not exactly one listed origin (`null` and an empty one included) is a 403 on
   `source.header` `Origin`; no `Origin` passes (curl, servers); empty list = off, `none` = every write with an
   `Origin` refused. Then
   `middleware.JSONAPIMediaType` (every `/api` route) checks content negotiation (406 / 415). Every public
   route but refresh / logout then passes `middleware.RateLimitByIP` (the general per-IP budget), and register /
   login a second one (the auth budget) — 429 past either.
2. `AccessTokenMiddleware` reads the access token from the `app-access-token` cookie, else
   `Authorization: Bearer`, verifies it (ES256, `iss`, `aud` = `CLIENT_ID`, `exp`, `typ = access`), then
   re-reads `users.is_active` and `users.role` on **every** request (inactive / deleted → 401, DB error → 500). It sets
   `user_id` and `user_role` — the **stored** role, never the token's `role` claim: a demoted admin loses `/api/admin`
   at once — in the gin context, and the caller on the request context
   (`requestuser.With`) so logs written with `c.Request.Context()` carry `user_id`. `RequireRole(enum.RoleAdmin)` gates `/api/admin`.
3. The handler parses the query with `handlerutil.ParseQuery(c, type, spec)` **first** (before any side
   effect), binds the request document with `handlerutil.BindResource(c, ResourceSpec{Type, ID}, &req)`,
   calls the service, and writes with `handlerutil.WriteData` (or `WriteMeta` / `c.Status(204)`).
4. The service returns `*apperror.AppError` for anything the client should see; any other error becomes a
   500 in `handlerutil.WriteError`. `jsonapi.WriteErrorsContext(ctx, w, ...)` logs the wrapped cause with
   `status`, `code`, `err`: `request rejected` (warn, 4xx), `request failed` (error, 5xx), or `request
   cancelled` (warn) for a 5xx whose ctx is cancelled or whose chain holds `context.Canceled` — the ctx is the
   real signal (a store may report a cancelled call with an error of its own; pgx answers `context.Canceled`). That ctx is the request's
   (`handlerutil.RequestContext`), which net/http cancels when the client hangs up. **gin's `ContextWithFallback` is
   on** (`server.NewRouter`, decision 0046): the `*gin.Context` a service runs its queries, Redis calls and
   transactions on falls back to that ctx, so a hang-up stops them (a transaction not yet committed rolls back whole).
   Such a cancelled 5xx is answered **`499`** (`jsonapi.StatusClientClosedRequest`, nginx's "client closed request";
   each 5xx object of it too, a 4xx keeps its own; a real 5xx next to it keeps the document a 5xx): nobody reads it,
   but the access log, the activity row and `http_requests_total` say what happened and the 5xx alert stays about the
   server. The log keeps the error's own status. `context.DeadlineExceeded` stays an error and a 5xx (our timeout). `request_id` comes from ctx, else from the response header. `WriteErrors` is the
   `context.Background()` variant. `AppError.Unwrap()` returns `Err`, so `errors.Is` sees through it; the cause
   never reaches the response body. An error with `RetryAfter` (`WithRetryAfter`, every rate-limit 429) adds a
   `Retry-After` header.

### JSON:API

The whole API is JSON:API 1.1; keep it that way in a new slice.

- **Media type** (`middleware.JSONAPIMediaType`, on `/api`): a request body must be
  `Content-Type: application/vnd.api+json` with no parameter but `profile` (else 415); an `Accept` that lists the
  JSON:API type only with other parameters is a 406. No extensions are supported. Every response has
  `Vary: Accept`. `/healthz` and `/readyz` sit outside `/api`.
- **Request documents** (`handlerutil.BindResource` → `DecodeResource`): `{"data": {"type", "id"?,
  "attributes"}}`; the attributes decode into the slice's `Request` and are validated with gin binding tags.
  A body over the route's limit → 413 (above); no `data` / not one object → 400; wrong `type` → 409; an `id` on a create (client-generated) → 403; on an
  update the `id` is required and must equal the URL's (else 409); any `relationships` → 403; an attribute the
  `Request` doesn't declare (read-only, unknown) → 403; a wrong JSON type → 422; a failed rule → 422 per field.
  A limit that is really in bytes (bcrypt's 72, a column in bytes) uses the custom `maxbytes=N`, never `max=N`
  (which counts characters). `maxbytes` is for string fields (or `*string`); on any other kind it fails every
  value. A password field uses `nfcmaxbytes=N` instead (a new password: the bytes of its NFC form, the one
  that is hashed) or `checkmaxbytes=N` (one checked against a stored hash: fits as sent or in NFC) — decision
  0019; same 422 text. A new password adds `assignedchars` (no code point Unicode hasn't assigned yet; its own
  422 text, see `auth.md`).
  Every error carries `source.pointer` (`/data/attributes/title`).
- **Updates are `PATCH` and partial**: `Request` fields are pointers, nil keeps the current value (`note/update`
  → `COALESCE(sqlc.narg(...), col)`; `admin/user` with nothing to change just reads the user back).
- **Query parameters** (`handlerutil.ParseQuery` with the endpoint's `jsonapi.QuerySpec`): `include` (an
  `IncludeConfig{Allowed, Default}`, opt-in with a server default — never hardcode a policy), `fields[TYPE]`
  (sparse fieldsets; `Fields` maps each type the response carries to its resource struct), `sort` (one field,
  `-` for descending, from `SortConfig.Allowed`; the SQL orders with a `CASE` per value), `page[number]` /
  `page[size]`, `filter[NAME]` (`Filters`). Whatever the spec leaves out is a 400 with `source.parameter`, and
  so is any other all-lowercase name (reserved by the spec); names with a non a-z character are
  implementation-specific and ignored. An endpoint with no parameters still calls `ParseQuery` with an empty
  spec (delete, refresh, logout).
- **Responses** (`jsonapi.WriteData` via `handlerutil.WriteData`): `jsonapi.version`, `data`, `included`
  (each related resource once, never one that's also primary data), `meta`, `links.self`; a
  `pagination.Meta` meta adds `first` / `last` / `prev` / `next` (`null` when unavailable). Struct tags drive
  serialization: `jsonapi:"id"`, `json:"name"` for an attribute, `jsonapi:"relation,<name>,<type>"` for a
  relationship (nil pointer → `data: null`, slice → to-many). A create is 201 with a `Location` header; a
  delete / logout 204 with no body.
- **Costly relationships** (to-many, big tables): `include` / `fields` only trim at serialization, so pass
  the `Query` (or two bools) to the service and load by need — `q.Includes("path")` → full rows;
  else `q.WantsField(type, "rel")` → ids only (linkage); else skip it. Never render an empty to-many to mean
  "not loaded". A cheap to-one (note → `created_by` via JOIN) just always loads.
- **Errors**: `{"jsonapi", "errors": [{status, code, title, detail, source}]}`; several errors take their
  shared status, else 400 (all 4xx) / 500. Unknown routes (404), a wrong method (405) and panics (500) are
  JSON:API errors too (`router.go`); `RedirectTrailingSlash` is off, so a path with a stray `/` is that 404, not
  gin's bare 301 / 307 that skips every middleware (decision 0027 item 6). A non-numeric path id is a 404 (it
  names no resource).
- **Error codes** (`apperror.Code`) carry their status and title: a domain declares its own in its package,
  `var CodeNoteArchived = apperror.NewCode("note_archived", http.StatusConflict)` (`.WithTitle("...")` only when
  the title isn't the status text), never in `internal/shared/apperror`. Read them with `Status()` / `Title()` /
  `String()`; the zero `Code{}` is 500. Decision 0015.
