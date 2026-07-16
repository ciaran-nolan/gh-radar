// Package config loads gh-radar's YAML config from the XDG config directory.
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type Config struct {
	// Repos to watch, as "owner/name".
	Repos []string `yaml:"repos"`
	// Seconds between notification heartbeats. GitHub's floor is 60.
	PollIntervalSeconds int `yaml:"poll_interval_seconds"`
	// Full re-fetch of all repos every N heartbeats, as a safety net.
	ReconcileEveryTicks int  `yaml:"reconcile_every_ticks"`
	Chime               bool `yaml:"chime"`
	DesktopNotify       bool `yaml:"desktop_notifications"`
	// Minutes a requested review may sit unanswered before it is flagged
	// as stalled.
	StallAfterMinutes int `yaml:"stall_after_minutes"`
	// Premium requests one Copilot code review costs (GitHub's multiplier;
	// 13 as of June 2026). Drives the spend counter only.
	CopilotReqPerReview int `yaml:"copilot_premium_requests_per_review"`
}

func Default() Config {
	return Config{
		PollIntervalSeconds: 60,
		ReconcileEveryTicks: 10,
		Chime:               true,
		DesktopNotify:       true,
		StallAfterMinutes:   10,
		CopilotReqPerReview: 13,
	}
}

// Path returns the config file location, honouring XDG_CONFIG_HOME.
func Path() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "gh-radar", "config.yml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gh-radar", "config.yml"), nil
}

func Load() (Config, error) {
	path, err := Path()
	if err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg := Default()
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	if len(cfg.Repos) == 0 {
		return Config{}, fmt.Errorf("%s: no repos configured", path)
	}
	if cfg.PollIntervalSeconds < 60 {
		cfg.PollIntervalSeconds = 60
	}
	return cfg, nil
}
