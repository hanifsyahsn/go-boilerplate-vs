---
paths:
  - "internal/features/**"
  - "internal/platform/db/migration/**"
  - "internal/platform/db/tx/**"
  - "internal/shared/testhelper/**"
  - "sqlc.yaml"
  - "internal/platform/netguard/**"
---
# Slice patterns (reference implementations)

How a slice does the recurring things, written down so the knowledge **does not depend on any slice
existing**. The code is the `notes` example domain as it was in `go_boilerplate_vs` (2026-11-04) — copy it and
rename `note` → your resource. Related rules: jsonapi.md (request documents, query parameters, responses),
logging.md, auth.md. The slice layout and the adding-a-slice checklist are in the root CLAUDE.md.

**Maintenance rule.** A pattern is never removed from this file because no slice uses it right now. When a
real slice uses a pattern, add it to that pattern's `Used by:` line; when the slice is deleted, remove only
that line entry. A new recurring pattern gets a section here in the same change that introduces it.

## 1. An owned resource: table + `<domain>/shared`

Used by: `internal/features/note/*`.

Migration — owner column, soft delete, partial index for the list, the `updated_at` trigger:

```sql
CREATE TABLE notes
(
    id         bigserial PRIMARY KEY,
    title      varchar(255) NOT NULL,
    body       text         NOT NULL DEFAULT '',
    created_by bigint       NOT NULL REFERENCES users (id),
    created_at timestamptz  NOT NULL DEFAULT now(),
    updated_at timestamptz  NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    deleted_by bigint REFERENCES users (id)
);
-- The list reads a creator's live notes, newest first.
CREATE INDEX notes_created_by_live_idx ON notes (created_by, created_at DESC) WHERE deleted_at IS NULL;
CREATE TRIGGER notes_updated_at BEFORE UPDATE ON notes FOR EACH ROW EXECUTE PROCEDURE update_updated_at_column();
```

`<domain>/shared` holds what ≥ 2 slices need, in four files:

- `resource.go` — the resource type const, the include policy, the response struct(s), a `Fields` struct
  every slice's sqlc row maps onto (rows are distinct generated types with the same columns), the builder:

```go
const NotesRT = "notes"

var NoteIncludes = jsonapi.IncludeConfig{Allowed: []string{"created_by"}, Default: []string{"created_by"}}

type NoteResource struct {
	ID        string       `json:"id" jsonapi:"id"`
	Title     string       `json:"title"`
	Body      string       `json:"body"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
	CreatedBy UserResource `jsonapi:"relation,created_by,users"`
}
type UserResource struct {
	ID    string `json:"id" jsonapi:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}
type NoteFields struct { ID int64; Title, Body string; CreatedBy int64; CreatedAt, UpdatedAt time.Time; CreatorName, CreatorEmail string }

func NewNoteResource(f NoteFields) NoteResource // ids → strconv.FormatInt, creator → UserResource
```

- `query.go` — the fieldsets map and the `QuerySpec` of every single-resource endpoint:

```go
const UsersRT = "users"
var NoteFieldsets = map[string]any{NotesRT: NoteResource{}, UsersRT: UserResource{}}
var NoteQuery = jsonapi.QuerySpec{Include: &NoteIncludes, Fields: NoteFieldsets}
```

- `query/queries.sql` — the read (with the to-one JOIN) and the lock; nothing else unless two slices need it:

```sql
-- name: GetNoteByID :one
SELECT n.id, n.title, n.body, n.created_by, n.created_at, n.updated_at,
       u.name AS creator_name, u.email AS creator_email
FROM notes n JOIN users u ON u.id = n.created_by
WHERE n.id = $1 AND n.deleted_at IS NULL;

-- name: LockNoteForUpdate :one
-- Locks a live row for the rest of the transaction; a concurrent update / delete waits.
SELECT id, created_by FROM notes WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;
```

- `access.go` — **ownership: missing, deleted and someone else's all read the same 404** (existence never
  leaks to a non-owner):

```go
const NotFoundMessage = "We couldn't find that note. It may have been removed."

func GetOwnedNote(ctx context.Context, q sqlc.Querier, id, userID int64, feature string) (sqlc.GetNoteByIDRow, error) {
	note, err := q.GetNoteByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.GetNoteByIDRow{}, apperror.New(apperror.CodeNotFound, NotFoundMessage,
			fmt.Errorf("GetNoteByID(%d) (%s): %w", id, feature, err))
	}
	if err != nil {
		return sqlc.GetNoteByIDRow{}, apperror.New(apperror.CodeInternal,
			"We couldn't load the note. Please try again, and contact support if the problem continues.",
			fmt.Errorf("GetNoteByID(%d) (%s): %w", id, feature, err))
	}
	if err = EnsureOwner(note.CreatedBy, userID, id, feature); err != nil {
		return sqlc.GetNoteByIDRow{}, err
	}
	return note, nil
}

// LockOwnedNote: the same, over q.LockNoteForUpdate, returning only the error.

func EnsureOwner(createdBy, userID, noteID int64, feature string) error {
	if createdBy != userID {
		return apperror.New(apperror.CodeNotFound, NotFoundMessage,
			fmt.Errorf("note %d not owned by caller %d (%s)", noteID, userID, feature))
	}
	return nil
}

func FieldsFromRow(r sqlc.GetNoteByIDRow) NoteFields
```

Visibility wider than "owner only" (an approver, an admin, a role) changes `EnsureOwner`, never the rule that
"can't see it" reads as 404.

**Decision 0024: every route with a resource id proves it.** A service integration case "someone else's X is a
404, the same answer as a missing one, and untouched" (§7), and the route listed in `noAccessTests`
(`server/router_access_unit_test.go`) with that case's file and exact name. The router guard fails the build for
a route with a path parameter that isn't listed, or whose listed case is gone. A role-gated route (`/api/admin`)
is listed with its router case "… refuses a user (403, the handler never runs)" instead.

## 2. Create: insert, then read back through the shared query

Used by: `note/create`.

No transaction (one insert); the service takes the slice's querier and the shared one. Reading back makes the
response carry the JOINed relationship and the DB-set timestamps, identical to detail's.

```go
func NewService(noteSharedQuerier notesharedsqlc.Querier, querier sqlc.Querier) S

func (s *service) Create(ctx context.Context, req Request, userID int64) (shared.NoteResource, error) {
	id, err := s.querier.CreateNote(ctx, sqlc.CreateNoteParams{Title: strings.TrimSpace(req.Title), Body: req.Body, CreatedBy: userID})
	if err != nil {
		return shared.NoteResource{}, apperror.New(apperror.CodeInternal,
			"We couldn't save the note. Please try again, and contact support if the problem continues.",
			fmt.Errorf("querier.CreateNote() (%s): %w", feature, err))
	}
	note, err := shared.GetOwnedNote(ctx, s.noteSharedQuerier, id, userID, feature)
	if err != nil {
		return shared.NoteResource{}, err
	}
	return shared.NewNoteResource(shared.FieldsFromRow(note)), nil
}
```

Handler: no `ResourceSpec.ID` (a client id is a 403), `201` + `Location`:

```go
q, ok := handlerutil.ParseQuery(c, shared.NotesRT, shared.NoteQuery)
if !ok { return }
var req Request
if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: shared.NotesRT}, &req) { return }
note, err := h.service.Create(c, req, c.GetInt64(internalsharedconstant.UserIDKey))
if handlerutil.WriteError(c, err, "Create Note Handler") { return }
c.Header("Location", path.Join(c.Request.URL.Path, note.ID))
handlerutil.WriteData(c, http.StatusCreated, shared.NotesRT, note, q, nil)
```

Request: `Title string \`json:"title" binding:"required,notblank,max=255" label:"Title"\``.

## 3. Lock before you write: a transaction over two queriers

Used by: `note/update`, `note/delete`. Also (token rows, not an owned resource) `auth/refresh`, `session/revoke`
(lock the caller's live session, then revoke), `admin/user` (deactivate + revoke the user's sessions),
`auth/passwordreset` (an atomic consume is the lock; end the login challenges before the `users` write), `auth/passwordresetrequest` (issue a token),
`auth/passwordchange` (end the login challenges, then new hash + revoke the other sessions), `auth/register` (insert + issue a verify token),
`auth/emailverification`, `auth/emailverificationrequest`, `auth/logout` (lock the session, then revoke),
`auth/loginotpverification` (lock the challenge, judge the code, commit a wrong-code count or end + start the
session), `auth/loginotpresend` (lock the challenge, store a new code).

Every update / delete / state transition of an existing row starts with the `FOR UPDATE` lock **inside** the
tx, then writes, then (update) reads back in the same tx. **Rows of two tables that more than one path locks
(a parent and its children) are locked in one fixed order everywhere**, parent first, each in its own
statement before the write. Two paths that lock them in opposite orders deadlock under load. Example:
`auth_sessions` before `refresh_tokens` (auth.md *Lock order*). `store.go`:

```go
// Querier is what the transaction runs: the slice's queries plus the domain-shared ones, on one *sql.Tx.
type Querier interface {
	sqlc.Querier
	notesharedsqlc.Querier
}

type StoreI interface {
	RunInTx(ctx context.Context, fn func(q Querier) error) error
}

type Store struct {
	db      *sql.DB
	queries *sqlc.Queries
	shared  *notesharedsqlc.Queries
}

func NewStore(db *sql.DB) StoreI {
	return &Store{db: db, queries: sqlc.New(db), shared: notesharedsqlc.New(db)}
}

// The shared one is embedded under a local alias so the embedded field names don't clash.
type sharedQuerier = notesharedsqlc.Queries

type txQueries struct {
	*sqlc.Queries
	*sharedQuerier
}

func (s *Store) RunInTx(ctx context.Context, fn func(q Querier) error) error {
	return tx.Exec(ctx, s.db, func(t *sql.Tx) Querier {
		return txQueries{Queries: s.queries.WithTx(t), sharedQuerier: s.shared.WithTx(t)}
	}, fn)
}
```

`tx.Exec` commits when `fn` returns nil and rolls back on an error, **a panic** or `runtime.Goexit` (a deferred
rollback; the panic goes on): a panic cancels neither a service's `*gin.Context` (live until its client hangs up) nor
a background job's detached ctx, so nothing else would end the transaction (decision 0002, amended 2026-12-27).

**A hang-up cancels the transaction** (decision 0046: the `*gin.Context` falls back to the request's ctx): one not yet
committed rolls back whole, the request is answered `499`. That is right for the caller's own work. **A
security-relevant write must not depend on the caller staying** (a revocation, a count that guards against
guessing): run its transaction on `context.WithoutCancel(ctx)` as a whole when it is short
(`auth/loginotpverification`), or redo it detached when the request's transaction didn't commit it (`auth/refresh`'s
reuse revocation, through `authshared.EndSession`). Its test calls the service on a cancelled ctx and asserts the
write is in the table.

`mockgen -source=store.go` → `MockStoreI` + `MockQuerier`. Service:

```go
err := s.store.RunInTx(ctx, func(q Querier) error {
	if err := shared.LockOwnedNote(ctx, q, id, userID, feature); err != nil { // lock first
		return err
	}
	// ... q.UpdateNote / q.SoftDeleteNote → on error apperror.CodeInternal "We couldn't save/delete ..."
	note, err := shared.GetOwnedNote(ctx, q, id, userID, feature) // read back (update only)
	if err != nil { return err }
	out = shared.NewNoteResource(shared.FieldsFromRow(note))
	return nil
})
```

Soft delete (204, row kept):

```sql
-- name: SoftDeleteNote :exec
UPDATE notes SET deleted_at = now(), deleted_by = $2 WHERE id = $1;
```

called with `sqlc.SoftDeleteNoteParams{ID: id, DeletedBy: utility.NullInt64(userID)}`.

## 4. PATCH is partial: pointer fields + `COALESCE(narg)`

Used by: `note/update`. Variant without SQL: `admin/user` (nothing to change → read back).

```go
type Request struct {
	Title *string `json:"title" binding:"omitempty,notblank,max=255" label:"Title"`
	Body  *string `json:"body" binding:"omitempty,max=10000" label:"Content"`
}
```

```sql
-- name: UpdateNote :exec
-- A NULL title / body keeps the current value. Run after LockNoteForUpdate, in the same tx.
UPDATE notes
SET title = COALESCE(sqlc.narg('title')::varchar, title),
    body  = COALESCE(sqlc.narg('body')::text, body)
WHERE id = sqlc.arg('id');
```

```go
params := sqlc.UpdateNoteParams{ID: id}
if req.Title != nil {
	params.Title = utility.NullString(strings.TrimSpace(*req.Title)) // "" → NULL (kept); notblank forbids it anyway
}
if req.Body != nil {
	params.Body = sql.NullString{String: *req.Body, Valid: true} // an empty body is a real value
}
```

`utility.NullString("")` is NULL, so use it only where "" can't be a wanted value. A column that must be
settable to NULL needs an explicit flag (`clear_x`) — `COALESCE` can't express it.

Handler: the id is required and must equal the URL's (`ResourceSpec{Type, ID: strconv.FormatInt(id, 10)}`),
`handlerutil.ParamID(c, "id", "note")` first (a non-numeric / ≤ 0 id is a 404), 200 with the resource.

## 5. List: filter, one-field sort, pagination

Used by: `note/list`. Also `admin/user` (pagination), `session/list` (sort only, no pagination).

`dto.go`:

```go
var querySpec = jsonapi.QuerySpec{
	Include: &shared.NoteIncludes,
	Fields:  shared.NoteFieldsets,
	Sort:    &jsonapi.SortConfig{Allowed: []string{"created_at", "updated_at", "title"}, Default: "-created_at"},
	Page:    true,
	Filters: []string{"q"},
}

type Request struct {
	Q    string // filter[q]
	Sort string // one querySpec sort value, e.g. "-created_at"
	pagination.Request
}

func requestFromQuery(q jsonapi.Query) Request {
	return Request{Q: q.Filter["q"], Sort: q.Sort, Request: q.Page}
}
```

SQL — optional filter via `narg IS NULL OR`, sort via one `CASE` per allowed value, `id` as tie-breaker in the
same direction, and a count with the **same** filters:

```sql
-- name: ListNotes :many
SELECT n.id, n.title, n.body, n.created_by, n.created_at, n.updated_at,
       u.name AS creator_name, u.email AS creator_email
FROM notes n JOIN users u ON u.id = n.created_by
WHERE n.created_by = sqlc.arg('user_id')
  AND n.deleted_at IS NULL
  AND (sqlc.narg('q_pattern')::varchar IS NULL
    OR n.title ILIKE sqlc.narg('q_pattern')::varchar
    OR n.body ILIKE sqlc.narg('q_pattern')::varchar)
ORDER BY CASE WHEN sqlc.arg('sort')::text = 'title' THEN n.title END,
         CASE WHEN sqlc.arg('sort')::text = '-title' THEN n.title END DESC,
         CASE WHEN sqlc.arg('sort')::text = 'created_at' THEN n.created_at END,
         CASE WHEN sqlc.arg('sort')::text = '-created_at' THEN n.created_at END DESC,
         CASE WHEN sqlc.arg('sort')::text = 'updated_at' THEN n.updated_at END,
         CASE WHEN sqlc.arg('sort')::text = '-updated_at' THEN n.updated_at END DESC,
         CASE WHEN left(sqlc.arg('sort')::text, 1) = '-' THEN n.id END DESC,
         n.id
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: CountNotes :one
-- Same filters as ListNotes.
SELECT count(*) FROM notes n WHERE n.created_by = sqlc.arg('user_id') AND n.deleted_at IS NULL AND (...same q_pattern...);
```

**A search is a literal substring** (decision 0034): the query takes a ready pattern, never the raw text inside
`'%' || q || '%'` — there `%` and `_` would be wildcards and `\` LIKE's escape, so `50%` matched `500` and `%` alone
matched everything. `utility.ContainsPattern(q)` trims, makes blank SQL NULL (no filter), escapes `\` `%` `_` with a
backslash (LIKE's default escape: no `ESCAPE` clause) and wraps it in `%…%`. Integration cases: a `%`, a `%` alone,
an `_`, a `\` and a trailing `\` in the search each match only themselves.

Service:

```go
page, pageSize, limit, offset := req.Resolve()
q := utility.ContainsPattern(req.Q) // trimmed, blank = NULL, wildcards escaped, wrapped in %…%
rows, err := s.querier.ListNotes(ctx, sqlc.ListNotesParams{UserID: userID, QPattern: q, Sort: req.Sort, Limit: limit, Offset: offset})
// ... CountNotes with the same filters; each error → CodeInternal with one shared loadErrorMessage
notes := make([]shared.NoteResource, 0, len(rows)) // never nil: an empty page is "data": []
// ... map each row onto shared.NoteFields → NewNoteResource
return notes, pagination.NewMeta(page, pageSize, total), nil
```

Handler: `ParseQuery(c, shared.NotesRT, querySpec)` → `service.List(c, requestFromQuery(q), userID)` →
`WriteData(c, 200, shared.NotesRT, notes, q, meta)` (the `pagination.Meta` adds the page links).

## 6. Detail: a slice with no sqlc of its own

Used by: `note/detail`. Also `auth/passwordresetrequest` (every query in `auth/shared`; its store binds only the
shared querier to the tx).

Everything it reads is domain-shared, so it has no `query/` / `sqlc/` and no `sqlc.yaml` block:
`NewService(noteSharedQuerier)` → `shared.GetOwnedNote` → `NewNoteResource`. Handler: `ParamID` →
`ParseQuery(..., shared.NoteQuery)` → service → `WriteData(200)`.

## 7. Tests for the patterns above

Used by: every `note/*` slice.

- **Service unit test over a transaction** — `RunInTx` runs `fn` with the mock querier; `gomock.InOrder`
  asserts lock → write → read back; a failed ownership check asserts nothing was written (no further
  `EXPECT`):

```go
store := NewMockStoreI(ctrl)
store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
	func(ctx context.Context, fn func(Querier) error) error { return fn(q) })

gomock.InOrder(
	q.EXPECT().LockNoteForUpdate(gomock.Any(), noteID).Return(owned, nil),
	q.EXPECT().UpdateNote(gomock.Any(), sqlc.UpdateNoteParams{ID: noteID, Title: sql.NullString{String: "New", Valid: true}}).Return(nil),
	q.EXPECT().GetNoteByID(gomock.Any(), noteID).Return(row, nil),
)
```

  Cases to always have: own resource (happy path, exact params incl. trimming), partial update keeps what
  wasn't sent, someone else's → 404 and nothing written, missing → 404, write error → 500.
- **Ownership helper unit test** (`shared/access_unit_test.go`): own / someone else's → 404 / `ErrNoRows` →
  404 / other error → 500, for both `GetOwned*` and `LockOwned*`.
- **Handler unit test**: inject the caller with a middleware, register through the slice's `Route`:

```go
r := gin.New()
r.Use(func(c *gin.Context) { c.Set(internalsharedconstant.UserIDKey, int64(7)); c.Next() })
Route(r.Group("/api"), NewHandler(svc))
```

  Cases: happy path, partial body, empty attributes (no-op), bad id → 404, body id ≠ URL id → 409 with
  `"source":{"pointer":"/data/id"}`, blank → 422 with the `label` text and pointer, read-only attribute → 403,
  service AppError passes through, plain error → 500. `require.NoError(t, validation.RegisterGinValidators())`
  first.
- **Service integration test**: each case has an `arrange(t, db, me, other) int64` that seeds; assert both
  the returned value **and** the stored row (`testhelper.GetX`) — e.g. "someone else's is a 404, the same
  answer as a missing one, *and untouched*", "deleted is a 404 and untouched". Every 404 case also compares its
  error with the one for an id that was never seeded (decision 0024):

```go
svc := NewService(NewStore(testDB))
got, err := svc.Update(context.Background(), id, tc.req, me)
if !tc.wantCode.IsZero() {
	// ... the code
	_, missingErr := svc.Update(context.Background(), testhelper.MissingID, tc.req, me)
	testhelper.RequireSameAnswer(t, missingErr, err) // status, headers, JSON:API body
}
```

  The plain test below:

```go
defer testhelper.Truncate(t, testDB)
me := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
other := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
id := tc.arrange(t, testDB, me, other)
got, err := NewService(NewStore(testDB)).Update(context.Background(), id, tc.req, me)
stored := testhelper.GetNote(t, testDB, id)
```

- **testhelper** for a new table: `SeedXParams` with defaults for "" / zero and a `Deleted bool` that
  soft-deletes in the same insert; `GetX` reads the row **deleted or not** (all columns incl. `deleted_at` /
  `deleted_by`); add the table to `Truncate`:

```go
err := db.QueryRow(`
	INSERT INTO notes (title, body, created_by, deleted_at, deleted_by)
	VALUES ($1, $2, $3,
	        CASE WHEN $4::boolean THEN now() END,
	        CASE WHEN $4::boolean THEN $3::bigint END)
	RETURNING id
`, p.Title, p.Body, p.CreatedBy, p.Deleted).Scan(&id)
```

## 8. sqlc block per slice

Used by: every slice with its own `query/`.

```yaml
  - engine: "postgresql"
    schema: "internal/platform/db/migration"
    queries: "internal/features/note/shared/query"
    gen:
      go:
        package: "sqlc"
        out: "internal/features/note/shared/sqlc"
        emit_json_tags: true
        emit_prepared_queries: false
        emit_interface: true
        emit_exact_table_names: false
        emit_empty_slices: true
        omit_unused_structs: true
```

Then `make sqlc` and `make mock SOURCE=<slice>/sqlc/querier.go DESTINATION=<slice>/sqlc/mock_querier.go PKG_NAME=sqlc`.

## 9. Fetching a URL a user gave (webhook, image proxy, link preview): `netguard`

Used by: — (none yet; `internal/platform/netguard` is reference code, decision 0028).

Any outbound request whose URL — or its host, path, or a redirect it follows — comes from a request, a row a user
wrote or an uploaded file goes through `netguard.NewClient`, never `http.DefaultClient` or a bare
`http.Client`. Build the client once (in `main`, like the mailer) and inject it; the policy is as narrow as the
feature allows:

```go
// main.go: the feature's own policy, https only, exact hosts (port only when not the default).
previewClient := netguard.NewClient(netguard.Policy{
	Schemes: []string{"https"},
	Hosts:   []string{"images.example.com", "cdn.example.com:8443"},
}, 10*time.Second)
// A user's own webhook URL can't be listed: AllowAnyHost on purpose (default ports only), the address
// check is then the only guard.
webhookClient := netguard.NewClient(netguard.Policy{Schemes: []string{"https"}, AllowAnyHost: true}, 10*time.Second)
```

In the service:

```go
u, err := url.Parse(req.URL)
if err != nil {
	return apperror.New(apperror.CodeUnprocessableEntity, "URL is not valid", err).WithPointer("/data/attributes/url")
}
if err := s.policy.Check(u); err != nil { // fail fast with a clear 422 before any network call
	return apperror.New(apperror.CodeUnprocessableEntity, "URL is not allowed", err).WithPointer("/data/attributes/url")
}
httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
// ...
resp, err := s.client.Do(httpReq)
if resp != nil { // also set when Do fails on a redirect (too many, refused): close it either way
	defer func() { _ = resp.Body.Close() }()
}
if errors.Is(err, netguard.ErrBlocked) { // a redirect or DNS led to a refused host / address
	slog.WarnContext(ctx, "fetch refused", "host", u.Hostname()) // never the resolved address
	// ErrBlocked itself, not err: err is a *url.Error naming the redirect target, which the error log would print.
	return apperror.New(apperror.CodeUnprocessableEntity, "URL is not allowed", netguard.ErrBlocked).WithPointer("/data/attributes/url")
}
if err != nil {
	return fmt.Errorf("fetch: %w", err) // network failure → 502 / 500 per the feature
}
body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1)) // cap the size; > maxBytes → refuse
```

Rules: a refusal is the caller's 4xx and never echoes the resolved address; the client is not given an
environment proxy (it would dial the target past the check); a **headless renderer** runs in its own container on
a network with no route to the DB / cache / host and intercepts every request the page makes (decision 0028 item
6). Tests: a refused URL is never sent and a redirect to `http://169.254.169.254/` is refused before it is sent
(a fake `RoundTripper` under the guard, like `netguard`'s own `TestNewClient_ChecksEveryRequest_U`), plus the
feature's 4xx for each.

## 10. Row level security on an owned table (when a service adopts it)

Used by: — (none; decision 0026 keeps RLS off by default. This is the pattern a service follows once one of 0026's
criteria holds — after 0024 tests and 0025 roles, which it depends on.)

**Which tables:** resource tables a signed-in user owns or is scoped to (`notes`). Never `users` or the auth
tables: login / refresh / reset read them before a user is known. A table joined to an RLS table (the read-back's
`JOIN users`) needs no policy of its own.

**Migration** (one per table; `000NNN_notes_rls.up.sql`). `FORCE` applies it to the owner (the migrator) too;
`NULLIF(…, '')` because after a `set_config(…, true)` transaction ends the setting reads `''` on that connection,
not NULL — without it the cast fails; no setting = no rows (fail closed):

```sql
ALTER TABLE notes ENABLE ROW LEVEL SECURITY;
ALTER TABLE notes FORCE ROW LEVEL SECURITY;

-- One policy per command, so INSERT / UPDATE also check the new row (WITH CHECK): a user can't write a row for
-- another owner or move a row to another owner.
CREATE POLICY notes_select ON notes FOR SELECT
    USING (created_by = NULLIF(current_setting('app.user_id', true), '')::bigint);
CREATE POLICY notes_insert ON notes FOR INSERT
    WITH CHECK (created_by = NULLIF(current_setting('app.user_id', true), '')::bigint);
CREATE POLICY notes_update ON notes FOR UPDATE
    USING (created_by = NULLIF(current_setting('app.user_id', true), '')::bigint)
    WITH CHECK (created_by = NULLIF(current_setting('app.user_id', true), '')::bigint);
CREATE POLICY notes_delete ON notes FOR DELETE
    USING (created_by = NULLIF(current_setting('app.user_id', true), '')::bigint);
```

Down: `DROP POLICY` each, `ALTER TABLE notes NO FORCE ROW LEVEL SECURITY; … DISABLE ROW LEVEL SECURITY;`. The
owner column keeps its index (§1's partial index on `created_by`); a scope wider than the owner (a department, an
admin seeing all) goes into the `USING` as another setting (`app.role`, `app.department_id`), set the same way —
and into the `WITH CHECK` of the insert / update policies too when that scope may also write.

**A later migration that changes rows of the table** (a backfill, a cleanup) runs as the migrator, which `FORCE`
also restricts: without the wrapper its `UPDATE` / `DELETE` match 0 rows with no error. Lift `FORCE` inside the
migration's own transaction (the `ALTER` keeps the table locked until `COMMIT`, so no request sees it lifted):

```sql
BEGIN;
SET LOCAL lock_timeout = '5s'; -- only on a hot-path table (CLAUDE.md Gotchas)
ALTER TABLE notes NO FORCE ROW LEVEL SECURITY;
UPDATE notes SET slug = lower(title) WHERE slug IS NULL;
ALTER TABLE notes FORCE ROW LEVEL SECURITY;
COMMIT;
```

**Every query on the table runs in a transaction that sets the user first** — the reads too (§6's detail reads
through the pool today: move it into the transaction, or it returns nothing once RLS is on). The store's
`RunInTx` takes the user and runs one shared sqlc query before `fn` (`<domain>/shared/query`):

```sql
-- name: SetRequestUser :exec
-- Decision 0026: the request's user for this transaction only (third argument true).
SELECT set_config('app.user_id', sqlc.arg(user_id)::text, true);
```

```go
func (s *Store) RunInTx(ctx context.Context, userID int64, fn func(q Querier) error) error {
	return tx.Exec(ctx, s.db, func(t *sql.Tx) Querier {
		return txQueries{Queries: s.queries.WithTx(t), sharedQuerier: s.shared.WithTx(t)}
	}, func(q Querier) error {
		if err := q.SetRequestUser(ctx, strconv.FormatInt(userID, 10)); err != nil {
			return fmt.Errorf("set request user: %w", err)
		}
		return fn(q)
	})
}
```

Rules:
- **The Go owner check stays** (`GetOwnedNote` / `LockOwnedNote`): RLS is the second line. A hidden row comes back
  as `sql.ErrNoRows` → the same 404 as a missing id, so 0024's tests keep passing. An `UPDATE` / `DELETE` on a
  hidden row affects 0 rows without an error — §3's lock-first already turns that into a 404; a write without a
  lock checks `RowsAffected`.
- **The app role never gets `BYPASSRLS`** (0025's guard refuses it). A background job that must see every row
  connects as its own `<prefix>_jobs` role (`BYPASSRLS`, rows-only grants like `_service`, its own DSN), added to
  `scripts/postgres/roles.sh` — never a "bypass" setting or a policy that shows everything when the user is unset.
- **Limits** (0026 item 4): injected SQL can call `set_config` itself — parameterised queries stay the defence;
  no help against a stolen token or a compromised host.

**Tests** (integration, `testhelper.SetupRolesDB`, queries on `Service` — the superuser and the owner-without-FORCE
would skip the policies): for user B's note, as user A: a read returns `sql.ErrNoRows`, an update and a delete
change nothing (read back on `Super`), an insert with `created_by` = B and an update that moves A's own note to B both fail (`42501`, new row violates
policy);
without `SetRequestUser` a read of A's own note returns nothing; the same connection (pinned with `db.Conn(ctx)`)
after A's transaction sees nothing (the setting did not leak). Before / after enabling: `EXPLAIN ANALYZE` the list query and keep the
index scan.
