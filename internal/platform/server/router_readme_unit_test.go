package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// readmeRow is one line of the README's endpoint table: | METHOD | `path` | …
var readmeRow = regexp.MustCompile("(?m)^\\| (GET|POST|PUT|PATCH|DELETE) \\| `([^`]+)` \\|")

// TestNewRouter_READMEListsEveryEndpoint_U keeps the README's endpoint table
// in step with the router: a new route fails the build until it has a row, and
// a row whose route was removed or renamed fails it too. The README is what a
// team reads first; docs/API.md is the full contract.
func TestNewRouter_READMEListsEveryEndpoint_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctrl := gomock.NewController(t)
	r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), Security{
		AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
		PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
	})
	require.NoError(t, err)

	routes := map[string]bool{}
	for _, route := range r.Routes() {
		routes[route.Method+" "+route.Path] = true
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	require.NoError(t, err)
	readme := strings.ReplaceAll(string(raw), "\r\n", "\n") // a Windows checkout may have CRLF
	rows := map[string]bool{}
	for _, m := range readmeRow.FindAllStringSubmatch(readme, -1) {
		rows[m[1]+" "+m[2]] = true
	}
	require.NotEmpty(t, rows, "the README's endpoint table wasn't found")

	testCases := []struct {
		name    string
		want    map[string]bool // every entry must be in have
		have    map[string]bool
		message string
	}{
		{
			name: "every route the router serves has a row in the README's endpoint table",
			want: routes, have: rows,
			message: "add a row for %s to the README's Endpoints table (and its section to docs/API.md)",
		},
		{
			name: "every row of the README's endpoint table is a route the router serves",
			want: rows, have: routes,
			message: "the README lists %s, which the router doesn't serve: removed or renamed?",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for entry := range tc.want {
				require.True(t, tc.have[entry], tc.message, entry)
			}
		})
	}
}
