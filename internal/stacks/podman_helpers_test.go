package stacks

import (
	"context"
	"os"
	"os/exec"
	"testing"
)

// testComposeProvider is the podman-compose the real-Podman tests run:
// SORRY_PORTAINER_TEST_COMPOSE, so another version can be tested, or the
// distribution's.
func testComposeProvider() string {
	if provider := os.Getenv("SORRY_PORTAINER_TEST_COMPOSE"); provider != "" {
		return provider
	}
	return "/usr/bin/podman-compose"
}

// removeProjectNetwork removes the network podman-compose made for project,
// if `down` left it: 1.0.6 does, 1.5.0 removes it itself.
func removeProjectNetwork(ctx context.Context, t *testing.T, project string) {
	t.Helper()
	network := project + "_default"
	if exec.CommandContext(ctx, "podman", "network", "exists", network).Run() != nil {
		return
	}
	if out, err := exec.CommandContext(ctx, "podman", "network", "rm", network).CombinedOutput(); err != nil {
		t.Errorf("remove network %s: %v: %s", network, err, out)
	}
}
