package server

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// readyCacheTTL is how long one check's result answers every GET /readyz (decision 0042): a burst of probes, or a
// flood from outside (the route is public and not rate limited), costs the database at most one check per TTL.
const readyCacheTTL = time.Second

// readiness runs Handlers.Ready for GET /readyz: one check at a time, shared by every caller waiting on it, its
// result kept for readyCacheTTL. The check runs on its own context (readyTimeout from its start), never a caller's,
// so a client that hangs up can't cancel it — lib/pq would answer a cancelled query by dialing the server a second
// time to cancel it and dropping the pooled connection. A caller waits at most until its own context is done: a check
// that hangs (lib/pq's dial ignores the context, a half-open socket blocks its read) leaves the caller a 503 at its
// deadline, and no second check starts while it hangs.
type readiness struct {
	check   func(ctx context.Context) error
	timeout time.Duration
	ttl     time.Duration
	now     func() time.Time

	mu      sync.Mutex
	err     error         // the last finished check's result
	at      time.Time     // when it finished; zero = none yet
	running chan struct{} // non-nil while a check runs, closed when it finished
}

func newReadiness(check func(ctx context.Context) error) *readiness {
	return &readiness{check: check, timeout: readyTimeout, ttl: readyCacheTTL, now: time.Now}
}

// ready answers whether the service can serve: the last result if it is fresh, else the result of the running (or
// a new) check, or ctx's error if ctx is done first.
func (r *readiness) ready(ctx context.Context) error {
	r.mu.Lock()
	if !r.at.IsZero() && r.now().Sub(r.at) < r.ttl {
		err := r.err
		r.mu.Unlock()
		return err
	}
	if r.running == nil {
		done := make(chan struct{})
		r.running = done
		go r.run(done) // #nosec G118 -- on purpose: the check outlives a caller that hangs up (decision 0042)
	}
	wait := r.running
	r.mu.Unlock()

	select {
	case <-wait:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run runs one check and records its result; a panic in it is a failed check (logged and reported), never a
// /readyz stuck on a check that never finishes.
func (r *readiness) run(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	var err error
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(ctx, "panic recovered", "panic", recovered, "stack", string(debug.Stack()))
			utility.ReportPanic(ctx, recovered)
			err = fmt.Errorf("readiness check panicked: %v", recovered)
		}
		r.mu.Lock()
		r.err, r.at, r.running = err, r.now(), nil
		r.mu.Unlock()
		close(done)
	}()
	err = r.check(ctx)
}
