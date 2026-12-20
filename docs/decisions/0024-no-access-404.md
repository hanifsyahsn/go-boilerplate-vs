# 0024 — Every resource-by-id route has a "no access → 404, same answer, nothing changed" test

Status: built (2026-12-20) — `testhelper.RequireSameAnswer`, `server/router_access_unit_test.go`, the `note` and
`session/revoke` integration tests

Amends 0016 (the done checklist gains one line).

## Decision
1. **Every route whose path takes a resource id** (`/notes/:id`, an action on it, `/me/sessions/:id`, …) has a
   test where a signed-in caller **without access** is refused, and the test asserts all three:
   - the answer is **404**, never 403 — a 403 says the resource exists;
   - the answer is **the same as for an id that doesn't exist**: status, headers and JSON:API body
     (`testhelper.RequireSameAnswer(t, missingErr, err)`, which writes both errors the way the API does and
     compares them; only the logged cause may differ);
   - **nothing changed**: the row, its history and anything queued from it are read back and are as they were.

   It is a service integration test (real Postgres), one case of the slice's table, named after the rule:
   "someone else's note is a 404, the same answer as a missing one, and untouched".
2. **A role-gated route** (the `/api/admin` group: the caller needs a role, not ownership) proves instead that a
   caller without the role gets **403 before the handler runs** (a router test). Its resources aren't hidden from
   the role that may see them, so a 403 leaks nothing. A route gated by a narrower scope (a department, a
   plant) is an owned resource for this rule: 404.
3. **The guard**: `TestNewRouter_EveryResourceByIDRouteHasANoAccessTest_U` lists every route of the router whose
   path has a parameter and compares the list with `noAccessTests` (route → test file + case name). A new route
   with a parameter fails the build until its no-access test is written and listed; a listed test that was
   renamed or removed fails it too (the case name must still be in that file).
4. **0016's done checklist** gains: a new resource-by-id route has its no-access test, listed in the guard.

## Why
Access control lives in Go code only: a query scoped by owner, an `EnsureOwner`, a role check. One forgotten check
on an id route is an IDOR (OWASP A01: Broken Access Control), and nothing in the build caught it. An answer that
differs between "not yours" and "doesn't exist" (another message, a 403, a different `source`) lets an outsider
enumerate ids. The test turns both into a red build, and the guard makes the test hard to forget.

A semgrep rule was considered and dropped: it reads one file at a time, while the route (`:id`) and the check
(the service) live in different files, so it would flag many routes falsely and still miss a check removed from
a service.

## Tests
`TestRequireSameAnswer_U`, `TestNewRouter_EveryResourceByIDRouteHasANoAccessTest_U`, the router case "admin
update user refuses a user (403, the handler never runs)", and the no-access cases of `TestService_Get_I`,
`TestService_Update_I`, `TestService_Delete_I` (note) and `TestService_Revoke_I` (session), each also comparing
the deleted / missing cases with a missing id.

## Adopting it in a derivative
Copy `testhelper/access.go` (+ its unit test) and `server/router_access_unit_test.go`. List every route the guard
reports; for each without a no-access test, decide **who may see what first** (owner, role, scope), then write the
case. The guard only sees ids in the **path**: a route that takes a resource id in its body or query (an action
endpoint, `filter[id]`) needs its no-access test all the same; the guard can't find it, so the 0016 checklist line has to. Expect real
findings here: a route that answers 403 to an outsider, a message that names the resource, a query not scoped to
the caller.
