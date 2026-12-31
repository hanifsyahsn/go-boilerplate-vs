// Package workpool runs background jobs on a fixed number of workers from a bounded queue (decision 0047).
//
// A request that will hand work to the background reserves its place first, before any work of its own:
// Reserve answers a 503 with Retry-After when the queue is full, so a flood can neither grow goroutines and
// memory without bound nor leave half-done work behind (a challenge opened whose code is never sent, a token
// consumed whose notice never goes out). The reserved place is then used with Slot.Go, or given back with
// Slot.Release (deferred: a no-op once Go ran).
//
// Run starts the workers in main's background group. When its ctx is done, the pool stops taking jobs onto
// the queue (a Go after that runs the job in the caller's goroutine, so nothing reserved is ever lost), the
// workers run what is queued and Run returns: main waits for it, bounded by its shutdown deadline.
package workpool

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// CodeBusy is the 503 of a full queue: the request did nothing, the client tries again after Retry-After.
var CodeBusy = apperror.NewCode("server_busy", http.StatusServiceUnavailable)

// BusyMessage is CodeBusy's detail.
const BusyMessage = "We're handling a lot of requests right now. Please try again in a few seconds."

// RetryAfter is the wait a full queue asks for: a queue drains in seconds unless the mail server hangs, and a
// client that waits longer only delays a sign-in.
const RetryAfter = 5 * time.Second

// ErrBusy is the cause inside CodeBusy's error (errors.Is sees it through the AppError).
var ErrBusy = errors.New("workpool: queue full")

type job struct {
	ctx context.Context
	fn  func(context.Context)
}

// Pool is a fixed set of workers and a bounded queue. The zero value is not usable: New, or Inline / Busy in
// tests.
type Pool struct {
	name    string
	workers int
	// places holds one token per reserved place (a Slot not yet used or released, or a job queued and not yet
	// picked up): Reserve fails when it is full, and since a token is freed only when a worker picks the job up,
	// the queue (same capacity) never blocks a Go.
	places chan struct{}
	jobs   chan job

	mu      sync.Mutex
	stopped bool
	quit    chan struct{}

	inline bool // tests: every Reserve succeeds, Go runs the job at once in the caller's goroutine
}

// New makes a pool of workers workers and a queue of queue jobs. name is the metrics' pool label (a
// metrics.Pool* constant). It panics on a size below 1: a pool that can't run anything is a wiring bug.
func New(name string, workers, queue int) *Pool {
	if workers < 1 || queue < 1 {
		panic(fmt.Sprintf("workpool.New(%q): workers %d and queue %d must be at least 1", name, workers, queue))
	}
	return &Pool{name: name, workers: workers, places: make(chan struct{}, queue), jobs: make(chan job, queue),
		quit: make(chan struct{})}
}

// Inline is a pool for tests: every Reserve succeeds and a Slot's Go runs the job before it returns.
func Inline() *Pool {
	return &Pool{inline: true}
}

// Busy is a pool for tests whose queue is always full: every Reserve is the 503.
func Busy() *Pool {
	return &Pool{places: make(chan struct{}), quit: make(chan struct{})}
}

// Len is the number of jobs queued and not yet picked up by a worker (the queue gauge).
func (p *Pool) Len() int {
	return len(p.jobs)
}

// Reserve takes a place in the queue for one job, or returns the 503 (CodeBusy, Retry-After, ErrBusy inside)
// when the queue is full. feature names the caller in the error's cause, for the log.
func (p *Pool) Reserve(feature string) (*Slot, error) {
	if p.inline {
		return &Slot{pool: p}, nil
	}
	select {
	case p.places <- struct{}{}:
		return &Slot{pool: p}, nil
	default:
		if p.name != "" {
			metrics.BackgroundRefused.WithLabelValues(p.name).Inc()
		}
		return nil, apperror.New(CodeBusy, BusyMessage, fmt.Errorf("(%s) pool %s: %w", feature, p.name, ErrBusy)).
			WithRetryAfter(RetryAfter)
	}
}

// Run runs the workers until ctx is done, then the jobs still queued, and returns once they all have.
func (p *Pool) Run(ctx context.Context) {
	if p.inline || p.jobs == nil {
		<-ctx.Done()
		return
	}
	var wg sync.WaitGroup
	for range p.workers {
		wg.Go(p.work)
	}
	<-ctx.Done()
	p.mu.Lock()
	p.stopped = true // no Go puts a job on the queue after this: the drain below is final
	close(p.quit)
	p.mu.Unlock()
	wg.Wait()
}

func (p *Pool) work() {
	for {
		select {
		case j := <-p.jobs:
			p.run(j)
		case <-p.quit:
			for {
				select {
				case j := <-p.jobs:
					p.run(j)
				default:
					return
				}
			}
		}
	}
}

func (p *Pool) run(j job) {
	<-p.places // the place is free again once a worker holds the job
	utility.RunRecovered(j.ctx, j.fn)
}

// Slot is one reserved place. Use it once with Go, or give it back with Release; a Slot is owned by the
// goroutine that reserved it.
type Slot struct {
	pool *Pool
	done bool
}

// Go hands fn to the pool with a ctx detached from the request (requestid.Detach: the request id and the
// caller stay, the cancel doesn't — a *gin.Context is reused for the next request). A panic in fn is
// recovered and logged. Calling Go twice, or after Release, panics: it is a bug in the caller.
func (s *Slot) Go(ctx context.Context, fn func(context.Context)) {
	if s.done {
		panic("workpool: Slot used twice")
	}
	s.done = true
	ctx = requestid.Detach(ctx)
	p := s.pool
	if p.inline {
		utility.RunRecovered(ctx, fn)
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		// The workers are draining or gone (a request outlived the server's drain): run it here rather than
		// lose it. Its place is freed first, as a worker would.
		<-p.places
		utility.RunRecovered(ctx, fn)
		return
	}
	p.jobs <- job{ctx: ctx, fn: fn} // never blocks: a place is held for it
	p.mu.Unlock()
}

// Release gives the place back when the work didn't happen (an error before Go). A no-op after Go or a first
// Release, so `defer slot.Release()` right after Reserve is the way to use it.
func (s *Slot) Release() {
	if s.done {
		return
	}
	s.done = true
	if !s.pool.inline {
		<-s.pool.places
	}
}
