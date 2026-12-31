// Package deploy holds the tests of the repo's deploy.sh and build.sh (decisions 0022, 0035). The scripts run in
// a Debian container with stub docker / curl / sudo / sleep on PATH (testdata/stubs) that log every call and keep
// the containers as files, so each case asserts what the script did to Docker, nginx and the upstream file.
package deploy

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
)

const (
	appContainer   = "go_boilerplate_vs_api"
	blueContainer  = "go_boilerplate_vs_api_blue"
	greenContainer = "go_boilerplate_vs_api_green"
	newVersion     = "1.4.0"
	oldVersion     = "1.3.0"
)

func startScripts(t *testing.T) *testhelper.Shell {
	t.Helper()
	root := utility.ProjectRoot()
	files := []testcontainers.ContainerFile{
		{HostFilePath: filepath.Join(root, "deploy.sh"), ContainerFilePath: "/src/deploy.sh", FileMode: 0o755},
		{HostFilePath: filepath.Join(root, "build.sh"), ContainerFilePath: "/src/build.sh", FileMode: 0o755},
	}
	for _, stub := range []string{"docker", "curl", "sudo", "sleep"} {
		files = append(files, testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(root, "internal", "platform", "deploy", "testdata", "stubs", stub+".sh"),
			ContainerFilePath: "/stubs/" + stub,
			FileMode:          0o755,
		})
	}
	return testhelper.StartShell(t, files...)
}

// run is one deploy.sh / build.sh run in a fresh folder: a .env for blue-green (8080 app, 8081 blue, 8082 green),
// VERSION newVersion, the image built, then the case's setup lines (helpers: live / stopped / upstream, first ARGS =
// an earlier ./deploy.sh run whose calls are then cleared; $S the stub state). It returns the exit code, the output,
// the stubs' call log, the upstream file and the containers (existing, running or not) afterwards.
func run(t *testing.T, sh *testhelper.Shell, env, setup, command string, tty bool) (int, string, string, string, []string) {
	t.Helper()
	if tty {
		command = fmt.Sprintf("script -qec %q /dev/null", command)
	}
	script := `set -e
W=$(mktemp -d)
S=$W/state
mkdir -p "$S"/exists "$S"/running "$S"/restarting "$S"/healthy "$S"/broken "$S"/inuse
cp /src/deploy.sh /src/build.sh "$W"/
echo ` + newVersion + ` >"$W"/VERSION
cat >"$W"/.env <<EOF
ENVIRONMENT=production
DEPLOY_STRATEGY=bluegreen
LOCAL_ADDRESS=8080
LOCAL_ADDRESS_BLUE=8081
LOCAL_ADDRESS_GREEN=8082
NGINX_UPSTREAM_FILE=$W/upstream.conf
DEPLOY_DRAIN_SECONDS=35
EOF
printf '%s\n' "8080 app" "8081 app_blue" "8082 app_green" >"$S"/ports
touch "$S"/image "$S"/calls
# live SERVICE CONTAINER VERSION: running and healthy; stopped SERVICE CONTAINER VERSION: exists, not running.
live() { touch "$S/exists/$2" "$S/running/$2"; echo "$3" >"$S/healthy/$1"; }
stopped() { touch "$S/exists/$2"; echo "$3" >"$S/healthy/$1"; }
# looping CONTAINER: crash-looping under the restart policy (Docker's status "restarting", not "running").
looping() { touch "$S/exists/$1" "$S/restarting/$1"; }
upstream() { printf 'server 127.0.0.1:%s;\n' "$1" >"$W"/upstream.conf; }
upstream 8080
cat >>"$W"/.env <<'EOF'
` + env + `
EOF
first() { (cd "$W" && PATH=/stubs:$PATH STATE=$S UPSTREAM=$W/upstream.conf ./deploy.sh "$@" >"$S"/first 2>&1 </dev/null) || true; : >"$S"/calls; }
` + setup + `
cd "$W"
set +e
export PATH=/stubs:$PATH STATE=$S UPSTREAM=$W/upstream.conf
` + command + ` >"$S"/out 2>&1 </dev/null
echo "exit=$?"
echo "---out"; cat "$S"/out
echo "---calls"; cat "$S"/calls
echo "---upstream"; cat "$W"/upstream.conf 2>/dev/null || true
echo "---containers"; ls "$S"/exists
`
	code, out := sh.Run(t, script)
	require.Equal(t, 0, code, out)
	head, rest, ok := strings.Cut(out, "---out\n")
	require.True(t, ok, out)
	output, rest, ok := strings.Cut(rest, "---calls\n")
	require.True(t, ok, out)
	calls, rest, ok := strings.Cut(rest, "---upstream\n")
	require.True(t, ok, out)
	upstream, containers, ok := strings.Cut(rest, "---containers\n")
	require.True(t, ok, out)
	var exit int
	_, err := fmt.Sscanf(strings.TrimSpace(head[strings.LastIndex(head, "exit="):]), "exit=%d", &exit)
	require.NoError(t, err, out)
	return exit, output, calls, strings.TrimSpace(upstream), strings.Fields(containers)
}

// requireInOrder: each call is in the log (as a substring of a line), each after the one before.
func requireInOrder(t *testing.T, calls string, want []string) {
	t.Helper()
	lines := strings.Split(calls, "\n")
	at := 0
	for _, w := range want {
		found := false
		for at < len(lines) {
			line := lines[at]
			at++
			if strings.Contains(line, w) {
				found = true
				break
			}
		}
		require.True(t, found, "call %q not found (in order) in:\n%s", w, calls)
	}
}

func TestDeployScript_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test (Docker): skipped with -short")
	}
	sh := startScripts(t)

	const (
		upBlue    = "docker compose --profile bluegreen up -d --force-recreate --no-build app_blue"
		upGreen   = "docker compose --profile bluegreen up -d --force-recreate --no-build app_green"
		checkBlue = "curl -fsS --max-time 2 http://127.0.0.1:8081/healthz"
		checkApp  = "curl -fsS --max-time 2 http://127.0.0.1:8080/healthz"
		drain     = "sleep 35"
		reload    = "sudo -n nginx -s reload"
		rmGreen   = "docker compose --profile bluegreen rm -f app_green"
		rmApp     = "docker compose --profile bluegreen rm -f app"
	)
	testCases := []struct {
		name         string
		env          string
		setup        string
		args         string
		tty          bool
		wantExit     int
		wantOut      string
		wantCalls    []string // in this order
		notCalls     []string // nowhere in the log
		wantUpstream string
		wantGone     []string // containers that must not exist afterwards
		wantKept     []string // containers that must still exist afterwards
	}{
		{
			name:  "recreate (the default) is the stop-start swap: a stop (SIGTERM, 55 s), so the restart policy leaves it down, then start app",
			env:   "DEPLOY_STRATEGY=recreate",
			setup: `live app ` + appContainer + ` ` + oldVersion,
			wantCalls: []string{
				"docker image inspect go_boilerplate_vs_api:" + newVersion,
				"docker compose stop --timeout 55 app",
				"docker compose up -d app",
				checkApp,
				"docker exec " + appContainer + " id -u",
			},
			notCalls:     []string{"--profile bluegreen", "sudo", "docker kill"},
			wantOut:      "healthy on 127.0.0.1:8080 (uid 10001)",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:  "recreate waits for the new app to come up: a few failed checks, then healthy, is a success",
			env:   "DEPLOY_STRATEGY=recreate",
			setup: `live app ` + appContainer + ` ` + oldVersion + `; echo 2 >"$S"/slow_start_app`,
			wantCalls: []string{
				"docker compose up -d app",
				checkApp,
				"sleep 1",
				checkApp,
			},
			wantOut:      "healthy on 127.0.0.1:8080",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:     "recreate fails when the new app never gets healthy: its logs and the rollback steps are shown",
			env:      "DEPLOY_STRATEGY=recreate",
			setup:    `live app ` + appContainer + ` ` + oldVersion + `; touch "$S"/broken/app`,
			wantExit: 1,
			wantCalls: []string{
				"docker compose up -d app",
				checkApp,
				"docker logs --tail 30 " + appContainer,
			},
			notCalls:     []string{"docker exec", "docker compose rm"},
			wantOut:      "put the previous version in VERSION and ./deploy.sh",
			wantUpstream: "server 127.0.0.1:8080;",
			wantKept:     []string{appContainer},
		},
		{
			name:     "recreate fails when the new app answers with another version (the old image), not only when it is down",
			env:      "DEPLOY_STRATEGY=recreate",
			setup:    `live app ` + appContainer + ` ` + oldVersion + `; echo ` + oldVersion + ` >"$S"/starts_version`,
			wantExit: 1,
			wantCalls: []string{
				"docker compose up -d app",
				checkApp,
			},
			wantOut:      "a log line of " + appContainer,
			notCalls:     []string{"docker exec", "docker compose rm"},
			wantUpstream: "server 127.0.0.1:8080;",
			wantKept:     []string{appContainer},
		},
		{
			name:         "recreate with no valid LOCAL_ADDRESS stops nothing",
			env:          "DEPLOY_STRATEGY=recreate\nLOCAL_ADDRESS=",
			setup:        `live app ` + appContainer + ` ` + oldVersion,
			wantExit:     1,
			notCalls:     []string{"docker compose"},
			wantOut:      "LOCAL_ADDRESS must be a port",
			wantUpstream: "server 127.0.0.1:8080;",
			wantKept:     []string{appContainer},
		},
		{
			name:  "recreate stops an app that is crash-looping (restarting), or the restart policy would bring it back next to the new one",
			env:   "DEPLOY_STRATEGY=recreate",
			setup: `looping ` + appContainer,
			wantCalls: []string{
				"docker compose stop --timeout 55 app",
				"docker compose up -d app",
			},
			notCalls:     []string{"--profile bluegreen"},
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:  "recreate with only a slot running (its name holds the app's) doesn't count it as the app",
			env:   "DEPLOY_STRATEGY=recreate",
			setup: `touch "$S"/running/` + blueContainer,
			wantCalls: []string{
				"docker compose up -d app",
			},
			notCalls:     []string{"docker kill", "compose stop"},
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:  "the first blue-green deploy starts blue next to the stop-start app, switches nginx, drains, stops app",
			setup: `live app ` + appContainer + ` ` + oldVersion,
			wantCalls: []string{
				"sudo -n nginx -t",
				upBlue,
				checkBlue,
				"sudo -n nginx -t",
				reload,
				"nginx reloaded with: server 127.0.0.1:8081;",
				drain,
				"docker compose --profile bluegreen stop --timeout 55 app",
				"docker exec " + blueContainer + " id -u",
			},
			notCalls:     []string{"docker rm ", "docker kill", "app_green", "rm -f app"},
			wantOut:      blueContainer + " is live on 127.0.0.1:8081 (version " + newVersion + ", uid 10001)",
			wantUpstream: "server 127.0.0.1:8081;",
			wantKept:     []string{appContainer, blueContainer},
		},
		{
			name:  "with blue live the next deploy goes to green and stops blue, kept for a rollback",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081`,
			wantCalls: []string{
				upGreen,
				"curl -fsS --max-time 2 http://127.0.0.1:8082/healthz",
				reload,
				"nginx reloaded with: server 127.0.0.1:8082;",
				drain,
				"docker compose --profile bluegreen stop --timeout 55 app_blue",
			},
			notCalls:     []string{"docker rm ", upBlue},
			wantUpstream: "server 127.0.0.1:8082;",
		},
		{
			name:  "with green live the next deploy goes to blue",
			setup: `live app_green ` + greenContainer + ` ` + oldVersion + `; stopped app_blue ` + blueContainer + ` 1.2.0; upstream 8082`,
			wantCalls: []string{
				upBlue,
				"nginx reloaded with: server 127.0.0.1:8081;",
				"docker compose --profile bluegreen stop --timeout 55 app_green",
			},
			wantUpstream: "server 127.0.0.1:8081;",
		},
		{
			name: "the second blue-green deploy removes the stop-start app: two releases back, never a rollback",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; stopped app ` + appContainer + ` 1.2.0; ` +
				`upstream 8081`,
			wantCalls: []string{
				upGreen,
				"nginx reloaded with: server 127.0.0.1:8082;",
				"docker compose --profile bluegreen stop --timeout 55 app_blue",
				rmApp,
			},
			notCalls:     []string{"rm -f app_blue"},
			wantOut:      "Removed " + appContainer + ": two releases back",
			wantUpstream: "server 127.0.0.1:8082;",
			wantGone:     []string{appContainer},
			wantKept:     []string{blueContainer, greenContainer},
		},
		{
			name: "a stop-start app still running next to a live slot (started by hand) is left alone",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; live app ` + appContainer + ` 1.2.0; ` +
				`upstream 8081`,
			wantCalls: []string{
				upGreen,
				"nginx reloaded with: server 127.0.0.1:8082;",
			},
			notCalls:     []string{rmApp, "stop --timeout 55 app\n"},
			wantUpstream: "server 127.0.0.1:8082;",
			wantKept:     []string{appContainer},
		},
		{
			name: "after a failed deploy a rollback never starts the rejected release: nothing to roll back to",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; stopped app_green ` + greenContainer +
				` 1.2.0; upstream 8081; echo 1.3.9 >"$S"/starts_version; first; rm "$S"/starts_version`,
			args:         "rollback",
			wantExit:     1,
			notCalls:     []string{"start app_green", "sudo", "curl"},
			wantOut:      "nothing to roll back to: no " + appContainer,
			wantUpstream: "server 127.0.0.1:8081;",
		},
		{
			name: "after a failed second deploy a rollback goes back to the stop-start app, the release before blue",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; stopped app ` + appContainer +
				` 1.2.0; upstream 8081; touch "$S"/broken/app_green; first; rm "$S"/broken/app_green`,
			args: "rollback",
			wantCalls: []string{
				"docker compose --profile bluegreen start app",
				"nginx reloaded with: server 127.0.0.1:8080;",
				"docker compose --profile bluegreen stop --timeout 55 app_blue",
			},
			notCalls:     []string{"app_green"},
			wantOut:      appContainer + " is live on 127.0.0.1:8080 (version 1.2.0, uid 10001)",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:  "a live slot that isn't running (a new server) gets no drain and no stop",
			setup: `upstream 8080`,
			wantCalls: []string{
				upBlue,
				"nginx reloaded with: server 127.0.0.1:8081;",
			},
			notCalls:     []string{drain, "stop --timeout"},
			wantUpstream: "server 127.0.0.1:8081;",
		},
		{
			name:     "a new slot that never reports up is stopped again; nginx and the live slot untouched",
			setup:    `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; touch "$S"/broken/app_green`,
			wantExit: 1,
			wantCalls: []string{
				upGreen,
				"curl -fsS --max-time 2 http://127.0.0.1:8082/healthz",
				"sleep 1",
				"docker logs --tail 30 " + greenContainer,
				"docker compose --profile bluegreen stop --timeout 55 app_green",
				rmGreen,
			},
			notCalls:     []string{reload, "stop --timeout 55 app_blue", drain},
			wantOut:      greenContainer + " stopped and removed (it never served); " + blueContainer + " still serves, nginx unchanged",
			wantUpstream: "server 127.0.0.1:8081;",
			wantGone:     []string{greenContainer},
			wantKept:     []string{blueContainer},
		},
		{
			name:     "a new slot that docker fails to start (a port taken) is stopped again; nginx untouched",
			setup:    `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; touch "$S"/up_fails`,
			wantExit: 1,
			wantCalls: []string{
				upGreen,
				"docker compose --profile bluegreen stop --timeout 55 app_green",
				rmGreen,
			},
			notCalls:     []string{reload, "curl", "stop --timeout 55 app_blue"},
			wantOut:      greenContainer + " stopped and removed (it never served); " + blueContainer + " still serves, nginx unchanged",
			wantUpstream: "server 127.0.0.1:8081;",
			wantGone:     []string{greenContainer},
			wantKept:     []string{blueContainer},
		},
		{
			name:     "a new slot that reports another version (it ran another image) never gets traffic",
			setup:    `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; echo 1.3.9 >"$S"/starts_version`,
			wantExit: 1,
			wantCalls: []string{
				upGreen,
				"docker compose --profile bluegreen stop --timeout 55 app_green",
				rmGreen,
			},
			notCalls:     []string{reload},
			wantOut:      "did not report " + newVersion,
			wantUpstream: "server 127.0.0.1:8081;",
			wantGone:     []string{greenContainer},
		},
		{
			name:     "nginx -t refusing the new upstream puts the old file back and stops the new slot",
			setup:    `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; echo 8082 >"$S"/nginx_rejects`,
			wantExit: 1,
			wantCalls: []string{
				upGreen,
				"sudo -n nginx -t",
				"docker compose --profile bluegreen stop --timeout 55 app_green",
				rmGreen,
			},
			notCalls:     []string{reload, "stop --timeout 55 app_blue"},
			wantOut:      "nginx -t failed with the new upstream",
			wantUpstream: "server 127.0.0.1:8081;",
			wantGone:     []string{greenContainer},
		},
		{
			name:     "sudo that needs a password, with no terminal (a CI runner), stops before anything changes",
			setup:    `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; touch "$S"/sudo_password`,
			wantExit: 1,
			wantCalls: []string{
				"sudo -n nginx -t",
			},
			notCalls:     []string{"docker compose", "sudo -v"},
			wantOut:      "NOPASSWD:",
			wantUpstream: "server 127.0.0.1:8081;",
		},
		{
			name:  "sudo that needs a password at a terminal asks once at the start, then runs through",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; upstream 8081; touch "$S"/sudo_password`,
			tty:   true,
			wantCalls: []string{
				"sudo -n nginx -t",
				"sudo -v",
				"sudo -n nginx -t",
				upGreen,
				reload,
			},
			wantUpstream: "server 127.0.0.1:8082;",
		},
		{
			name: "rollback from green starts blue again, switches back, drains, stops green",
			setup: `live app_green ` + greenContainer + ` ` + newVersion + `; stopped app_blue ` + blueContainer + ` ` +
				oldVersion + `; upstream 8082`,
			args: "rollback",
			wantCalls: []string{
				"docker compose --profile bluegreen start app_blue",
				checkBlue,
				"nginx reloaded with: server 127.0.0.1:8081;",
				drain,
				"docker compose --profile bluegreen stop --timeout 55 app_green",
			},
			notCalls:     []string{"up -d", "docker image inspect"},
			wantOut:      blueContainer + " is live on 127.0.0.1:8081 (version " + oldVersion + ", uid 10001)",
			wantUpstream: "server 127.0.0.1:8081;",
			wantKept:     []string{blueContainer, greenContainer},
		},
		{
			name: "rollback away from a crash-looping green stops it at once, with no drain (it serves nothing), so it stays down",
			setup: `looping ` + greenContainer + `; echo ` + newVersion + ` >"$S"/healthy/app_green; stopped app_blue ` +
				blueContainer + ` ` + oldVersion + `; upstream 8082`,
			args: "rollback",
			wantCalls: []string{
				"docker compose --profile bluegreen start app_blue",
				"nginx reloaded with: server 127.0.0.1:8081;",
				"docker compose --profile bluegreen stop --timeout 55 app_green",
			},
			notCalls:     []string{drain},
			wantUpstream: "server 127.0.0.1:8081;",
			wantKept:     []string{blueContainer, greenContainer},
		},
		{
			name:  "a crash-looping stop-start app next to the slots is not counted as stopped: not removed",
			setup: `live app_blue ` + blueContainer + ` ` + oldVersion + `; looping ` + appContainer + `; upstream 8081`,
			wantCalls: []string{
				upGreen,
				"nginx reloaded with: server 127.0.0.1:8082;",
			},
			notCalls:     []string{rmApp},
			wantUpstream: "server 127.0.0.1:8082;",
			wantKept:     []string{appContainer},
		},
		{
			name:  "rollback after the first blue-green deploy goes back to the stop-start app",
			setup: `live app_blue ` + blueContainer + ` ` + newVersion + `; stopped app ` + appContainer + ` ` + oldVersion + `; upstream 8081`,
			args:  "rollback",
			wantCalls: []string{
				"docker compose --profile bluegreen start app",
				"nginx reloaded with: server 127.0.0.1:8080;",
				"docker compose --profile bluegreen stop --timeout 55 app_blue",
			},
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name: "rollback from green with no blue is refused: the stop-start app is older than the release before",
			setup: `live app_green ` + greenContainer + ` ` + newVersion + `; stopped app ` + appContainer + ` ` +
				oldVersion + `; upstream 8082`,
			args:         "rollback",
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo", "curl"},
			wantOut:      "nothing to roll back to: no " + blueContainer,
			wantUpstream: "server 127.0.0.1:8082;",
		},
		{
			name:         "rollback with the stop-start app live has nothing to go back to",
			setup:        `live app ` + appContainer + ` ` + oldVersion,
			args:         "rollback",
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "nothing to roll back to",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "rollback with recreate is refused",
			env:          "DEPLOY_STRATEGY=recreate",
			args:         "rollback",
			wantExit:     1,
			notCalls:     []string{"docker"},
			wantOut:      "rollback needs DEPLOY_STRATEGY=bluegreen",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "an upstream file naming a port of no slot stops before anything changes",
			setup:        `upstream 9999`,
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "names port 9999",
			wantUpstream: "server 127.0.0.1:9999;",
		},
		{
			name:     "a missing upstream file stops before anything changes",
			setup:    `rm "$W"/upstream.conf`,
			wantExit: 1,
			notCalls: []string{"docker compose", "sudo"},
			wantOut:  "doesn't exist: create it once with the live port",
		},
		{
			name:         "blue and green on one port is refused",
			env:          "LOCAL_ADDRESS_GREEN=8081",
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "LOCAL_ADDRESS_BLUE and LOCAL_ADDRESS_GREEN must differ",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "the stop-start app on a slot's port is refused: the upstream port would name the wrong container",
			env:          "LOCAL_ADDRESS=8081",
			setup:        `live app ` + appContainer + ` ` + oldVersion + `; upstream 8081`,
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "LOCAL_ADDRESS must differ from LOCAL_ADDRESS_BLUE and LOCAL_ADDRESS_GREEN",
			wantUpstream: "server 127.0.0.1:8081;",
		},
		{
			name:         "a stop-start app port that isn't a port is refused",
			env:          "LOCAL_ADDRESS=",
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "LOCAL_ADDRESS must be a port",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "a drain that isn't a whole number is refused",
			env:          "DEPLOY_DRAIN_SECONDS=35s",
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "DEPLOY_DRAIN_SECONDS must be a whole number",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "an unknown strategy is refused",
			env:          "DEPLOY_STRATEGY=rolling",
			wantExit:     1,
			notCalls:     []string{"docker"},
			wantOut:      "DEPLOY_STRATEGY must be recreate or bluegreen",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:         "an image build.sh didn't make is refused",
			setup:        `rm "$S"/image`,
			wantExit:     1,
			notCalls:     []string{"docker compose", "sudo"},
			wantOut:      "Image go_boilerplate_vs_api:" + newVersion + " not found",
			wantUpstream: "server 127.0.0.1:8080;",
		},
		{
			name:  "the environment wins over .env (a CI runner), and the drain follows its setting",
			env:   "DEPLOY_STRATEGY=recreate",
			setup: `export DEPLOY_STRATEGY=bluegreen DEPLOY_DRAIN_SECONDS=5; live app ` + appContainer + ` ` + oldVersion,
			wantCalls: []string{
				upBlue,
				"sleep 5",
				"docker compose --profile bluegreen stop --timeout 55 app",
			},
			wantUpstream: "server 127.0.0.1:8081;",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			exit, out, calls, upstream, containers := run(t, sh, tc.env, tc.setup, strings.TrimSpace("./deploy.sh "+tc.args), tc.tty)
			require.Equal(t, tc.wantExit, exit, "output:\n%s\ncalls:\n%s", out, calls)
			requireInOrder(t, calls, tc.wantCalls)
			for _, n := range tc.notCalls {
				require.NotContains(t, calls, n)
			}
			if tc.wantOut != "" {
				require.Contains(t, out, tc.wantOut)
			}
			require.Equal(t, tc.wantUpstream, upstream)
			for _, c := range tc.wantGone {
				require.NotContains(t, containers, c, "container %s still exists", c)
			}
			for _, c := range tc.wantKept {
				require.Contains(t, containers, c, "container %s is gone", c)
			}
		})
	}
}

func TestBuildScript_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test (Docker): skipped with -short")
	}
	sh := startScripts(t)

	testCases := []struct {
		name      string
		setup     string
		wantCalls []string
		wantOut   []string
	}{
		{
			name:      "dangling images are removed one by one",
			setup:     `printf '%s\n' aaa bbb >"$S"/dangling`,
			wantCalls: []string{"docker compose build app", "docker rmi aaa", "docker rmi bbb"},
			wantOut:   []string{"Removed aaa", "Removed bbb", "Build complete"},
		},
		{
			name:      "an image a stopped blue-green slot still uses is kept and the build still succeeds",
			setup:     `printf '%s\n' aaa bbb >"$S"/dangling; touch "$S"/inuse/aaa`,
			wantCalls: []string{"docker compose build app", "docker rmi aaa", "docker rmi bbb"},
			wantOut:   []string{"Kept aaa: a container still uses it", "Removed bbb", "Build complete"},
		},
		{
			name:      "no dangling image",
			wantCalls: []string{"docker compose build app"},
			wantOut:   []string{"No dangling images to clean up", "Build complete"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			exit, out, calls, _, _ := run(t, sh, "", tc.setup, "./build.sh", false)
			require.Equal(t, 0, exit, "output:\n%s\ncalls:\n%s", out, calls)
			requireInOrder(t, calls, tc.wantCalls)
			for _, w := range tc.wantOut {
				require.Contains(t, out, w)
			}
		})
	}
}

// TestScripts_MissingVersion_I: with no VERSION file, build.sh and deploy.sh stop at once, before any docker call —
// an `export X=$(cat VERSION)` would hide the failed read from set -e and go on with an empty version (the
// shellcheck SC2155 fix).
func TestScripts_MissingVersion_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test (Docker): skipped with -short")
	}
	sh := startScripts(t)
	for _, script := range []string{"./build.sh", "./deploy.sh"} {
		t.Run(script+" without a VERSION file fails before building or starting anything", func(t *testing.T) {
			exit, out, calls, _, _ := run(t, sh, "", `rm "$W"/VERSION`, script, false)
			require.NotEqual(t, 0, exit, "output:\n%s", out)
			require.Contains(t, out, "VERSION")
			require.Empty(t, strings.TrimSpace(calls), "no docker / curl call")
		})
	}
}
