package middleware

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// countingReader counts the bytes read from the client's body, so a test can
// tell "refused before reading" from "read, then refused".
type countingReader struct {
	r    io.Reader
	read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}

func TestMaxBody_U(t *testing.T) {
	testCases := []struct {
		name string
		// engineLimit is MaxBody on the engine; routeLimit (0 = none) a second
		// MaxBody on the route.
		engineLimit, routeLimit int64
		bodySize                int
		// chunked sends no Content-Length (-1), as a streamed body does.
		chunked bool
		// wantRead is what the handler gets before the error (or in all).
		wantRead int
		// wantLimit is the limit the read error names; 0 = no error.
		wantLimit int64
		// wantFromClient caps what was taken from the client's body.
		wantFromClient int
	}{
		{name: "a body under the limit is read whole",
			engineLimit: 100, bodySize: 60, wantRead: 60, wantFromClient: 60},
		{name: "a body of exactly the limit is read whole",
			engineLimit: 100, bodySize: 100, wantRead: 100, wantFromClient: 100},
		{name: "a declared length over the limit fails on the first read, before a byte is taken from the client",
			engineLimit: 100, bodySize: 101, wantRead: 0, wantLimit: 100, wantFromClient: 0},
		{name: "a streamed body over the limit is cut at the limit: the reader gets the limit, then the error",
			engineLimit: 100, bodySize: 500, chunked: true, wantRead: 100, wantLimit: 100, wantFromClient: 101},
		{name: "a route's own higher limit replaces the engine's: a declared body between the two is read whole",
			engineLimit: 100, routeLimit: 1000, bodySize: 600, wantRead: 600, wantFromClient: 600},
		{name: "a route's own higher limit wraps the client's body, not the engine's reader: a streamed one between the two is read whole",
			engineLimit: 100, routeLimit: 1000, bodySize: 600, chunked: true, wantRead: 600, wantFromClient: 600},
		{name: "a route's own higher limit still caps: over it, the error names the route's limit",
			engineLimit: 100, routeLimit: 1000, bodySize: 1001, wantRead: 0, wantLimit: 1000, wantFromClient: 0},
		{name: "a route's own higher limit still caps a streamed body: cut at the route's limit",
			engineLimit: 100, routeLimit: 1000, bodySize: 1500, chunked: true, wantRead: 1000, wantLimit: 1000, wantFromClient: 1001},
		{name: "a route's own lower limit replaces the engine's too",
			engineLimit: 1000, routeLimit: 10, bodySize: 50, chunked: true, wantRead: 10, wantLimit: 10, wantFromClient: 11},
		{name: "a route's own lower limit refuses a declared length over it before a byte is taken",
			engineLimit: 1000, routeLimit: 10, bodySize: 50, wantRead: 0, wantLimit: 10, wantFromClient: 0},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			client := &countingReader{r: strings.NewReader(strings.Repeat("a", tc.bodySize))}

			var got []byte
			var readErr error
			handlers := []gin.HandlerFunc{func(c *gin.Context) {
				got, readErr = io.ReadAll(c.Request.Body)
				c.Status(http.StatusNoContent)
			}}
			if tc.routeLimit > 0 {
				handlers = append([]gin.HandlerFunc{MaxBody(tc.routeLimit)}, handlers...)
			}
			r := gin.New()
			r.Use(MaxBody(tc.engineLimit))
			r.POST("/x", handlers...)

			req := httptest.NewRequest(http.MethodPost, "/x", io.NopCloser(client))
			req.ContentLength = int64(tc.bodySize)
			if tc.chunked {
				req.ContentLength = -1
			}
			r.ServeHTTP(httptest.NewRecorder(), req)

			require.Len(t, got, tc.wantRead)
			require.LessOrEqual(t, client.read, tc.wantFromClient, "never more than the limit (+1 to see it is over) is taken from the client")
			if tc.wantLimit == 0 {
				require.NoError(t, readErr)
				return
			}
			tooLarge, ok := errors.AsType[*http.MaxBytesError](readErr)
			require.True(t, ok, "the read fails with *http.MaxBytesError (BindResource / WriteError make it the 413), got %v", readErr)
			require.Equal(t, tc.wantLimit, tooLarge.Limit)
		})
	}
}

func TestMaxBody_NoBody_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var body io.ReadCloser
	r := gin.New()
	r.Use(MaxBody(10))
	r.GET("/x", func(c *gin.Context) { body = c.Request.Body })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	require.Equal(t, http.NoBody, body, "a request without a body keeps http.NoBody, so an optional body still reads as absent")
}

func TestMaxBody_BadLimit_U(t *testing.T) {
	for _, limit := range []int64{0, -1} {
		require.Panics(t, func() { MaxBody(limit) }, "a limit of %d is a wiring mistake, caught at start", limit)
	}
}

// TestMaxBody_OverrunClosesConnection_U runs a real server: a body over the
// limit, streamed or declared, makes the server close the connection after the
// answer instead of reading on (net/http would otherwise drain a declared
// remainder under 256 KiB before answering, to keep the connection).
func TestMaxBody_OverrunClosesConnection_U(t *testing.T) {
	testCases := []struct {
		name     string
		bodySize int
		// declared sends a Content-Length; otherwise the body is streamed (chunked).
		declared bool
		// noRead: the route never reads its body.
		noRead     bool
		wantClose  bool
		wantStatus int
	}{
		{name: "a streamed body over the limit: the answer closes the connection",
			bodySize: 4096, wantClose: true, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "a declared length over the limit (under the 256 KiB net/http would drain): the answer closes the connection",
			bodySize: 4096, declared: true, wantClose: true, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "a declared length over the limit on a route that never reads its body: not refused, the connection stays open",
			bodySize: 4096, declared: true, noRead: true, wantClose: false, wantStatus: http.StatusNoContent},
		{name: "a body under the limit: the connection stays open for the next request",
			bodySize: 10, wantClose: false, wantStatus: http.StatusNoContent},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(MaxBody(100))
			var serverLength int64
			r.POST("/x", func(c *gin.Context) {
				serverLength = c.Request.ContentLength
				if tc.noRead {
					c.Status(http.StatusNoContent)
					return
				}
				if _, err := io.ReadAll(c.Request.Body); err != nil {
					c.Status(http.StatusRequestEntityTooLarge)
					return
				}
				c.Status(http.StatusNoContent)
			})
			srv := httptest.NewServer(r)
			defer srv.Close()

			// A strings.Reader has a known length (Content-Length); wrapped in a
			// MultiReader it has none and the client streams it chunked.
			var body io.Reader = strings.NewReader(strings.Repeat("a", tc.bodySize))
			wantLength := int64(tc.bodySize)
			if !tc.declared {
				body = io.MultiReader(body)
				wantLength = -1
			}
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/x", body)
			require.NoError(t, err)
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()

			require.Equal(t, wantLength, serverLength, "the length the server saw up front (-1 = streamed)")
			require.Equal(t, tc.wantClose, resp.Close, "Connection: close on the answer")
			require.Equal(t, tc.wantStatus, resp.StatusCode)
		})
	}
}

// TestMaxBody_DeclaredOverClosingRequest_U runs a real server on a raw
// connection: a request that asks to close the connection (HTTP/1.0, or
// HTTP/1.1 with Connection: close, as nginx sends to an upstream by default)
// declares a body over the limit and keeps sending it. The 413 must reach the
// client whole, followed by a clean end of stream: the server half-closes and
// waits before closing, instead of closing at once over the unread body, which
// resets the connection and can wipe the answer.
func TestMaxBody_DeclaredOverClosingRequest_U(t *testing.T) {
	testCases := []struct {
		name  string
		proto string
		// header is the extra request header ("" = none).
		header string
	}{
		{name: "HTTP/1.1 with Connection: close: the 413 arrives whole, then a clean end", proto: "HTTP/1.1", header: "Connection: close\r\n"},
		{name: "HTTP/1.0 (closes by default): the 413 arrives whole, then a clean end", proto: "HTTP/1.0"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(MaxBody(100))
			r.POST("/x", func(c *gin.Context) {
				if _, err := io.ReadAll(c.Request.Body); err != nil {
					c.String(http.StatusRequestEntityTooLarge, "too large")
					return
				}
				c.Status(http.StatusNoContent)
			})
			srv := httptest.NewServer(r)
			defer srv.Close()

			// An attempt whose read started too late can't be judged: net/http
			// waits 500 ms after its half-close, then closes, and a reset by
			// then may wipe an answer that arrived whole. Under a heavy load
			// the test goroutine can stall that long, so such an attempt is
			// run again; a server that closes at once fails every attempt.
			for range closingRequestAttempts {
				got, readErr, late := sendDeclaredOverClosing(t, srv.Listener.Addr().String(), tc.proto, tc.header)
				if late && readErr != nil {
					continue
				}
				require.NoError(t, readErr, "a clean end of stream after the answer, not a reset")
				require.True(t, strings.HasPrefix(string(got), tc.proto+" 413 "), "got %q", got)
				require.True(t, strings.HasSuffix(string(got), "too large"), "the whole answer, got %q", got)
				return
			}
			t.Fatalf("every one of %d attempts started reading too late to judge", closingRequestAttempts)
		})
	}
}

// closingRequestAttempts and closingRequestReadBy: an attempt counts when its
// read started within closingRequestReadBy of the request, well under
// net/http's 500 ms wait after its half-close.
const (
	closingRequestAttempts = 3
	closingRequestReadBy   = 400 * time.Millisecond
)

// sendDeclaredOverClosing sends a request that asks to close the connection,
// declares a body over the limit and keeps sending it, then reads the answer
// after a pause, as a busy proxy would. late: the read started after
// closingRequestReadBy. The writer goroutine is joined before it returns.
func sendDeclaredOverClosing(t *testing.T, addr, proto, header string) (got []byte, readErr error, late bool) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	writerDone := make(chan struct{})
	defer func() {
		_ = conn.Close() // ends a write still blocked on the unread body
		<-writerDone
	}()

	const declared = 1 << 20
	sent := time.Now()
	_, err = io.WriteString(conn, "POST /x "+proto+"\r\nHost: test\r\n"+header+
		"Content-Length: "+strconv.Itoa(declared)+"\r\n\r\n")
	if err != nil {
		close(writerDone)
		require.NoError(t, err)
	}
	// The client keeps sending; the server never reads it (it refuses on the
	// declared length), so it sits unread on the server side.
	go func() {
		defer close(writerDone)
		_, _ = conn.Write(make([]byte, 256<<10))
	}()

	// Give the server time to answer and close before reading: a reset by
	// then would have wiped the answer.
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	late = time.Since(sent) > closingRequestReadBy
	got, readErr = io.ReadAll(conn)
	return got, readErr, late
}

// TestMaxBody_DeclaredOverHTTP2_U runs a real HTTP/2 server: refusing a
// declared length over the limit ends only that stream; the next request goes
// on the same connection.
func TestMaxBody_DeclaredOverHTTP2_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "a refused body on HTTP/2: a 413, and the next request reuses the connection"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(MaxBody(100))
			r.POST("/x", func(c *gin.Context) {
				if _, err := io.ReadAll(c.Request.Body); err != nil {
					c.Status(http.StatusRequestEntityTooLarge)
					return
				}
				c.Status(http.StatusNoContent)
			})
			srv := httptest.NewUnstartedServer(r)
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()
			client := srv.Client()

			// send returns the status, the protocol's major version and whether
			// the request went on a connection already open.
			send := func(size int) (status, protoMajor int, reused bool) {
				trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
				req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace),
					http.MethodPost, srv.URL+"/x", strings.NewReader(strings.Repeat("a", size)))
				require.NoError(t, err)
				resp, err := client.Do(req)
				require.NoError(t, err)
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				return resp.StatusCode, resp.ProtoMajor, reused
			}

			status, protoMajor, _ := send(4096)
			require.Equal(t, 2, protoMajor, "served over HTTP/2")
			require.Equal(t, http.StatusRequestEntityTooLarge, status)

			status, _, reused := send(10)
			require.Equal(t, http.StatusNoContent, status)
			require.True(t, reused, "%s: the connection outlives the refused stream", tc.name)
		})
	}
}
