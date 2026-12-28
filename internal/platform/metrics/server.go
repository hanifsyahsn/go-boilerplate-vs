package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Path is where the metrics are served on their own listener.
const Path = "/metrics"

// Timeouts of the metrics listener: a scrape is small and quick.
const (
	readHeaderTimeout = 5 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 5 * time.Second
)

func promhttpHandler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{
		// A collector's error is logged and the rest still served, so one bad collector doesn't hide the others.
		ErrorHandling: promhttp.ContinueOnError,
		ErrorLog:      slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
	})
}

// Server is the metrics listener: GET /metrics only, everything else 404. It has no auth: the address is published
// on 127.0.0.1 or a Docker network only, never through the reverse proxy (decision 0038).
type Server struct {
	ln              net.Listener
	srv             *http.Server
	shutdownTimeout time.Duration // a seam for tests
}

// Listen opens the metrics listener on addr (host:port; ":9091" in the container), so a port already taken stops
// the start instead of failing quietly later.
func Listen(ctx context.Context, addr string) (*Server, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("metrics: listen on %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+Path, Handler())
	return &Server{ln: ln, shutdownTimeout: shutdownTimeout, srv: &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readHeaderTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    16 << 10,
	}}, nil
}

// Addr is the address the listener is bound to (the real port when it was ":0").
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Run serves until ctx is done, then shuts down (up to 5 s for a scrape in flight). main runs it in the background
// group, which is cancelled only after the API has drained: the last scrape still sees the final counts.
func (s *Server) Run(ctx context.Context) {
	var serveErr error
	done := make(chan struct{})
	go func() { serveErr = s.srv.Serve(s.ln); close(done) }()
	slog.InfoContext(ctx, "metrics: listening", "addr", s.Addr(), "path", Path)

	select {
	case <-done:
		if !errors.Is(serveErr, http.ErrServerClosed) {
			slog.ErrorContext(ctx, "metrics: server stopped", "err", serveErr)
		}
		return
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
	defer cancel()
	if err := s.srv.Shutdown(shutdownCtx); err != nil {
		slog.WarnContext(ctx, "metrics: shutdown", "err", err)
	}
	<-done // Serve returns http.ErrServerClosed as soon as Shutdown starts
}
