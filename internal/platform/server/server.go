package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
)

// ShutdownTimeout is how long in-flight requests get to finish on shutdown:
// writeTimeout, so a request still inside its own deadline is never cut by a
// deploy (decision 0022 item 11). With nothing in flight Shutdown returns at
// once; the wait is only ever as long as the slowest request.
const ShutdownTimeout = writeTimeout

// The HTTP server's limits (decision 0031), so a slow or idle client can't
// hold a connection and its goroutine for ever. The reverse proxy has its own;
// these hold when it is not in front, and cap what it lets through.
const (
	// readHeaderTimeout: the request line and headers.
	readHeaderTimeout = 10 * time.Second
	// readTimeout: the whole request, body included (MAX_REQUEST_BODY_BYTES
	// at a slow mobile link fits well inside it). A route that takes big
	// uploads widens its own deadlines with http.NewResponseController:
	// SetReadDeadline and SetWriteDeadline (the write deadline below also
	// runs while the body is read).
	readTimeout = 30 * time.Second
	// writeTimeout: from the end of the headers to the end of the answer —
	// the handler's whole run. An answer that takes longer (a big export, a
	// rendered file) widens its own deadline with http.NewResponseController's
	// SetWriteDeadline; past it the client gets a closed connection, not an
	// answer.
	writeTimeout = 30 * time.Second
	// idleTimeout: a keep-alive connection with no request. Longer than
	// nginx's upstream keepalive_timeout (60 s), so nginx closes an idle
	// upstream connection first and never sends on one this side has just
	// closed.
	idleTimeout = 120 * time.Second
	// maxHeaderBytes: the request line and headers (Go's default is 1 MiB).
	// The cookies and a bearer token take a few KiB; nginx's default header
	// buffers stop at 32 KiB. Over it: 431.
	maxHeaderBytes = 64 << 10
)

type Server struct {
	httpServer *http.Server
}

// NewServer builds the HTTP server around NewRouter; it fails when the router
// can't apply sec.
func NewServer(conf config.Config, version string, tokenMaker jwttoken.M, accessStatus middleware.AccessStatusReader, handlers Handlers, sec Security) (*Server, error) {
	router, err := NewRouter(version, tokenMaker, accessStatus, handlers, sec)
	if err != nil {
		return nil, err
	}
	return &Server{
		httpServer: &http.Server{
			Addr:              conf.ServerAddress,
			Handler:           router,
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			WriteTimeout:      writeTimeout,
			IdleTimeout:       idleTimeout,
			MaxHeaderBytes:    maxHeaderBytes,
		},
	}, nil
}

// Run serves until ctx is cancelled (SIGINT / SIGTERM in main), then shuts
// down gracefully. It returns the listener's error if the server couldn't
// start.
func (server *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "server running", "addr", server.httpServer.Addr)
		if err := server.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.InfoContext(ctx, "shutting down server")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()

	if err := server.httpServer.Shutdown(shutdownCtx); err != nil {
		slog.ErrorContext(ctx, "server forced to shutdown", "err", err)
		return err
	}

	slog.InfoContext(ctx, "server exited gracefully")
	return nil
}
