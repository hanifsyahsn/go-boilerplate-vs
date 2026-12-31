package workpool

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// requireBusy asserts err is the full queue's 503.
func requireBusy(t *testing.T, err error) {
	t.Helper()
	var appErr *apperror.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, CodeBusy, appErr.Code)
	require.Equal(t, http.StatusServiceUnavailable, appErr.Code.Status())
	require.Equal(t, BusyMessage, appErr.Message)
	require.Equal(t, RetryAfter, appErr.RetryAfter)
	require.ErrorIs(t, err, ErrBusy)
}

func TestPool_Reserve_U(t *testing.T) {
	testCases := []struct {
		name string
		run  func(t *testing.T, p *Pool)
	}{
		{name: "places up to the queue's size are given, the next one is a 503 with Retry-After and counted",
			run: func(t *testing.T, p *Pool) {
				before := testutil.ToFloat64(metrics.BackgroundRefused.WithLabelValues(metrics.PoolJobs))
				for range 3 {
					_, err := p.Reserve("test")
					require.NoError(t, err)
				}
				_, err := p.Reserve("test")
				requireBusy(t, err)
				require.InDelta(t, before+1, testutil.ToFloat64(metrics.BackgroundRefused.WithLabelValues(metrics.PoolJobs)), 0)
			}},
		{name: "a released place can be reserved again",
			run: func(t *testing.T, p *Pool) {
				var slots []*Slot
				for range 3 {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					slots = append(slots, s)
				}
				slots[0].Release()
				slots[0].Release() // a second Release gives back nothing more
				_, err := p.Reserve("test")
				require.NoError(t, err)
				_, err = p.Reserve("test")
				requireBusy(t, err)
			}},
		{name: "a queued job keeps its place until a worker picks it up; Release after Go gives back nothing",
			run: func(t *testing.T, p *Pool) {
				for range 3 {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					s.Go(context.Background(), func(context.Context) {})
					s.Release()
				}
				require.Equal(t, 3, p.Len())
				_, err := p.Reserve("test")
				requireBusy(t, err)
			}},
		{name: "a slot used twice, or after Release, panics",
			run: func(t *testing.T, p *Pool) {
				s, err := p.Reserve("test")
				require.NoError(t, err)
				s.Go(context.Background(), func(context.Context) {})
				require.PanicsWithValue(t, "workpool: Slot used twice", func() { s.Go(context.Background(), func(context.Context) {}) })
				r, err := p.Reserve("test")
				require.NoError(t, err)
				r.Release()
				require.Panics(t, func() { r.Go(context.Background(), func(context.Context) {}) })
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, New(metrics.PoolJobs, 1, 3)) // workers not started: nothing leaves the queue
		})
	}
}

func TestNew_U(t *testing.T) {
	testCases := []struct {
		name             string
		workers, queue   int
		wantPanicContain string
	}{
		{name: "no worker is a wiring bug", workers: 0, queue: 1, wantPanicContain: "workers 0"},
		{name: "no queue is a wiring bug", workers: 1, queue: 0, wantPanicContain: "queue 0"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				require.NotNil(t, r)
				require.Contains(t, r, tc.wantPanicContain)
			}()
			New("x", tc.workers, tc.queue)
		})
	}
}

func TestPool_Run_U(t *testing.T) {
	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "never more jobs run at once than the pool has workers",
			run: func(t *testing.T) {
				p := New("", 2, 10)
				ctx, stop := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { p.Run(ctx); close(done) }()
				var mu sync.Mutex
				running, most := 0, 0
				entered := make(chan struct{}, 6)
				release := make(chan struct{})
				for range 6 {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					s.Go(context.Background(), func(context.Context) {
						mu.Lock()
						running++
						most = max(most, running)
						mu.Unlock()
						entered <- struct{}{}
						<-release
						mu.Lock()
						running--
						mu.Unlock()
					})
				}
				<-entered
				<-entered // both workers are busy
				time.Sleep(20 * time.Millisecond)
				require.Empty(t, entered, "no third job started while two run")
				require.Equal(t, 4, p.Len(), "the rest wait in the queue")
				close(release)
				stop()
				<-done
				mu.Lock()
				defer mu.Unlock()
				require.Equal(t, 2, most)
				require.Zero(t, p.Len())
			}},
		{name: "at shutdown the queued jobs still run, and Run returns only after them",
			run: func(t *testing.T) {
				p := New("", 1, 10)
				var ran atomic.Int32
				for range 5 {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					s.Go(context.Background(), func(context.Context) { time.Sleep(time.Millisecond); ran.Add(1) })
				}
				ctx, stop := context.WithCancel(context.Background())
				stop() // stopped before any worker started: everything is drained
				p.Run(ctx)
				require.Equal(t, int32(5), ran.Load())
			}},
		{name: "a job handed over after the pool stopped runs in the caller's goroutine before Go returns",
			run: func(t *testing.T) {
				p := New("", 1, 2)
				s, err := p.Reserve("test")
				require.NoError(t, err)
				ctx, stop := context.WithCancel(context.Background())
				stop()
				p.Run(ctx)
				ran := false
				s.Go(context.Background(), func(context.Context) { ran = true })
				require.True(t, ran)
				_, err = p.Reserve("test")
				require.NoError(t, err, "its place was given back")
			}},
		{name: "a job runs on a ctx detached from the request: the request id stays, the cancel doesn't",
			run: func(t *testing.T) {
				p := New("", 1, 2)
				reqCtx, cancel := context.WithCancel(requestid.With(context.Background(), "req-1"))
				var got context.Context
				s, err := p.Reserve("test")
				require.NoError(t, err)
				s.Go(reqCtx, func(ctx context.Context) { got = ctx })
				cancel()
				ctx, stop := context.WithCancel(context.Background())
				stop()
				p.Run(ctx)
				require.NoError(t, got.Err())
				require.Equal(t, "req-1", requestid.FromContext(got))
			}},
		{name: "callers reserving, handing over and releasing in parallel while the pool stops: every job handed over runs exactly once, no place leaks",
			run: func(t *testing.T) {
				p := New("", 3, 8)
				ctx, stop := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { p.Run(ctx); close(done) }()
				var handed, ran atomic.Int64
				var callers sync.WaitGroup
				for i := range 16 {
					callers.Go(func() {
						for j := range 200 {
							s, err := p.Reserve("test")
							if err != nil {
								continue // full: the 503
							}
							if (i+j)%3 == 0 {
								s.Release()
								continue
							}
							handed.Add(1)
							s.Go(context.Background(), func(context.Context) { ran.Add(1) })
						}
					})
				}
				time.Sleep(time.Millisecond)
				stop() // the stop races the callers: some jobs queue, some run in their caller
				callers.Wait()
				<-done
				require.Equal(t, handed.Load(), ran.Load())
				require.Zero(t, p.Len())
				for range 8 { // every place is free again
					_, err := p.Reserve("test")
					require.NoError(t, err)
				}
			}},
		{name: "a panic in a job is recovered and reported; the worker goes on with the next job",
			run: func(t *testing.T) {
				var reported atomic.Int32
				utility.SetPanicHook(func(context.Context, any) { reported.Add(1) })
				defer utility.SetPanicHook(nil)
				p := New("", 1, 2)
				ran := false
				for _, fn := range []func(context.Context){func(context.Context) { panic("boom") }, func(context.Context) { ran = true }} {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					s.Go(context.Background(), fn)
				}
				ctx, stop := context.WithCancel(context.Background())
				stop()
				p.Run(ctx)
				require.Equal(t, int32(1), reported.Load())
				require.True(t, ran)
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}

func TestTestPools_U(t *testing.T) {
	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "Inline: every place is given and the job runs before Go returns, on a detached ctx",
			run: func(t *testing.T) {
				p := Inline()
				reqCtx, cancel := context.WithCancel(requestid.With(context.Background(), "req-1"))
				cancel()
				for range 3 {
					s, err := p.Reserve("test")
					require.NoError(t, err)
					var got context.Context
					s.Go(reqCtx, func(ctx context.Context) { got = ctx })
					require.NotNil(t, got)
					require.NoError(t, got.Err())
					require.Equal(t, "req-1", requestid.FromContext(got))
				}
				s, err := p.Reserve("test")
				require.NoError(t, err)
				s.Release() // nothing to give back
				ctx, stop := context.WithCancel(context.Background())
				stop()
				p.Run(ctx) // returns at once
				require.Zero(t, p.Len())
			}},
		{name: "Busy: every Reserve is the 503; Run returns once stopped",
			run: func(t *testing.T) {
				p := Busy()
				_, err := p.Reserve("test")
				requireBusy(t, err)
				ctx, stop := context.WithCancel(context.Background())
				stop()
				p.Run(ctx)
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}
