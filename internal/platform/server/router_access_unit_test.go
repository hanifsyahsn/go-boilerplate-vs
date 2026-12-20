package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/stretchr/testify/require"
)

// noAccessTest points at the test that proves a caller without access to a
// route's resource is refused and nothing changes (decision 0024).
type noAccessTest struct {
	file string // from the repo root
	name string // the test case's name, exactly as written in file
}

// noAccessTests lists every route whose path takes a parameter. An owned
// resource: a caller who may not see it gets 404, the same answer as a missing
// id, and nothing in the database changes (service integration test, through
// testhelper.RequireSameAnswer). A role-gated route: a caller without the role
// gets 403 before the handler runs (router test).
var noAccessTests = map[string]noAccessTest{
	"GET /api/notes/:id": {"internal/features/note/detail/service_integration_test.go",
		"someone else's note is a 404, the same answer as a missing one"},
	"PATCH /api/notes/:id": {"internal/features/note/update/service_integration_test.go",
		"someone else's note is a 404, the same answer as a missing one, and untouched"},
	"DELETE /api/notes/:id": {"internal/features/note/delete/service_integration_test.go",
		"someone else's note is a 404, the same answer as a missing one, and kept"},
	"DELETE /api/me/sessions/:id": {"internal/features/session/revoke/service_integration_test.go",
		"another user's session is a 404, the same answer as a missing one, and stays live"},
	"PATCH /api/admin/users/:userId": {"internal/platform/server/router_unit_test.go",
		"admin update user refuses a user (403, the handler never runs)"},
}

// TestNewRouter_EveryResourceByIDRouteHasANoAccessTest_U is the guard of
// decision 0024: a new route with a path parameter fails the build until it
// is listed in noAccessTests with its no-access test, and a listed test must
// still exist under that name.
func TestNewRouter_EveryResourceByIDRouteHasANoAccessTest_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctrl := gomock.NewController(t)
	r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), Security{
		AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
		PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
	})
	require.NoError(t, err)

	var withParam []string
	for _, route := range r.Routes() {
		if strings.ContainsAny(route.Path, ":*") {
			withParam = append(withParam, route.Method+" "+route.Path)
		}
	}
	listed := make([]string, 0, len(noAccessTests))
	for route := range noAccessTests {
		listed = append(listed, route)
	}
	require.ElementsMatch(t, listed, withParam,
		"every route with a path parameter needs a no-access test listed in noAccessTests (decision 0024)")

	for route, test := range noAccessTests {
		require.NotEmpty(t, test.name, route)
		require.True(t, strings.HasSuffix(test.file, "_test.go"), "%s: %s is not a test file", route, test.file)
		src, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(test.file)))
		require.NoError(t, err, route)
		require.Contains(t, string(src), strconv.Quote(test.name), "%s: its no-access test is gone or renamed", route)
	}
}
