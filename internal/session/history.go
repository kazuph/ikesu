package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// History is separate from the session shape because terminal contents may
// contain credentials. It is read and written only with explicit opt-in.
type History struct {
	Version int                 `json:"version"`
	Panes   map[int]PaneHistory `json:"panes"`
}
type PaneHistory struct {
	ANSI  string `json:"ansi"`
	Lines int    `json:"lines"`
}

func HistoryPath(dir string) string { return filepath.Join(dir, "session-history.json") }
func SaveHistory(dir string, h History) error {
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return WriteFileAtomic(HistoryPath(dir), data, 0o600)
}

// ErrHistoryUnavailable marks an older or newer pane history format.
var ErrHistoryUnavailable = errors.New("unsupported pane history version")

func LoadHistory(dir string) (*History, error) {
	data, err := os.ReadFile(HistoryPath(dir))
	if err != nil {
		return nil, err
	}
	var h History
	if err = json.Unmarshal(data, &h); err != nil {
		return nil, err
	}
	if h.Version != CurrentVersion {
		return nil, ErrHistoryUnavailable
	}
	return &h, nil
}
