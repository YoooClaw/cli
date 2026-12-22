package skills

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	assets "github.com/YoooClaw/cli"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
)

type Edition string

const (
	Personal    Edition = "personal"
	Enterprise  Edition = "enterprise"
	editionFile         = ".yoooclaw-skills.json"
)

// Installations belong to the agent's skills directory, shared by profiles.
// Older installers shipped every skill, so directory contents cannot identify
// an enterprise account. Only an explicit choice opts in.
type installation struct {
	Edition Edition `json:"edition"`
}

func ResolveEdition(target, requested string) (Edition, error) {
	if requested != "" {
		switch Edition(requested) {
		case Personal, Enterprise:
			return Edition(requested), nil
		}
		return "", errs.New(errs.CodeInvalidArgument, "--edition must be personal or enterprise")
	}
	if target == "" {
		return Personal, nil
	}
	var saved installation
	exists, err := fsutil.ReadJSON(filepath.Join(target, editionFile), &saved)
	if err != nil {
		return "", err
	}
	if !exists {
		return Personal, nil
	}
	if saved.Edition != Personal && saved.Edition != Enterprise {
		return "", errs.New(errs.CodeConfigInvalid, "Unknown saved skill edition. Specify --edition personal or enterprise")
	}
	return saved.Edition, nil
}

func regularSkill(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	info, err = os.Lstat(filepath.Join(dir, "SKILL.md"))
	return err == nil && info.Mode().IsRegular()
}

// Remove the entry point only for an identifiable CLI skill. Older bundles
// can differ from the current copy and have no installation metadata.
func retireExcludedSkill(dest, name string) (bool, error) {
	if !regularSkill(dest) {
		return false, nil
	}
	entry := filepath.Join(dest, "SKILL.md")
	raw, err := os.ReadFile(entry)
	if err != nil {
		return false, err
	}
	src := embedRoot + "/" + name
	bundled, err := assets.SkillsFS.ReadFile(src + "/SKILL.md")
	if err != nil {
		return false, err
	}
	clean := wuyingCommandRE.ReplaceAll(raw, nil)
	matches := bytes.Equal(bytes.TrimSpace(clean), bytes.TrimSpace(substituteSkillDir(bundled, dest)))
	declared, _ := parseSkillMeta(string(raw))
	legacy := declared == name && bytes.Contains(raw, []byte("yc --format json "+strings.TrimPrefix(name, "yoooclaw-")))
	if !matches && !legacy {
		return false, nil
	}
	if err := os.Remove(entry); err != nil {
		return false, err
	}
	removeBundledFiles(src, dest)
	return true, nil
}

// Only retire unchanged companion files. Leave unknown files, modified
// references and symbolic links alone, including linked subdirectories.
func removeBundledFiles(src, dest string) {
	entries, _ := assets.SkillsFS.ReadDir(src)
	for _, e := range entries {
		from, to := src+"/"+e.Name(), filepath.Join(dest, e.Name())
		st, err := os.Lstat(to)
		if err != nil {
			continue
		}
		if e.IsDir() && st.IsDir() {
			removeBundledFiles(from, to)
		} else if !e.IsDir() && st.Mode().IsRegular() {
			data, err := assets.SkillsFS.ReadFile(from)
			if err != nil || st.Size() != int64(len(data)) {
				continue
			}
			if got, err := os.ReadFile(to); err == nil && bytes.Equal(data, got) {
				_ = os.Remove(to)
			}
		}
	}
	_ = os.Remove(dest) // only if empty
}
