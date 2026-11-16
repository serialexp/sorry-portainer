package stacks

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Podman 6.0 prints a container's labels in `podman ps` templates as a
// "k=v,k=v" string, as the Docker CLI does, instead of a map. podman-compose
// 1.0.6 (Ubuntu 24.04's) reads each container's config hash with
// `{{ index .Labels "io.podman.compose.config-hash" }}`, so on Podman 6 its
// `up` fails as soon as the project has a container: every update, every
// `up` of a running stack, and Resume after a reboot. 1.5.0 reads
// `ps --format json` and is the version verified with Podman 6.
var minComposeOnPodman6 = [3]int{1, 5, 0}

// CheckComposeProvider asks provider for its version and refuses one that
// cannot drive podmanVersion. It returns the provider's version.
func CheckComposeProvider(ctx context.Context, provider, podmanVersion string) (string, error) {
	if provider == "" {
		provider = defaultComposeProvider
	}
	out, err := exec.CommandContext(ctx, provider, "version", "--short").Output()
	if err != nil {
		return "", fmt.Errorf("%s version --short: %w", provider, err)
	}
	// 1.0.6 prints its banner lines first; the version is the last line.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	version := strings.TrimSpace(lines[len(lines)-1])
	return version, composeSupports(podmanVersion, version)
}

// composeSupports says whether podman-compose composeVersion can drive
// Podman podmanVersion.
func composeSupports(podmanVersion, composeVersion string) error {
	podman, ok := parseVersion(podmanVersion)
	if !ok {
		return fmt.Errorf("cannot read Podman version %q", podmanVersion)
	}
	compose, ok := parseVersion(composeVersion)
	if !ok {
		return fmt.Errorf("cannot read podman-compose version %q", composeVersion)
	}
	if podman[0] >= 6 && versionLess(compose, minComposeOnPodman6) {
		return fmt.Errorf("podman-compose %s cannot run `up` on Podman %s, which changed `podman ps` label templates; podman-compose %d.%d.%d or later is required",
			composeVersion, podmanVersion, minComposeOnPodman6[0], minComposeOnPodman6[1], minComposeOnPodman6[2])
	}
	return nil
}

// parseVersion reads "major.minor[.patch]", ignoring a leading "v" and
// anything after the patch number ("6.1.4-dev", "1.5.0rc1").
func parseVersion(text string) ([3]int, bool) {
	var v [3]int
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(text), "v"), ".", 3)
	if len(parts) < 2 {
		return v, false
	}
	for i, part := range parts {
		end := 0
		for end < len(part) && part[end] >= '0' && part[end] <= '9' {
			end++
		}
		if end == 0 {
			return v, false
		}
		n, err := strconv.Atoi(part[:end])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func versionLess(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
