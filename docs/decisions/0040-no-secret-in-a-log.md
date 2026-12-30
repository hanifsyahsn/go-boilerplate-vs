# 0040 — No request secret and no email body in a log

Status: built (2026-12-31) — item 1 `middleware.Recovery`, mounted in `server.NewRouter`; item 2 `mailer.Log`.

## Decision
1. **A panic's record holds nothing of the request** (built 2026-12-31). The router recovers with
   `middleware.Recovery`, not gin's recovery: gin's prints the request with every header but `Authorization` to
   stderr in debug mode (`ENVIRONMENT=development`, or a binary that never calls `gin.SetMode` and has no
   `GIN_MODE`) and on a broken connection in **any** mode — the `Cookie` header with the session's access and
   refresh tokens, `X-API-Key`, anything a proxy adds. `Recovery` writes one record, `panic recovered` (error, the
   value, the stack, `request_id` / `user_id` from ctx), hands the panic to the hook (the ops alert, decision 0011)
   and answers the JSON:API 500 — before the hook, so a hook that panics can't cost the client its answer — unless the
   response had already started (then nothing more is written). A client that hung up (`EPIPE`, `ECONNRESET`) is no
   bug: `request: client connection closed` at warn, no stack, no alert, nothing written. `http.ErrAbortHandler` is
   net/http's own signal (a handler cutting its response off on purpose, a reverse proxy whose upstream failed): it is
   panicked on again, as that exact value, so the server closes the connection and the client sees the response cut
   off — never an empty or truncated 200. A semgrep rule (`no-gin-recovery`, `make sec`) refuses gin's recovery outside
   tests.
2. **The development mailer logs the recipient and the subject, never the body** (built 2026-12-31). The body of
   a login code, a reset or a verification email is a credential; at `LOG_LEVEL=debug` it reached the log. Testing
   a flow without a mail server goes through the login-OTP test accounts (decision 0023: a `.test` address with a
   fixed code) or a local mail sink (`SMTP_HOST` set in development). Cost, accepted: a reset or verification link
   has no test account, so reading one locally needs a mail sink, and `mailer.SMTP` refuses plain text and verifies
   the certificate — the sink needs a certificate the machine trusts.

## Why
A log is read by more people and kept longer than the database it describes (Loki, a support ticket, a pasted
screenshot), so a secret in it outlives the session it belonged to. Both leaks needed only a setting that is easy
to get wrong on a server: a debug `GIN_MODE` (or none), a `LOG_LEVEL=debug` left from a test. Decision 0008 already
keeps bodies, query strings and headers out of the activity log; this closes the two paths around it.

## Tests
`TestRecovery_U` (in debug mode, with a `Cookie` and an `Authorization` header: a panic is a JSON:API 500 and one
`panic recovered` record with its stack and request id, no header value in the log, the hook called; a panic
after the response started adds nothing to the body; a broken pipe and a reset are one
warning, nothing written, no alert; the record carries the caller's `user_id`, the 500 is `application/vnd.api+json`,
an `X-API-Key` never reaches the log). `TestRecovery_AbortHandler_U` (`http.ErrAbortHandler`, bare or wrapped,
before or in the middle of a body: the exact value comes out of the engine, a real client's read fails, no record,
no alert). `TestNewRouter_PanicLogsNoRequestHeaders_U` (the real router in debug and release mode, and a broken pipe
in release mode: neither the log nor gin's error writer holds the cookies, the bearer token or the API key). `TestNewRouter_U`'s
panic case and `TestNewRouter_PanicHook_U` keep the 500 and the alert. `TestLogAndFake_U` (item 2: an email with a
code and a link with a token in its text and HTML, logged at debug: one info record with the recipient and the
subject, none of the code or tokens anywhere).

## Adopting it in a derivative
Item 1: copy `middleware/recovery.go` (+ its unit test) and mount `middleware.Recovery()` where `gin.Recovery()` /
`gin.CustomRecovery(…)` is, in the same place in the chain (after the access and activity logs, so a panic is
recorded as its 500). Check that `main` calls `gin.SetMode` from the environment, not only from `GIN_MODE`. Item 2:
drop any log line that carries an email's body, at every level, and check that nothing else logs a code or a link
with a token in it; test the mailer at debug level with a code and a token in both the text and the HTML, so a body
log put back fails the test.
