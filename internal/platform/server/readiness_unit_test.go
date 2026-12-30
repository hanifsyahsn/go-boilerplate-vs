package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// fakeClock is a now() the test moves by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.t }
func (f *fakeClock) add(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

func newTestReadiness(check func(ctx context.Context) error) (*readiness, *fakeClock) {
	clock := &fakeClock{t: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
	r := newReadiness(check)
	r.now = clock.now
	return r, clock
}

func TestReadiness_U(t *testing.T) {
	down := errors.New("connection refused")
	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "callers at the same time share one check and its answer", run: func(t *testing.T) {
			var calls atomic.Int32
			release := make(chan struct{})
			r, _ := newTestReadiness(func(context.Context) error { calls.Add(1); <-release; return down })
			var wg sync.WaitGroup
			errs := make([]error, 20)
			for i := range errs {
				wg.Go(func() { errs[i] = r.ready(context.Background()) })
			}
			require.Eventually(t, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.running != nil },
				time.Second, time.Millisecond)
			time.Sleep(20 * time.Millisecond) // let every caller reach the wait
			close(release)
			wg.Wait()
			require.Equal(t, int32(1), calls.Load(), "one check for 20 callers")
			for _, err := range errs {
				require.ErrorIs(t, err, down)
			}
		}},
		{name: "a result answers for readyCacheTTL, then a new check runs", run: func(t *testing.T) {
			var calls atomic.Int32
			r, clock := newTestReadiness(func(context.Context) error { calls.Add(1); return nil })
			require.NoError(t, r.ready(context.Background()))
			clock.add(readyCacheTTL - time.Millisecond)
			require.NoError(t, r.ready(context.Background()))
			require.Equal(t, int32(1), calls.Load(), "still fresh: no second check")
			clock.add(time.Millisecond)
			require.NoError(t, r.ready(context.Background()))
			require.Equal(t, int32(2), calls.Load(), "stale: checked again")
		}},
		{name: "a failure is kept for the TTL too (a flood during an outage costs one check per second)", run: func(t *testing.T) {
			var calls atomic.Int32
			r, clock := newTestReadiness(func(context.Context) error { calls.Add(1); return down })
			for range 50 {
				require.ErrorIs(t, r.ready(context.Background()), down)
			}
			require.Equal(t, int32(1), calls.Load())
			clock.add(readyCacheTTL)
			require.ErrorIs(t, r.ready(context.Background()), down)
			require.Equal(t, int32(2), calls.Load())
		}},
		{name: "a hanging check: the caller gets its own deadline's error, and no second check starts", run: func(t *testing.T) {
			var calls atomic.Int32
			release := make(chan struct{})
			r, clock := newTestReadiness(func(context.Context) error { calls.Add(1); <-release; return nil })
			for range 3 {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				require.ErrorIs(t, r.ready(ctx), context.DeadlineExceeded)
				cancel()
				clock.add(readyCacheTTL) // even past the TTL: the hanging check is still the one
			}
			require.Equal(t, int32(1), calls.Load(), "one check hangs, none piles up behind it")
			close(release)
			require.Eventually(t, func() bool { return r.ready(context.Background()) == nil }, time.Second, time.Millisecond)
			require.Equal(t, int32(1), calls.Load(), "its late result is the answer (still fresh)")
		}},
		{name: "the check runs on its own context: a caller that hangs up doesn't cancel it", run: func(t *testing.T) {
			checkErr := make(chan error, 1)
			started := make(chan struct{})
			r, _ := newTestReadiness(func(ctx context.Context) error {
				close(started)
				time.Sleep(30 * time.Millisecond)
				checkErr <- ctx.Err()
				return nil
			})
			ctx, cancel := context.WithCancel(context.Background())
			go func() { <-started; cancel() }()
			require.ErrorIs(t, r.ready(ctx), context.Canceled)
			require.NoError(t, <-checkErr, "the check's context outlived the caller's")
		}},
		{name: "the check's own context ends after readyTimeout", run: func(t *testing.T) {
			var got time.Duration
			r, _ := newTestReadiness(func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				got = time.Until(deadline)
				return nil
			})
			require.NoError(t, r.ready(context.Background()))
			require.LessOrEqual(t, got, readyTimeout)
			require.Greater(t, got, readyTimeout-time.Second)
		}},
		{name: "a check that panics is a failed check, reported; the next one runs", run: func(t *testing.T) {
			var reported atomic.Int32
			utility.SetPanicHook(func(context.Context, any) { reported.Add(1) })
			defer utility.SetPanicHook(nil)
			var calls atomic.Int32
			r, clock := newTestReadiness(func(context.Context) error {
				if calls.Add(1) == 1 {
					panic("boom")
				}
				return nil
			})
			require.ErrorContains(t, r.ready(context.Background()), "readiness check panicked: boom")
			require.Equal(t, int32(1), reported.Load())
			clock.add(readyCacheTTL)
			require.NoError(t, r.ready(context.Background()))
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}
