package skills

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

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

func (e Edition) Includes(name string) bool {
	switch name {
	case "yoooclaw-share", "yoooclaw-knowledge":
		return e == Enterprise
	}
	return true
}

func regularSkill(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	info, err = os.Lstat(filepath.Join(dir, "SKILL.md"))
	return err == nil && info.Mode().IsRegular()
}

// Pre-edition bundles have no manifest. Check both frontmatter and the
// documented command before retiring them. Never remove a whole directory
// of unknown files, or follow a linked skill into a different installation.
func retireEnterpriseSkill(dest, name string) (bool, error) {
	if !regularSkill(dest) {
		return false, nil
	}
	path := filepath.Join(dest, "SKILL.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	declared, _ := parseSkillMeta(string(raw))
	if declared != name || !bytes.Contains(raw, []byte("yc --format json "+strings.TrimPrefix(name, "yoooclaw-"))) {
		return false, nil
	}
	if name == "yoooclaw-share" {
		refs := filepath.Join(dest, "references")
		if st, err := os.Lstat(refs); err == nil && st.IsDir() {
			send := filepath.Join(refs, "send.md")
			if info, err := os.Lstat(send); err == nil && info.Mode().IsRegular() {
				if b, err := os.ReadFile(send); err == nil && bytes.HasPrefix(b, []byte("# Send or forward an enterprise share")) {
					if err := os.Remove(send); err != nil {
						return false, err
					}
				}
			}
			_ = os.Remove(refs) // only if empty
		}
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	_ = os.Remove(dest)
	return true, nil
}
