package deploy

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// megabytes reads a compose / Redis size ("512m", "256m", "192mb") as MiB.
func megabytes(t *testing.T, s string) float64 {
	t.Helper()
	m := regexp.MustCompile(`^(\d+)(m|mb)$`).FindStringSubmatch(strings.ToLower(s))
	require.NotNil(t, m, "size %q", s)
	n, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	return float64(n)
}

// TestCompose_ResourceLimits_U (decision 0022 item 13): no container can take the host's memory, CPU or process
// table, none swaps, and Redis keeps its data inside its container's limit.
func TestCompose_ResourceLimits_U(t *testing.T) {
	xApp, services := composeFile(t)
	limited := map[string]string{"the app's shared settings": xApp, "redis": services["redis"]}

	for name, block := range limited {
		t.Run(name+" have a memory limit with no swap, a CPU limit and a process limit", func(t *testing.T) {
			mem := regexp.MustCompile(`(?m)^\s+mem_limit: (\S+)$`).FindStringSubmatch(block)
			require.NotNil(t, mem, "no mem_limit")
			require.Regexp(t, `(?m)^\s+memswap_limit: `+regexp.QuoteMeta(mem[1])+`$`, block,
				"memswap_limit must equal mem_limit (no swap)")
			cpus := regexp.MustCompile(`(?m)^\s+cpus: (?:\$\{\w+:-)?([0-9.]+)\}?$`).FindStringSubmatch(block)
			require.NotNil(t, cpus, "no cpus limit")
			c, err := strconv.ParseFloat(cpus[1], 64)
			require.NoError(t, err)
			require.Positive(t, c, "cpus 0 means no limit")
			pids := regexp.MustCompile(`(?m)^\s+pids_limit: (\d+)$`).FindStringSubmatch(block)
			require.NotNil(t, pids, "no pids_limit")
			require.NotEqual(t, "0", pids[1], "pids_limit 0 means no limit")
		})
	}

	t.Run("no app slot overrides the shared limits", func(t *testing.T) {
		for _, slot := range []string{"app", "app_blue", "app_green"} {
			for _, key := range []string{"mem_limit", "memswap_limit", "cpus", "pids_limit"} {
				require.NotRegexp(t, `(?m)^    `+key+`:`, services[slot], "%s overrides %s", slot, key)
			}
		}
	})

	t.Run("the app's default memory and CPU limits are the ones .env.example documents", func(t *testing.T) {
		env, err := os.ReadFile(filepath.Join(utility.ProjectRoot(), ".env.example"))
		require.NoError(t, err)
		text := strings.ReplaceAll(string(env), "\r\n", "\n")
		for key, re := range map[string]string{"APP_MEMORY_LIMIT": `mem_limit: \$\{APP_MEMORY_LIMIT:-(\S+)\}`, "APP_CPUS": `cpus: \$\{APP_CPUS:-(\S+)\}`} {
			def := regexp.MustCompile(re).FindStringSubmatch(xApp)
			require.NotNil(t, def, key)
			require.Regexp(t, `(?m)^`+key+`=`+regexp.QuoteMeta(def[1])+`$`, text, ".env.example's %s", key)
		}
	})

	t.Run("Redis is capped at half its container, evicting the buckets idle longest", func(t *testing.T) {
		redis := services["redis"]
		limit := regexp.MustCompile(`(?m)^\s+mem_limit: (\S+)$`).FindStringSubmatch(redis)
		maxmemory := regexp.MustCompile(`--maxmemory (\S+)`).FindStringSubmatch(redis)
		require.NotNil(t, limit)
		require.NotNil(t, maxmemory, "redis-server runs without --maxmemory")
		require.LessOrEqual(t, megabytes(t, maxmemory[1]), 0.5*megabytes(t, limit[1]),
			"maxmemory leaves no room for the AOF rewrite's fork (a second copy at worst) under mem_limit")
		require.Contains(t, redis, "--maxmemory-policy volatile-ttl")
	})
}

// TestImages_PinnedByDigest_U (decision 0022 item 13): every image a build or a test pulls names its exact bytes, so
// two hosts building one commit get one image, and the Go images follow go.mod's toolchain.
func TestImages_PinnedByDigest_U(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(utility.ProjectRoot(), filepath.FromSlash(name)))
		require.NoError(t, err)
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	gomod := read("go.mod")
	toolchain := regexp.MustCompile(`(?m)^toolchain go(\S+)$`).FindStringSubmatch(gomod)
	require.NotNil(t, toolchain, "go.mod has no toolchain line")
	digest := `@sha256:[0-9a-f]{64}`

	testCases := []struct {
		name string
		file string
		re   string // one match per image line; group 1 = the image
		goes bool   // a Go image: its tag starts with the toolchain version
	}{
		{name: "the Dockerfile's builder", file: "Dockerfile", re: `(?m)^FROM (golang:\S+?` + digest + `) AS builder$`, goes: true},
		{name: "the Dockerfile's runtime stage", file: "Dockerfile", re: `(?m)^FROM (alpine:\S+?` + digest + `)$`},
		{name: "the Makefile's race-detector image", file: "Makefile", re: `(?m)^RACE_IMAGE \?= (golang:\S+?` + digest + `)$`, goes: true},
		{name: "the test Postgres", file: "internal/shared/testhelper/db.go", re: `const postgresImage = "(postgres:\S+?` + digest + `)"`},
		{name: "the shared Postgres the README starts", file: "README.md", re: `(postgres:\S+?` + digest + `) -c max_connections`},
		{name: "the scanner image (trivy)", file: "Makefile", re: `(?m)^TRIVY_IMAGE \?= (\S+:\S+?` + digest + `)$`},
		{name: "the workflow linter image (actionlint)", file: "Makefile", re: `(?m)^ACTIONLINT_IMAGE \?= (\S+:\S+?` + digest + `)$`},
		{name: "the shell script linter image (shellcheck)", file: "Makefile", re: `(?m)^SHELLCHECK_IMAGE \?= (\S+:\S+?` + digest + `)$`},
		{name: "the Postgres of the exporters check", file: "Makefile", re: `(?m)^OBS_POSTGRES_IMAGE \?= (postgres:\S+?` + digest + `)$`},
		{name: "the S3-compatible storage of the backup's tests", file: "internal/platform/backup/s3_integration_test.go", re: `const versitygwImage = "(versity/versitygw:\S+?` + digest + `)"`},
	}
	for _, tc := range testCases {
		t.Run(tc.name+" is pinned by digest", func(t *testing.T) {
			m := regexp.MustCompile(tc.re).FindStringSubmatch(read(tc.file))
			require.NotNil(t, m, "%s: no image pinned by tag and digest", tc.file)
			if tc.goes {
				require.True(t, strings.HasPrefix(m[1], "golang:"+toolchain[1]+"@") || strings.HasPrefix(m[1], "golang:"+toolchain[1]+"-"),
					"%s is not go.mod's toolchain %s", m[1], toolchain[1])
			}
		})
	}

	t.Run("the exporters check runs postgres_monitor.sh on the test Postgres' own pin", func(t *testing.T) {
		test := regexp.MustCompile(`const postgresImage = "(\S+)"`).FindStringSubmatch(read("internal/shared/testhelper/db.go"))
		require.NotNil(t, test)
		require.Regexp(t, `(?m)^OBS_POSTGRES_IMAGE \?= `+regexp.QuoteMeta(test[1])+`$`, read("Makefile"), "bump them together")
	})

	t.Run("the Dockerfile has no FROM without a digest", func(t *testing.T) {
		for _, line := range strings.Split(read("Dockerfile"), "\n") {
			if strings.HasPrefix(line, "FROM ") {
				require.Regexp(t, digest, line)
			}
		}
	})
}
