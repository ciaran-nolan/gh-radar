package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// AckStore records when the user last viewed each PR, so fresh activity can
// be highlighted until seen. Persisted as plain JSON of timestamps — it never
// contains review content or credentials.
type AckStore struct {
	path  string
	seen  map[string]time.Time
	dirty bool
}

func ackPath() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "gh-radar", "acks.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "gh-radar", "acks.json"), nil
}

func LoadAcks() (*AckStore, error) {
	path, err := ackPath()
	if err != nil {
		return nil, err
	}
	store := &AckStore{path: path, seen: map[string]time.Time{}}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &store.seen); err != nil {
		// A corrupt ack file only costs some re-highlighting; start fresh.
		store.seen = map[string]time.Time{}
	}
	return store, nil
}

// Mark records that the user has viewed a PR now.
func (a *AckStore) Mark(key string) {
	a.seen[key] = time.Now()
	a.dirty = true
}

// SeenAt returns when the PR was last viewed (zero time if never).
func (a *AckStore) SeenAt(key string) time.Time { return a.seen[key] }

// Fresh reports whether an agent has activity newer than the last viewing.
func (a *AckStore) Fresh(key string, v AgentView) bool {
	return !v.LastReviewAt.IsZero() && v.LastReviewAt.After(a.seen[key])
}

func (a *AckStore) Save() error {
	if !a.dirty {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(a.seen, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.path, raw, 0o644); err != nil {
		return err
	}
	a.dirty = false
	return nil
}
