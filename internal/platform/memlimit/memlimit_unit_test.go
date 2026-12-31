package memlimit

import (
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

// cgroupDir writes files (relative path → content) into a temporary cgroup root.
func cgroupDir(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return root
}

func TestLimit_U(t *testing.T) {
	testCases := []struct {
		name    string
		files   map[string]string
		want    int64
		wantErr string
	}{
		{name: "cgroup v2 with a limit: the limit in bytes", files: map[string]string{"memory.max": "536870912\n"}, want: 512 << 20},
		{name: "cgroup v2 without a limit (max): no limit", files: map[string]string{"memory.max": "max\n"}},
		{name: "cgroup v1 with a limit: the limit in bytes", files: map[string]string{"memory/memory.limit_in_bytes": "268435456\n"}, want: 256 << 20},
		{name: "cgroup v1 without a limit (its huge number): no limit",
			files: map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"}},
		{name: "v2 is read before v1", files: map[string]string{"memory.max": "1048576", "memory/memory.limit_in_bytes": "2097152"}, want: 1 << 20},
		{name: "no cgroup file (not in a container): no limit, no error", files: map[string]string{}},
		{name: "a file that isn't a number is an error, not a guess", files: map[string]string{"memory.max": "lots"},
			wantErr: `memlimit: memory.max holds "lots"`},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Limit(cgroupDir(t, tc.files))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestApply_U(t *testing.T) {
	before := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(before) })

	testCases := []struct {
		name       string
		env        string
		files      map[string]string
		wantSource Source
		wantLimit  int64 // the runtime's limit afterwards
		wantReturn int64 // what Apply returns (0 = none)
		wantErr    bool
		runtime    int64 // the runtime's limit before Apply (what a GOMEMLIMIT gave it); 0 = unlimited
	}{
		{name: "a container limit of 512 MiB gives the Go heap 90% of it",
			files: map[string]string{"memory.max": "536870912"}, wantSource: SourceCgroup, wantLimit: 483183820, wantReturn: 483183820}, // 512 MiB × 0.9, rounded down
		{name: "GOMEMLIMIT set by hand wins: the runtime's own value is kept and reported",
			env: "300MiB", runtime: 300 << 20, files: map[string]string{"memory.max": "536870912"}, wantSource: SourceEnv, wantLimit: 300 << 20, wantReturn: 300 << 20},
		{name: "GOMEMLIMIT=off wins too, and is reported as no limit (0), not as the runtime's huge number",
			env: "off", runtime: math.MaxInt64, files: map[string]string{"memory.max": "536870912"}, wantSource: SourceEnv, wantLimit: math.MaxInt64},
		{name: "no container limit leaves the runtime unlimited",
			files: map[string]string{"memory.max": "max"}, wantSource: SourceNone, wantLimit: math.MaxInt64},
		{name: "an unreadable limit leaves the runtime unlimited and says why",
			files: map[string]string{"memory.max": "lots"}, wantSource: SourceNone, wantLimit: math.MaxInt64, wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			start := int64(math.MaxInt64)
			if tc.runtime != 0 {
				start = tc.runtime
			}
			debug.SetMemoryLimit(start)
			getenv := func(key string) string {
				if key == "GOMEMLIMIT" {
					return tc.env
				}
				return ""
			}
			got, source, err := Apply(getenv, cgroupDir(t, tc.files))
			require.Equal(t, tc.wantErr, err != nil, "err: %v", err)
			require.Equal(t, tc.wantSource, source)
			require.Equal(t, tc.wantLimit, debug.SetMemoryLimit(-1), "the runtime's memory limit")
			require.Equal(t, tc.wantReturn, got, "the limit Apply reports")
		})
	}
}
