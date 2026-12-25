# 0033 — Register answers the same for a new and a taken email

Status: built (2026-12-25) — `auth/register` (service + handler), `authshared.GetUserByEmail`,
`authshared.AccountExistsEmail`

## Decision
1. **`POST /api/auth/register` gives one answer to every request that passes its checks**: `202 Accepted` with a
   meta-only document `{"meta":{"message":"Check your email: we've sent the next step to that address."}}`
   (`register.AcceptedMessage`). No account resource, no `409`. Before this decision a new email got `201` with the
   account and a taken one `409 "That email is already registered."`, so anyone could ask whether an email has an
   account. Login and the password reset request already answered the same either way.
2. **Only what tells nothing about an account is checked on the request path**: the document and its attributes
   (400 / 403 / 409 / 422 as before, a `role` attribute a 403), and an email under the reserved `.test` domain
   (422 on `/data/attributes/email`, decision 0023). Query parameters: none apply (there is no resource to trim),
   so `fields[users]` / `include` are a 400.
3. **Everything else runs after the answer**, in main's background group (`Emailer.Go`, `requestid.Detach`), the
   password reset request's way (Q16): a new and a taken email take the same time to answer — no bcrypt, insert or
   lookup before it. In the background:
   - the password is hashed (on both paths), then one transaction inserts the account (role `user`) and a
     `VERIFY_EMAIL` token (24 h); the verification link is emailed (unchanged);
   - a **taken email** (the insert's unique violation, any case) looks up the account (`authshared.GetUserByEmail`,
     the query the reset request uses too). An **active** account's owner gets one "You already have an account"
     email at the **stored** address (`authshared.AccountExistsEmail`: the front end's address to sign in, "Forgot
     password" there, no token); an inactive one gets nothing. The account itself is never touched — name and
     password stay.
   - **At most 3 such emails an hour per account** (`registerRecipientRate`, limiter `register`, key `register:` +
     the account id — every spelling of the email shares one count): a refused or failing limit sends nothing
     (never an uncounted email). The verification email of a new account needs no limit: an email gets one account.
4. **Every failure is only logged, never shown** (the caller already has its 202): `register: hash password
   failed`, `register: create account failed`, `register: owner lookup failed`, `register: recipient limit failed`,
   `register: recipient limit reached` (warn) — with `recipient_id` where an account is known, **never the address**.
   A failed send is the emailer's `send email failed` (`purpose` `VERIFY_EMAIL` / `ACCOUNT_EXISTS`). A user whose
   account wasn't made gets no email and registers again.
5. **Breaking API change**: `201` + the account → `202` + meta; the `409` is gone. A client shows "check your email"
   after register and never reads an account from the answer.

## Why
- An account list is the first step of credential stuffing and targeted phishing; register was the one public
  endpoint that still answered "this email has an account".
- Answering after the work (bcrypt on both paths, as planned first) would still leave the insert's few
  milliseconds (two inserts for a new email, a failing one for a taken one) — measurable over many requests. The
  maintainer chose the background way (2026-12-25), accepting that a DB failure while creating an account is only
  logged.
- The owner's email turns a probe into a notice: the owner learns someone used their address, and a person who
  forgot they had an account is pointed to sign in or reset.

Considered: a 201 / 202 split with timing padding (fragile, still a different body); a CAPTCHA (front-end work,
doesn't stop a slow probe); keeping the 409 behind the per-IP limit (still a list, 300 tries / 15 min per IP).
Known cost: the work behind a 202 no longer slows the caller, so a flood finishes its requests faster; the per-IP
limits (`auth` 300 / 15 min, `public` 300 / min) still cap how much bcrypt one address can queue.

## Tests
- `register`: `TestService_Register_U` (new email: exact params, token, link; taken + active: no account, one email
  to the stored address, key `register:<id>`; taken + inactive / gone: nothing; limit reached / failing, lookup /
  insert / token / hash errors: nothing sent, logged without the address), `TestService_Register_AnswersBeforeWork_U`
  (nothing hashed, written, looked up or sent before the answer, on both paths; the work keeps the request id and
  outlives the request), `TestService_Register_Emails_U`, `TestService_Register_ReservedEmail_U`,
  `TestService_Register_I` (new account stored; a taken email in another case leaves the account untouched and tells
  its owner; the 4th attempt in an hour sends nothing; inactive: nothing), `TestHandler_Register_U` (202 meta-only,
  never the password; the service's 422 passes through; `fields[users]` is a 400).
- `server`: `TestRouter_EndToEnd_I` — a taken email answers exactly what a new one answers (status and body), the
  owner gets the "already exists" email.
- `passwordresetrequest`: its lookup moved to `authshared.GetUserByEmail`; its tests run unchanged in behaviour.

## Adopting it in a derivative
A derivative with a public register: copy the service / handler shape and the two `authshared` additions, wire the
`register` limiter (memory and Redis), and change the clients first — the answer is a `202` meta-only document and
the `409` is gone (a client that read the account or branched on `409` breaks). A register that must return the
account (an invite flow, an admin creating users) is a different endpoint behind auth and keeps its own answer. A
derivative whose registration needs more than an email (a company code, an approval) applies the same rule: the
answer must not depend on whether the email has an account.
