package passwordresetrequest

import (
	"context"
	"database/sql"

	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/tx"
)

// Querier is what the issuing transaction runs: the auth-shared token
// queries, bound to one *sql.Tx. Every query of this slice is shared, so it
// has no sqlc block of its own.
type Querier interface {
	authsharedsqlc.Querier
}

// StoreI owns the transaction boundary; the business logic stays in the
// service.
type StoreI interface {
	RunInTx(ctx context.Context, fn func(q Querier) error) error
}

type Store struct {
	db     *sql.DB
	shared *authsharedsqlc.Queries
}

func NewStore(db *sql.DB) StoreI {
	return &Store{db: db, shared: authsharedsqlc.New(db)}
}

func (s *Store) RunInTx(ctx context.Context, fn func(q Querier) error) error {
	return tx.Exec(ctx, s.db, func(t *sql.Tx) Querier { return s.shared.WithTx(t) }, fn)
}
