package tx

import (
	"context"
	"database/sql"
	"fmt"
)

// DBExecutor *sql.DB satisfies the interface
type DBExecutor interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

type QueriesFactory[Q any] func(tx *sql.Tx) Q

// Exec runs fn in one transaction: committed when fn returns nil, rolled back
// when it returns an error — and when Exec is left any other way (a panic in
// newQueries or fn, runtime.Goexit): the deferred rollback runs unless the
// transaction was already committed or rolled back, and a panic goes on
// untouched. database/sql ends a transaction by itself only when its ctx is
// cancelled, and a panic cancels none: a service's *gin.Context falls back to
// the request's ctx, live until its client hangs up (decision 0046), and a
// background job's (requestid.Detach) is never cancelled. Without the deferred
// rollback a panic would keep the
// connection out of the pool for good, its locks held until the server's
// idle-in-transaction timeout.
func Exec[Q any](
	ctx context.Context,
	db DBExecutor,
	newQueries QueriesFactory[Q],
	fn func(q Q) error,
) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	ended := false
	defer func() {
		if !ended {
			_ = tx.Rollback() // the panic (or Goexit) under way is the failure that counts
		}
	}()

	q := newQueries(tx)

	err = fn(q)
	ended = true
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("tx err: %w, rb err: %w", err, rbErr)
		}
		return err
	}
	return tx.Commit()
}
