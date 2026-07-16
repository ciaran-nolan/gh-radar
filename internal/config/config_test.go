package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleConfig = `# my radar config — comment must survive writes
repos:
  - owner/alpha
  # beta is the important one
  - owner/beta
  - name: owner/gamma
    enabled: false

poll_interval_seconds: 120
`

func writeSample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "gh-radar", "config.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(sampleConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadMixedRepoForms(t *testing.T) {
	writeSample(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	enabled := cfg.EnabledRepos()
	if len(enabled) != 2 || enabled[0] != "owner/alpha" || enabled[1] != "owner/beta" {
		t.Errorf("enabled repos = %v, want [owner/alpha owner/beta]", enabled)
	}
	if cfg.PollIntervalSeconds != 120 {
		t.Errorf("poll interval = %d, want 120", cfg.PollIntervalSeconds)
	}
}

func TestSetRepoEnabledRoundTrip(t *testing.T) {
	path := writeSample(t)

	// Disable a bare-string repo, enable the mapping-form one.
	if err := SetRepoEnabled("owner/beta", false); err != nil {
		t.Fatal(err)
	}
	if err := SetRepoEnabled("owner/gamma", true); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	enabled := cfg.EnabledRepos()
	if len(enabled) != 2 || enabled[0] != "owner/alpha" || enabled[1] != "owner/gamma" {
		t.Errorf("enabled repos = %v, want [owner/alpha owner/gamma]", enabled)
	}

	// Comments and unrelated settings survive the write.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"comment must survive", "beta is the important one", "poll_interval_seconds: 120"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config file lost %q after write:\n%s", want, raw)
		}
	}
}

func TestSetRepoEnabledUnknownRepo(t *testing.T) {
	writeSample(t)
	if err := SetRepoEnabled("owner/nope", true); err == nil {
		t.Error("expected error for unknown repo")
	}
}
