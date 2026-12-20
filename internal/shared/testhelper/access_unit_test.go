package testhelper

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/stretchr/testify/require"
)

// fakeT records a failure instead of stopping the test.
type fakeT struct{ failed bool }

func (f *fakeT) Errorf(string, ...any) { f.failed = true }
func (f *fakeT) FailNow()              { f.failed = true }
func (f *fakeT) Helper()               {}

func TestRequireSameAnswer_U(t *testing.T) {
	notFound := func(msg string, cause error) error { return apperror.New(apperror.CodeNotFound, msg, cause) }
	missing := notFound("We couldn't find that note.", errors.New("sql: no rows in result set"))

	testCases := []struct {
		name     string
		missing  error
		got      error
		wantFail bool
	}{
		{name: "the same answer with a different logged cause passes",
			missing: missing, got: notFound("We couldn't find that note.", errors.New("note 7 not owned by caller 1"))},
		{name: "a wrapped AppError is unwrapped", missing: missing,
			got: fmt.Errorf("tx: %w", notFound("We couldn't find that note.", nil))},
		{name: "another message fails (it tells the resource exists)", missing: missing,
			got: notFound("That note isn't yours.", nil), wantFail: true},
		{name: "another status fails", missing: missing,
			got: apperror.New(apperror.CodeForbidden, "We couldn't find that note.", nil), wantFail: true},
		{name: "another source fails", missing: missing,
			got: apperror.New(apperror.CodeNotFound, "We couldn't find that note.", nil).WithParameter("id"), wantFail: true},
		{name: "another header fails", missing: apperror.New(apperror.CodeTooManyRequests, "Slow down.", nil),
			got: apperror.New(apperror.CodeTooManyRequests, "Slow down.", nil).WithRetryAfter(time.Minute), wantFail: true},
		{name: "a got that isn't an AppError fails", missing: missing, got: errors.New("boom"), wantFail: true},
		{name: "a missing that isn't an AppError fails", missing: nil, got: missing, wantFail: true},
		{name: "a typed-nil AppError fails instead of panicking", missing: missing, got: (*apperror.AppError)(nil), wantFail: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeT{}
			RequireSameAnswer(f, tc.missing, tc.got)
			require.Equal(t, tc.wantFail, f.failed)
		})
	}
}
