# 0034 — A search filter matches its text literally

Status: built (2026-12-27) — `utility.ContainsPattern`; `note/list` and `admin/user` (`ListNotes` / `CountNotes`,
`ListUsers` / `CountUsers`)

## Decision
1. **`filter[q]` is a literal, case-insensitive substring.** The characters `ILIKE` reads specially — `%` (any
   run), `_` (any one character) and `\` (the escape) — match only themselves: a search for `50%` finds `Sale 50%
   off` and not `Sale 500 g`, `a_b` does not find `axb`, `%` alone is not a match-all. Before this decision the
   value went into `ILIKE '%' || q || '%'` as it was. No injection either way (a bound parameter); the answer did
   not match the contract (`docs/API.md`: "substring").
2. **The query takes a ready pattern, never the raw text.** `utility.ContainsPattern(q)` trims the value, makes a
   blank one SQL NULL (no filter, as before), puts a backslash before every `\`, `%` and `_`, and wraps the result
   in `%…%`. The SQL compares `col ILIKE sqlc.narg('q_pattern')::varchar` with no `ESCAPE` clause (the backslash is
   LIKE's default). The parameter's name says it is a pattern, so a raw value passed to it stands out.
3. **Every new search filter does the same** (`slice-patterns.md` §5). A filter that wants wildcards on purpose
   (a "starts with", a user-typed `*`) builds its own pattern from escaped text, never from the raw value.

## Why
- A search box is typed by people: `50%`, `snake_case`, a Windows path are ordinary text. Reading them as
  wildcards gave more rows than the text said — at worst every row for `%` or `_` — and a `\` swallowed the
  character after it (`C:\tmp` searched for `C:tmp`; a trailing `\` turned the closing `%` into a literal one).
- Escaping in Go keeps each query short (two columns × list + count = four places per slice) and puts the rule in
  one tested function, where a copy of four nested `replace()` calls in every query could drift.
- `ILIKE` stays (not `strpos(lower(…))`): a service that adds a `pg_trgm` index for its search keeps using it.

## Tests
- `TestContainsPattern_U` (utility): blank and whitespace-only → NULL, trimming, each special character, an escaped
  wildcard (`\%`), a trailing `\`, only wildcards, non-ASCII text.
- `TestService_List_I` in `note/list`: a `%`, a `%` alone, an `_`, a `\` and a trailing `\` in the search each
  match only themselves; `TestService_List_I` in `admin/user`: an `_` in an email and a `%` alone.
- The service unit tests pin the pattern passed to the queries (`%groc%` for `"  groc "`).
- Mutation: with the escaping removed, the seven integration cases fail.

## Adopting it in a derivative
Copy `internal/shared/utility/like.go` (+ its test). For each search query: replace
`'%' || sqlc.narg('q')::varchar || '%'` with `sqlc.narg('q_pattern')::varchar` (and the `q` of its `IS NULL` check
with `q_pattern`), `make sqlc`, regenerate the querier mock, pass `utility.ContainsPattern(req.Q)` as `QPattern`,
and add the literal cases to the list's integration test. Look for other `LIKE` / `ILIKE` built from
user text too (a hand-written `"%" + q + "%"` in Go has the same problem). API docs: the value is matched literally.
Not breaking for a client that searches text; one that relied on `%` / `_` as wildcards loses them.
