// Package config loads gh-radar's YAML config from the XDG config directory.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// RepoConfig is one watched repo. In YAML it can be a bare string
// ("owner/name", enabled) or a mapping with an enabled toggle, so repos can
// be switched off without deleting the line.
type RepoConfig struct {
	Name    string
	Enabled bool
}

func (r *RepoConfig) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		r.Name = value.Value
		r.Enabled = true
		return nil
	}
	var aux struct {
		Name    string `yaml:"name"`
		Enabled *bool  `yaml:"enabled"`
	}
	if err := value.Decode(&aux); err != nil {
		return err
	}
	r.Name = aux.Name
	r.Enabled = aux.Enabled == nil || *aux.Enabled
	return nil
}

type Config struct {
	// Repos to watch, as "owner/name".
	Repos []RepoConfig `yaml:"repos"`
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

// Load reads the config from disk and fills defaults for any unset or
// out-of-range fields, so the rest of the program can trust the values.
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
	if len(cfg.EnabledRepos()) == 0 {
		return Config{}, fmt.Errorf("%s: no enabled repos configured", path)
	}
	if cfg.PollIntervalSeconds < 60 {
		cfg.PollIntervalSeconds = 60
	}
	// Guard fields used as divisors/bounds so a hand-edited config can't crash
	// the watcher (e.g. reconcile_every_ticks: 0 would divide by zero).
	if cfg.ReconcileEveryTicks < 1 {
		cfg.ReconcileEveryTicks = Default().ReconcileEveryTicks
	}
	return cfg, nil
}

// EnabledRepos returns the names of repos currently switched on.
func (c Config) EnabledRepos() []string {
	var names []string
	for _, r := range c.Repos {
		if r.Enabled {
			names = append(names, r.Name)
		}
	}
	return names
}

// SetRepoEnabled flips one repo's enabled flag in the config file, editing
// the YAML node tree in place so comments and everything else in the file
// survive the write.
func SetRepoEnabled(name string, enabled bool) error {
	path, err := Path()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return fmt.Errorf("%s: empty config", path)
	}

	seq := findMapValue(doc.Content[0], "repos")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s: no repos list found", path)
	}
	if !toggleRepoNode(seq, name, enabled) {
		return fmt.Errorf("%s: repo %q not found", path, name)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	enc.Close()
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// AddRepo appends a repo to the config file's repos list (enabled, bare
// string form). Idempotent: adding a repo already present is a no-op.
func AddRepo(name string) error {
	path, err := Path()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return fmt.Errorf("%s: empty config", path)
	}
	seq := findMapValue(doc.Content[0], "repos")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s: no repos list found", path)
	}
	for _, item := range seq.Content {
		if item.Kind == yaml.ScalarNode && item.Value == name {
			return nil
		}
		if item.Kind == yaml.MappingNode {
			if n := findMapValue(item, "name"); n != nil && n.Value == name {
				return nil
			}
		}
	}
	seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name})

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	enc.Close()
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func findMapValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func toggleRepoNode(seq *yaml.Node, name string, enabled bool) bool {
	boolNode := func(v bool) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprintf("%t", v)}
	}
	for _, item := range seq.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			// Bare "owner/name" form; enabling is a no-op, disabling
			// converts it to the mapping form, keeping its comments.
			if item.Value != name {
				continue
			}
			if !enabled {
				head, line, foot := item.HeadComment, item.LineComment, item.FootComment
				*item = yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "name"},
					{Kind: yaml.ScalarNode, Value: name},
					{Kind: yaml.ScalarNode, Value: "enabled"},
					boolNode(false),
				}}
				item.HeadComment, item.LineComment, item.FootComment = head, line, foot
			}
			return true
		case yaml.MappingNode:
			nameNode := findMapValue(item, "name")
			if nameNode == nil || nameNode.Value != name {
				continue
			}
			if enabledNode := findMapValue(item, "enabled"); enabledNode != nil {
				enabledNode.Tag = "!!bool"
				enabledNode.Value = fmt.Sprintf("%t", enabled)
			} else {
				item.Content = append(item.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Value: "enabled"}, boolNode(enabled))
			}
			return true
		}
	}
	return false
}
