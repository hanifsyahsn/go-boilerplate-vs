# 0011 — Ops notifier

Status: built (2026-11-11).

## Decision
A `Notifier` interface for operational alerts (background failures, panics), Telegram as the first
implementation, a no-op when unconfigured. Tokens from env only.

## As built
- `internal/platform/notifier`: `Notifier` (never blocks, never errors), `NewTelegram` (async queue of 100 sent by
  `Run` on its own ctx and group in main, stopped after the background group so a job's last alert is sent, one alert per title per 5 min with "(N more since)", plain text, 5 s timeout,
  the bot token redacted from every logged error) and `NewNoop`.
- `TELEGRAM_BOT_TOKEN` + `TELEGRAM_CHAT_ID`, both or neither.
- Alerts: every recovered panic (request or background goroutine, through `utility.SetPanicHook`), a cleanup
  table's failure, a failed activity-log write.

## Amended 2026-12-26: dedupe entries are forgotten, held-back counts are sent

The dedupe kept a `lastSent` time and a held-back count per title for the whole uptime. Security alert titles
(decision 0029) carry their subject (an IP, a login key, a user id), so the maps only grew. And an alert held
back was reported only inside the next alert with the same title — hours later, or never: a burst of 50 panics
showed as one message.

- `Run` checks every minute (`pruneEvery`): a title last sent at least `dedupeWindow` (5 min) ago is forgotten,
  so the next alert with it goes out at once.
- If alerts with that title were held back since, it is not forgotten silently: one closing alert is queued first,
  under the same title and the latest held-back alert's level, text `(N more in the 5 min after the last one)`.
- Closing alerts go through the same queue as every alert (`queueClosing` → `enqueue`): they wait behind the alerts
  already queued (never ahead of the one they count after), obey its cap of 100 (full → dropped, logged), and `Run`
  stays free to drain the queue. Once shutdown has started none is queued.
- An alert with the same title after the window but before the check still carries `(N more since)`, as before;
  the count is reported once either way.
- Held-back counts still waiting at shutdown are not sent (as before).
- Tests: `TestTelegram_U` (closing alert with count and level, forgotten titles, a title inside its window kept,
  several titles sorted, `Run`'s own tick, FIFO behind queued alerts, the queue cap, nothing queued or sent for
  held-back counts at shutdown, `Notify` from many goroutines while `Run` prunes).
