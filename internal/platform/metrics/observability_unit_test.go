package metrics

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The host stack (deploy/observability, decision 0038 item 3) reads the metrics by name: a renamed or removed
// metric would leave a panel empty or an alert silent with no error anywhere. These tests hold the two together.

const repoRoot = "../../.."

var (
	// A metric name of this service in a PromQL text: its own prefixes, the Go / process collectors and go_sql_*.
	usedName = regexp.MustCompile(`\b((?:http|auth|ratelimit|activitylog|background|cleanup|security_alerts?|notifier|app|go|process)_[a-z0-9_]+)\b`)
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

// composeService matches a service's first line under `services:` (two spaces, a name, a colon).
var composeService = regexp.MustCompile(`^  ([a-z][a-z0-9_-]*):\s*$`)

// composeServices cuts the compose file's `services:` section into one block of lines per service.
func composeServices(t *testing.T, compose string) map[string]string {
	t.Helper()
	services := map[string]string{}
	in, current := false, ""
	for line := range strings.SplitSeq(compose, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "services:":
			in = true
			continue
		case !in:
			continue
		case line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#"):
			return services // the next top-level key
		}
		if m := composeService.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		if current != "" {
			services[current] += line + "\n"
		}
	}
	return services
}

func TestObservabilityStack_ContainersHardened_U(t *testing.T) {
	testCases := []struct {
		name    string
		line    *regexp.Regexp
		present bool
	}{
		{name: "every container drops every Linux capability", line: regexp.MustCompile(`(?m)^    cap_drop: \[ALL\]$`), present: true},
		{name: "every container has a read-only root filesystem", line: regexp.MustCompile(`(?m)^    read_only: true$`), present: true},
		{name: "no container can gain privileges (setuid binaries)", line: regexp.MustCompile(`(?m)^    security_opt: \["no-new-privileges:true"\]$`), present: true},
		{name: "no container adds a capability back", line: regexp.MustCompile(`(?m)^\s+cap_add:`), present: false},
		{name: "no container runs privileged", line: regexp.MustCompile(`(?m)^\s+privileged:`), present: false},
	}
	services := composeServices(t, readRepoFile(t, "deploy/observability/docker-compose.yml"))
	require.Len(t, services, 6, "the stack's six containers not found: the pattern no longer matches the compose file")
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var wrong []string
			for name, block := range services {
				if tc.line.MatchString(block) != tc.present {
					wrong = append(wrong, name)
				}
			}
			sort.Strings(wrong)
			require.Empty(t, wrong, "containers in deploy/observability/docker-compose.yml")
		})
	}
	t.Run("Grafana keeps a writable /tmp on its read-only filesystem (its plugin processes start there)", func(t *testing.T) {
		require.Regexp(t, `(?m)^    tmpfs:\n      - /tmp$`, services["grafana"])
	})
	t.Run("the socket proxy keeps a writable /run and /tmp (its pid file and the config its entrypoint renders)", func(t *testing.T) {
		require.Regexp(t, `(?m)^    tmpfs:\n      - /run\n      - /tmp$`, services["docker-socket-proxy"])
	})
	t.Run("Alertmanager keeps its state in a volume and reads the Telegram bot token and chat id as secret files", func(t *testing.T) {
		require.Regexp(t, `(?m)^      - alertmanager_data:/alertmanager$`, services["alertmanager"])
		require.Regexp(t, `(?m)^    secrets:\n      - telegram_bot_token\n      - telegram_chat_id$`, services["alertmanager"])
		require.NotContains(t, services["alertmanager"], "TELEGRAM", "never through the environment")
	})
	t.Run("Alertmanager, which has no login, is reached only on 127.0.0.1 and the stack's own network, as one instance", func(t *testing.T) {
		block := services["alertmanager"]
		require.Regexp(t, `(?m)^    ports:\n      - "127\.0\.0\.1:\$\{ALERTMANAGER_LOCAL_PORT:-9094\}:9093"$`, block)
		require.Regexp(t, `(?m)^    networks:\n      - observability$`, block)
		require.NotContains(t, block, "internal_network", "a service container could silence or fake an alert")
		require.Regexp(t, `(?m)^      - --cluster\.listen-address=$`, block)
		require.Regexp(t, `(?m)^      - \./alertmanager:/etc/alertmanager:ro$`, block)
	})
	t.Run("Alloy runs as its image's own non-root user, not the image's default root", func(t *testing.T) {
		require.Regexp(t, `(?m)^    user: "473:473"$`, services["alloy"])
	})
}

// mebibytes reads a compose size ("1g", "512m") as MiB.
func mebibytes(t *testing.T, s string) float64 {
	t.Helper()
	m := regexp.MustCompile(`^(\d+)([mg])$`).FindStringSubmatch(strings.ToLower(s))
	require.NotNil(t, m, "size %q", s)
	n, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	if m[2] == "g" {
		n *= 1024
	}
	return float64(n)
}

// TestObservabilityStack_ResourceLimits_U (decision 0038 item 3, amended 2026-12-31): no container of the stack can
// take the memory, CPU or process table the services on the same host need, none swaps, and the defaults are the
// ones .env.example writes out.
func TestObservabilityStack_ResourceLimits_U(t *testing.T) {
	services := composeServices(t, readRepoFile(t, "deploy/observability/docker-compose.yml"))
	require.Len(t, services, 6, "the stack's six containers not found: the pattern no longer matches the compose file")
	env := strings.ReplaceAll(readRepoFile(t, "deploy/observability/.env.example"), "\r\n", "\n")
	memory := regexp.MustCompile(`(?m)^    mem_limit: \$\{(\w+)_MEMORY_LIMIT:-(\S+)\}$`)
	cpus := regexp.MustCompile(`(?m)^    cpus: \$\{(\w+)_CPUS:-([0-9.]+)\}$`)
	pids := regexp.MustCompile(`(?m)^    pids_limit: (\d+)$`)

	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names) // every container in the file, a seventh one too
	t.Run("each container has its own .env name prefix", func(t *testing.T) {
		owner := map[string]string{}
		for _, name := range names {
			mem := memory.FindStringSubmatch(services[name])
			require.NotNil(t, mem, "%s: no mem_limit with a <NAME>_MEMORY_LIMIT default", name)
			require.NotContains(t, owner, mem[1], "%s and %s share one prefix", owner[mem[1]], name)
			owner[mem[1]] = name
		}
	})
	for _, name := range names {
		block := services[name]
		t.Run(name+" has a memory limit with no swap, a CPU limit and a process limit", func(t *testing.T) {
			mem := memory.FindStringSubmatch(block)
			require.NotNil(t, mem, "no mem_limit with a <NAME>_MEMORY_LIMIT default")
			require.Regexp(t, `(?m)^    memswap_limit: \$\{`+mem[1]+`_MEMORY_LIMIT:-`+regexp.QuoteMeta(mem[2])+`\}$`, block,
				"memswap_limit must be the same value as mem_limit (no swap)")
			require.Positive(t, mebibytes(t, mem[2]))
			cpu := cpus.FindStringSubmatch(block)
			require.NotNil(t, cpu, "no cpus limit with a <NAME>_CPUS default")
			require.Equal(t, mem[1], cpu[1], "one name prefix per container")
			c, err := strconv.ParseFloat(cpu[2], 64)
			require.NoError(t, err)
			require.Positive(t, c, "cpus 0 means no limit")
			p := pids.FindStringSubmatch(block)
			require.NotNil(t, p, "no pids_limit")
			n, err := strconv.Atoi(p[1])
			require.NoError(t, err)
			require.Positive(t, n, "pids_limit 0 means no limit")
		})
		t.Run(name+"'s default limits are the ones .env.example writes out", func(t *testing.T) {
			mem, cpu := memory.FindStringSubmatch(block), cpus.FindStringSubmatch(block)
			require.NotNil(t, mem)
			require.NotNil(t, cpu)
			require.Regexp(t, `(?m)^`+mem[1]+`_MEMORY_LIMIT=`+regexp.QuoteMeta(mem[2])+`$`, env)
			require.Regexp(t, `(?m)^`+cpu[1]+`_CPUS=`+regexp.QuoteMeta(cpu[2])+`$`, env)
		})
	}
	t.Run("the defaults add up to the 3.2 GB and 3.5 CPUs the compose file and .env.example tell the host to keep free", func(t *testing.T) {
		totalMemory, totalCPUs := 0.0, 0.0
		for _, name := range names {
			mem, cpu := memory.FindStringSubmatch(services[name]), cpus.FindStringSubmatch(services[name])
			require.NotNil(t, mem, name)
			require.NotNil(t, cpu, name)
			totalMemory += mebibytes(t, mem[2])
			c, err := strconv.ParseFloat(cpu[2], 64)
			require.NoError(t, err)
			totalCPUs += c
		}
		require.InDelta(t, 3264, totalMemory, 0, "MiB")
		require.InDelta(t, 3.5, totalCPUs, 0.001)
		require.Contains(t, readRepoFile(t, "deploy/observability/docker-compose.yml"), "about 3.2 GB and 3.5 CPUs")
		require.Contains(t, env, "about 3.2 GB and 3.5 CPUs")
	})
}
