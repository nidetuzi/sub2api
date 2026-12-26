//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpdateDockerImageStripsTag(t *testing.T) {
	t.Setenv(updateDockerImageEnv, "ghcr.io/nidetuzi/sub2api:latest")
	require.Equal(t, "ghcr.io/nidetuzi/sub2api", updateDockerImage())
}

func TestUpdateGitHubRepoDefault(t *testing.T) {
	t.Setenv(updateGitHubRepoEnv, "")
	require.Equal(t, DefaultUpdateGitHubRepo, updateGitHubRepo())
}
