// Package config loads gh-radar's YAML config from the XDG config directory.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Poll interval bounds, in seconds. GitHub asks clients to poll the
// notifications feed no more than once a minute; the ceiling keeps an
// absurd hand-edit from overflowing time.Duration in the watcher.
const (
	minPollIntervalSeconds = 60
	maxPollIntervalSeconds = 24 * 60 * 60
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
	// The decoder's KnownFields check doesn't reach through a custom
	// unmarshaler, so reject misspelled keys by hand.
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			switch k := value.Content[i].Value; k {
			case "name", "enabled":
			default:
				return fmt.Errorf("repo entry: unknown key %q (want name or enabled)", k)
			}
		}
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

// Config is gh-radar's configuration. Values are validated at load, so the
// rest of the program can trust them.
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
	// as stalled. 0 disables stall alerts.
	StallAfterMinutes int `yaml:"stall_after_minutes"`
	// Premium requests one Copilot code review costs (GitHub's multiplier;
	// 13 as of June 2026). Drives the spend counter only.
	CopilotReqPerReview int `yaml:"copilot_premium_requests_per_review"`
}

// Default returns the built-in configuration used for any field the file
// leaves unset.
func Default() Config {
	return Config{
		PollIntervalSeconds: minPollIntervalSeconds,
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
// Unknown keys are rejected — a misspelled key in a hand-edited file should
// surface at load, not silently do nothing.
func Load() (Config, error) {
	path, err := Path()
	if err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- path is the tool's own config location from Path(), never user-supplied
	if err != nil {
		return Config{}, err
	}
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	for _, r := range cfg.Repos {
		if strings.TrimSpace(r.Name) == "" {
			return Config{}, fmt.Errorf("%s: repo entry with an empty name", path)
		}
	}
	if len(cfg.EnabledRepos()) == 0 {
		return Config{}, fmt.Errorf("%s: no enabled repos configured", path)
	}
	cfg.PollIntervalSeconds = min(max(cfg.PollIntervalSeconds, minPollIntervalSeconds), maxPollIntervalSeconds)
	// Guard fields used as divisors/bounds so a hand-edited config can't
	// crash the watcher (e.g. reconcile_every_ticks: 0 would divide by zero).
	if cfg.ReconcileEveryTicks < 1 {
		cfg.ReconcileEveryTicks = Default().ReconcileEveryTicks
	}
	cfg.StallAfterMinutes = max(cfg.StallAfterMinutes, 0)
	cfg.CopilotReqPerReview = max(cfg.CopilotReqPerReview, 0)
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
	return editConfig(func(seq *yaml.Node) error {
		if !toggleRepoNode(seq, name, enabled) {
			return fmt.Errorf("repo %q not found", name)
		}
		return nil
	})
}

// AddRepo appends a repo to the config file's repos list (enabled, bare
// string form). Idempotent: adding a repo already present is a no-op.
func AddRepo(name string) error {
	return editConfig(func(seq *yaml.Node) error {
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
		return nil
	})
}

// editConfig loads the config file's YAML node tree, hands the repos
// sequence to mutate, and writes the result back — encoding with the file's
// comments intact and replacing the file atomically.
func editConfig(mutate func(repos *yaml.Node) error) error {
	path, err := Path()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- path is the tool's own config location from Path(), never user-supplied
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
	if err := mutate(seq); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	return writeFileAtomic(path, buf.Bytes())
}

// writeFileAtomic replaces path with data via a same-directory temp file and
// rename, so a crash mid-write can't leave the user's config empty or torn.
// The existing file's permissions are preserved.
func writeFileAtomic(path string, data []byte) error {
	perm := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// On any failure before the rename, discard the temp file. Cleanup errors
	// are deliberately ignored — the original error is the one worth returning.
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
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
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}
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
				enabledNode.Value = strconv.FormatBool(enabled)
			} else {
				item.Content = append(item.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Value: "enabled"}, boolNode(enabled))
			}
			return true
		}
	}
	return false
}
