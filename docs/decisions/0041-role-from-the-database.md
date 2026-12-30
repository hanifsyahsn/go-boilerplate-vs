# 0041 — Authorization reads the stored role, never the token's

Status: built (2026-12-31) — `GetAccessStatus` returns `users.role`, `AccessTokenMiddleware` sets `user_role` from it.

## Decision
1. **`AccessTokenMiddleware` sets the caller's role from the database**, read in the query it already runs on every
   authenticated request (`GetAccessStatus`: user active, session live, now the role too — no extra round trip).
   `RequireRole` and every handler that reads `user_role` see the role as it is stored now.
2. **The access token's `role` claim grants nothing.** It stays in the token for clients that show it (an admin
   menu), as a hint; `docs/API.md` says so. A refresh still re-reads the role into the new token.
3. So a role change counts at once, both ways: a demoted admin's live access token is refused `/api/admin` (403) on
   its next request, a promoted user's live token gets it — instead of when the access token expires. The
   session itself is untouched (demoting is not signing out; deactivating still ends every session, decision 0006).

## Why
The middleware already re-read the user on every request so that a deactivated user or a signed-out device is
locked out at once (decision 0006); the role was the one fact still taken from a token that lives up to its
expiry. A demotion is usually urgent (a person leaving a role, a mistake), and the read cost nothing: the row was
already being read.

## Tests
`TestAccessTokenMiddleware_U` (the stored role is the one in the context: a token saying admin with a stored user,
a token saying user with a stored admin, a token without a role claim), `TestNewRouter_U` (the admin route refuses a
demoted admin and serves a promoted user, the handler never running for the first), `TestRouter_EndToEnd_I`
(real Postgres: two live tokens, the roles swapped in the table, the demoted admin's next admin request is a 403
while `/api/me` still answers, the promoted user's a 200).

## Adopting it in a derivative
Add the role to the query the access middleware runs on every request (or add that query, if the middleware trusts
the token alone — then decision 0006's active / session check comes with it) and set the context's role from the
row. Grep for every read of the token's role claim outside the token maker and the refresh: none may decide
access. Tell the front end that a `403` on an admin route means "no longer an admin" (refresh the menu from
`/api/me`).
