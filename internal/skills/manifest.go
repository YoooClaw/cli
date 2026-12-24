package skills

import (
	"encoding/json"
	"fmt"
	"io/fs"

	"github.com/YoooClaw/cli/internal/errs"
)

const manifestPath = embedRoot + "/manifest.json"

func (s Bundled) AvailableIn(edition Edition) bool {
	return s.group == "shared" || s.group == string(edition)
}

// Check both directions before installation can change the target directory.
// A new unclassified skill must never silently become available to everyone.
func readGroups(fsys fs.FS) (map[string]string, error) {
	raw, err := fs.ReadFile(fsys, manifestPath)
	if err != nil {
		return nil, err
	}
	var groups map[string][]string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	byName := make(map[string]string)
	for _, group := range []string{"shared", string(Personal), string(Enterprise)} {
		names := groups[group]
		if names == nil {
			return nil, errs.New(errs.CodeConfigInvalid, manifestPath+": missing array "+group)
		}
		for _, name := range names {
			if previous, ok := byName[name]; ok {
				return nil, errs.New(errs.CodeConfigInvalid, fmt.Sprintf("%s: duplicate skill %q in %s and %s", manifestPath, name, previous, group))
			}
			byName[name] = group
		}
		delete(groups, group)
	}
	for group := range groups {
		return nil, errs.New(errs.CodeConfigInvalid, manifestPath+": unknown group "+group)
	}
	return byName, nil
}
