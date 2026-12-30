package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
)

// UnmatchedRoute is the route label of a request no route declares (a 404, or a 405 of a path declared for other
// methods): the path itself would let any client add a label value per URL.
const UnmatchedRoute = "unmatched"

// OtherMethod is the method label of a method outside knownMethods, for the same reason.
const OtherMethod = "OTHER"

var knownMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodOptions: true,
}

// Metrics counts every request (decision 0038): metrics.HTTPRequests by method, route template and status,
// metrics.HTTPDuration by method and route template, metrics.HTTPInFlight while it runs. It runs on the engine with
// the access and activity logs, outside recovery, so a 404, a 405 and a panic's 500 are counted as answered.
//
// The probes (/healthz, /readyz) are not counted: compose's healthcheck polls /healthz every 10 s (decision 0022 item
// 10), a load balancer /readyz (0042), and those instant 200s would dilute the error rate and the latency of a quiet
// service until its alerts could never fire.
func Metrics() gin.HandlerFunc {
	return func(c *gin.Context) {
		if isProbe(c.Request.URL.Path) {
			c.Next()
			return
		}
		start := time.Now()
		metrics.HTTPInFlight.Inc()
		defer metrics.HTTPInFlight.Dec()

		c.Next()

		method := c.Request.Method
		if !knownMethods[method] {
			method = OtherMethod
		}
		route := c.FullPath()
		if route == "" {
			route = UnmatchedRoute
		}
		metrics.HTTPRequests.WithLabelValues(method, route, strconv.Itoa(c.Writer.Status())).Inc()
		metrics.HTTPDuration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
	}
}
