package stacks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComposeSupports(t *testing.T) {
	cases := []struct {
		podman, compose string
		ok              bool
	}{
		{"6.1.4", "1.0.6", false},
		{"6.0.0", "1.4.1", false},
		{"v6.1.4-dev", "1.0.6", false},
		{"6.1.4", "1.5.0", true},
		{"6.1.4", "1.10.0", true},
		{"7.0", "2.0", true},
		{"4.9.3", "1.0.6", true},
		{"5.7.0", "1.0.6", true},
		{"6.1.4", "1.5.0rc1", true},
		{"6.1.4", "", false},
		{"6.1.4", "podman-compose", false},
		{"", "1.5.0", false},
	}
	for _, c := range cases {
		err := composeSupports(c.podman, c.compose)
		if (err == nil) != c.ok {
			t.Errorf("composeSupports(%q, %q) = %v, want ok=%v", c.podman, c.compose, err, c.ok)
		}
	}
	err := composeSupports("6.1.4", "1.0.6")
	if err == nil || !strings.Contains(err.Error(), "1.5.0 or later") {
		t.Errorf("refusal %v does not name the required version", err)
	}
}

// fakeCompose writes an executable that prints what podman-compose 1.0.6
// prints for `version --short`: banner lines, then the version.
func fakeCompose(t *testing.T, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "podman-compose")
	script := "#!/bin/sh\n[ \"$1 $2\" = 'version --short' ] || exit 2\necho 'podman-compose version: " + version + "'\necho \"['podman', '--version', '']\"\necho " + version + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckComposeProvider(t *testing.T) {
	version, err := CheckComposeProvider(context.Background(), fakeCompose(t, "1.0.6"), "6.1.4")
	if version != "1.0.6" || err == nil {
		t.Errorf("1.0.6 on Podman 6: got %q, %v; want a refusal", version, err)
	}
	version, err = CheckComposeProvider(context.Background(), fakeCompose(t, "1.5.0"), "6.1.4")
	if version != "1.5.0" || err != nil {
		t.Errorf("1.5.0 on Podman 6: got %q, %v", version, err)
	}
	if _, err := CheckComposeProvider(context.Background(), filepath.Join(t.TempDir(), "missing"), "6.1.4"); err == nil {
		t.Error("a missing provider was accepted")
	}
}
