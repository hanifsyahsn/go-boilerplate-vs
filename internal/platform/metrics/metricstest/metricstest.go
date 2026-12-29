// Package metricstest holds test helpers over the service's metrics registry.
package metricstest

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/stretchr/testify/require"
)

// freshProcessEnv marks the child process RequireSeriesAtStart starts.
const freshProcessEnv = "METRICSTEST_FRESH_PROCESS"

// RequireSeries asserts that a scrape of the registry serves every series given, written as the text format
// writes it (`cleanup_runs_total{result="failed"}`), whatever its value.
func RequireSeries(t *testing.T, series ...string) {
	t.Helper()
	requireSeries(t, `\S+`, series)
}

// requireSeries asserts every series is served with a value matching the pattern value.
func requireSeries(t *testing.T, value string, series []string) {
	t.Helper()
	w := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, metrics.Path, nil))
	require.Equal(t, http.StatusOK, w.Code)
	for _, s := range series {
		require.Regexp(t, "(?m)^"+regexp.QuoteMeta(s)+" "+value+"$", w.Body.String(), "series %s not served (with a value matching %s)", s, value)
	}
}

// RequireSeriesAtStart asserts that the series are served at 0 before anything counted: it runs the calling test
// again, alone, in a new process of this test binary (-short, so no database), where only the packages' init has
// run. In the shared registry of the first process, another test may have created the series already.
func RequireSeriesAtStart(t *testing.T, series ...string) {
	t.Helper()
	if os.Getenv(freshProcessEnv) == "1" {
		requireSeries(t, "0", series)
		return
	}
	levels := strings.Split(t.Name(), "/")
	for i, l := range levels {
		levels[i] = "^" + regexp.QuoteMeta(l) + "$"
	}
	// #nosec G204 G702 -- runs this same test binary (os.Args[0]) on one of its own tests, no outside input
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run="+strings.Join(levels, "/"), "-test.short", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), freshProcessEnv+"=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "in a fresh process:\n%s", out)
	require.Contains(t, string(out), "--- PASS: "+t.Name()+" (", "the fresh process didn't run this (sub)test:\n%s", out)
}
