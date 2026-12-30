package deploy

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// docker runs the docker CLI and returns its combined output.
func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return string(out), err
}

// composeValue reads one line's value from a compose block: the first match of re's group 1.
func composeValue(t *testing.T, block, re string) string {
	t.Helper()
	m := regexp.MustCompile(re).FindStringSubmatch(block)
	require.NotNil(t, m, "no %s in the block", re)
	return m[1]
}

// TestCompose_RedisHardened_I runs docker-compose.yml's redis service as compose would (its image, user, tmpfs,
// command and healthcheck read from the file; read-only, no capability, no-new-privileges): it starts and stores
// data, answers only with the password, its healthcheck passes, and the password is in no process's command line
// nor in the container's Cmd.
func TestCompose_RedisHardened_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test (docker)")
	}
	_, services := composeFile(t)
	redis := services["redis"]
	image := composeValue(t, redis, `(?m)^    image: (\S+)$`)
	user := composeValue(t, redis, `(?m)^    user: "([^"]+)"$`)
	tmpfs := composeValue(t, redis, `(?m)^    tmpfs:\n      - (\S+)$`)
	// The shell command: compose turns $$ into $.
	command := strings.ReplaceAll(composeValue(t, redis, `(?m)^      - -c\n      - (.+)$`), "$$", "$")
	health := composeValue(t, redis, `(?m)^      test: \["CMD-SHELL", "(.+)"\]$`)
	health = strings.ReplaceAll(strings.ReplaceAll(health, `\"`, `"`), "$$", "$")

	const password = "s3cretRedisPassword42"
	name := fmt.Sprintf("compose_redis_test_%d", os.Getpid())
	out, err := docker("run", "-d", "--name", name, "--user", user, "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges:true", "--tmpfs", tmpfs, "-e", "REDIS_PASSWORD="+password,
		image, "sh", "-c", command)
	require.NoError(t, err, out)
	defer func() { _, _ = docker("rm", "-f", "-v", name) }()

	ready := false
	for range 30 {
		logs, _ := docker("logs", name)
		if strings.Contains(logs, "Ready to accept connections") {
			ready = true
			break
		}
		time.Sleep(time.Second)
	}
	logs, _ := docker("logs", name)
	require.True(t, ready, "redis didn't start: %s", logs)
	require.NotContains(t, strings.ToLower(logs), "read-only file system")
	require.NotContains(t, logs, password)

	testCases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{name: "the compose healthcheck passes", check: func(t *testing.T) {
			out, err := docker("exec", name, "sh", "-c", health)
			require.NoError(t, err, out)
		}},
		{name: "the healthcheck fails with a wrong password (it really checks)", check: func(t *testing.T) {
			wrong := strings.ReplaceAll(health, "$REDIS_PASSWORD", "wrong")
			_, err := docker("exec", name, "sh", "-c", wrong)
			require.Error(t, err)
		}},
		{name: "without the password redis refuses", check: func(t *testing.T) {
			out, _ := docker("exec", name, "redis-cli", "ping")
			require.Contains(t, out, "NOAUTH")
		}},
		{name: "with the password it stores data (/data is writable by its user)", check: func(t *testing.T) {
			out, err := docker("exec", "-e", "REDISCLI_AUTH="+password, name, "redis-cli", "set", "k", "v")
			require.NoError(t, err, out)
			require.Contains(t, out, "OK")
		}},
		{name: "no process inside has the password on its command line", check: func(t *testing.T) {
			out, err := docker("exec", name, "ps", "-o", "args")
			require.NoError(t, err, out)
			require.Contains(t, out, "redis-server")
			require.NotContains(t, out, password)
		}},
		{name: "the container's Cmd doesn't hold the password", check: func(t *testing.T) {
			out, err := docker("inspect", "-f", "{{json .Config.Cmd}}", name)
			require.NoError(t, err, out)
			require.NotContains(t, out, password)
		}},
		{name: "it runs with no capability, read-only, as 999", check: func(t *testing.T) {
			out, err := docker("inspect", "-f", "{{.HostConfig.ReadonlyRootfs}} {{json .HostConfig.CapDrop}} {{.Config.User}}", name)
			require.NoError(t, err, out)
			require.Equal(t, `true ["ALL"] 999:1000`, strings.TrimSpace(out))
			status, err := docker("exec", name, "grep", "CapEff", "/proc/1/status")
			require.NoError(t, err, status)
			require.Contains(t, status, "0000000000000000")
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.check)
	}
}
