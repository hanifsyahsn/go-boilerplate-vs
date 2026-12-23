# 0029 — Security alerts from the activity log

Status: built (2026-12-23) — `internal/features/securityalert`, migrations 000011 (`api_activity_logs.login_key`)
and 000012 (`security_alerts`); extends 0008 (activity log) and 0011 (ops notifier)

## Decision
1. **A background worker reads `api_activity_logs` every minute** (`securityalert.Worker`, in main's background
   group like the cleanup worker) and sends a warning through the ops `Notifier` (Telegram, decision 0011) when a
   subject goes over a rule's threshold within its window:

   | Rule | Counts | Subject | Default (`SECURITY_ALERT_*`) |
   |---|---|---|---|
   | `unauthorized_per_ip` | 401 answers | the client IP | `UNAUTHORIZED_PER_IP=20/10m` |
   | `login_failures_per_identifier` | login attempts answered 401 or 429 | the account's login key | `LOGIN_FAILURES_PER_IDENTIFIER=10/15m` |
   | `not_found_per_user` | 404 on a matched route with a `:param` (a resource by id) | the signed-in user | `NOT_FOUND_PER_USER=50/10m` |
   | `admin_writes_per_user` | any method but GET / HEAD / OPTIONS on `/api/admin/*`, any status | the signed-in user | `ADMIN_WRITES_PER_USER=30/10m` |

   Each key is `count/window`; `0` turns the rule off. The window is between 1 minute (the worker's interval) and
   24 hours (how long a claim is kept, item 3). Anything else stops the service at start.
2. **The login identifier never reaches the table as an email.** The activity log keeps no body (0008), so the
   login slice notes the attempt's account on its row: `api_activity_logs.login_key` = the first 16 hex
   characters of the SHA-256 of the email **as Postgres folds it** (the same fold the account lookup and the
   per-email limit use, so every spelling of one account shares one key). `middleware.ActivityLog` leaves an
   `ActivityNote` under the gin key `ActivityNoteKey`; the login service calls
   `middleware.NoteLoginIdentifier(ctx, folded)` once the email is folded. An attempt the per-IP limit refuses
   before the email is read has no key. The key is a hash, not a secret: whoever can read the table and guess an
   email can match it (the same people can read `users`); it keeps the email out of the log, its exports and the
   alerts.
3. **One alert per rule + subject per window, whatever the replica count.** Before it sends, the worker claims
   the subject in `security_alerts` (primary key `rule, subject`) with an upsert that only wins when the last
   alert for it is at least one window old; the row lock makes exactly one of several replicas win. A subject
   still over the threshold in the next window alerts again. The cleanup worker deletes claims older than 24 h,
   re-checking the age on the row it deletes: a stale claim renewed while the DELETE waits on it is kept.
4. **A flood can't fill the alert queue.** At most 5 subjects alert per rule and run, the most hits first; past
   that one summary alert per rule ("N more subjects…") — those not alerted yet alert in the next runs.
5. **Alert shape.** Level `warn`, title `security: <rule> <subject>` (the notifier's 5-minute dedupe is per
   title, so per subject), text with the hits, the window, the threshold and how widely they spread (routes,
   paths or IPs). An IP, a user id or a login key; never an email, a token or a body. Each alert is also logged
   (`security alert`, `rule`, `subject`, `hits`, `window`). A failed query is logged (`worker run failed`,
   `worker=securityalert`, `rule`) and sent as an error alert `security alert failed: <rule>`; the other rules
   still run.
6. **Reads.** Each rule is one grouped query over a few minutes of rows on `api_activity_logs_occurred_at_idx`;
   no new index.
7. **Telegram only for now** (through `Notifier`); email later if needed. Without `TELEGRAM_*` the worker still
   runs and the alerts are only logged.
8. **Out of scope:** blocking. The rate limits (0003) already stop guessing; this decision makes an attack visible.
   An IPv6 client is counted per address, not per /64 as the limits count it.

## Why
The activity log was only read by hand: a password-guessing run, a client trying stolen tokens or a user walking
through ids went unnoticed until someone looked. The rows are already there; a small worker over them turns them
into a message to the people running the service, without touching the request path.

## Tests
`TestWorker_RunOnce_U` (an alert once, claimed first with the window; a claimed subject quiet; a rule off never
reads; the per-rule cap and its summary; claimed subjects don't count against the cap; a failed read logged and
alerted while the other rules run; a failed claim ends the rule; a done ctx quiet; each rule's window, count and
text), `TestWorker_FailedOnShutdown_U`, `TestWorker_Run_U`; `TestWorker_Rules_I` (each rule against real rows:
at the threshold alerts, one under or outside the window stays quiet, other statuses / anonymous / unmatched routes
/ GETs don't count, the spread counted, never the email) and `TestWorker_OncePerWindow_I` (a second run quiet, a
new burst after the window alerts again, five replicas at once send one alert); `TestActivityLog_U` /
`TestLoginKey_U` (the key on the row, never the email, kept on a panic's 500), `TestService_Login_NotesLoginKey_U`
(wrong password, unknown email and an email-limit 429 note the key; an IP-limit 429 and a failed fold don't),
`TestRecorder_Columns_I`, `TestMigration_LockTimeout_I` (000011 too), the cleanup worker's
`security_alerts` cases and `TestWorker_SecurityAlertClaimRace_I` (a claim renewed while the cleanup waits on its
row survives), the config's `SECURITY_ALERT_*` cases.

## Adopting it in a derivative
Needs 0008 (activity log) and 0011 (notifier). Copy migrations 000011 / 000012 (renumbered; 000011 runs under
`lock_timeout`, see the hot-path migration rule), `internal/features/securityalert` with its tests, the
`ActivityNote` / `LoginKey` / `NoteLoginIdentifier` part of `middleware/activity_log.go` and the `login_key` column
in the recorder, the `NoteLoginIdentifier` call in the login service right after the email is folded, the cleanup
step, the `SECURITY_ALERT_*` config and the wiring in `main`. Check the rules against the service: an admin prefix
other than `/api/admin`, a login identifier that isn't an email (a username, a phone number: fold it the way the
lookup does), a service where 401s are normal traffic (raise or turn off that rule). With several replicas the
claim table already keeps one alert per window.
