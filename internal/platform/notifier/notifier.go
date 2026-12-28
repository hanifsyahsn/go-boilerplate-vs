// Package notifier sends operational alerts (a panic, a background job that
// failed) to the people running the service (decision 0011): a Notifier
// interface, Telegram as the first implementation, Noop when unconfigured.
package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
)

// Level is how bad an alert is.
type Level string

const (
	LevelError Level = "error"
	LevelWarn  Level = "warn"
)

// Alert is one operational event.
type Alert struct {
	Level Level
	// Title is short and stable — it is the dedupe key ("panic", "cleanup
	// failed: auth_tokens").
	Title string
	// Text is the details; never a body, token, password or email address.
	Text string
	// RequestID is optional.
	RequestID string
}

// Notifier takes an alert. Notify never blocks and never returns an error:
// alerting must not hurt the code that alerts.
type Notifier interface {
	Notify(ctx context.Context, a Alert)
}

// Noop drops every alert (no TELEGRAM_* configured).
type Noop struct{}

func NewNoop() Noop { return Noop{} }

func (Noop) Notify(context.Context, Alert) {}

const (
	// queueSize alerts wait for the sender; past it they are dropped.
	queueSize = 100
	// dedupeWindow sends one alert per title at most this often; the ones in
	// between are counted into the next one, or into a closing alert once the
	// window has passed (prune).
	dedupeWindow = 5 * time.Minute
	// pruneEvery is how often Run forgets the titles whose window has passed.
	pruneEvery = time.Minute
	// sendTimeout bounds one Telegram call.
	sendTimeout = 5 * time.Second
	// defaultAPIBase is Telegram's Bot API.
	defaultAPIBase = "https://api.telegram.org"
)

// Telegram sends alerts to one chat through a bot, asynchronously: Notify
// queues, Run (in main's background group) sends. The bot token never
// reaches a log.
type Telegram struct {
	token, chatID        string
	environment, service string

	queue  chan Alert
	client *http.Client

	// mu guards lastSent and suppressed. An entry lives one dedupeWindow
	// after its title was last sent; prune removes it, so titles that carry a
	// subject (an IP, a user id) don't pile up over the uptime.
	mu         sync.Mutex
	lastSent   map[string]time.Time
	suppressed map[string]held

	// Seams for tests.
	apiBase    string
	now        func() time.Time
	pruneEvery time.Duration
}

// held counts the alerts of one title held back since it was last sent; level
// is the latest one's.
type held struct {
	n     int
	level Level
}

// NewTelegram builds the notifier; environment and service head every
// message ("[production] go_boilerplate_vs — ERROR: …").
func NewTelegram(botToken, chatID, environment, service string) *Telegram {
	return &Telegram{
		token: botToken, chatID: chatID, environment: environment, service: service,
		queue:      make(chan Alert, queueSize),
		client:     &http.Client{Timeout: sendTimeout},
		lastSent:   map[string]time.Time{},
		suppressed: map[string]held{},
		apiBase:    defaultAPIBase,
		now:        time.Now,
		pruneEvery: pruneEvery,
	}
}

// Notify queues a for the sender. The same title is sent at most once per
// dedupeWindow: the ones in between are counted and the next one sent says
// "(N more since)" — or, when none comes within the window, Run sends a
// closing alert with the count (prune). A full queue drops the alert (logged).
func (t *Telegram) Notify(ctx context.Context, a Alert) {
	t.mu.Lock()
	now := t.now()
	if last, ok := t.lastSent[a.Title]; ok && now.Sub(last) < dedupeWindow {
		t.suppressed[a.Title] = held{n: t.suppressed[a.Title].n + 1, level: a.Level}
		t.mu.Unlock()
		return
	}
	t.lastSent[a.Title] = now
	if h := t.suppressed[a.Title]; h.n > 0 {
		a.Text += fmt.Sprintf("\n(%d more since)", h.n)
		delete(t.suppressed, a.Title)
	}
	t.mu.Unlock()
	t.enqueue(ctx, a)
}

// enqueue hands a to the sender without blocking; a full queue drops it.
func (t *Telegram) enqueue(ctx context.Context, a Alert) {
	select {
	case t.queue <- a:
	default:
		slog.WarnContext(ctx, "notifier: queue full, alert dropped", "title", a.Title)
		metrics.NotifierAlertsDropped.Inc()
	}
}

// Run sends queued alerts until ctx is done, then sends what is still queued
// and returns. Each send outlives a cancel (an alert raised during shutdown
// is still delivered), bounded by the client's timeout. Every pruneEvery,
// while ctx is live, it queues the closing alerts of prune behind the alerts
// already waiting (one queue: its cap and its order hold for them too).
func (t *Telegram) Run(ctx context.Context) {
	sendCtx := context.WithoutCancel(ctx)
	tick := time.NewTicker(t.pruneEvery)
	defer tick.Stop()
	for {
		select {
		case a := <-t.queue:
			t.send(sendCtx, a)
		case <-tick.C:
			t.queueClosing(ctx)
		case <-ctx.Done():
			for {
				select {
				case a := <-t.queue:
					t.send(sendCtx, a)
				default:
					return
				}
			}
		}
	}
}

// queueClosing queues the closing alerts of prune behind the waiting ones.
// Once ctx is done it does nothing: shutdown drains the queue, and held-back
// counts stay unsent (decision 0011).
func (t *Telegram) queueClosing(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	for _, a := range t.prune() {
		t.enqueue(ctx, a)
	}
}

// prune forgets every title last sent at least dedupeWindow ago, so the next
// alert with it goes out at once. A title with alerts held back since is not
// forgotten silently: it returns one closing alert with their count, under the
// same title and the latest one's level.
func (t *Telegram) prune() []Alert {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	var closing []Alert
	for title, last := range t.lastSent {
		if now.Sub(last) < dedupeWindow {
			continue
		}
		if h := t.suppressed[title]; h.n > 0 {
			closing = append(closing, Alert{Level: h.level, Title: title,
				Text: fmt.Sprintf("(%d more in the %d min after the last one)", h.n, int(dedupeWindow.Minutes()))})
		}
		delete(t.lastSent, title)
		delete(t.suppressed, title)
	}
	slices.SortFunc(closing, func(x, y Alert) int { return strings.Compare(x.Title, y.Title) })
	return closing
}

// message is the alert as Telegram shows it (plain text, no parse_mode).
func (t *Telegram) message(a Alert) string {
	msg := "[" + t.environment + "] " + t.service + " — " + strings.ToUpper(string(a.Level)) + ": " + a.Title + "\n" + a.Text
	if a.RequestID != "" {
		msg += "\nrequest_id: " + a.RequestID
	}
	return msg
}

func (t *Telegram) send(ctx context.Context, a Alert) {
	body, _ := json.Marshal(map[string]any{ // a map of strings and a bool always marshals
		"chat_id":                  t.chatID,
		"text":                     t.message(a),
		"disable_web_page_preview": true,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.apiBase+"/bot"+t.token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		slog.ErrorContext(ctx, "notifier: send failed", "status", 0, "err", t.redact(err))
		metrics.NotifierSendFailures.Inc()
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		// A *url.Error carries the URL, which carries the token.
		slog.ErrorContext(ctx, "notifier: send failed", "status", 0, "err", t.redact(err))
		metrics.NotifierSendFailures.Inc()
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		slog.ErrorContext(ctx, "notifier: send failed", "status", resp.StatusCode, "err", "telegram answered "+resp.Status)
		metrics.NotifierSendFailures.Inc()
	}
}

// redact is err's text with the bot token replaced by ***.
func (t *Telegram) redact(err error) string {
	if t.token == "" {
		return err.Error()
	}
	return strings.ReplaceAll(err.Error(), t.token, "***")
}
