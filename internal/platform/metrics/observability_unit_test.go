package metrics

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The host stack (deploy/observability, decision 0038 item 3) reads the metrics by name: a renamed or removed
// metric would leave a panel empty or an alert silent with no error anywhere. These tests hold the two together.

const repoRoot = "../../.."

var (
	// A metric name of this service in a PromQL text: its own prefixes, the Go / process collectors and go_sql_*.
	usedName = regexp.MustCompile(`\b((?:http|auth|ratelimit|activitylog|cleanup|security_alerts?|notifier|app|go|process)_[a-z0-9_]+)\b`)
	// A metric the code declares: `Name: "…"` in metrics.go, RegisterQueue("…") in main.
	declaredName = regexp.MustCompile(`(?:Name:\s+|RegisterQueue\()"([a-z0-9_]+)"`)
	alertName    = regexp.MustCompile(`(?m)^\s*- alert: (\S+)$`)
	testedAlert  = regexp.MustCompile(`(?m)^\s*alertname: (\S+)$`)
)

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(path)))
	require.NoError(t, err)
	return string(b)
}

// exported is every metric name a scrape of this service can serve: the declared ones (a vector serves nothing
// until its first label value, so the source is the list) and what the registry gathers (the Go, process and pool
// collectors).
func exported(t *testing.T) map[string]bool {
	t.Helper()
	db := sql.OpenDB(noConnector{})
	t.Cleanup(func() { _ = db.Close() })
	registered(t, RegisterDB(db))

	names := map[string]bool{}
	for _, src := range []string{"internal/platform/metrics/metrics.go", "cmd/api/main.go"} {
		for _, m := range declaredName.FindAllStringSubmatch(readRepoFile(t, src), -1) {
			names[m[1]] = true
		}
	}
	families, err := Registry.Gather()
	require.NoError(t, err)
	for _, f := range families {
		names[f.GetName()] = true
	}
	return names
}

// known says whether name is served, counting a histogram's _bucket / _sum / _count series.
func known(names map[string]bool, name string) bool {
	if names[name] {
		return true
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(name, suffix); ok && names[base] {
			return true
		}
	}
	return false
}

func TestObservabilityStack_ReadsExportedMetrics_U(t *testing.T) {
	testCases := []struct {
		name string
		file string
	}{
		{name: "every metric the dashboard reads is one this service serves", file: "deploy/observability/grafana/dashboards/service-overview.json"},
		{name: "every metric an alert rule reads is one this service serves", file: "deploy/observability/prometheus/rules/app.yml"},
	}
	names := exported(t)
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var unknown []string
			for _, m := range usedName.FindAllStringSubmatch(readRepoFile(t, tc.file), -1) {
				if !known(names, m[1]) {
					unknown = append(unknown, m[1])
				}
			}
			require.Empty(t, unknown, "%s reads metrics nothing serves (renamed or removed?)", tc.file)
		})
	}
}

func TestObservabilityStack_ShowsEveryMetric_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "every metric the code declares has a panel on the dashboard (logging.md Metrics: a new counter is listed there)"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dashboard := readRepoFile(t, "deploy/observability/grafana/dashboards/service-overview.json")
			var declared, missing []string
			for _, src := range []string{"internal/platform/metrics/metrics.go", "cmd/api/main.go"} {
				for _, m := range declaredName.FindAllStringSubmatch(readRepoFile(t, src), -1) {
					declared = append(declared, m[1])
					if !strings.Contains(dashboard, m[1]) {
						missing = append(missing, m[1])
					}
				}
			}
			require.Greater(t, len(declared), 15, "too few declared metrics found: the pattern no longer matches the code")
			require.Empty(t, missing, "metrics with no panel on the dashboard")
		})
	}
}

func TestObservabilityStack_EveryAlertTested_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "every alert rule has a promtool test case (prometheus/tests/app_test.yml)"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tested := map[string]bool{}
			for _, m := range testedAlert.FindAllStringSubmatch(readRepoFile(t, "deploy/observability/prometheus/tests/app_test.yml"), -1) {
				tested[m[1]] = true
			}
			var rules, untested []string
			for _, m := range alertName.FindAllStringSubmatch(readRepoFile(t, "deploy/observability/prometheus/rules/app.yml"), -1) {
				rules = append(rules, m[1])
				if !tested[m[1]] {
					untested = append(untested, m[1])
				}
			}
			sort.Strings(untested)
			require.NotEmpty(t, rules, "no alert rule found: the pattern no longer matches the file")
			require.Empty(t, untested, "alert rules with no test")
		})
	}
}
