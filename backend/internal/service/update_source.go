package service

import (
	"os"
	"strings"
)

const (
	// DefaultUpdateGitHubRepo is this fork's release repository.
	DefaultUpdateGitHubRepo = "nidetuzi/sub2api"
	// DefaultUpdateDockerImage is this fork's GHCR image (tags have no "v" prefix).
	DefaultUpdateDockerImage = "ghcr.io/nidetuzi/sub2api"

	UpdateMethodBinary = "binary"
	UpdateMethodDocker = "docker"

	updateGitHubRepoEnv  = "UPDATE_GITHUB_REPO"
	updateDockerImageEnv = "UPDATE_DOCKER_IMAGE"
	containerRuntimeEnv  = "SUB2API_CONTAINER"
)

func updateGitHubRepo() string {
	if repo := strings.TrimSpace(os.Getenv(updateGitHubRepoEnv)); repo != "" {
		return repo
	}
	return DefaultUpdateGitHubRepo
}

func updateDockerImage() string {
	image := strings.TrimSpace(os.Getenv(updateDockerImageEnv))
	if image == "" {
		return DefaultUpdateDockerImage
	}
	if host, name, ok := strings.Cut(image, "/"); ok && strings.Contains(name, ":") {
		return host + "/" + strings.SplitN(name, ":", 2)[0]
	}
	if strings.Contains(image, ":") && !strings.Contains(image, "/") {
		return strings.SplitN(image, ":", 2)[0]
	}
	return image
}

func runningInContainer() bool {
	return strings.TrimSpace(os.Getenv(containerRuntimeEnv)) == "1"
}
