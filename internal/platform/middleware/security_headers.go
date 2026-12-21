package middleware

import "github.com/gin-gonic/gin"

// securityHeaders are the response headers every answer carries (decision
// 0027). The API answers JSON to scripts, never a page to show, so a browser
// gets the strictest value of each:
//
//   - X-Content-Type-Options: nosniff — never sniff a JSON answer as HTML or a
//     script, whatever it holds.
//   - X-Frame-Options: DENY and CSP frame-ancestors 'none' — no page may frame an
//     answer (the CSP form for current browsers, the header for older ones).
//   - Content-Security-Policy: default-src 'none' — an answer opened as a
//     document loads and runs nothing.
//   - Referrer-Policy: no-referrer — an answer opened in a tab sends no URL on.
//   - Cache-Control: no-store — no browser or shared proxy keeps an answer: they
//     carry tokens, cookies and personal data, and a public one is cheap.
//
// HSTS is not here: TLS ends at the reverse proxy, which sends it.
var securityHeaders = [...]struct{ name, value string }{
	{"X-Content-Type-Options", "nosniff"},
	{"X-Frame-Options", "DENY"},
	{"Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'"},
	{"Referrer-Policy", "no-referrer"},
	{"Cache-Control", "no-store"},
}

// SecurityHeaders sets the security response headers (securityHeaders) before
// the handlers run, so every answer carries them — errors, 404 / 405, a
// panic's 500 and a CORS preflight included. A handler that must answer
// otherwise (a cacheable public file) sets its own value, which replaces this
// one. Mount it on the engine right after RequestID.
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		for _, sh := range securityHeaders {
			h.Set(sh.name, sh.value)
		}
		c.Next()
	}
}
