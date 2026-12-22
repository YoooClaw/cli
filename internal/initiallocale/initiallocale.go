// Package initiallocale stores the pre-install App language hint for Thread's
// first database initialization. It is intentionally separate from the
// existing runtime App locale sync so both can coexist.
package initiallocale

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/fsutil"
)

const (
	// FileName is stored at the shared root (not under a profile).
	FileName = "initial-locale.json"
	// Version is the on-disk schema understood by Thread's installer.
	Version = 1
	// MaxBytes bounds a file that only needs one enum and a timestamp.
	MaxBytes = 4 << 10
)

const (
	English = "en"
	Chinese = "zh-CN"
)

// State is the on-disk hint.
type State struct {
	Version   int    `json:"version"`
	Locale    string `json:"locale"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// Path returns the shared hint path.
func Path(root string) string { return filepath.Join(root, FileName) }

// Normalize maps the common language tags to the two values Thread supports.
// Any English tag maps to en and any Chinese tag maps to zh-CN; Japanese and
// unknown values are rejected.
func Normalize(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = strings.ReplaceAll(value, "_", "-")
	value = strings.TrimSuffix(value, ".utf-8")
	value = strings.TrimSuffix(value, ".utf8")
	switch {
	case value == "en" || strings.HasPrefix(value, "en-"):
		return English
	case value == "zh" || strings.HasPrefix(value, "zh-"):
		return Chinese
	default:
		return ""
	}
}

// Read returns the stored hint. A missing file is not an error.
func Read(root string) (State, bool, error) {
	file, err := os.Open(Path(root))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return State{}, false, err
	}
	if len(raw) > MaxBytes {
		return State{}, false, fmt.Errorf("initial locale hint exceeds %d bytes", MaxBytes)
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		return State{}, false, err
	}
	if state.Version == 0 {
		state.Version = Version
	}
	if state.Version != Version {
		return State{}, false, fmt.Errorf("unsupported app locale hint version %d", state.Version)
	}
	locale := Normalize(state.Locale)
	if locale == "" {
		return State{}, false, errors.New("initial locale hint has no supported locale")
	}
	state.Locale = locale
	return state, true, nil
}

// Write stores a canonical hint. A corrupt or missing old file is replaced.
func Write(root, raw string) (State, bool, error) {
	locale := Normalize(raw)
	if locale == "" {
		return State{}, false, fmt.Errorf("unsupported locale %q: use en or zh-CN", raw)
	}
	if current, found, err := Read(root); err == nil && found && current.Locale == locale {
		return current, false, nil
	}
	state := State{Version: Version, Locale: locale, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := fsutil.WriteJSON(Path(root), state, fsutil.SecretFileMode); err != nil {
		return State{}, false, err
	}
	return state, true, nil
}

// Clear removes the hint; a missing file is not an error.
func Clear(root string) error {
	if err := os.Remove(Path(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
