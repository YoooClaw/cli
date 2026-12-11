// Package applocale stores the last App-supplied language tag for a profile.
package applocale

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/YoooClaw/cli/internal/fsutil"
	"golang.org/x/text/language"
)

func Valid(tag string) bool {
	if tag == "" || len(tag) > 255 || strings.Contains(tag, "_") {
		return false
	}
	_, err := language.Parse(tag)
	return err == nil
}

// Read returns an empty string only when the App has never synced this profile.
func Read(state string) (string, error) {
	var tag string
	exists, err := fsutil.ReadJSON(filepath.Join(state, "app-locale.json"), &tag)
	if !exists || err != nil {
		return "", err
	}
	if !Valid(tag) {
		return "", fmt.Errorf("invalid stored App locale")
	}
	return tag, nil
}

func Save(state, tag string) error {
	if !Valid(tag) {
		return fmt.Errorf("expected a BCP 47 App language tag")
	}
	return fsutil.WriteJSON(filepath.Join(state, "app-locale.json"), tag, 0600)
}

func Result(tag string) map[string]any {
	if tag == "" {
		return map[string]any{"locale": nil, "source": "unset"}
	}
	return map[string]any{"locale": tag, "source": "app"}
}
