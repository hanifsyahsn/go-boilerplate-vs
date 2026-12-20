package testhelper

import (
	"context"
	"errors"
	"net/http/httptest"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/stretchr/testify/require"
)

// MissingID is a bigserial id no seeded row ever has: the "doesn't exist"
// side of RequireSameAnswer.
const MissingID int64 = 1 << 62

// TestingT is what RequireSameAnswer needs of a *testing.T.
type TestingT interface {
	require.TestingT
	Helper()
}

// RequireSameAnswer fails unless got reaches the client exactly as missing
// does: the same status, headers and JSON:API body once written (decision
// 0024). A resource the caller may not see must answer like one that doesn't
// exist, so the answer never tells an outsider it's there. Both must be
// *apperror.AppError; the wrapped cause (logged, never sent) may differ.
func RequireSameAnswer(t TestingT, missing, got error) {
	t.Helper()

	want, ok := render(t, "missing", missing)
	if !ok {
		return
	}
	have, ok := render(t, "got", got)
	if !ok {
		return
	}
	require.Equal(t, want.Code, have.Code, "status")
	require.Equal(t, want.Header(), have.Header(), "headers")
	require.JSONEq(t, want.Body.String(), have.Body.String(), "body")
}

func render(t TestingT, which string, err error) (*httptest.ResponseRecorder, bool) {
	t.Helper()

	var appErr *apperror.AppError
	if !errors.As(err, &appErr) || appErr == nil {
		t.Errorf("%s: want an *apperror.AppError, got %v", which, err)
		t.FailNow()
		return nil, false
	}
	w := httptest.NewRecorder()
	jsonapi.WriteErrorsContext(context.Background(), w, appErr)
	return w, true
}
