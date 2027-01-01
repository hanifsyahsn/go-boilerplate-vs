---
paths:
  - "internal/features/auth/**"
  - "internal/features/me/**"
  - "internal/features/admin/**"
  - "internal/features/session/**"
  - "internal/platform/middleware/access_token*"
  - "internal/platform/middleware/require_role*"
  - "internal/platform/middleware/rate_limit*"
  - "internal/platform/ratelimit/**"
  - "internal/platform/server/**"
  - "internal/platform/config/**"
  - ".semgrep/**"
  - "internal/platform/jwttoken/**"
  - "internal/shared/password/**"
  - "internal/shared/onetimetoken/**"
  - "internal/shared/testaccount/**"
  - "cmd/testaccount/**"
  - "internal/platform/mailer/**"
  - "internal/shared/enum/**"
  - "internal/platform/db/migration/000002_*"
  - "internal/platform/db/migration/000004_*"
  - "internal/platform/db/migration/000005_*"
  - "internal/platform/db/migration/000010_*"
---
# Auth: register, login, refresh, logout

Moved verbatim from CLAUDE.md on 2026-11-04. Related rules: jsonapi.md (request documents, the `sessions` /
`users` types), logging.md (`user_id` on the request context). What applies everywhere is in the root CLAUDE.md.

### Auth

- **Password length is in bytes** (decision 0018), never `max=72` — `max` counts characters, bcrypt refuses over
  72 **bytes**, so 40 accented letters passed `max` and register answered 500. A **new** password (register,
  reset, change's `password`) validates `nfcmaxbytes=72` (`validation.NFCMaxBytes`: bytes of the NFC form, the one
  hashed); a password being **checked** (login, change's `current_password`) `checkmaxbytes=72`
  (`validation.CheckMaxBytes`: fits as sent **or** in NFC — the two forms `Verify` compares). A new password's
  minimum stays `min=8` characters as sent. A new password also validates `assignedchars` (after `nfcmaxbytes`, so a
  huge body is refused before it is scanned): every code point assigned in the Unicode version NFC uses
  (`password.AllAssigned`, `rangetable.Assigned(norm.Version)`) — NFC is stable only for assigned code points, and
  `x/text` switches tables with the Go version (Go 1.27: Unicode 15 → 17). Never on a checked password (it would lock
  its owner out). Tests: `TestAllAssigned_U`, `TestAssignedChars_U`, the handler tests of register, reset, change,
  login.
- **Passwords are NFC** (decision 0019): only through the `password` package, never bcrypt directly. `Hash` and
  `Verify` normalize (`password.Normalize`); `Verify` falls back to the bytes as sent for a hash made before 0019
  (`Match.Legacy`, only when the NFC form fits bcrypt), and login then rehashes it — after the active check, on
  `context.WithoutCancel` (`RehashPassword`, compare-and-set on the old hash: 0 rows → info `login: rehash
  skipped, stored hash no longer the one checked`; a failure → warn `login: rehash password failed`, both with
  `target_user_id`). **A form over 72 bytes never matches** (`password.MaxBytes`): `CompareHashAndPassword`
  doesn't check the length, it reads the first 72 bytes, so a 72-byte password plus anything would pass. `VerifyOrWaste` spends a second comparison for non-NFC input on an
  unknown email too (timing). Tests: `TestVerify_NFC_U`, `TestVerifyOrWaste_Comparisons_U`,
  `TestService_Login_LegacyRehash_U`, `TestService_Login_NFC_I`, `TestNFCMaxBytes_U`, `TestCheckMaxBytes_U`,
  `TestFitsNFC_U`, `TestService_Change_I`.
- **Register answers the same for a new and a taken email** (decision 0033): a `users` document; role is always
  `user` (a `role` attribute is a 403); a `.test` email is a 422; no query parameter applies (empty `QuerySpec`).
  Then **always `202`** meta-only (`register.AcceptedMessage`), answered **before any work**: `Register` reserves a
  place in the `jobs` pool and hands it the rest (`emailer.Jobs.Reserve` → `slot.Go`, decision 0047) and returns —
  no bcrypt, insert or lookup before the answer (the reset request's Q16 rule); a full queue is the `503`
  `server_busy` (`Retry-After`), the same for a new and a taken email. In the background: hash (both paths), then one tx `CreateUser`
  + `VERIFY_EMAIL` token → the link; a taken email (`users_email_lower_key`, `*pgconn.PgError` `23505`, any case) → the shared
  `GetUserByEmail` → an **active** owner gets `authshared.AccountExistsEmail` at the stored address (log label
  `ACCOUNT_EXISTS`, no token), at most 3 / h per account (`registerRecipientRate`, key `register:` + id; refused or
  failing → nothing sent); inactive / gone → nothing; the account is never touched. Every failure only logged
  (`register: …`, `recipient_id`, never the address), never a 500. Tests: `TestService_Register_U`,
  `TestService_Register_AnswersBeforeWork_U`, `TestService_Register_I`, `TestHandler_Register_U`,
  `TestRouter_EndToEnd_I` (taken = new, status and body).
- **Every login is two steps** (decision 0023, no switch to turn it off: no env, no per-user DB flag — a bypass
  one `UPDATE` or one env value can create is invisible). Login takes a `sessions` document (`email`, `password`,
  `trust_device`). One 401 message for unknown email and wrong password; "no longer active" only after the
  password matched. The right password opens a **challenge** (migration 000010, table `login_otps`; login's
  `StartLoginChallenge` ends the user's live ones as `superseded` and inserts the new one in **one statement**,
  only while `users.password_hash` is still the hash the login checked — the rehash result for a legacy one: a
  reset / change committed after the check → 0 rows → the same 401, the send `Return`ed, info `login: password
  changed during login`; the `users` row is read, never locked, which would deadlock with a reset),
  emails a 6-digit code (`authshared.LoginCodeEmail` through `Emailer.SendAlerting`: a failed send is also an
  ops alert `send email failed: LOGIN_CODE` with a fixed text — an alert never carries a mail server's reply) and answers
  **202** with a `login-challenges` resource (`challenge_token`, `email_masked`, `expires_at`,
  `resend_available_at`, `resends_left`) — no cookie, no token, no session. Stored: the challenge token's
  SHA-256 (`onetimetoken`) and `code_hash = SHA-256(token + ":" + code)` (`authshared.LoginCodeHash`; the plain
  token is never stored, so a leaked table can't be walked through the 10^6 codes; compared in constant time,
  `LoginCodeMatches`). Codes sent per user: `Limiters.Send`, key `otpsend:` + id, 5 / 15 min, taken after the
  right password (refused → 429 + `Retry-After`, error → 500, a failed insert `Return`s it). Constants in
  `authshared/otp.go`: `LoginCodeTTL` 5 min, `LoginCodeMaxAttempts` 5, `LoginCodeResendCooldown` 60 s,
  `LoginCodeMaxResends` 3. Tests: `TestService_Login_U`, `TestService_Login_SendLimit_U`, `TestService_Login_I`,
  `TestService_Login_PasswordChangedAfterCheck_I`, `TestService_Login_LegacyRehash_U` (the checked hash).
- **Login-OTP test accounts** (decision 0023, piece 2; `internal/shared/testaccount`): `LOGIN_OTP_TEST_ACCOUNTS`
  (`email:code,…`) lists accounts that sign in with a **fixed code and get no email** (QA, an app-store reviewer,
  monitoring). Every email must be a plain **ASCII address under `.test`** (`testaccount.CheckEmail`, the rule is
  in code: RFC 6761's `.test` never receives mail) — registration refuses `.test` (422 on `/data/attributes/email`,
  `register.ReservedEmailMessage`) and the accounts are made only by `cmd/testaccount` (`make test_account`, DB
  access), so editing the env alone can never put a real user's account on the list. Login looks the folded
  email up (`Accounts.Code`; ASCII, so Go's and Postgres' lowercase agree), keys the challenge by the fixed code
  and skips the email; the send is still counted and the verification is unchanged. Verify logs info `login otp:
  fixed code used` (`target_user_id`) and raises the alert `login otp: test account signed in` when main gives it
  the notifier (every environment but `development`). main warns the count at start. Tests: `TestParse_U`,
  `TestCheckEmail_U`, config's cases, `TestService_Login_TestAccount_U`, `TestService_Verify_TestAccount_U`,
  `TestService_Register_U` (`.test` case), `TestRun_I` (the CLI), `TestRouter_EndToEnd_I`.
- **Login code resend** (decision 0023, piece 3; slice `auth/loginotpresend`, `limited` group,
  `POST /api/auth/login-otp-resends`, `login-otp-resends`: `challenge_token` `max=64`): in one tx the shared
  `LockLoginChallenge` (`authshared` query, also verify's: one challenge's verify and resend run one after the
  other); unknown / ended / expired → 422 `invalid_challenge`; `resend_count >= LoginCodeMaxResends` → 422
  `resend_limit_reached` (`loginotpresend.CodeResendLimit`, on the token); before `last_sent_at +
  LoginCodeResendCooldown` → 429 with exactly the time left; inactive → 401 `account_inactive`; then the per-user
  send budget **shared with login** (`authshared.LoginCodeSendKey`, `otpsend:` + id; refused → 429 +
  `Retry-After`, error → 500); `ResendLoginChallenge` stores the new code's hash (the old code dies), counts the
  resend, restarts `last_sent_at` and `expires_at` and **keeps `attempts`**; after commit `SendAlerting` (a test
  account: its fixed code, no email) → 200 `login-challenges` (same token, `resends_left` − 1). A send taken for a
  resend that didn't commit is `Return`ed (on `context.WithoutCancel`). Tests: `TestService_Resend_U`,
  `TestService_Resend_I`, `TestHandler_Resend_U`, `TestRouter_EndToEnd_I` (429 + `Retry-After` right after login).
- **Login step 2** (slice `auth/loginotpverification`, `limited` group, `POST /api/auth/login-otp-verifications`,
  `login-otp-verifications`: `challenge_token` `max=64`, `code` `len=6,number`): in one tx `LockLoginChallenge`
  (`FOR UPDATE` by the token's hash: two codes at once are judged one after the other); unknown / ended /
  expired → 422 `invalid_challenge` on `/data/attributes/challenge_token` (`authshared.CodeInvalidChallenge`);
  then the per-user wrong-code limiter (`otp:` + id, 10 / h across challenges) is **taken before the
  comparison** (refused → 429, error → 500); a wrong code is counted on the row (`CountWrongLoginCode`, the 5th
  ends it `too_many_attempts` → 422 `invalid_challenge` "Too many wrong codes…", else 422 `wrong_code` on
  `/data/attributes/code`) and the tx **commits** the count; the right code → user read (inactive → 401
  `account_inactive`, nothing changes), `EndLoginChallenge(verified)`, `MarkEmailVerifiedIfUnverified` (updates
  and locks only a row not yet verified; the email link's `MarkEmailVerified` keeps the first time with
  `COALESCE` instead), then the session exactly as login used to (token pair, `StartSession` with the
  challenge's `trust_device`, untrusted capped) → 200 with the account as `data` and the pair delivered as the
  document's optional `token_delivery` asks (*Cookies or body* below). Limiter give-backs (on `context.WithoutCancel`): the right code `Reset`s (even if the rest
  failed — not a guess); no code judged or a judgement that didn't commit `Return`s; a counted wrong code keeps
  it. **The whole tx runs on `context.WithoutCancel`** (decision 0046): a hang-up between the comparison and the commit
  would roll the count back and give the token back — a free guess (`TestService_Verify_CallerGone_U`, the hang-up
  cases of `TestService_Verify_I`). Lock order: the challenge row, then `users` (`MarkEmailVerifiedIfUnverified`) — password reset / change end the
  challenges **first** (`EndUserLoginChallenges`, before their `users` write), and any new path touching both does too. Tests: `TestService_Verify_U`,
  `TestService_Verify_GiveBack_U`, `TestService_Verify_I` (incl. the right code twice at once → one session),
  `TestHandler_Verify_U`. In cookie mode it sets `app-access-token` (path `/`) and
  `app-refresh-token` (path `/api/auth`) HttpOnly, SameSite=Lax cookies (`COOKIE_SECURE`, `false` refused outside development; `COOKIE_DOMAIN`). **Both cookies expire
  with the refresh token** (`authshared.SetTokenCookies`, decision 0020): the access JWT still expires on its
  own, but an SSR server (no refresh cookie, it's scoped to `/api/auth`) can tell an expired user (cookie, 401
  `unauthorized`) from a guest (no cookie). The refresh handler clears both cookies on `session_expired` /
  `session_ended` / `account_inactive` (`endsSession`), never on `refresh_superseded` or a 500
  (`TestSetTokenCookies_U`, `TestHandler_Refresh_U`) — unless the token came in a body: no `Set-Cookie` then.
- **Cookies or body, never both** (decision 0045): a pair is handed out only through `authshared.DeliverTokens`
  (`TokenDeliveryCookie` → both cookies, `meta` = `ExpiryMeta`, the two expiry times; `TokenDeliveryBody` → no
  `Set-Cookie`, `meta` = `TokenMeta`, both tokens; any other value → the cookie side). The login-code verification
  takes `token_delivery` (`cookie` default / `body`, `oneof` → 422 on `/data/attributes/token_delivery`; the
  service never reads it); refresh mirrors its input (`RefreshTokenFromRequest` returns `from`: the cookie, or no
  token at all → cookie side; a non-empty token from the `sessions` document → body side; the cookie wins when both
  come). A token readable in a body while its HttpOnly cookie hides it is the bug this closes: an XSS could refresh
  by cookie and read `meta.refresh_token`. A new endpoint that issues tokens goes through `DeliverTokens` with the
  caller's explicit choice. Logout is unchanged. Tests: `TestDeliverTokens_U`, `TestRefreshTokenFromRequest_U`,
  `TestHandler_Verify_U`, `TestHandler_Refresh_U`, `TestRouter_EndToEnd_I` (a browser flow and a native-app flow).
- **CSRF**: the cookies are SameSite=Lax **and** `/api` runs `middleware.OriginGuard` (decision 0004): a write
  whose `Origin` isn't in `ALLOWED_ORIGINS` is a 403 before anything else runs. Lax alone leaves a same-site
  sibling (another subdomain) and old browsers; a request without `Origin` passes (no page sent it).
  `ALLOWED_ORIGINS` is required outside development (decision 0021, `Config.Validate`), so a deployed service
  can't run with the guard off by forgetting it; `none` = no browser origin (writes with an `Origin` → 403);
  empty (development only) turns the guard and CORS off with a startup warning. `newOriginSet` returns the set
  **and** whether it's on — never infer "off" from an empty set (`none` is on and empty).
- Tokens carry `typ` (`access` / `refresh`); each verify rejects the other type.
- **Every token carries a `kid` header** (decision 0044, `jwttoken.KeyID`: 16 hex characters of the SHA-256 of the
  public key's DER): the current key signs; verify picks the key the `kid` names — the current one or one of
  `EC_PUBLIC_KEY_PATHS_PREVIOUS` —, never tries keys in turn; an unknown or non-string `kid` → `jwttoken.ErrUnknownKeyID`
  (a 401 like any bad token). A token **without** a `kid` (from before 0044) is checked against the current key only,
  so the first rotation ends it. `NewTokenMakerES256` refuses a public key that isn't the private key's half, a
  non-P-256 key, and a previous key that is the current one or listed twice. Tests: `TestMakerES256_KeyRotation_U`,
  `TestNewTokenMakerES256_U`, `TestKeyID_U`, `TestNewTokenMaker_U` (main: the files, the startup log).
- **Refresh tokens rotate** (migration 000004, table `refresh_tokens`, one row per refresh token keyed on its
  `jti`). Signing in (the verified login code, decision 0023) starts a *family* (one per login / device). `POST /api/auth/refresh` locks the presented token's
  row, issues a **new pair** (delivered the way the old token came in: cookies or `meta`, decision 0045), inserts the successor in the same
  family and marks the old one `revoked_at` + `replaced_by`. The new refresh token lives
  `REFRESH_TOKEN_DURATION` (optional, default 7 days) from now, so it's an idle timeout: a user who keeps
  coming back is never logged out; one who's away longer logs in again.
- **Trusted vs untrusted device** (migration 000005): login's optional `trust_device` attribute. Trusted →
  `refresh_tokens.session_expires_at` NULL, the session slides with no cap. Untrusted (the default) →
  `session_expires_at = login + UNTRUSTED_SESSION_DURATION` (optional, default 7 days), copied to every
  successor; refresh issues a token no longer than what's left and is a 401 past it.
- **Reuse detection**: a spent token presented again revokes its whole session (`token_reused`, → 401
  `session_expired`), since it was probably stolen. Exception: within `reuseGrace` (10s, `refresh/service.go`) of
  its rotation it's treated as two tabs refreshing at once — 401 `refresh_superseded`, family kept. Clients should
  still single-flight their refresh calls. The refresh tx runs on the request's ctx (a rotation for a client that hung
  up rolls back whole: its old token still works); a reuse whose revocation didn't commit (a hang-up, a DB error) is
  **redone** through `authshared.EndSession` on `context.WithoutCancel` (decision 0046; its failure → error `refresh:
  revoke of a reused session failed`, a 500 — `499` when the caller is gone). Tests: `TestService_Refresh_U`, `TestService_Refresh_CallerGone_I`.
- **Auth 401 codes** (decision 0020): a client branches on the code, never the detail. `unauthorized` = the
  access token is missing / bad / expired (refresh once, retry) — also wrong login credentials and a bad API key;
  `session_ended` / `account_inactive` (`middleware.CodeSessionEnded` / `CodeAccountInactive`, with
  `middleware.SessionEndedMessage` / `AccountInactiveMessage`) from the access-token check, refresh, login,
  the login-code verification and the login-code resend;
  `session_expired` / `refresh_superseded` (`refresh.CodeSessionExpired` / `CodeRefreshSuperseded`) from refresh
  only. Every 401 path of those three returns one of them — a new one picks its code from this list, and the
  shared two are declared once in `middleware` (it can't import a feature; refresh and login import it). Tests
  assert the code per case (`TestAccessTokenMiddleware_U`, `TestService_Refresh_U` / `_I`, `TestService_Login_U`).
- Refresh re-reads the user, so the new access token carries the **current** role and a deactivated user gets
  none. The `role` claim is for clients only: authorization reads the stored role (`GetAccessStatus`). An unknown jti (no row) is a 401.
- Refresh / logout take the token from the cookie, else an optional `sessions` document
  (`{"data":{"type":"sessions","attributes":{"refresh_token":"..."}}}`). Refresh answers with a meta-only
  document (the expiry times, or the tokens for a token sent in the document).
- **Sessions** (decision 0006, migration 000006, table `auth_sessions`): one row per refresh-token family =
  one login on one device (`trusted`, `user_agent` cut to 512 runes, `client_ip`, `created_at`,
  `last_used_at`, `revoked_at` + `revoke_reason`). The login-code verification starts it together with the first refresh token in
  **one statement** (`authshared` query `StartSession`); refresh requires it live (`LockRefreshToken` joins it:
  a signed-out session is a 401 "Your session has ended. Please sign in again." — `middleware.SessionEndedMessage`
  — or "no longer active" when the account is inactive / gone, checked first: the same details and order as the
  access-token check; not treated as reuse) and `TouchSession`s it (last use, User-Agent, IP).
  The access token carries `sid` = the family id; `AccessTokenMiddleware` reads user, **role** and session in
  **one** query (`GetAccessStatus`) on every request — `user_role` is the stored role, never the token's claim
  (a demoted admin is refused `/api/admin` at once, `TestRouter_EndToEnd_I`) — no / bad `sid` → 401 "not authorized" (tokens from before
  sessions: everyone signs in again once), inactive → "no longer active", session revoked → **"Your session
  has ended. Please sign in again."** — and sets gin key `session_id` (`constant.SessionIDKey`, a
  `uuid.UUID`). Ending sessions goes through two shared queries only, each revoking the tokens **and** the
  session row in one statement: `RevokeSession(family_id, reason)` and `RevokeUserSessions(user_id, reason,
  keep_family_id NULL = all)`; reasons are the `authshared.RevokeReason*` constants (the column's CHECK).
- **Lock order: the session row, then its token rows — everywhere** (review fix 2026-11-12). Refresh runs
  `LockSessionOfToken` before `LockRefreshToken`. A revoke never runs `RevokeSession` / `RevokeUserSessions`
  alone: it goes through `authshared.EndSession` / `EndUserSessions` (lock the session row(s) — many in
  `family_id` order — then revoke, in a transaction), or a slice's own session lock first (`session/revoke`'s
  `LockLiveSession`; refresh's reuse path already holds it). The opposite orders deadlocked (Postgres aborts one
  → a 500). The revoke is a later statement than the lock, so it also sees a token a concurrent refresh
  rotated in. Logout has a transaction for this. A new path that touches a session and its tokens follows the
  same order. Tests: `TestService_Refresh_RevokeInFlight_I`, `TestEndSessions_RefreshInFlight_I`,
  `TestService_Logout_RefreshInFlight_I` (`testhelper.BeginRotation` / `LockSessionRow` hold the locks).
- **Metrics** (decision 0038 item 2): login step 1 / 2 results (`auth_login_attempts_total`,
  `auth_login_code_verifications_total`), refresh reuse, and every ended session by reason
  (`auth_sessions_revoked_total`, added with `authshared.CountSessionsRevoked` **after** the commit). A new path that
  ends sessions counts them the same way; never a user, email or IP in a label (see logging.md *Metrics*).
- Logout revokes the presented token's session (`logout`) and clears the cookies; a missing / invalid /
  unknown token is still a 204. The session's access tokens stop working at once.
- **Signed-in devices** (slices `session/list`, `session/revoke`, resource type `sessions`, shared in
  `session/shared`): `GET /api/me/sessions` lists the caller's **live** sessions — not revoked and with a refresh
  token still usable (not revoked, not expired, inside `session_expires_at`) — sorted `-last_used_at` by default
  (`last_used_at` / `created_at`), `expires_at` = the untrusted cap or null, `current` = the request's `sid`.
  `DELETE /api/me/sessions/:id` locks the caller's live session (`LockLiveSession`, `FOR UPDATE`) and
  `RevokeSession(signed_out_remotely)` → 204; a non-UUID id, someone else's or a non-live session → 404 "That
  session doesn't exist." (not-yours reads as not-found); the current `sid` also clears the cookies (a logout).
- **Deactivating a user** (`PATCH /api/admin/users/:id`, `is_active: false`) revokes all their sessions
  (`deactivated`) in the same transaction, so reactivating never brings an old device back.

- **One-time email tokens** (decision 0007, migration 000007): table `auth_tokens` (`purpose` `VERIFY_EMAIL` 24 h
  / `RESET_PASSWORD` 1 h, only the SHA-256 of the link's token is stored — `onetimetoken`), `users.email_verified_at`.
  `authshared.IssueAuthToken` (in the caller's tx) spends the user's unused tokens of that purpose, then inserts
  the new one — only the latest link works; `ConsumeAuthToken` is the atomic single use (`UPDATE … WHERE unused
  AND unexpired RETURNING user_id`: two parallel requests with one token → one row). Emails go out through
  `authshared.Emailer.Send` / `SendAlerting` — off the request path through a place the service reserved **before its
  first side effect** in a bounded pool (`Emailer.Jobs`, the login codes `Emailer.Codes`; full → `503` `server_busy`
  with `Retry-After`, nothing done; decision 0047 and logging.md), a failure logged
  `send email failed` with `purpose` and `recipient_id`, **never the address or the link** (the SMTP mailer's
  error text has the address replaced by `[recipient]`, decision 0007 amended 2026-11-30). Texts and links
  (`APP_BASE_URL + "/reset-password?token="`, `"/verify-email?token="`) are `authshared.ResetEmail` /
  `PasswordChangedEmail` / `VerifyEmail`.
- **Forgot password** (slices `auth/passwordresetrequest`, `auth/passwordreset`, both in the `limited` group):
  `POST /api/auth/password-reset-requests` (`password-reset-requests`, attribute `email`) is **always 202** with
  one meta message, **answered before any work** (Q16, 2026-11-12): `Request` only reserves a place in the `jobs`
  pool and hands it the work (decision 0047; full → the `503` `server_busy`, whatever the email), so a known and an unknown email take
  the same time (a lookup or token write before answering told them apart). In the background: the
  per-recipient limit (3 / h, key `reset:` + the trimmed email folded by Postgres (`FoldEmail`), taken **before** the lookup; refused or
  failing → nothing sent), the lookup (`authshared` `GetUserByEmail`, register's too), a `RESET_PASSWORD` token (1 h) for an active account, the email. Every
  failure (`password reset: recipient limit failed` / `lookup failed` / `issue token failed`) is only logged,
  never with the address; there is no 500. Tests: `TestService_Request_AnswersBeforeWork_U`,
  `TestService_Request_BackgroundGroup_I`.
  `POST /api/auth/password-resets` (`password-resets`, `token` + `password` `min=8,nfcmaxbytes=72,assignedchars`): in one tx
  `ConsumeAuthToken` (none → 422 `invalid_token` on `/data/attributes/token`, `authshared.CodeInvalidToken`), the
  user's live login challenges ended (`authshared` query `EndUserLoginChallenges`, reason `password_reset`;
  **before** the `users` write — verify's lock order, decision 0023), new hash + `email_verified_at`
  (`SetPasswordAfterReset`), `RevokeUserSessions(password_reset)`; bcrypt runs before
  the tx; after commit the "password changed" notice → 204.
- **Change password** (slice `auth/passwordchange`, authed, `POST /api/auth/password-changes`, `password-changes`:
  `current_password` `checkmaxbytes=72`, `password` `min=8,nfcmaxbytes=72,assignedchars`): the per-user failure limiter (5 / 15 min, key
  `pwchange:` + user id) is **taken first** (refused → 429 "Too many wrong attempts…", error → 500), a wrong
  current password → 422 `wrong_password` on `/data/attributes/current_password`, the right one `Reset`s the count
  (a failed reset only logged); then in one tx `EndUserLoginChallenges(password_changed)` (before the `users` write, as reset), the new
  hash + `RevokeUserSessions(password_changed, keep = the caller's sid)` → 204, the caller stays signed in; then the notice (log label `PASSWORD_CHANGED`). Ending
  challenges: `TestService_Reset_EndsLoginChallenges_I`, `TestService_Change_EndsLoginChallenges_I`; the lock order
  against a verification in flight: `TestService_Reset_VerifyInFlight_I`, `TestService_Change_VerifyInFlight_I`
  (`testhelper.BeginVerification`).
- **Email verification** (boilerplate shape): register issues a `VERIFY_EMAIL` token (24 h) in its insert tx
  (in the background, decision 0033) and emails the link after commit; login is **not** blocked for an unverified email, and a verified login
  code marks it verified (decision 0023), so a signed-in user's email is always verified; `GET /api/me` carries
  `email_verified`. `POST /api/auth/email-verifications` (`auth/emailverification`, `limited` group,
  `email-verifications`, `token`): consume → `email_verified_at = COALESCE(…, now())` → 204, else the same 422
  `invalid_token`. `POST /api/me/email-verification-requests` (`auth/emailverificationrequest`, authed, body
  optional): verified → 409 `email_already_verified`, then the per-user limit (3 / h, key `verify:` + id → 429),
  then issue + send → 202 meta "We've sent a new verification link.". A derivative with its own registration
  flow keeps its domain flow and reuses `onetimetoken`, `auth_tokens`, `ConsumeAuthToken`, `mailer` and the 422.
- **`mailer`**: `NewSMTP` refuses to send without TLS (465 implicit, else STARTTLS required, certificate verified),
  15 s per email, a header with CR / LF refused; `NewLog` (development, no `SMTP_HOST`) logs to + subject at info,
  never the body at any level (decision 0040); `mailer.Fake` records messages for tests.

- **Machine callers** (decision 0010): `middleware.APIKey(conf.APIKeys)` on a group of machine-only routes — the
  boilerplate mounts none. Header `X-API-Key`, exactly one and non-empty (two headers → 401); its SHA-256 is compared with every configured key's in constant
  time, over **all** keys (no early exit); none matches → 401 "A valid API key is required." on `source.header`
  `X-API-Key`; a match sets gin key `api_client` (the name), which `AccessLog` adds to its record and the activity log stores (`api_client`) — never the key.
  Never mount it next to the cookie auth on one route: a machine route takes no user session.

### Rate limits and the client IP

Added 2026-11-09 as the boilerplate's base security.

- **Client IP = `c.ClientIP()`, never a header read by hand.** `server.NewRouter` calls
  `r.SetTrustedProxies(Security.TrustedProxies)` (`TRUSTED_PROXIES`); empty or `none` alone
  (`platformconstant.NoTrustedProxies`) passes `nil` = trust no proxy, so the
  IP is the connection's address and a forged `X-Forwarded-For` changes nothing. gin's default (no call) trusts
  **every** peer — that's what let a client pick its own IP. Behind nginx / a load balancer, list its IP or CIDR,
  else every client shares the proxy's IP. **Required unless `ENVIRONMENT=development`** (decision 0021, amended
  2026-12-31): a production that forgot it would put every client in the proxy's bucket with nothing in the log;
  `none` is the explicit "no proxy". Each entry is validated in `Config.Validate()` (IP or CIDR; `none` alone) and
  again by gin; `NewRouter` / `NewServer` return the error and `main` stops.
- **`internal/platform/ratelimit.Limiter`** (decision 0003): a **token bucket** per key behind an interface —
  `Take` (take a token if there is one, **atomically**), `Reset` (refill) and `Return` (give **one** token
  back, never past Burst); each takes a ctx and can return an error (a shared store that's down); `Take` answers
  a `Decision{Allowed, RetryAfter}`. **No peek-then-take**: a check now and a count later is a race (N parallel
  requests all pass the check) — take first, give back with `Reset` / `Return`. A
  `Rate{Burst, Per}` is Burst tokens refilled evenly over Per: `{5, 15m}` = five at once, then one every 3 min.
  `ratelimit.NewRedis(client, rate, name)` (with `REDIS_URL`) is the shared one: the same bucket as one Lua script
  per operation (`take.lua`, `return.lua`, a `DEL` for Reset), timed by Redis' `TIME`, keys `rl:<name>:<key>`
  expiring after Per + 1 s, every call bounded by `RedisTimeout` (150 ms). Main wraps it: auth limits in
  `ratelimit.WithFallback(redis, memory, name)` (Redis error → the memory one decides; Reset / Return hit both),
  the general per-IP limit in `ratelimit.FailOpen(redis, name)` (error → allowed); both warn `rate limit: store
  unavailable` (`limiter`, `mode`) at most once per 30 s. **A `Take` whose caller is gone** (ctx done, a hang-up)
  neither falls back nor fails open: it returns the error (decision 0046) — memory would be charged instead of Redis,
  and the caller's give-back to both would add to Redis a token it never took (`TestWithFallback_CallerGone_I`). One behaviour table runs against both implementations
  (`runLimiterContract`: `TestMemory_Contract_U`, `TestRedis_Contract_I`), plus `TestRedis_Take_Parallel_I`.
  `ratelimit.NewMemory(rate)` is the in-process one (never errors; one instance only, see *Gotchas* in
  CLAUDE.md; like `NewRedis` it panics on a rate whose token interval `Per / Burst` is zero). It keeps only buckets still refilling (a full one is dropped; swept once per `Per`, and while the
  map is full once per token interval — not on every request, which a flood could use to burn CPU) and at most `DefaultMaxKeys` (100,000) of them: when all are still refilling, a **new** key is
  refused (warn `rate limit: bucket map full, new key refused`) rather than an old one forgotten — forgetting
  would let a flood of fresh keys wipe a victim's count. Keys of a client IP go through `ratelimit.IPKey`: IPv4
  as is, **IPv6 per /64** (one subscriber gets a whole /64).
- **Per IP** (`middleware.RateLimitByIP(limiter, "auth")`, `Security.AuthIPLimit`, **required** — `NewRouter`
  refuses nil, a typed nil such as a nil `*ratelimit.Memory` included): register, login (both steps) and the other `limited` routes share one bucket,
  300 / 15 min per IP (`authIPRate` in `main.go`; generous
  because an office NAT shares one IP). Past it → 429 `too_many_requests` with `Retry-After` (whole seconds,
  rounded up — `apperror.RetryAfterSeconds`, set from the error's `WithRetryAfter`), detail
  `middleware.TooManyRequestsMessage`, the handler never runs. A limiter error is a 500 (the limiter owns surviving its store — decision 0003). **Refresh and logout are not IP-limited**: they run
  off the refresh cookie on every open tab.
- **General per IP** (`middleware.RateLimitByIP(limiter, "public")`, `Security.PublicIPLimit`, **required** —
  `NewRouter` refuses nil): every public route **except refresh and logout** (router group `guarded`; `limited`
  is its child, so register / login spend from both), 300 / 1 min per IP (`publicIPRate`). A flood guard only:
  many users share one IP (office NAT, mobile carrier CGNAT), so it's generous — the per-email / per-IP failure
  limits are what stop guessing. Refresh / logout stay out (every open tab calls them; a forged token fails the
  signature check before the DB). Authenticated routes aren't IP-limited. Same 429 + `Retry-After` as the auth one.
- **Per email, failed logins** (`login` service, its own limiter, 5 / 15 min — `loginFailureRate`): key
  `login:` + the trimmed email **folded by Postgres** (`authshared` query `FoldEmail`, `SELECT lower($1)`), exactly
  as `GetUserForLogin` matches it. Never Go's `strings.ToLower` for a key a SQL `lower()` lookup must agree with:
  their Unicode tables differ (glibc lowers U+A7DC to `ƛ`, Go doesn't), so one account got two counts
  (`TestService_Login_FoldedLikeTheLookup_I`). Login takes the IP's token first (it needs no email, so a login the IP cap refuses costs no query), then folds
  (an error is a 500 and gives the IP its token back), then the email's token; the fold and the lookup get the
  same trimmed email. Once folded, login notes the account on its activity row (`middleware.NoteLoginIdentifier`,
  a hash in `login_key`, decision 0029) so a burst of failures on one account raises a security alert; an attempt
  the IP cap refuses has no key. A failed account lookup (a DB error, not "no such email") gives both tokens back with `Return`: no password
  was tried. Every give-back (`Return` / `Reset`, in login and password change) runs on
  `context.WithoutCancel(ctx)`, so a give-back never depends on the caller's ctx still being live: a service's
  `*gin.Context` is cancelled when the client hangs up (`ContextWithFallback` on, decision 0046), Redis refuses
  a call on a cancelled ctx, and the count would stay taken although no password was tried or the right one was
  (`TestService_Login_GiveBackOutlivesRequest_U`, `TestService_Change_ResetOutlivesRequest_U`). Every
  attempt `Take`s a token
  **before the DB read** (so parallel guesses can't outrun the count — `TestService_Login_ParallelGuesses_U`);
  an unknown email and a wrong password keep it (so a 429 doesn't reveal whether the email exists); the right
  password `Reset`s the bucket — a deactivated account included, it isn't a guess — so in effect only failures
  count. Once empty, every attempt for that email is a 429, the right password too, until a token comes back
  (3 min). A limiter error is a 500 and a refused key (empty bucket, or a full bucket map) a 429 — fail closed,
  never an uncounted guess; a failed `Reset` after the right password is only logged. The 429 carries the
limiter's wait (`WithRetryAfter(d.RetryAfter)` → `Retry-After`). Known trade-off: anyone can keep an email locked out
  by spending a token every 3 min.
- **Per IP, failed logins across emails** (`login` service, `Limiters.IP`, 100 / 6 h — `loginIPFailureRate`): key
  `loginip:` + `ratelimit.IPKey(c.ClientIP())` (the handler passes `login.Client{IP}`). Credential
  stuffing tries each leaked email once, so the per-email cap never fires; this one does. The IP's token is
  taken **first** (before the fold too), then the email's, both before the account lookup: a caller the IP cap already stopped can't drain a
  victim's email budget, and when the **email** refuses (or errors) the IP gets its token back with `Return` — no
  password was tried, so hammering a locked email from a shared IP doesn't lock the IP. The right password
  `Return`s the IP's token — **never `Reset`**: one real account would otherwise wipe an attacker's count. Same
  429 message as the per-email cap; a limiter error is a 500; a failed give-back is logged (warn
  `login: give back failure count failed`, `limiter` = `email` / `ip`). No IP allowlist (an office NAT only
  reaches it with 100 wrong passwords). Tests: `TestService_Login_IPFailureLimit_U`,
  `TestService_Login_LimiterOutcomes_U`, `TestService_Login_ParallelGuesses_U` (20 emails from one IP).
- **Every 429 says how long to wait** (decision 0003, Q18 2026-11-12): a rate-limit refusal is
  `apperror.New(apperror.CodeTooManyRequests, msg, err).WithRetryAfter(d.RetryAfter)` (the limiter's `Decision`),
  in a service as in `RateLimitByIP`. `jsonapi.WriteErrorsContext` turns it into a `Retry-After` header (whole
  seconds, rounded up, at least 1; the longest wait of several errors), and CORS exposes it. A service limit
  that answers 429 without it is a bug. Tests: `TestWriteErrors_RetryAfter_U`, `TestWriteError_U`, and each
  service's 429 case asserts `RetryAfter`.
- **A new public endpoint** (no access token) goes into the `guarded` group in `router.go` (the general per-IP
  limit), or its `limited` child when it touches credentials or sends email; only one that runs automatically per
  tab, like refresh, goes straight into `public`. **One that sends email** (verify link, password reset) also needs a
  per-recipient limit in its service (e.g. 3 / h), or it can be used to spam any address through our SMTP.
- Tests: `ratelimit/limiter_unit_test.go` (`TestMemory_U`, `TestMemory_Take_Parallel_U`, `TestIPKey_U`), `middleware/rate_limit_unit_test.go`,
  `server/router_unit_test.go` (`TestNewRouter_Security_U` — which
  routes are limited, forged vs trusted `X-Forwarded-For`; `TestNewRouter_SecurityErrors_U`),
  `login/service_unit_test.go` (`TestService_Login_FailureLimit_U`,
  `TestService_Login_LimiterOutcomes_U`, `TestService_Login_ParallelGuesses_U`), config's `TRUSTED_PROXIES` cases.
  Integration routers pass a high limit (`testLimit`) so multi-login flows from httptest's one address pass.
- `make sec SEC_PASSWORD=imsureitislocal` (local only — see *Gotchas* in CLAUDE.md; gosec without generated code, semgrep with `p/golang` + `.semgrep/`, govulncheck, gitleaks over git
  history, trivy over the OS packages of a throwaway image built from the Dockerfile) is the security scan; it runs
  all five and fails at the end if any failed, and must stay green (see
  *Gotchas* in CLAUDE.md for `#nosec` / `nosemgrep`). It runs before every production release, on every push and weekly on
  `master` in CI (`make ci_sec`, decision 0037), and after a dependency / toolchain bump (decision 0002, amended
  2026-12-22 and 2026-12-29). `.semgrep/gin.yml` bans `gin.Default()` (trusts every
  proxy), `context.WithoutCancel` on a `*gin.Context` and gin's recovery outside tests (`no-gin-recovery`: it prints
  the request headers, decision 0040). A convention worth enforcing gets a rule there.
- **Login timing**: an unknown email still spends the bcrypt comparisons a wrong password would
  (`password.VerifyOrWaste("", …)` against a dummy hash: one, two for non-NFC input), so the response time doesn't
  reveal which emails have an account; `password.Verify` never matches an empty hash. `TestService_Login_TimingEqualized_U` pins it.
