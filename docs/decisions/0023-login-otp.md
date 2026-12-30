# 0023 — Login OTP: a 6-digit email code after the password, always on (fixed codes for test accounts)

Status: built (2026-11-30; accepted 2026-11-29). Built in four pieces, see *As built*.

## Decision

### Always on
1. **Every** login needs the code after its password. There is no switch to turn it off: no env variable, no
   per-user database flag (see *Why*, item 2). The only accounts that skip the email are the test accounts below.
   A failed send of a login code raises an ops alert (an SMTP outage means nobody can sign in).
2. Test accounts: `LOGIN_OTP_TEST_ACCOUNTS` (optional, `email:code,…`). Such an account still goes through the
   whole challenge flow, but **no email is sent** and the accepted code is its fixed one. Checked when the config
   loads (`config.LoadConfig` → `testaccount.Parse`): valid and unique emails, a code of exactly 6 digits, no error or log ever echoes a code
   (like `API_KEYS`). Matched on the email folded the way Postgres folds it (`FoldEmail`, as the login limiter key).
   Allowed in every environment, production included. The password, the per-user OTP failure limit and every rate
   limit still apply. At start: warn with the count of test accounts (no addresses). Each use: info
   `login otp: fixed code used` with `target_user_id`, and **in production an ops alert** (decision 0011).

### Flow
3. `POST /api/auth/login`, right password, active account → **202** with a `login-challenges` resource
   (`id` uuid, `challenge_token`, `email_masked`, `expires_at`, `resend_available_at`, `resends_left`); no
   session, no cookie. Earlier live challenges of the user are invalidated; the code goes out by email in main's
   background group. A wrong password, an unknown email, an inactive account and every limit answer as today, so
   whether an account uses OTP is learnt only with its password.
4. `POST /api/auth/login-otp-verifications` (`login-otp-verifications`: `challenge_token`, `code`): the right code
   ends exactly like today's successful login (200, both cookies, the account as `data`, the tokens under `meta`,
   the session started with the `trust_device` chosen at login). The session / token issuing moves out of login
   into `authshared`, so both use one path.
5. `POST /api/auth/login-otp-resends` (`login-otp-resends`: `challenge_token`): a new code (the old one dies) →
   200 with the updated `login-challenges` resource.
6. All three in the `limited` router group.
7. Every login needs the code, a trusted device included; `trust_device` only decides the session cap.
8. A verified code also sets `email_verified_at` (`COALESCE`): it proves the inbox.

### Limits and constants
9. A code lives 5 minutes; 5 wrong codes per challenge end it; a resend waits 60 s after the last send; at most 3
   resends per challenge. **A resend never resets the wrong-code count.**
10. Wrong codes per user, across challenges: `otp:` + user id, 10 / h, taken **before** the comparison (the login
    pattern: take first, a right code `Reset`s, a limiter error is a 500, an empty bucket a 429 + `Retry-After`).
11. Codes sent per user (login and resend together): `otpsend:` + user id, 5 / 15 min → 429 + `Retry-After`.

### Storage
12. Migration 000010: table `login_otps` (`id` uuid, `user_id`, `challenge_token_hash` unique, `code_hash`,
    `trust_device`, `attempts`, `resend_count`, `last_sent_at`, `expires_at`, `consumed_at`, `invalidated_at`,
    `created_at`). The challenge token is an `onetimetoken` (only its SHA-256 stored). `code_hash` =
    SHA-256(challenge token + code): the plain challenge token is never stored, so a leaked table can't be
    reversed through the 10⁶ possible codes.
13. Password reset and password change invalidate the user's live challenges in their transaction.
14. The cleanup worker (decision 0005) deletes challenges past their expiry.

### Errors
15. Wrong code → 422 `wrong_code` on `/data/attributes/code`. A dead challenge (unknown, expired, used, 5 wrong
    codes, invalidated) → 422 `invalid_challenge` on `/data/attributes/challenge_token` ("please log in again"),
    like `invalid_token` for email links, so decision 0020's 401 list doesn't grow. An account deactivated while
    its challenge was pending → 401 `account_inactive`.

### Locks
16. Verify and resend lock the challenge row (`FOR UPDATE`) then insert; login updates the user's live challenges
    then inserts. No transaction takes a session row and a challenge row in opposite orders.

## Why
1. A stolen password alone no longer signs anyone in.
2. **No off switch.** A per-user "skip OTP" column lets a single `UPDATE` (SQL injection, a data fix, a staging
   dump restored to production) turn a real account's second factor off with no trace in code, config or deploy.
   A service-wide `true` / `false` env variable is the same risk one level up: one wrong value at deploy and every
   account is back to password only, silently. The only bypass left needs the deploy config **and** a code per
   account, is listed in one place, and each use is logged (alerted in production).
   Cost, accepted: local development needs a way to read the code (a test account or a local mail sink; the
   development log mailer printed the body at `LOG_LEVEL=debug` until decision 0040), and an SMTP outage stops every sign-in but the test
   accounts' — hence the alert on a failed send.
3. Test accounts (QA, an app-store reviewer, monitoring) still sign in without a mailbox, and they exercise the
   same OTP screen real users see.
4. The limits close what a naive OTP flow leaves open: wrong-code counts reset by a resend or by logging in again
   give unlimited guesses to anyone holding the password; an unhashed or unsalted 6-digit code hash is reversed
   instantly from a database leak; repeated logins with a known password flood the victim's inbox.

## Pieces
1. Login issues a challenge: migration, config, `authshared` session helper, the 202 branch, the email (+ alert on
   a failed send), the cleanup step. Every existing test that logs in moves to the two-step flow (a test helper).
2. Verify, with the per-user wrong-code limit and the test-account path (+ alert).
3. Resend, with the per-user send limit.
4. Password reset / change invalidate challenges; `docs/API.md`; this file → built.

## As built (piece 1, 2026-11-29: login challenge + verification)
- Migration 000010 `login_otps` (uuid id, token / code hashes, `trust_device`, `attempts`, `resend_count`,
  `last_sent_at`, `expires_at`, `ended_at` + `end_reason` CHECK). Login (`auth/login`) answers 202
  `login-challenges` after the right password; `StartLoginChallenge` ends the user's live challenges and inserts
  the new one in one statement. Two logins at the very same moment can each leave a live challenge (each statement
  sees the other's row only after commit); both codes then work until they expire, and the per-user wrong-code
  limit still covers them both.
- `POST /api/auth/login-otp-verifications` (`auth/loginotpverification`) as in items 4, 8, 10 and 15; the session
  issuing moved there from login (only verify starts sessions now, so it stays in that slice).
- The per-user send limit (item 11) is built with login (it covers login already); resend reuses it in piece 3.
- `authshared.Emailer.SendAlerting` + `Emailer.Alerts`: a failed login-code email logs and alerts; the alert text
  is fixed because an SMTP error can quote the recipient.
- Cleanup deletes expired challenges (`login_otps` in its log line).
- Consequence of item 8, noted: every signed-in user's email is verified (the code proved it), so
  `POST /api/me/email-verification-requests` answers 409 to any signed-in caller; the link flow still matters
  between register and the first sign-in.
- Test accounts → piece 2. Resend → piece 3. Reset / change ending challenges,
  challenges **before** `users` in their transactions (verify locks the challenge, then updates `users`) →
  piece 4.

## As built (piece 2, 2026-11-29: test accounts)
- Agreed 2026-11-29 on top of item 2: a test account's email must be under the reserved `.test` domain (RFC 6761),
  **hardcoded** (`internal/shared/testaccount`), ASCII only; registration refuses `.test` (422 on the email); the
  accounts are made by `cmd/testaccount` (`make test_account`: email, name, password on stdin — asked twice and hidden at a terminal with `golang.org/x/term`
  since 2026-12-23, so it stays out of the scrollback; prints the
  `email:code` entry with a fresh random code). Putting a real user on the list now needs env access **and** DB
  access to rename their email **and** their password — and the rename shows.
- `LOGIN_OTP_TEST_ACCOUNTS` parsed in config (`testaccount.Parse`): an error names the entry number and the rule,
  never the code or the email. main warns the count at start.
- Login keys the challenge by the fixed code and sends no email (the send limit still counts); the verification
  is unchanged and, on a test account's sign-in, logs `login otp: fixed code used` and alerts `login otp: test
  account signed in` in every environment but `development` (decision 0021's split: `ENVIRONMENT` is free text,
  so "production only" couldn't be detected reliably).
- Whether a sign-in is logged as a test account's is decided at verification, from the env then: a fixed-code
  challenge started just before a redeploy that drops the entry still verifies in its 5 minutes, unlogged (backlog).
- `cmd/testaccount` runs from a checkout (Go and the source), with the deployment's `.env` / environment: it loads
  the whole config like the API and uses only the database settings. The deploy image carries neither, so it is run
  from a developer's or the server's checkout pointed at the database.

## As built (piece 3, 2026-11-29: resend)
- `POST /api/auth/login-otp-resends` (`auth/loginotpresend`) as in items 5, 9 and 11: the new code's hash replaces
  the old (the old code dies), `resend_count` + 1, `last_sent_at` and `expires_at` restart, `attempts` kept.
- Past the 3 resends: 422 `resend_limit_reached` (not a 429: the wait would never end for this challenge; the code
  already sent still works). Inside the 60 s wait: 429 with exactly the time left.
- `LockLoginChallenge` moved to the `authshared` queries (two slices use it); the send key is
  `authshared.LoginCodeSendKey`, one budget for login and resend.

## As built (piece 4, 2026-11-30: password reset / change end the challenges)
- Item 13: password reset and password change end the user's live challenges (`authshared` query
  `EndUserLoginChallenges`, reasons `password_reset` / `password_changed`, already allowed by 000010's CHECK) in
  their transaction, **before** they write `users`: verification locks the challenge, then updates `users`, so
  the opposite order deadlocked (checked: with the call moved after the `users` write, the in-flight test fails).
- A reset / change waiting on a verification in flight lets it finish: the challenge stays `verified` (the
  `ended_at IS NULL` filter skips it once re-read) and the session it started is then revoked, by a reset and by a
  change alike (it is a new family, never the changing caller's own session). A refused reset / change (bad token, wrong current password)
  ends nothing.
- Login vs reset, narrowed (2026-11-30, user: "persempit"): `StartLoginChallenge` ends the earlier challenges and
  inserts the new one only while `users.password_hash` is still the hash the login checked (the rehash result for
  a legacy hash, decision 0019). A reset / change that committed after the check → 0 rows → no challenge, the same
  401 as a wrong password (it now is one), the send given back, info `login: password changed during login`.
  What is left is the one statement's width (its snapshot taken just before the reset commits). Closing that too
  would need login to lock the `users` row, which deadlocks with a reset (challenges, then `users`), so it isn't.
  Side effect, rare: two parallel logins of one legacy account — one rehashes, the other answers 401; a retry
  works.
- No migration and no API shape change; `docs/API.md` lists the new cause of `invalid_challenge`.

## Adopting it in a derivative
Only a derivative with local users. Adopting it turns OTP on for every account at once, so first: a working
SMTP in every deployed environment, the front end's code screen live (login answers 202 instead of 200), and
`LOGIN_OTP_TEST_ACCOUNTS` set for the accounts that sign in without a mailbox (QA, reviewers, monitoring), each made
with the derivative's copy of `cmd/testaccount` under a `.test` email. A
derivative that already has its own OTP flow moves to this one: drop its per-user skip column for the env list.
