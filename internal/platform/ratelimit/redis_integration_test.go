package ratelimit

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// testCallTimeout replaces RedisTimeout in the tests against the real Redis:
// they check behaviour, not latency, and under a full make check a first call
// (dial + EVALSHA + EVAL) once took over the 150 ms production bound.
// TestRedis_Timeout_U pins that bound; TestRedis_Down_I keeps it.
const testCallTimeout = 2 * time.Second

// newTestRedis is NewRedis with testCallTimeout.
func newTestRedis(c *redis.Client, rate Rate, name string) *Redis {
	l := NewRedis(c, rate, name)
	l.timeout = testCallTimeout
	return l
}

var (
	redisOnce   sync.Once
	redisClient *redis.Client
	redisErr    error
)

// testRedis starts one testhelper.RedisImage container for the package's tests.
func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	redisOnce.Do(func() {
		addr, _, err := testhelper.StartRedis(context.Background()) // Ryuk stops it with the test binary
		if err != nil {
			redisErr = err
			return
		}
		redisClient = redis.NewClient(&redis.Options{Addr: addr})
	})
	require.NoError(t, redisErr)
	return redisClient
}

func TestRedis_Contract_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	c := testRedis(t)
	// A real clock: the refill case sleeps 1.2 intervals and then wants the
	// second take refused, which holds while less than 2 intervals passed
	// since the burst was spent. 2 s leaves a loaded machine 1.6 s of slack
	// (1 s left only 0.8 s, and a full make check once used it up).
	runLimiterContract(t, 2*time.Second, func(r Rate) Limiter {
		return newTestRedis(c, r, uuid.NewString()) // a fresh name: fresh keys
	}, func(_ Limiter, d time.Duration) {
		time.Sleep(d)
	})
}

func TestRedis_Take_Parallel_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	c := testRedis(t)

	testCases := []struct {
		name        string
		parallel    int
		burst       int
		wantAllowed int64
	}{
		{name: "50 goroutines on a burst of 10: exactly 10 allowed", parallel: 50, burst: 10, wantAllowed: 10},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			l := newTestRedis(c, Rate{Burst: tc.burst, Per: time.Hour}, uuid.NewString())
			var allowed atomic.Int64
			var wg sync.WaitGroup
			for range tc.parallel {
				wg.Add(1)
				go func() {
					defer wg.Done()
					d, err := l.Take(context.Background(), "k")
					if err == nil && d.Allowed {
						allowed.Add(1)
					}
				}()
			}
			wg.Wait()
			require.Equal(t, tc.wantAllowed, allowed.Load())
		})
	}
}

func TestRedis_KeyExpires_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	c := testRedis(t)

	testCases := []struct {
		name string
		rate Rate
	}{
		{name: "a bucket's key expires within Per + 1 s (left alone that long it is full again)", rate: Rate{Burst: 5, Per: time.Minute}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			name := uuid.NewString()
			l := newTestRedis(c, tc.rate, name)
			_, err := l.Take(context.Background(), "k")
			require.NoError(t, err)
			ttl, err := c.PTTL(context.Background(), "rl:"+name+":k").Result()
			require.NoError(t, err)
			require.Greater(t, ttl, time.Duration(0))
			require.LessOrEqual(t, ttl, tc.rate.Per+time.Second)
		})
	}
}

func TestRedis_Down_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name string
	}{
		{name: "an unreachable Redis is an error from every method, within the timeout"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
			defer func() { _ = c.Close() }()
			l := NewRedis(c, Rate{Burst: 1, Per: time.Minute}, "down")
			start := time.Now()
			_, err := l.Take(context.Background(), "k")
			require.ErrorContains(t, err, "ratelimit.Redis.Take")
			require.ErrorContains(t, l.Reset(context.Background(), "k"), "ratelimit.Redis.Reset")
			require.ErrorContains(t, l.Return(context.Background(), "k"), "ratelimit.Redis.Return")
			require.Less(t, time.Since(start), 3*time.Second)
		})
	}
}

func TestRedis_StoredStatePrecision_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	c := testRedis(t)

	testCases := []struct {
		name string
		take func(l *Redis) error
	}{
		{name: "after a take, the bucket's timestamp is stored as whole microseconds, every digit kept", take: func(l *Redis) error {
			_, err := l.Take(context.Background(), "k")
			return err
		}},
		{name: "after a return, the same", take: func(l *Redis) error {
			if _, err := l.Take(context.Background(), "k"); err != nil {
				return err
			}
			return l.Return(context.Background(), "k")
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			name := uuid.NewString()
			l := newTestRedis(c, Rate{Burst: 5, Per: time.Minute}, name)
			require.NoError(t, tc.take(l))

			ts, err := c.HGet(context.Background(), "rl:"+name+":k", "ts").Result()
			require.NoError(t, err)
			// Lua 5.1's tostring gave "1.7629434567891e+15": 14 digits, 100 µs.
			require.Regexp(t, `^\d{16}$`, ts, "a 16-digit µs timestamp, no exponent, no rounding")
			tm, err := c.Time(context.Background()).Result()
			require.NoError(t, err)
			stored, err := strconv.ParseInt(ts, 10, 64)
			require.NoError(t, err)
			require.InDelta(t, tm.UnixMicro(), stored, float64(time.Second.Microseconds()), "it is Redis' clock, in µs")
		})
	}
}

// TestWithFallback_CallerGone_I: a hang-up must not let a caller refill a
// Redis bucket (decision 0046, review R1). A login takes its token, a query
// fails because the client left, and the give-back runs on a ctx that
// outlives the request, to both stores; had the hung-up Take fallen back to
// memory, that give-back would add to Redis a token Redis never took.
func TestWithFallback_CallerGone_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	c := testRedis(t)

	testCases := []struct {
		name string
	}{
		{name: "an empty Redis bucket stays empty through hung-up attempts and their give-backs"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rate := Rate{Burst: 1, Per: time.Hour}
			l := WithFallback(newTestRedis(c, rate, uuid.NewString()), NewMemory(rate), "auth")
			d, err := l.Take(context.Background(), "k")
			require.NoError(t, err)
			require.True(t, d.Allowed, "the one token")

			for range 3 {
				gone, hangUp := context.WithCancel(context.Background())
				hangUp()
				d, err := l.Take(gone, "k")
				require.ErrorIs(t, err, context.Canceled, "the hung-up attempt is an error, not a memory token")
				if err == nil && d.Allowed {
					// The login's next query fails (the client left): it gives
					// the token it was handed back, as login does.
					require.NoError(t, l.Return(context.WithoutCancel(gone), "k"))
				}
			}
			d, err = l.Take(context.Background(), "k")
			require.NoError(t, err)
			require.False(t, d.Allowed, "the bucket is still empty")
		})
	}
}
