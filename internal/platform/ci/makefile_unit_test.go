// Package ci holds the tests of the CI entry points in the Makefile (decision 0037). It has no code of its own.
package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const secPhrase = "imsureitislocal" // the Makefile's SEC_PASSWORD_EXPECTED, as CLAUDE.md quotes it

// runMake runs make in the repository root with a clean environment: no SEC_PASSWORD, and none of the parent make's
// flags (go test may run under `make check`).
func runMake(t *testing.T, env []string, args ...string) (int, string) {
	t.Helper()
	_, err := exec.LookPath("make")
	require.NoError(t, err, "make is needed to build this repository")
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)

	cmd := exec.Command("make", append([]string{"--no-print-directory"}, args...)...)
	cmd.Dir = root
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "SEC_PASSWORD", "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES":
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr, string(out))
		return exitErr.ExitCode(), string(out)
	}
	return 0, string(out)
}

func TestMakefile_SecGuard_U(t *testing.T) {
	asFile := filepath.Join(t.TempDir(), "env.mk")
	require.NoError(t, os.WriteFile(asFile, []byte("SEC_PASSWORD := "+secPhrase+"\n"), 0o600))

	testCases := []struct {
		name     string
		env      []string
		args     []string
		wantPass bool
		wantOut  []string
		notOut   []string
	}{
		{
			name:     "the phrase typed on the command line unlocks the scan",
			args:     []string{"sec_guard", "SEC_PASSWORD=" + secPhrase},
			wantPass: true,
			notOut:   []string{"Not run."},
		},
		{
			name:    "the phrase from the environment doesn't count (a server's environment)",
			env:     []string{"SEC_PASSWORD=" + secPhrase},
			args:    []string{"sec_guard"},
			wantOut: []string{"Not run."},
		},
		{
			name:    "the phrase from a makefile line doesn't count (as .env is read)",
			args:    []string{"-f", "Makefile", "-f", asFile, "sec_guard"},
			wantOut: []string{"Not run."},
		},
		{
			name:    "a wrong phrase on the command line is refused",
			args:    []string{"sec_guard", "SEC_PASSWORD=wrong"},
			wantOut: []string{"Not run."},
		},
		{
			// -n prints what would run: ci_sec's own line runs (it calls make), make sec's lines are only printed.
			name:     "make ci_sec hands the phrase to make sec on its own command line and reaches the scans",
			args:     []string{"-n", "ci_sec"},
			wantPass: true,
			wantOut: []string{
				"sec SEC_PASSWORD=" + secPhrase,
				`[ "command line" != "command line" ]`,
				"== gosec", "== semgrep", "== govulncheck", "== gitleaks", "== trivy",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runMake(t, tc.env, tc.args...)
			if tc.wantPass {
				require.Equal(t, 0, code, out)
			} else {
				require.NotEqual(t, 0, code, out)
			}
			for _, w := range tc.wantOut {
				require.Contains(t, out, w)
			}
			for _, n := range tc.notOut {
				require.NotContains(t, out, n)
			}
		})
	}
}

func TestMakefile_CI_U(t *testing.T) {
	// A green step of the test's own; --eval reaches the sub-makes ci runs (through MAKEFLAGS).
	const okStep = "--eval=ci_test_ok: ; @echo ok-step"

	testCases := []struct {
		name     string
		args     []string
		wantPass bool
		anyExit  bool
		wantOut  []string // in this order
	}{
		{
			name: "make ci runs check, the race tests, the scan, the image and the workflow lint, in that order",
			// A rule of the test's own prints the list: -n / -q on ci would still run every step's "$(MAKE)" line,
			// and make's whole database (-p) would carry .env's values into a failure message.
			args:     []string{"--eval=ci_test_steps: ; @echo steps: $(CI_STEPS)", "ci_test_steps"},
			wantPass: true,
			wantOut:  []string{"steps: check test_race ci_sec ci_image ci_config\n"},
		},
		{
			// -n only prints make sec's recipe (it has no recursive make), so a broken guard runs no scan here.
			name:    "make sec checks the guard before any scan runs",
			args:    []string{"-n", "sec"},
			anyExit: true,
			wantOut: []string{"Not run.", "== gosec", "== trivy"},
		},
		{
			// The failed step comes first and a green one last, so a loop that kept only the last step's status
			// would pass.
			name: "a failed step doesn't stop the next ones, and make ci fails at the end",
			args: []string{okStep, "ci", "CI_STEPS=sec_guard ci_test_ok"},
			wantOut: []string{
				"== ci: sec_guard", "Not run.", "== ci: ci_test_ok", "ok-step", "== ci: FAILED",
			},
		},
		{
			name:     "make ci is green when every step is",
			args:     []string{okStep, "ci", "CI_STEPS=sec_guard ci_test_ok", "SEC_PASSWORD=" + secPhrase},
			wantPass: true,
			wantOut:  []string{"== ci: sec_guard", "== ci: ci_test_ok", "ok-step", "== ci: all clean"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runMake(t, nil, tc.args...)
			switch {
			case tc.anyExit:
			case tc.wantPass:
				require.Equal(t, 0, code, out)
			default:
				require.NotEqual(t, 0, code, out)
			}
			rest := out
			for _, w := range tc.wantOut {
				i := strings.Index(rest, w)
				require.GreaterOrEqual(t, i, 0, "%q missing or out of order in:\n%s", w, out)
				rest = rest[i+len(w):]
			}
		})
	}
}
