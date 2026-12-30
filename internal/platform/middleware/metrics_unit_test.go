package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

func TestMetrics_U(t *testing.T) {
	testCases := []struct {
		name       string
		method     string
		path       string
		wantMethod string
		wantRoute  string
		wantStatus int
	}{
		{name: "a request is counted under its route template, never its path", method: http.MethodGet,
			path: "/notes/42", wantMethod: "GET", wantRoute: "/notes/:id", wantStatus: http.StatusOK},
		{name: "an error answer is counted with its status", method: http.MethodPost,
			path: "/notes/7", wantMethod: "POST", wantRoute: "/notes/:id", wantStatus: http.StatusForbidden},
		{name: "a path no route declares is counted as unmatched, not under its path", method: http.MethodGet,
			path: "/wp-admin/install.php", wantMethod: "GET", wantRoute: UnmatchedRoute, wantStatus: http.StatusNotFound},
		{name: "a method a declared path doesn't take is counted as unmatched", method: http.MethodDelete,
			path: "/notes/1", wantMethod: "DELETE", wantRoute: UnmatchedRoute, wantStatus: http.StatusMethodNotAllowed},
		{name: "a panic is counted as the 500 it became", method: http.MethodGet,
			path: "/boom", wantMethod: "GET", wantRoute: "/boom", wantStatus: http.StatusInternalServerError},
		{name: "an unknown method is counted as OTHER, not under its own name", method: "BREW",
			path: "/notes/1", wantMethod: OtherMethod, wantRoute: UnmatchedRoute, wantStatus: http.StatusMethodNotAllowed},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.HandleMethodNotAllowed = true
			r.Use(Metrics(), gin.Recovery())
			var inFlight float64
			r.GET("/notes/:id", func(c *gin.Context) {
				inFlight = testutil.ToFloat64(metrics.HTTPInFlight)
				c.Status(http.StatusOK)
			})
			r.POST("/notes/:id", func(c *gin.Context) { c.AbortWithStatus(http.StatusForbidden) })
			r.GET("/boom", func(*gin.Context) { panic("boom") })

			counter := metrics.HTTPRequests.WithLabelValues(tc.wantMethod, tc.wantRoute, strconv.Itoa(tc.wantStatus))
			before := testutil.ToFloat64(counter)
			samplesBefore := durationSamples(t, tc.wantMethod, tc.wantRoute)
			seriesBefore := testutil.CollectAndCount(metrics.HTTPRequests)

			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))

			require.Equal(t, tc.wantStatus, w.Code)
			require.InDelta(t, before+1, testutil.ToFloat64(counter), 0, "one request counted under its labels")
			require.Equal(t, samplesBefore+1, durationSamples(t, tc.wantMethod, tc.wantRoute), "its duration observed once")
			require.Equal(t, seriesBefore, testutil.CollectAndCount(metrics.HTTPRequests), "no series of its own (the labels existed before the call)")
			require.InDelta(t, 0, testutil.ToFloat64(metrics.HTTPInFlight), 0, "in flight back to zero")
			if tc.wantRoute == "/notes/:id" && tc.method == http.MethodGet {
				require.InDelta(t, 1, inFlight, 0, "counted in flight while the handler runs")
			}
		})
	}
}

func TestMetrics_ProbesNotCounted_U(t *testing.T) {
	testCases := []struct {
		name   string
		path   string
		status int
	}{
		{name: "a healthy /healthz is neither counted nor timed", path: healthzPath, status: http.StatusOK},
		{name: "a failing /healthz isn't counted either (the healthcheck reports it, not the request metrics)", path: healthzPath, status: http.StatusServiceUnavailable},
		{name: "a ready /readyz is neither counted nor timed", path: readyzPath, status: http.StatusOK},
		{name: "a not-ready /readyz isn't counted either", path: readyzPath, status: http.StatusServiceUnavailable},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(Metrics())
			inFlight := -1.0
			r.GET(tc.path, func(c *gin.Context) {
				inFlight = testutil.ToFloat64(metrics.HTTPInFlight)
				c.Status(tc.status)
			})

			counter := metrics.HTTPRequests.WithLabelValues(http.MethodGet, tc.path, strconv.Itoa(tc.status))
			before := testutil.ToFloat64(counter)
			samplesBefore := durationSamples(t, http.MethodGet, tc.path)

			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))

			require.Equal(t, tc.status, w.Code, "the handler still ran")
			require.InDelta(t, before, testutil.ToFloat64(counter), 0)
			require.Equal(t, samplesBefore, durationSamples(t, http.MethodGet, tc.path))
			require.InDelta(t, 0, inFlight, 0, "not counted in flight while it runs")
		})
	}
}

// durationSamples is how many durations the histogram holds for method and route (their series is created if new,
// so the request under test adds no series of its own).
func durationSamples(t *testing.T, method, route string) uint64 {
	t.Helper()
	h, ok := metrics.HTTPDuration.WithLabelValues(method, route).(prometheus.Metric)
	require.True(t, ok, "a histogram child is a prometheus.Metric")
	var m dto.Metric
	require.NoError(t, h.Write(&m))
	return m.GetHistogram().GetSampleCount()
}
