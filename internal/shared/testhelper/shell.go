package testhelper

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// Shell is a throwaway Debian container with bash and the GNU tools a server has, for tests of the repo's shell
// scripts (deploy.sh, build.sh). It is the pinned Postgres image, already pulled for every test run, with its server
// never started.
type Shell struct {
	container testcontainers.Container
}

// StartShell starts a Shell with files copied in; t.Cleanup terminates it, a failure stops the test.
func StartShell(t *testing.T, files ...testcontainers.ContainerFile) *Shell {
	t.Helper()
	ctx := context.Background()
	container, err := startContainer("shell", func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:      postgresImage,
				Entrypoint: []string{"sleep", "infinity"},
				Files:      files,
			},
			Started: true,
		})
	})
	require.NoError(t, err, "start the shell container")
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(container) })
	return &Shell{container: container}
}

// Run runs script with bash and returns its exit code and output (stdout and stderr together).
func (s *Shell) Run(t *testing.T, script string) (int, string) {
	t.Helper()
	code, out, err := s.container.Exec(context.Background(), []string{"bash", "-c", script}, tcexec.Multiplexed())
	require.NoError(t, err)
	b, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(b)
}
