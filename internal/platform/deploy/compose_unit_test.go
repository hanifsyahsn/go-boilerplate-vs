package deploy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// composeKey matches a two-space indented key that opens a block (a service under services:).
var composeKey = regexp.MustCompile(`^  ([a-z][a-z0-9_-]*):\s*$`)

// composeFile reads the repo's docker-compose.yml and splits it into the x-app anchor's block and one block per
// service.
func composeFile(t *testing.T) (xApp string, services map[string]string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(utility.ProjectRoot(), "docker-compose.yml"))
	require.NoError(t, err)
	text := strings.ReplaceAll(string(b), "\r\n", "\n")

	top := func(name string) string { // a top-level section, up to the next top-level key
		start := strings.Index(text, "\n"+name)
		require.GreaterOrEqual(t, start, 0, "docker-compose.yml has no %s", name)
		rest := text[start+1:]
		end := regexp.MustCompile(`\n[a-z]`).FindStringIndex(rest[1:])
		if end == nil {
			return rest
		}
		return rest[:end[0]+1]
	}
	xApp = top("x-app: &app")

	services = map[string]string{}
	current := ""
	for line := range strings.SplitSeq(top("services:"), "\n") {
		if m := composeKey.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		if current != "" && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			services[current] += line + "\n"
		}
	}
	return xApp, services
}

// TestCompose_ContainersHardened_U: decision 0022 item 10 — the app (all three slots) and Redis run without
// capabilities, without gaining privileges, on a read-only root filesystem; the app has a /healthz healthcheck;
// Redis is pinned and its password is never on a command line.
func TestCompose_ContainersHardened_U(t *testing.T) {
	xApp, services := composeFile(t)
	require.ElementsMatch(t, []string{"redis", "app", "app_blue", "app_green"}, keys(services),
		"a new service is checked here too")

	hardened := []struct {
		name string
		re   string
	}{
		{name: "drops every capability", re: `(?m)^\s+cap_drop: \[ALL\]$`},
		{name: "has a read-only root filesystem", re: `(?m)^\s+read_only: true$`},
		{name: "can't gain privileges (no-new-privileges)", re: `(?m)^\s+security_opt: \["no-new-privileges:true"\]$`},
	}
	for _, h := range hardened {
		t.Run("the app's shared settings "+h.name, func(t *testing.T) {
			require.Regexp(t, h.re, xApp)
		})
		t.Run("redis "+h.name, func(t *testing.T) {
			require.Regexp(t, h.re, services["redis"])
		})
	}

	t.Run("app, app_blue and app_green take the shared settings and override none of the hardening", func(t *testing.T) {
		for _, name := range []string{"app", "app_blue", "app_green"} {
			require.Regexp(t, `(?m)^    <<: \*app$`, services[name], name)
			for _, key := range []string{"read_only", "cap_drop", "cap_add", "security_opt", "privileged", "user",
				"healthcheck", "tmpfs"} {
				require.NotRegexp(t, `(?m)^    `+key+`:`, services[name], "%s overrides %s", name, key)
			}
		}
	})
	t.Run("no service adds a capability back or runs privileged", func(t *testing.T) {
		for name, block := range services {
			require.NotRegexp(t, `(?m)^\s+(cap_add|privileged):`, block, name)
		}
		require.NotRegexp(t, `(?m)^\s+(cap_add|privileged):`, xApp)
	})
	t.Run("the app is healthchecked on its own /healthz, with a writable /tmp", func(t *testing.T) {
		require.Regexp(t, `(?m)^    test: \["CMD", "wget", "-q", "-O", "/dev/null", "http://127\.0\.0\.1:\$\{ADDRESS\}/healthz"\]$`, xApp)
		require.Regexp(t, `(?m)^  tmpfs:\n    - /tmp:size=\d+m$`, xApp)
	})
	t.Run("redis is pinned to a patch release and its digest, the same image the tests run", func(t *testing.T) {
		m := regexp.MustCompile(`(?m)^    image: (\S+)$`).FindStringSubmatch(services["redis"])
		require.NotNil(t, m)
		require.Regexp(t, `^redis:\d+\.\d+\.\d+-alpine@sha256:[0-9a-f]{64}$`, m[1])
		require.Equal(t, testhelper.RedisImage, m[1])
	})
	t.Run("redis runs as the image's redis user, with its config on a private tmpfs", func(t *testing.T) {
		require.Regexp(t, `(?m)^    user: "999:1000"$`, services["redis"])
		require.Regexp(t, `(?m)^      - /tmp:size=\d+m,mode=0700,uid=999,gid=1000$`, services["redis"])
	})
	t.Run("the redis password is never on a command line: no -a, no --requirepass, no interpolated value", func(t *testing.T) {
		redis := services["redis"]
		require.NotContains(t, redis, "--requirepass")
		require.NotRegexp(t, `redis-cli[^\n]* -a `, redis)
		require.NotRegexp(t, `(?m)^\s+(command|test|-).*\$\{REDIS_PASSWORD\}`, redis,
			"compose would put the value itself into the container's Cmd / healthcheck")
		require.Regexp(t, `(?m)^      REDIS_PASSWORD: \$\{REDIS_PASSWORD\}$`, redis)
		// One $ would be interpolated by compose itself: the value would land in the container's Cmd.
		require.Regexp(t, `(?m)^      - .*printf 'requirepass %s\\n' "\$\$REDIS_PASSWORD" > /tmp/redis\.conf`, redis)
		require.NotRegexp(t, `[^$]\$REDIS_PASSWORD`, redis, "every $REDIS_PASSWORD is escaped as $$REDIS_PASSWORD")
		require.Contains(t, redis, `REDISCLI_AUTH=\"$$REDIS_PASSWORD\" redis-cli ping`)
	})
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestCompose_AppRestartsAndStopsGracefully_U: decision 0022 item 11 — the app comes back on its own after a crash
// or a reboot, a stop on purpose leaves it down, and every stop gives it the same time as deploy.sh before SIGKILL.
func TestCompose_AppRestartsAndStopsGracefully_U(t *testing.T) {
	xApp, services := composeFile(t)
	raw, err := os.ReadFile(filepath.Join(utility.ProjectRoot(), "deploy.sh"))
	require.NoError(t, err)
	script := []byte(strings.ReplaceAll(string(raw), "\r\n", "\n")) // a Windows checkout may have CRLF
	timeout := regexp.MustCompile(`(?m)^TIMEOUT=(\d+)\s`).FindSubmatch(script)
	require.NotNil(t, timeout, "deploy.sh's TIMEOUT not found")

	testCases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{
			name: "the app restarts unless it was stopped on purpose (crash, OOM kill, host reboot)",
			check: func(t *testing.T) {
				require.Regexp(t, `(?m)^  restart: unless-stopped$`, xApp)
			},
		},
		{
			name: "every stop waits deploy.sh's TIMEOUT before SIGKILL (the app's drain, background work and exit)",
			check: func(t *testing.T) {
				require.Regexp(t, `(?m)^  stop_grace_period: `+string(timeout[1])+`s$`, xApp)
			},
		},
		{
			name: "no slot overrides the restart policy or the grace period",
			check: func(t *testing.T) {
				for _, name := range []string{"app", "app_blue", "app_green"} {
					require.Contains(t, services[name], "<<: *app", name)
					require.NotContains(t, services[name], "restart:", name)
					require.NotContains(t, services[name], "stop_grace_period:", name)
				}
			},
		},
		{
			name: "the recreate deploy stops the app (a kill would read as a crash to the restart policy)",
			check: func(t *testing.T) {
				require.Contains(t, string(script), `docker compose stop --timeout "$TIMEOUT" app`)
				require.NotContains(t, string(script), "docker kill")
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.check)
	}
}

// TestCompose_KeysMountedReadOnly_U: decisions 0022 item 7 and 0044 — the app reads the JWT pair and the folder of
// previous public keys read-only, every slot through the x-app anchor; nothing else under config/ is mounted.
func TestCompose_KeysMountedReadOnly_U(t *testing.T) {
	xApp, services := composeFile(t)
	const dir = "./internal/platform/config/"
	const target = "/app/internal/platform/config/"

	testCases := []struct {
		name  string
		mount string
	}{
		{name: "the private key is mounted read-only", mount: dir + "ec-private.pem:" + target + "ec-private.pem:ro"},
		{name: "the public key is mounted read-only", mount: dir + "ec-public.pem:" + target + "ec-public.pem:ro"},
		{name: "the previous public keys' folder is mounted read-only (decision 0044)", mount: dir + "previous-keys:" + target + "previous-keys:ro"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, xApp, "    - "+tc.mount+"\n")
		})
	}

	t.Run("exactly those three mounts, and no slot mounts anything of its own", func(t *testing.T) {
		require.Len(t, regexp.MustCompile(`(?m)^    - \./`).FindAllString(xApp, -1), 3)
		for _, name := range []string{"app", "app_blue", "app_green"} {
			require.NotContains(t, services[name], "volumes:", name)
		}
	})
}
