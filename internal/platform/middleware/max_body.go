package middleware

import (
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// originalBodyKey keeps the request's own body in the gin context, so a second
// MaxBody (a route's own limit) wraps it instead of the first limit's reader.
const originalBodyKey = "middleware.originalBody"

// MaxBody caps the request body at limit bytes (decision 0031). Mount it on the
// engine with the service's limit (MAX_REQUEST_BODY_BYTES); a route that takes
// bigger (or smaller) bodies mounts it again with its own limit, which replaces
// the engine's: it wraps the request's own body again, not the first limit's
// reader. Mount it before anything reads the body.
//
// It never writes an answer itself: what reads the body gets an
// *http.MaxBytesError once it is over the limit, and handlerutil.BindResource /
// WriteError turn that into a JSON:API 413 (request_too_large). A declared
// Content-Length over the limit fails on the first read, before a byte is read;
// a chunked body fails once limit bytes have been read. A route that never reads
// its body is not refused: the server drops what is left. It panics on a limit
// below 1 (a wiring mistake, caught at start).
func MaxBody(limit int64) gin.HandlerFunc {
	if limit < 1 {
		panic("middleware.MaxBody(): limit must be at least 1 byte")
	}
	return func(c *gin.Context) {
		r := c.Request
		if r.Body == nil || r.Body == http.NoBody {
			c.Next()
			return
		}
		body := r.Body
		if v, ok := c.Get(originalBodyKey); ok {
			if orig, ok := v.(io.ReadCloser); ok {
				body = orig
			}
		} else {
			c.Set(originalBodyKey, body)
		}
		if r.ContentLength > limit {
			r.Body = tooLargeBody{ReadCloser: body, limit: limit, w: unwrapWriter(c.Writer)}
		} else {
			// The server's own writer, so an overrun also closes the
			// connection after the answer instead of reading on.
			r.Body = http.MaxBytesReader(unwrapWriter(c.Writer), body, limit)
		}
		c.Next()
	}
}

// tooLargeBody is a body whose declared length is already over the limit: the
// first read fails like http.MaxBytesReader's would, without reading anything,
// and tells the server the body is over its limit, as http.MaxBytesReader does
// on an overrun (net/http's requestTooLarge, through the server's own writer).
// The server then closes the connection after the 413 the way it does for an
// overrun: no draining of the unread body before the answer (net/http would
// read and drop a remainder under 256 KiB to keep the connection), and a
// half-close with a short wait before the socket closes, so the unread bytes
// don't make it reset the connection over the 413 — on a Connection: close
// request too (HTTP/1.0, nginx's default to an upstream). On HTTP/2 the hook
// doesn't exist and nothing changes for the other streams. A route that never
// reads the body keeps its connection.
type tooLargeBody struct {
	io.ReadCloser
	limit int64
	// w is the server's own writer (unwrapped from gin's).
	w http.ResponseWriter
}

func (b tooLargeBody) Read([]byte) (int, error) {
	signalTooLarge(b.w)
	return 0, &http.MaxBytesError{Limit: b.limit}
}

// signalTooLarge marks the request's body as over its limit on the server's
// writer. The hook (requestTooLarge) is unexported, so it reads one byte from
// a reader of its own through an http.MaxBytesReader of limit 0 — never a byte
// of the client's body. On any other writer it does nothing.
func signalTooLarge(w http.ResponseWriter) {
	var one [1]byte
	_, _ = http.MaxBytesReader(w, io.NopCloser(strings.NewReader("x")), 0).Read(one[:])
}

// unwrapWriter is the writer under gin's (and any other wrapper that offers
// Unwrap, as http.ResponseController expects).
func unwrapWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = u.Unwrap()
	}
}
