# 0031 — Request limits: a body cap (JSON:API 413) and HTTP server timeouts

Status: built (2026-12-24) — `middleware.MaxBody`, mounted in `server.NewRouter`; the timeouts in `server.NewServer`

(0030 is taken by a proposed decision that waits for a mobile client.)

## Decision
1. **Every request body is capped** at `MAX_REQUEST_BODY_BYTES` (optional, default `1048576` = 1 MiB, at least
   `1024`; `config.DefaultMaxRequestBodyBytes` / `MinRequestBodyBytes`). `middleware.MaxBody(limit)` runs on the
   engine right after `SecurityHeaders` (`Security.MaxBodyBytes`; 0 there = the default, negative = `NewRouter`
   refuses). It never writes an answer: it wraps the body, and whatever reads it gets an `*http.MaxBytesError` once
   it is over the limit.
   - A declared `Content-Length` over the limit fails on the **first read, before a byte is taken** from the
     client; a streamed (chunked) body fails once `limit` bytes have been read. Nothing reads more than the limit
     (+1 byte to see it is over).
   - The reader gets the **server's own writer** (unwrapped from gin's), so an overrun also closes the connection
     after the answer instead of reading the rest of the upload. A declared-length refusal signals net/http the
     same way (its unexported `requestTooLarge` hook, reached through an `http.MaxBytesReader` of limit 0 over a
     reader of its own, never the client's body): no draining of the unread body before the 413 (net/http would
     otherwise read and drop a remainder under 256 KiB first, to keep the connection), `Connection: close` on the
     answer, and a half-close with a short wait before the socket closes — so the unread upload doesn't make it
     reset the connection over the 413, also on a request that asked to close (HTTP/1.0, nginx's default to an
     upstream). On HTTP/2 the hook doesn't exist: only that stream ends. After the answer net/http may still read
     and drop up to 256 KiB of a keep-alive request before closing, as for any overrun.
   - A route that never reads its body is not refused: the server drops what is left.
2. **Over the limit is a JSON:API 413** `request_too_large` (`apperror.CodeRequestTooLarge`, title "Request Entity
   Too Large"), no `source` (the body as a whole), detail `The request body is larger than this endpoint accepts
   (N bytes).` — `handlerutil.RequestTooLarge`. `BindResource` / `DecodeResource` give it for a JSON:API document
   (instead of the 400 "not valid JSON" a cut body would be); `handlerutil.WriteError` gives it for any error that
   wraps an `*http.MaxBytesError` (a handler that reads the body itself, a file upload), unless it is already an
   `*apperror.AppError` (the service chose its status).
3. **A route that takes bigger bodies** (an upload) mounts `middleware.MaxBody(n)` again on that route with its
   own limit. The second one **replaces** the engine's: it wraps the request's own body again (kept in the gin
   context), not the first limit's reader, and its declared-length check uses the new limit. A lower limit works
   the same way. Mount it before anything reads the body. Such a route also widens its read **and** write
   deadlines (item 4): the write deadline runs from the end of the headers, so a 30 s+ upload outlives it too.
4. **The HTTP server's limits** (`server.go` constants, not env — a route that needs more widens its own deadline):

   | Field | Value | Why |
   |---|---|---|
   | `ReadHeaderTimeout` | 10 s | request line + headers (was already set) |
   | `ReadTimeout` | 30 s | the whole request, body included; 1 MiB fits well inside it on a slow mobile link |
   | `WriteTimeout` | 30 s | from the end of the headers to the end of the answer — the handler's whole run |
   | `IdleTimeout` | 120 s | an idle keep-alive connection; longer than nginx's upstream `keepalive_timeout` (60 s), so nginx closes first and never sends on a connection this side has just closed |
   | `MaxHeaderBytes` | 64 KiB | Go's default is 1 MiB; cookies + a bearer token take a few KiB, nginx's default header buffers stop at 32 KiB; over it the server answers a bare **431** before the router runs (no JSON:API body: gin never sees the request) |

   A handler that needs longer (a big upload, an export, a rendered file) calls
   `http.NewResponseController(c.Writer).SetReadDeadline` / `SetWriteDeadline` (gin's writer has `Unwrap`, so the
   controller reaches the connection); an upload needs both, an export only the write one. Past `WriteTimeout` the client gets a closed connection, not an answer;
   don't count on it to stop the handler — a slow handler still needs its own context deadline.
5. **The reverse proxy keeps its own limits**, and they must not be tighter than the app's: nginx's
   `client_max_body_size` ≥ `MAX_REQUEST_BODY_BYTES` (default `1m` = equal), else nginx answers its own HTML 413
   first; `proxy_read_timeout` (default 60 s) ≥ `WriteTimeout`. A route with a raised limit needs a matching
   `location` with its own `client_max_body_size`.

## Why
The app read a request body without any limit: `DecodeResource` decoded whatever the client sent, so a big or
endless body was held by a goroutine and buffered by the JSON decoder. Only nginx's default (`client_max_body_size
1m`) protected it, and nothing did when the app was reached another way (a misconfigured proxy, a second proxy, an
internal caller). `http.Server` had only `ReadHeaderTimeout`: a client sending its body one byte a minute, never
reading the answer, or leaving a keep-alive connection open held a connection and its goroutine for ever, and
headers could reach 1 MiB per request. Each limit is one line and costs nothing in normal use.

## Tests
`TestMaxBody_U` (under / exactly / over the limit, declared and streamed; nothing taken from the client before a
declared-length refusal; a route's higher and lower limit replace the engine's, also for a streamed body),
`TestMaxBody_NoBody_U` (a body-less request keeps `http.NoBody`), `TestMaxBody_BadLimit_U`,
`TestMaxBody_OverrunClosesConnection_U` (a real server: `Connection: close` after a streamed overrun and a
declared-length refusal, not after a small body nor on a route that never reads its body),
`TestMaxBody_DeclaredOverClosingRequest_U` (raw connection, HTTP/1.1 `Connection: close` and HTTP/1.0, the
client still sending: the 413 arrives whole, then a clean end, no reset), `TestMaxBody_DeclaredOverHTTP2_U` (a
refusal on HTTP/2 ends only its stream: the next request reuses the connection), `TestBindResource_U` (413 with the limit in the detail, no pointer; exactly the limit decodes),
`TestWriteError_U` (a wrapped `*http.MaxBytesError` → 413; an `AppError` wrapping one keeps its status),
`TestNewRouter_BodyLimit_U` (the real register handler behind the router: declared and streamed bodies over the
limit → 413 with every header and the service never runs; exactly the limit reaches the service; 0 = 1 MiB),
`TestNewRouter_SecurityErrors_U` (negative limit), `TestNewServer_U` (each server field),
`TestNewServer_HeaderLimit_U` (a real server: 32 KiB of cookies pass, 100 KiB of headers → 431),
`TestGenericCodes_KeepTheirIDStatusAndTitle_U` (`request_too_large` 413), config's `MAX_REQUEST_BODY_BYTES` cases
(default, past a 32-bit int, exactly 1 KiB, below it, 0, a unit).

## Adopting it in a derivative
Copy `middleware/max_body.go` (+ its unit test), `apperror.CodeRequestTooLarge`, `handlerutil.RequestTooLarge`
and the two `*http.MaxBytesError` checks (`DecodeResource`, `WriteError`), the config key and the server fields.
Before turning it on, list every route that takes a body bigger than 1 MiB (file uploads, imports, base64
attachments in JSON) and give each its own `middleware.MaxBody` + widened read and write deadlines, and check nginx's
`client_max_body_size` (and any per-route `location`) is not below the app's limit. Check that no handler runs
longer than 30 s (a report, a PDF render, a long external call) — widen that handler's write deadline, or the
client gets a closed connection. Headers: check no client sends more than 64 KiB (very large cookies set by
another app on the same domain).
