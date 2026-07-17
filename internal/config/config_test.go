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

// writeConfig writes body as the config file inside an isolated XDG home.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "gh-radar", "config.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSample(t *testing.T) string {
	t.Helper()
	return writeConfig(t, sampleConfig)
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

	// The atomic write leaves no temp files behind.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.yml" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("config dir holds %v, want just config.yml", names)
	}
}

func TestAddRepo(t *testing.T) {
	path := writeSample(t)

	if err := AddRepo("owner/delta"); err != nil {
		t.Fatal(err)
	}
	// Idempotent for both existing forms and fresh adds.
	if err := AddRepo("owner/delta"); err != nil {
		t.Fatal(err)
	}
	if err := AddRepo("owner/gamma"); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 4 {
		t.Errorf("repo count = %d, want 4", len(cfg.Repos))
	}
	enabled := cfg.EnabledRepos()
	if len(enabled) != 3 || enabled[2] != "owner/delta" {
		t.Errorf("enabled repos = %v, want delta appended", enabled)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "comment must survive") {
		t.Errorf("config file lost comments after AddRepo:\n%s", raw)
	}
}

func TestSetRepoEnabledUnknownRepo(t *testing.T) {
	writeSample(t)
	if err := SetRepoEnabled("owner/nope", true); err == nil {
		t.Error("expected error for unknown repo")
	}
}

func TestLoadMissingFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := Load(); err == nil {
		t.Error("expected error for missing config file")
	}
}

func TestLoadMalformedYAML(t *testing.T) {
	writeConfig(t, "repos: [unclosed\n")
	if _, err := Load(); err == nil {
		t.Error("expected error for malformed YAML")
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	writeConfig(t, "repos:\n  - owner/alpha\npoll_intervall_seconds: 120\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "poll_intervall_seconds") {
		t.Errorf("err = %v, want it to name the misspelled key", err)
	}
}

// The strict decode must reach inside repo mappings too: a typo'd toggle
// like "enabeld: false" would otherwise silently do nothing.
func TestLoadRejectsUnknownRepoKey(t *testing.T) {
	writeConfig(t, "repos:\n  - name: owner/alpha\n    enabeld: false\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "enabeld") {
		t.Errorf("err = %v, want it to name the misspelled key", err)
	}
}

func TestLoadRejectsEmptyRepoName(t *testing.T) {
	writeConfig(t, "repos:\n  - owner/alpha\n  - \"\"\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "empty name") {
		t.Errorf("err = %v, want an empty-name complaint", err)
	}
}

func TestLoadRejectsAllReposDisabled(t *testing.T) {
	writeConfig(t, "repos:\n  - name: owner/alpha\n    enabled: false\n")
	if _, err := Load(); err == nil {
		t.Error("expected error when no repos are enabled")
	}
}

// The mapping form without an explicit enabled key defaults to enabled.
func TestLoadMappingFormDefaultsEnabled(t *testing.T) {
	writeConfig(t, "repos:\n  - name: owner/alpha\n")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.EnabledRepos(); len(got) != 1 || got[0] != "owner/alpha" {
		t.Errorf("enabled repos = %v, want [owner/alpha]", got)
	}
}

func TestLoadClamps(t *testing.T) {
	cases := []struct {
		name string
		body string
		want func(cfg Config) bool
	}{
		{
			name: "poll interval floor",
			body: "repos:\n  - owner/alpha\npoll_interval_seconds: 5\n",
			want: func(cfg Config) bool { return cfg.PollIntervalSeconds == minPollIntervalSeconds },
		},
		{
			name: "poll interval ceiling",
			body: "repos:\n  - owner/alpha\npoll_interval_seconds: 99999999999\n",
			want: func(cfg Config) bool { return cfg.PollIntervalSeconds == maxPollIntervalSeconds },
		},
		{
			name: "reconcile divisor",
			body: "repos:\n  - owner/alpha\nreconcile_every_ticks: 0\n",
			want: func(cfg Config) bool { return cfg.ReconcileEveryTicks >= 1 },
		},
		{
			name: "negative stall minutes",
			body: "repos:\n  - owner/alpha\nstall_after_minutes: -5\n",
			want: func(cfg Config) bool { return cfg.StallAfterMinutes == 0 },
		},
		{
			name: "negative request multiplier",
			body: "repos:\n  - owner/alpha\ncopilot_premium_requests_per_review: -3\n",
			want: func(cfg Config) bool { return cfg.CopilotReqPerReview == 0 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeConfig(t, tc.body)
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want(cfg) {
				t.Errorf("clamp not applied: %+v", cfg)
			}
		})
	}
}

func TestPathHonoursXDG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "gh-radar", "config.yml"); path != want {
		t.Errorf("Path() = %q, want %q", path, want)
	}
}

func TestPathFallsBackToHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, filepath.Join(".config", "gh-radar", "config.yml")) {
		t.Errorf("Path() = %q, want the ~/.config fallback", path)
	}
}
