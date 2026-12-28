package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

const token = "123456:SECRET-BOT-TOKEN"

// syncBuffer is a bytes.Buffer safe for the logger of several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// telegramServer records the sendMessage bodies and answers with status.
type telegramServer struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	bodies []map[string]any
}

func newTelegramServer(t *testing.T, status int) *telegramServer {
	t.Helper()
	s := &telegramServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *telegramServer) texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, b := range s.bodies {
		out = append(out, b["text"].(string))
	}
	return out
}

// runUntilSent notifies, then runs the sender until the queue is empty.
func drain(tg *Telegram) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tg.Run(ctx)
}

func TestTelegram_U(t *testing.T) {
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)

	testCases := []struct {
		name   string
		status int
		run    func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, logs *syncBuffer)
	}{
		{name: "the message: environment, service, level, title, text and request id, plain text, no link preview", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom", RequestID: "req-1"})
				drain(tg)
				require.Equal(t, []string{"[production] go_boilerplate_vs — ERROR: panic\nboom\nrequest_id: req-1"}, srv.texts())
				require.Equal(t, "/bot"+token+"/sendMessage", srv.paths[0])
				require.Equal(t, "-100200", srv.bodies[0]["chat_id"])
				require.Equal(t, true, srv.bodies[0]["disable_web_page_preview"])
				require.NotContains(t, srv.bodies[0], "parse_mode")
			}},
		{name: "a warning without a request id", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelWarn, Title: "cleanup failed: auth_tokens", Text: "db down"})
				drain(tg)
				require.Equal(t, []string{"[production] go_boilerplate_vs — WARN: cleanup failed: auth_tokens\ndb down"}, srv.texts())
			}},
		{name: "the same title within 5 min is sent once; the next one after says how many were held back", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				for range 4 {
					tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				}
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "other", Text: "x"})
				*clock = clock.Add(5 * time.Minute)
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "again"})
				drain(tg)
				require.Equal(t, []string{
					"[production] go_boilerplate_vs — ERROR: panic\nboom",
					"[production] go_boilerplate_vs — ERROR: other\nx",
					"[production] go_boilerplate_vs — ERROR: panic\nagain\n(3 more since)",
				}, srv.texts())
			}},
		{name: "a title held back and quiet for 5 min gets a closing alert with the count and the latest level, then goes out at once again", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelWarn, Title: "panic", Text: "boom"})
				*clock = clock.Add(5 * time.Minute)
				require.Equal(t, []Alert{{Level: LevelWarn, Title: "panic", Text: "(2 more in the 5 min after the last one)"}}, tg.prune())
				require.Empty(t, tg.lastSent)
				require.Empty(t, tg.suppressed)
				require.Empty(t, tg.prune(), "the count is reported once")
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "again"})
				drain(tg)
				require.Equal(t, []string{
					"[production] go_boilerplate_vs — ERROR: panic\nboom",
					"[production] go_boilerplate_vs — ERROR: panic\nagain",
				}, srv.texts(), "no (N more since): the count already went out")
			}},
		{name: "titles sent once and quiet for 5 min are forgotten without a message (subject titles don't pile up)", status: 200,
			run: func(t *testing.T, tg *Telegram, _ *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.queue = make(chan Alert, 200)
				for i := range 150 {
					tg.Notify(context.Background(), Alert{Level: LevelWarn, Title: fmt.Sprintf("security: unauthorized_ip 10.0.0.%d", i)})
				}
				require.Len(t, tg.lastSent, 150)
				*clock = clock.Add(5 * time.Minute)
				require.Empty(t, tg.prune())
				require.Empty(t, tg.lastSent)
				require.Empty(t, tg.suppressed)
			}},
		{name: "a title still inside its window is kept with its count, which the next one after the window carries", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				*clock = clock.Add(5*time.Minute - time.Second)
				require.Empty(t, tg.prune())
				require.Len(t, tg.lastSent, 1)
				*clock = clock.Add(time.Second)
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "again"})
				drain(tg)
				require.Equal(t, "[production] go_boilerplate_vs — ERROR: panic\nagain\n(1 more since)", srv.texts()[1])
			}},
		{name: "several titles: closing alerts only for the ones past their window, sorted by title", status: 200,
			run: func(t *testing.T, tg *Telegram, _ *telegramServer, clock *time.Time, _ *syncBuffer) {
				for _, title := range []string{"b", "b", "a", "a", "a", "quiet"} {
					tg.Notify(context.Background(), Alert{Level: LevelError, Title: title})
				}
				*clock = clock.Add(3 * time.Minute)
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "late"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "late"})
				*clock = clock.Add(2 * time.Minute)
				require.Equal(t, []Alert{
					{Level: LevelError, Title: "a", Text: "(2 more in the 5 min after the last one)"},
					{Level: LevelError, Title: "b", Text: "(1 more in the 5 min after the last one)"},
				}, tg.prune())
				require.Equal(t, map[string]held{"late": {n: 1, level: LevelError}}, tg.suppressed)
				require.Len(t, tg.lastSent, 1)
			}},
		{name: "Run sends the closing alert on its own tick", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.pruneEvery = 5 * time.Millisecond
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				*clock = clock.Add(5 * time.Minute) // before Run starts: the clock isn't written while it reads
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { tg.Run(ctx); close(done) }()
				require.Eventually(t, func() bool { return len(srv.texts()) == 2 }, 2*time.Second, 5*time.Millisecond)
				cancel()
				<-done
				require.Equal(t, []string{
					"[production] go_boilerplate_vs — ERROR: panic\nboom",
					"[production] go_boilerplate_vs — ERROR: panic\n(1 more in the 5 min after the last one)",
				}, srv.texts())
			}},
		{name: "a closing alert waits behind the alerts already queued (never ahead of the one it counts after)", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				*clock = clock.Add(5 * time.Minute)
				tg.queueClosing(context.Background())
				drain(tg)
				require.Equal(t, []string{
					"[production] go_boilerplate_vs — ERROR: panic\nboom",
					"[production] go_boilerplate_vs — ERROR: panic\n(1 more in the 5 min after the last one)",
				}, srv.texts())
			}},
		{name: "closing alerts obey the queue cap: a full queue drops them, logged, and the titles are still forgotten", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, logs *syncBuffer) {
				tg.queue = make(chan Alert, 2)
				for _, title := range []string{"a", "a", "b", "b"} {
					tg.Notify(context.Background(), Alert{Level: LevelError, Title: title, Text: "x"})
				}
				*clock = clock.Add(5 * time.Minute)
				tg.queueClosing(context.Background())
				require.Empty(t, tg.lastSent)
				require.Empty(t, tg.suppressed)
				drain(tg)
				require.Equal(t, []string{
					"[production] go_boilerplate_vs — ERROR: a\nx",
					"[production] go_boilerplate_vs — ERROR: b\nx",
				}, srv.texts())
				require.Contains(t, logs.String(), `"msg":"notifier: queue full, alert dropped","title":"a"`)
				require.Contains(t, logs.String(), `"msg":"notifier: queue full, alert dropped","title":"b"`)
			}},
		{name: "once shutdown has started no closing alert is queued; held-back counts still waiting are not sent", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, clock *time.Time, _ *syncBuffer) {
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
				*clock = clock.Add(5 * time.Minute)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				tg.queueClosing(ctx)
				require.Len(t, tg.queue, 1, "only the alert sent before")
				require.Equal(t, map[string]held{"panic": {n: 1, level: LevelError}}, tg.suppressed)
				tg.pruneEvery = time.Millisecond
				tg.Run(ctx)
				require.Equal(t, []string{"[production] go_boilerplate_vs — ERROR: panic\nboom"}, srv.texts())
			}},
		{name: "Notify from many goroutines while Run prunes: one message, every other alert counted", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, _ *syncBuffer) {
				tg.now = time.Now // the test's clock var isn't safe across goroutines
				tg.pruneEvery = time.Millisecond
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { tg.Run(ctx); close(done) }()
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() {
						for range 50 {
							tg.Notify(context.Background(), Alert{Level: LevelError, Title: "panic", Text: "boom"})
							time.Sleep(50 * time.Microsecond) // let ticks land between them
						}
					})
				}
				wg.Wait()
				cancel()
				<-done
				require.Equal(t, []string{"[production] go_boilerplate_vs — ERROR: panic\nboom"}, srv.texts())
				require.Equal(t, 399, tg.suppressed["panic"].n)
			}},
		{name: "a full queue drops the alert and logs it", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, logs *syncBuffer) {
				tg.queue = make(chan Alert, 1)
				tg.Notify(context.Background(), Alert{Title: "a"})
				tg.Notify(context.Background(), Alert{Title: "b"}) // nothing drains yet: dropped
				drain(tg)
				require.Len(t, srv.texts(), 1)
				require.Contains(t, logs.String(), `"msg":"notifier: queue full, alert dropped"`)
			}},
		{name: "a 500 from Telegram is logged with the status, without the token", status: 500,
			run: func(t *testing.T, tg *Telegram, _ *telegramServer, _ *time.Time, logs *syncBuffer) {
				tg.Notify(context.Background(), Alert{Title: "a"})
				drain(tg)
				require.Contains(t, logs.String(), `"msg":"notifier: send failed"`)
				require.Contains(t, logs.String(), `"status":500`)
				require.NotContains(t, logs.String(), "SECRET-BOT-TOKEN")
			}},
		{name: "a transport error carries the URL; the log has the token as ***", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, logs *syncBuffer) {
				srv.Close() // nothing answers now
				tg.Notify(context.Background(), Alert{Title: "a"})
				drain(tg)
				require.Contains(t, logs.String(), `"msg":"notifier: send failed"`)
				require.Contains(t, logs.String(), "/bot***/sendMessage")
				require.NotContains(t, logs.String(), "SECRET-BOT-TOKEN")
			}},
		{name: "an unusable API URL is logged without the token", status: 200,
			run: func(t *testing.T, tg *Telegram, _ *telegramServer, _ *time.Time, logs *syncBuffer) {
				tg.apiBase = "http://bad host"
				tg.Notify(context.Background(), Alert{Title: "a"})
				drain(tg)
				require.Contains(t, logs.String(), `"msg":"notifier: send failed"`)
				require.NotContains(t, logs.String(), "SECRET-BOT-TOKEN")
			}},
		{name: "alerts queued before shutdown are still sent; Run keeps sending while live", status: 200,
			run: func(t *testing.T, tg *Telegram, srv *telegramServer, _ *time.Time, _ *syncBuffer) {
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { tg.Run(ctx); close(done) }()
				tg.Notify(context.Background(), Alert{Title: "live"})
				require.Eventually(t, func() bool { return len(srv.texts()) == 1 }, 2*time.Second, 5*time.Millisecond)
				cancel()
				<-done
			}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			logs := &syncBuffer{}
			l, err := logging.New(logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			srv := newTelegramServer(t, tc.status)
			tg := NewTelegram(token, "-100200", "production", "go_boilerplate_vs")
			tg.apiBase = srv.URL
			clock := now
			tg.now = func() time.Time { return clock }
			droppedBefore := testutil.ToFloat64(metrics.NotifierAlertsDropped)
			failedBefore := testutil.ToFloat64(metrics.NotifierSendFailures)
			tc.run(t, tg, srv, &clock, logs)

			// Metrics (decision 0038): every drop and every failed send logged is counted too.
			require.InDelta(t, droppedBefore+float64(strings.Count(logs.String(), `"msg":"notifier: queue full, alert dropped"`)),
				testutil.ToFloat64(metrics.NotifierAlertsDropped), 0, "notifier_alerts_dropped_total")
			require.InDelta(t, failedBefore+float64(strings.Count(logs.String(), `"msg":"notifier: send failed"`)),
				testutil.ToFloat64(metrics.NotifierSendFailures), 0, "notifier_send_failures_total")
		})
	}
}

func TestNoop_U(t *testing.T) {
	testCases := []struct{ name string }{{name: "Noop takes an alert and does nothing"}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var n Notifier = NewNoop()
			n.Notify(context.Background(), Alert{Title: "x"})
		})
	}
}

func TestTelegram_Redact_U(t *testing.T) {
	testCases := []struct {
		name  string
		token string
		err   error
		want  string
	}{
		{name: "the token is replaced by ***", token: "abc:XYZ", err: io.ErrUnexpectedEOF, want: io.ErrUnexpectedEOF.Error()},
		{name: "a token inside the message", token: "abc:XYZ", err: &json.SyntaxError{}, want: (&json.SyntaxError{}).Error()},
		{name: "no token: the text as is (never *** between every character)", token: "", err: io.EOF, want: "EOF"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, NewTelegram(tc.token, "1", "e", "s").redact(tc.err))
		})
	}
}
