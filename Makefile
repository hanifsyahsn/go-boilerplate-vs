-include .env
# The database roles' settings and passwords (decisions 0025 and 0032): `make db_roles` and `make migrate_*` read
# .env.db, the app never does. DB_MIGRATE_SOURCE (the migrator) is what `make migrate_*` runs as.
-include .env.db
export

TEST ?= .*
PACKAGE ?= ./...
# Windows only: testcontainers' auto-detection there intermittently fails ("rootless Docker is not supported on
# Windows"). Elsewhere DOCKER_HOST stays as the environment has it (unset = the default socket); `export` above
# would otherwise send the npipe value to docker and the tests on Linux / macOS.
ifeq ($(OS),Windows_NT)
DOCKER_HOST ?= npipe:////./pipe/docker_engine
endif

# Tests (integration tests start Postgres through testcontainers; -short skips them)
test:
	go test -count=1 ./...

test_short:
	go test -count=1 -short ./...

test_only:
	go test -v -run ^$(TEST)$$ $(PACKAGE) -count=1

test_package:
	go test -v -count=1 $(PACKAGE)

test_coverage:
	go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...

coverage_report_view:
	go tool cover -html=coverage.out

# Race detector, always in Docker (decision 0017): -race needs cgo on amd64 / arm64, which a local Go may not
# have. Debian image (it has gcc) at go.mod's toolchain patch version, bumped with it and the Dockerfile; module
# and build caches in named volumes. Unit tests only (-short): the integration tests would need the Docker socket.
RACE_IMAGE ?= golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3
test_race:
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR):/src" -w /src \
		-v go_boilerplate_vs_gomod:/go/pkg/mod -v go_boilerplate_vs_gobuild:/root/.cache/go-build \
		-e GOFLAGS=-buildvcs=false $(RACE_IMAGE) go test -race -short -count=1 $(PACKAGE)

# Codegen
SOURCE ?= .
DESTINATION ?= .
PKG_NAME ?= .

# mockgen is go.uber.org/mock's, pinned as a tool in go.mod (decision 0043): `go tool` runs the version that matches the
# gomock library the tests import, never whatever mockgen is on PATH.
mock:
	go tool mockgen -source=$(SOURCE) -destination=$(DESTINATION) -package=$(PKG_NAME)

sqlc:
	sqlc generate

# Migrations
DIRE ?= internal/platform/db/migration
NAME ?= .
SEQ ?= .

migrate_create:
	migrate create -ext sql -dir $(DIRE) -seq $(NAME)

# .env and .env.db from the one template, .env.example (decision 0025): .env gets everything above the
# "# ==== .env.db ====" line, .env.db that line and everything below. An existing file is never overwritten.
env:
	@if [ -e .env ]; then echo ".env exists, left as it is"; else sed '/^# ==== .env.db ====/,$$d' .env.example > .env && echo "wrote .env"; fi
	@if [ -e .env.db ]; then echo ".env.db exists, left as it is"; else sed -n '/^# ==== .env.db ====/,$$p' .env.example > .env.db && echo "wrote .env.db"; fi

# The roles script on the shared Postgres (decision 0032; locally the container local_postgres, on a server
# DB_CONTAINER=<its container>): creates / updates the migrator, service and readonly roles, closes DB_ROLE_DATABASE
# to every other login and moves what the superuser owns there to the migrator. Safe to run again (decision 0025).
# The script goes in on standard input and its settings with --env-file, so neither is on a command line.
DB_CONTAINER ?= local_postgres
db_roles:
	docker exec -i --env-file .env.db $(DB_CONTAINER) sh < scripts/postgres/roles.sh

# $$: the shell reads the exported value, so make's echo of the command doesn't show the migrator's password.
migrate_up:
	migrate -path internal/platform/db/migration -database "$$DB_MIGRATE_SOURCE" -verbose up

migrate_up1:
	migrate -path internal/platform/db/migration -database "$$DB_MIGRATE_SOURCE" -verbose up 1

migrate_down:
	migrate -path internal/platform/db/migration -database "$$DB_MIGRATE_SOURCE" -verbose down

migrate_down1:
	migrate -path internal/platform/db/migration -database "$$DB_MIGRATE_SOURCE" -verbose down 1

migrate_dirty:
	migrate -path internal/platform/db/migration -database "$$DB_MIGRATE_SOURCE" force $(SEQ)

# Security scans (base security). When (decision 0002): before every production release, on the
# commit being released; on every push and weekly on master in CI (make ci_sec, decision 0037); after a dependency or
# toolchain bump. Outside CI, LOCAL ONLY: it runs only
# with the confirmation typed on the command line —
#     make sec SEC_PASSWORD=imsureitislocal
# A value from .env or the environment is refused (origin must be "command line"),
# so a .env copied to a server can't unlock it. ENVIRONMENT can't tell a laptop
# from the dev server (both are development), hence the typed phrase. It guards
# against running it by accident; it isn't a secret. A server gains nothing (same
# source) and would pay CPU, outbound calls and .env secrets exported to the tools.
# Every tool runs even when
# an earlier one fails, and the target fails at the end if any did. gosec skips
# generated code (sqlc). A false positive is silenced on its line with a reason:
# `// #nosec G101 -- why` (gosec), `// nosemgrep: <rule-id>` (semgrep).
# Tools: `make sec_install` (gosec, govulncheck, gitleaks — pinned), plus semgrep
# via `pipx install semgrep` (or `pip install --user semgrep`, then put its
# Scripts / bin folder on PATH). .semgrep/ holds our own rules.
# The fifth step scans the OS packages of the image we ship (decision 0002, amended 2026-12-23): it builds a
# throwaway image from the Dockerfile with a VERSION of its own (so the runtime stage's `apk upgrade` runs again, as
# a release build would), hands it to trivy as a tar (trivy never gets the Docker socket) and fails on a MEDIUM+
# finding. The Go code in the image is govulncheck's (it knows which code is reachable), so trivy looks at
# OS packages only. trivy runs from TRIVY_IMAGE, pinned by tag AND digest — its release images were once replaced
# by malicious ones — so nothing to install; its vulnerability database is cached in a named volume.
SEC_PASSWORD_EXPECTED := imsureitislocal

GOSEC_VERSION ?= v2.30.0
GOVULNCHECK_VERSION ?= v1.9.0
GITLEAKS_VERSION ?= v8.30.1
TRIVY_IMAGE ?= aquasec/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36
# The scan's image and ci_image's get a per-run suffix (the shell's pid): two CI builds on one Docker daemon must
# never remove or inspect each other's image.
SEC_SCAN_IMAGE := go_boilerplate_vs_api:sec-scan
SEC_SCAN_DIR := .sec-scan

# The guard alone, so its rule can be tested without running the scans (decision 0037's tests).
sec_guard:
	@if [ "$(origin SEC_PASSWORD)" != "command line" ] || [ "$(SEC_PASSWORD)" != "$(SEC_PASSWORD_EXPECTED)" ]; then \
		echo "make sec runs only on a developer's machine or in CI. Confirm by typing: make sec SEC_PASSWORD=<phrase from the Makefile>"; \
		echo "(a SEC_PASSWORD from .env or the environment doesn't count; CI runs make ci_sec). Not run."; \
		exit 1; \
	fi

sec: sec_guard
	@status=0; \
	echo "== gosec"; gosec -quiet -exclude-generated -severity medium ./... || status=1; \
	echo "== semgrep"; semgrep scan --config p/golang --config .semgrep/ --error --metrics=off || status=1; \
	echo "== govulncheck"; govulncheck ./... || status=1; \
	echo "== gitleaks"; gitleaks git -v --redact || status=1; \
	echo "== trivy (image OS packages)"; img=$(SEC_SCAN_IMAGE)-$$$$; \
	if docker build -q --build-arg VERSION=sec-scan-$$(date +%s) -t $$img . >/dev/null \
		&& mkdir -p $(SEC_SCAN_DIR) && docker save -o $(SEC_SCAN_DIR)/image.tar $$img; then \
		MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR)/$(SEC_SCAN_DIR):/scan:ro" \
			-v go_boilerplate_vs_trivy_cache:/root/.cache $(TRIVY_IMAGE) image --input /scan/image.tar \
			--scanners vuln --pkg-types os --severity MEDIUM,HIGH,CRITICAL --exit-code 1 --no-progress || status=1; \
	else echo "image build / save failed (is Docker running?)"; status=1; fi; \
	rm -rf $(SEC_SCAN_DIR); docker rmi -f $$img >/dev/null 2>&1; \
	if [ $$status -ne 0 ]; then echo "== sec: FAILED (see above)"; else echo "== sec: all clean"; fi; \
	exit $$status

sec_install:
	GOTOOLCHAIN=$$(go env GOVERSION) go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
	GOTOOLCHAIN=$$(go env GOVERSION) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	GOTOOLCHAIN=$$(go env GOVERSION) go install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)

# Lint (static analysis + formatting). Runs anywhere, no guard: no secrets, no outbound calls.
# staticcheck runs on its own (staticcheck.conf) and inside golangci-lint (.golangci.yml, same checks);
# both run even when the first fails, and the target fails at the end if either did. A finding is fixed,
# or a false positive silenced on its line with a reason: `//nolint:<linter> // why` (golangci-lint),
# `//lint:ignore <check> why` on the line before (staticcheck). `make fmt` applies gofmt + goimports.
# Tools: `make lint_install` (pinned; golangci-lint must be built with a Go >= go.mod's).
STATICCHECK_VERSION ?= v0.8.2
GOLANGCI_LINT_VERSION ?= v2.15.0

lint:
	@status=0; \
	echo "== staticcheck"; staticcheck ./... || status=1; \
	echo "== golangci-lint"; golangci-lint run ./... || status=1; \
	if [ $$status -ne 0 ]; then echo "== lint: FAILED (see above)"; else echo "== lint: all clean"; fi; \
	exit $$status

fmt:
	golangci-lint fmt ./...

# After coding — the standard, for humans and AI alike (decision 0014): gofmt, go vet, lint, go test, in that
# order. Every step runs; the target fails at the end if any did. `make check` runs the full test suite
# (Docker); `make check_short` only the unit tests, for quick iterations — `make check` before calling it done.
CHECK_TEST_FLAGS ?=

check:
	@status=0; \
	echo "== gofmt"; out=$$("$$(go env GOROOT)/bin/gofmt" -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "$$out"; echo "not gofmt-ed: run make fmt"; status=1; fi; \
	echo "== go vet"; go vet ./... || status=1; \
	echo "== lint"; "$(MAKE)" --no-print-directory lint || status=1; \
	echo "== go test $(CHECK_TEST_FLAGS)"; go test -count=1 $(CHECK_TEST_FLAGS) ./... || status=1; \
	if [ $$status -ne 0 ]; then echo "== check: FAILED (see above)"; else echo "== check: all clean"; fi; \
	exit $$status

check_short:
	@"$(MAKE)" --no-print-directory check CHECK_TEST_FLAGS=-short

# CI (decision 0037): what every pipeline runs — GitHub Actions (.github/workflows/ci.yml) and Jenkins (Jenkinsfile)
# call these targets and nothing else, so a laptop run predicts the pipeline. `make ci` runs every step even when one
# fails and fails at the end if any did. Typing `make ci` / `make ci_sec` is the deliberate act that unlocks
# make sec (decision 0002, amended 2026-12-29): ci_sec passes the phrase on its own command line; a SEC_PASSWORD from
# .env or the environment still doesn't count. Never run it on a server: it gains nothing there and exports .env to
# the tools. `make ci_tools` installs the pinned tools on a CI machine (semgrep through pipx).
SEMGREP_VERSION ?= 1.184.0
ACTIONLINT_IMAGE ?= rhysd/actionlint:1.7.12@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667
SHELLCHECK_IMAGE ?= koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d
CI_IMAGE := go_boilerplate_vs_api:ci
CI_STEPS := check test_race ci_sec ci_image ci_config

ci:
	@status=0; \
	for step in $(CI_STEPS); do \
		echo "== ci: $$step"; "$(MAKE)" --no-print-directory $$step || status=1; \
	done; \
	if [ $$status -ne 0 ]; then echo "== ci: FAILED (see above)"; else echo "== ci: all clean"; fi; \
	exit $$status

ci_sec:
	@"$(MAKE)" --no-print-directory sec SEC_PASSWORD=$(SEC_PASSWORD_EXPECTED)

# The release image builds from the Dockerfile and runs as the non-root user (decision 0022); removed afterwards.
ci_image:
	@status=0; img=$(CI_IMAGE)-$$$$; \
	if docker build -q --build-arg VERSION=ci -t $$img . >/dev/null; then \
		user=$$(docker image inspect -f '{{.Config.User}}' $$img); \
		if [ "$$user" = "10001:10001" ]; then echo "image builds, runs as $$user"; \
		else echo "the image runs as '$$user', not 10001:10001 (decision 0022)"; status=1; fi; \
		hardened="--read-only --tmpfs /tmp:size=64m --cap-drop ALL --security-opt no-new-privileges:true"; \
		if docker run --rm $$hardened --entrypoint sh $$img -c 'command -v wget' >/dev/null; then \
			echo "the healthcheck's wget is in the image"; \
		else echo "no wget in the image: compose's healthcheck can't run (decision 0022 item 10)"; status=1; fi; \
		out=$$(docker run --rm $$hardened $$img 2>&1); \
		if echo "$$out" | grep -q 'load config failed' && ! echo "$$out" | grep -qi 'read-only file system'; then \
			echo "the app starts as compose runs it (read-only, no capability) and stops at the missing config"; \
		else echo "the app didn't start as compose runs it: $$out"; status=1; fi; \
	else echo "image build failed (is Docker running?)"; status=1; fi; \
	docker rmi -f $$img >/dev/null 2>&1; \
	exit $$status

# actionlint on .github/workflows/ (the Jenkinsfile can only be checked by a Jenkins; a repo without workflows, only
# a Jenkinsfile, has nothing to lint), shellcheck on every tracked *.sh (decision 0037, amended 2026-12-31), then the
# observability stack's configs (obs_check).
ci_config:
	@status=0; \
	if [ -d .github/workflows ]; then \
		MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR):/repo:ro" -w /repo $(ACTIONLINT_IMAGE) -color || status=1; \
	else echo "no .github/workflows: nothing to lint"; fi; \
	echo "== shellcheck"; scripts=$$(git ls-files '*.sh' | wc -l); \
	if [ "$$scripts" -eq 0 ]; then echo "no *.sh: nothing to check"; \
	elif git ls-files -z '*.sh' | MSYS_NO_PATHCONV=1 xargs -0 docker run --rm -v "$(CURDIR):/repo:ro" -w /repo $(SHELLCHECK_IMAGE) -x; then \
		echo "shellcheck: $$scripts scripts clean"; \
	else echo "shellcheck: fix the finding, or silence it on the line before with # shellcheck disable=SCxxxx # why"; status=1; fi; \
	"$(MAKE)" --no-print-directory obs_check || status=1; \
	exit $$status

# The observability stack (deploy/observability, decision 0038 item 3), checked with the binaries of the images it
# runs (the same pins as its compose file): Prometheus' config and alert rules (promtool check), the rules' behaviour
# tests (promtool test rules), Loki's config (-verify-config), Alloy's config (validate + fmt --test), the compose
# file itself, Prometheus' login end to end (login_test.sh: Prometheus and Grafana run on a throwaway network,
# removed after), the socket proxy's allow list end to end (socket_proxy_test.sh: the proxy over the real Docker
# socket, read-only, then Loki + Alloy through it; removed after), Alertmanager's config (amtool check-config) and
# the alert delivery end to end (alert_delivery_test.sh: Alertmanager next to a stub of Telegram; removed after). Every check runs; fails at the end if any did. The Go side (dashboard and rules read only metrics the
# service serves) is a unit test in internal/platform/metrics.
OBS_DIR := deploy/observability
OBS_PROMETHEUS_IMAGE ?= prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
OBS_LOKI_IMAGE ?= grafana/loki:3.7.11@sha256:4c86f2ad5003304c8da84d29da2279b04eb999d716f8089c88e4fa4a44b0781e
OBS_ALLOY_IMAGE ?= grafana/alloy:v1.23.0@sha256:b209f37fad4426ba7ce4bc9911a5b4db3d369502543558845c7d3699fd48fb74
OBS_GRAFANA_IMAGE ?= grafana/grafana-oss:13.0.2@sha256:5dad0df181cb644a14e13617b913b261a54f7d4fd4510721dba420929f35bea2
OBS_SOCKET_PROXY_IMAGE ?= tecnativa/docker-socket-proxy:v0.5.0@sha256:1f5038b54f06c3e18422902cf00ba21803d1c97805aae032e5e6673d532d3459
OBS_ALERTMANAGER_IMAGE ?= prom/alertmanager:v0.35.1@sha256:4e3d029e69c7f61dd53a2b31a3dc427a2b81736cffca185c0854075e07969e36
OBS_NODE_EXPORTER_IMAGE ?= prom/node-exporter:v1.13.1@sha256:7296504d4ada44b7d7ab4431e27e9f9900d8488f8d55842f4b12ae2704e16dfe
OBS_POSTGRES_EXPORTER_IMAGE ?= prometheuscommunity/postgres-exporter:v0.21.1@sha256:3b8e05a84282cd1199ad2fb6c66f362738bf4c68c1547d8f4226a34a7dd6d8d7
# The shared Postgres exporters_test.sh runs postgres_monitor.sh on: the test Postgres' pin (testhelper.postgresImage).
OBS_POSTGRES_IMAGE ?= postgres:17.9-trixie@sha256:2a0d0fe14825b0939f78a8cad5cd4e6aa68bf94d0e5dd96e24b6d23af4315545

obs_check:
	@status=0; obs="$(CURDIR)/$(OBS_DIR)"; \
	run() { MSYS_NO_PATHCONV=1 docker run --rm "$$@"; }; \
	echo "== obs: prometheus config"; \
	run -v "$$obs/prometheus:/etc/prometheus:ro" --entrypoint promtool $(OBS_PROMETHEUS_IMAGE) \
		check config /etc/prometheus/prometheus.yml || status=1; \
	echo "== obs: alert rule tests"; \
	run -v "$$obs/prometheus:/etc/prometheus:ro" -w /etc/prometheus/tests --entrypoint promtool $(OBS_PROMETHEUS_IMAGE) \
		test rules app_test.yml host_test.yml || status=1; \
	echo "== obs: alertmanager config"; \
	run -v "$$obs/alertmanager:/etc/alertmanager:ro" --entrypoint amtool $(OBS_ALERTMANAGER_IMAGE) \
		check-config /etc/alertmanager/alertmanager.yml || status=1; \
	echo "== obs: loki config"; \
	run -v "$$obs/loki:/etc/loki:ro" $(OBS_LOKI_IMAGE) -config.file=/etc/loki/loki.yml -verify-config || status=1; \
	echo "== obs: alloy config"; \
	run -v "$$obs/alloy:/etc/alloy:ro" $(OBS_ALLOY_IMAGE) validate /etc/alloy/config.alloy || status=1; \
	run -v "$$obs/alloy:/etc/alloy:ro" $(OBS_ALLOY_IMAGE) fmt --test /etc/alloy/config.alloy \
		|| { echo "alloy/config.alloy isn't formatted: alloy fmt"; status=1; }; \
	echo "== obs: compose file"; \
	GRAFANA_ADMIN_PASSWORD=checked-only HOST_LABEL=checked-only docker compose -f $(OBS_DIR)/docker-compose.yml \
		--env-file $(OBS_DIR)/.env.example config -q || status=1; \
	pins=$$(grep -h "image: " $(OBS_DIR)/docker-compose.yml | grep -v "@sha256:"); \
	if [ -n "$$pins" ]; then echo "images not pinned by digest:"; echo "$$pins"; status=1; fi; \
	for img in $(OBS_PROMETHEUS_IMAGE) $(OBS_LOKI_IMAGE) $(OBS_ALLOY_IMAGE) $(OBS_GRAFANA_IMAGE) $(OBS_SOCKET_PROXY_IMAGE) \
		$(OBS_ALERTMANAGER_IMAGE) $(OBS_NODE_EXPORTER_IMAGE) $(OBS_POSTGRES_EXPORTER_IMAGE); do \
		grep -q "image: $$img$$" $(OBS_DIR)/docker-compose.yml || { echo "$$img differs from the compose file's pin"; status=1; }; \
	done; \
	echo "== obs: prometheus login"; \
	OBS_PROMETHEUS_IMAGE=$(OBS_PROMETHEUS_IMAGE) OBS_GRAFANA_IMAGE=$(OBS_GRAFANA_IMAGE) \
		bash $(OBS_DIR)/login_test.sh || status=1; \
	echo "== obs: socket proxy allow list"; \
	OBS_SOCKET_PROXY_IMAGE=$(OBS_SOCKET_PROXY_IMAGE) OBS_LOKI_IMAGE=$(OBS_LOKI_IMAGE) OBS_ALLOY_IMAGE=$(OBS_ALLOY_IMAGE) \
		bash $(OBS_DIR)/socket_proxy_test.sh || status=1; \
	echo "== obs: alert delivery"; \
	OBS_ALERTMANAGER_IMAGE=$(OBS_ALERTMANAGER_IMAGE) bash $(OBS_DIR)/alert_delivery_test.sh || status=1; \
	echo "== obs: exporters"; \
	OBS_NODE_EXPORTER_IMAGE=$(OBS_NODE_EXPORTER_IMAGE) OBS_POSTGRES_EXPORTER_IMAGE=$(OBS_POSTGRES_EXPORTER_IMAGE) \
		OBS_POSTGRES_IMAGE=$(OBS_POSTGRES_IMAGE) bash $(OBS_DIR)/exporters_test.sh || status=1; \
	if [ $$status -ne 0 ]; then echo "== obs_check: FAILED (see above)"; else echo "== obs_check: all clean"; fi; \
	exit $$status

# semgrep is reinstalled only when its version differs: a pipx --force under another build's running semgrep (two
# branches on one agent) would pull it away mid-scan.
ci_tools: lint_install sec_install
	@if [ "$$(semgrep --version 2>/dev/null)" = "$(SEMGREP_VERSION)" ]; then echo "semgrep $(SEMGREP_VERSION) already installed"; \
	else pipx install --force semgrep==$(SEMGREP_VERSION); fi

# `go install pkg@version` ignores this module's go.mod, so with an older Go on PATH (a CI agent) the tools would be
# built with it and refuse a newer go.mod. GOTOOLCHAIN=$(go env GOVERSION) builds them with go.mod's toolchain
# (`go env` run in the module switches to it under GOTOOLCHAIN=auto); check's gofmt is that toolchain's too.
lint_install:
	GOTOOLCHAIN=$$(go env GOVERSION) go install honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION)
	GOTOOLCHAIN=$$(go env GOVERSION) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

# Run
run:
	go run cmd/api/main.go

# EC keys for the JWTs (paths match EC_PRIVATE_KEY_PATH / EC_PUBLIC_KEY_PATH)
ec_private:
	openssl ecparam -name prime256v1 -genkey -noout -out internal/platform/config/ec-private.pem

ec_public:
	openssl ec -in internal/platform/config/ec-private.pem -pubout -out internal/platform/config/ec-public.pem

# A login-OTP test account (decision 0023): EMAIL under .test, NAME optional; type the password on the first line
# (or pipe it from a UTF-8 file). Prints the LOGIN_OTP_TEST_ACCOUNTS entry to add, then redeploy. Needs a checkout (Go)
# and the deployment's .env (it loads the full config, uses only the DB settings): the image doesn't carry it.
test_account:
	go run ./cmd/testaccount -email "$(EMAIL)" -name "$(or $(NAME),Test account)"

.PHONY: check check_short ci ci_sec ci_image ci_config obs_check ci_tools lint fmt lint_install sec sec_guard sec_install test test_short test_race test_only test_package test_coverage coverage_report_view mock sqlc migrate_create migrate_up migrate_up1 migrate_down migrate_down1 migrate_dirty db_roles env run ec_private ec_public test_account
