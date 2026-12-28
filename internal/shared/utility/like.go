package utility

import (
	"database/sql"
	"strings"
)

// likeEscaper puts a backslash, LIKE's default escape character, before every
// character LIKE / ILIKE would read as a wildcard or an escape.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ContainsPattern turns a search text (a filter[q] value) into an ILIKE
// pattern that matches it as a literal substring: it is trimmed, its `\`, `%`
// and `_` are escaped, and it is wrapped in `%…%`. A text that is empty after
// trimming is SQL NULL, i.e. no filter. Compare it with `col ILIKE
// sqlc.narg('q_pattern')` and no ESCAPE clause (the default is the
// backslash). Without it a search for `50%` would also match `500`.
func ContainsPattern(q string) sql.NullString {
	q = strings.TrimSpace(q)
	if q == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: "%" + likeEscaper.Replace(q) + "%", Valid: true}
}
