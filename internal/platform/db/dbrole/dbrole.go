// Package dbrole checks, at startup, that the app's database role has no more
// power than the app needs (decision 0025): the app runs as <prefix>_service,
// which reads and writes rows but can't change the schema or skip row level
// security.
package dbrole

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
)

// checkQuery reads the powers of the connected role that the app must not
// have, its own and those of every role it is a member of.
// pg_has_role(..., 'MEMBER') is true for the role itself and for any
// membership, inheriting or not: a member that can SET ROLE to the migrator
// counts as an owner too. SUPERUSER and BYPASSRLS are never inherited, only
// reached that way.
const checkQuery = `
SELECT r.rolname,
       EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolsuper AND pg_has_role(r.oid, s.oid, 'MEMBER')),
       EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolbypassrls AND pg_has_role(r.oid, s.oid, 'MEMBER')),
       EXISTS (SELECT 1 FROM pg_roles s WHERE pg_has_role(r.oid, s.oid, 'MEMBER')
                 AND has_schema_privilege(s.oid, 'public', 'CREATE')),
       (SELECT count(*) FROM pg_class c
        WHERE c.relnamespace = 'public'::regnamespace
          AND c.relkind IN ('r', 'p')
          AND pg_has_role(r.oid, c.relowner, 'MEMBER'))
FROM pg_roles r
WHERE r.rolname = current_user`

// Result is what Check found: the role's name and every power it has that the
// app must not have (empty when the role is fine).
type Result struct {
	Role     string
	Problems []string
}

// Check reads the connected role's powers.
func Check(ctx context.Context, db *sql.DB) (Result, error) {
	var (
		res                      Result
		super, bypassRLS, create bool
		owned                    int64
	)
	err := db.QueryRowContext(ctx, checkQuery).Scan(&res.Role, &super, &bypassRLS, &create, &owned)
	if err != nil {
		return Result{}, fmt.Errorf("check db role: %w", err)
	}
	if super {
		res.Problems = append(res.Problems, "superuser")
	}
	if bypassRLS {
		res.Problems = append(res.Problems, "BYPASSRLS")
	}
	if create {
		res.Problems = append(res.Problems, "CREATE on schema public")
	}
	if owned > 0 {
		res.Problems = append(res.Problems, fmt.Sprintf("owns %d table(s) in schema public", owned))
	}
	return res, nil
}

// Guard runs Check at startup. A role with a power the app must not have
// stops the app (an error) outside development; in development it is a
// warning, so a local database still on the superuser keeps working. A failed
// check is an error in every environment.
func Guard(ctx context.Context, db *sql.DB, development bool) error {
	res, err := Check(ctx, db)
	if err != nil {
		return err
	}
	if len(res.Problems) == 0 {
		return nil
	}
	if development {
		slog.WarnContext(ctx, "db role has more power than the app needs (decision 0025)",
			"role", res.Role, "problems", strings.Join(res.Problems, "; "))
		return nil
	}
	return fmt.Errorf("db role %q has more power than the app needs (decision 0025): %s; "+
		"connect DB_SOURCE as the <prefix>_service role (scripts/postgres/roles.sh)",
		res.Role, strings.Join(res.Problems, "; "))
}
