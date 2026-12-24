// Package skills 列出并安装随二进制内嵌的 SKILL.md 到 agent 可发现目录
// （来源为二进制内嵌 FS，而非同级 skills/ 目录）。
package skills

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	assets "github.com/YoooClaw/cli"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
)

const embedRoot = "skills"

// The Wuying installer binds skills to a literal executable/profile, independent of PATH.
var wuyingCommandRE = regexp.MustCompile(`(?s)<!-- yoooclaw-wuying-command:start -->.*?<!-- yoooclaw-wuying-command:end -->(?:\r?\n)?`)

// Bundled 是一个内嵌 Skill 的元数据。
type Bundled struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	group       string
}

var fmBlockRE = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---`)

func pickMeta(block, key string) string {
	lines := strings.Split(block, "\n")
	prefix := key + ":"
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		// YAML 块标量（description: | 或 >）：收集后续更深缩进的行。
		if val == "|" || val == ">" || strings.HasPrefix(val, "|") || strings.HasPrefix(val, ">") {
			return collectBlockScalar(lines[i+1:], val[:1] == ">")
		}
		return val
	}
	return ""
}

// collectBlockScalar 读取块标量的后续缩进行，直到回到顶层键或 frontmatter 结束。
// folded 为 true（>）时用空格连接行，否则（|）保留换行。
func collectBlockScalar(rest []string, folded bool) string {
	var out []string
	for _, line := range rest {
		trimmed := strings.TrimSpace(line)
		// 空行属于块的一部分。
		if trimmed == "" {
			out = append(out, "")
			continue
		}
		// 顶层键（无前导空格且形如 key:）表示块结束。
		if line[0] != ' ' && line[0] != '\t' {
			break
		}
		out = append(out, trimmed)
	}
	// 去掉尾部空行。
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	sep := "\n"
	if folded {
		sep = " "
	}
	return strings.TrimSpace(strings.Join(out, sep))
}

func parseSkillMeta(md string) (name, description string) {
	block := md
	if m := fmBlockRE.FindStringSubmatch(md); m != nil {
		block = m[1]
	}
	return pickMeta(block, "name"), pickMeta(block, "description")
}

// List 列出所有内嵌 Skill（含 frontmatter 元数据），按名排序。
func List() ([]Bundled, error) {
	return listBundled(assets.SkillsFS)
}

func listBundled(fsys fs.FS) ([]Bundled, error) {
	groups, err := readGroups(fsys)
	if err != nil {
		return nil, err
	}
	// fs.ReadDir returns entries sorted by name.
	entries, err := fs.ReadDir(fsys, embedRoot)
	if err != nil {
		return nil, errs.New(errs.CodeNotFound, "Bundled skills resource missing")
	}
	var out []Bundled
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		mdPath := embedRoot + "/" + e.Name() + "/SKILL.md"
		raw, err := fs.ReadFile(fsys, mdPath)
		if err != nil {
			return nil, err
		}
		group, ok := groups[e.Name()]
		if !ok {
			return nil, errs.New(errs.CodeConfigInvalid, manifestPath+": unclassified skill "+e.Name())
		}
		delete(groups, e.Name())
		name, desc := parseSkillMeta(string(raw))
		title := name
		if title == "" {
			title = e.Name()
		}
		out = append(out, Bundled{Name: e.Name(), Title: title, Description: desc, group: group})
	}
	for name := range groups {
		return nil, errs.New(errs.CodeConfigInvalid, manifestPath+": unknown skill "+name)
	}
	return out, nil
}

// TargetCandidate 是一个可安装目标 agent。
type TargetCandidate struct {
	Agent          string `json:"agent"`
	Label          string `json:"label"`
	HomeDir        string `json:"homeDir"`
	Target         string `json:"target"`
	Detected       bool   `json:"detected"`
	Reason         string `json:"reason"`
	InstallCommand string `json:"installCommand"`
}

func claudeHome() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

func codexHome() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".codex")
}

type adapter struct {
	id, label, envHint string
	home               func() string
}

var adapters = []adapter{
	{id: "claude", label: "Claude Code", home: claudeHome},
	{id: "codex", label: "Codex", envHint: "CODEX_HOME", home: codexHome},
}

func adapterByID(id string) *adapter {
	for i := range adapters {
		if adapters[i].id == id {
			return &adapters[i]
		}
	}
	return nil
}

// Targets 列出 agent 候选目标及自动探测结果。
func Targets() []TargetCandidate {
	out := make([]TargetCandidate, 0, len(adapters))
	for _, a := range adapters {
		home := a.home()
		target := filepath.Join(home, "skills")
		hasHome := fsutil.Exists(home)
		hasTarget := fsutil.Exists(target)
		envVal := ""
		if a.envHint != "" {
			envVal = strings.TrimSpace(os.Getenv(a.envHint))
		}
		reason := "Configuration directory not detected; specify --agent " + a.id
		switch {
		case hasTarget:
			reason = "Skills directory exists"
		case hasHome:
			reason = "Agent configuration directory exists"
		case envVal != "" && a.envHint != "":
			reason = a.envHint + " is set"
		case a.envHint != "":
			reason = "Configuration directory not detected; set " + a.envHint + " or specify --agent " + a.id
		}
		out = append(out, TargetCandidate{
			Agent: a.id, Label: a.label, HomeDir: home, Target: target,
			Detected: hasHome || hasTarget || envVal != "", Reason: reason,
			InstallCommand: "yoooclaw skills install --agent " + a.id,
		})
	}
	return out
}

// Selection 是解析后的安装目标。
type Selection struct {
	Agent      string
	AgentLabel string
	Target     string
	Source     string
	Detected   []TargetCandidate
}

// ResolveTarget 解析安装目标（对齐 TS resolveTargetSelection）。
func ResolveTarget(agentRaw, targetRaw string) (Selection, error) {
	agent := strings.TrimSpace(agentRaw)
	if agent == "" {
		agent = "auto"
	}
	valid := map[string]bool{"auto": true, "custom": true, "claude": true, "codex": true}
	if !valid[agent] {
		return Selection{}, errs.New(errs.CodeInvalidArgument, "Unsupported agent: "+agent).
			WithHint("Choose auto | custom | claude | codex")
	}
	explicit := strings.TrimSpace(targetRaw)
	if explicit != "" {
		if agent == "auto" || agent == "custom" {
			return Selection{Agent: "custom", AgentLabel: "Custom", Target: explicit, Source: "explicit-target"}, nil
		}
		a := adapterByID(agent)
		return Selection{Agent: agent, AgentLabel: a.label, Target: explicit, Source: "explicit-target"}, nil
	}
	if agent == "custom" {
		return Selection{}, errs.New(errs.CodeInvalidArgument, "--agent custom requires --target <dir>").
			WithHint("Example: yoooclaw skills install --agent custom --target ~/.config/agent/skills")
	}
	if agent != "auto" {
		a := adapterByID(agent)
		return Selection{Agent: agent, AgentLabel: a.label, Target: filepath.Join(a.home(), "skills"), Source: "agent-default"}, nil
	}
	candidates := Targets()
	var detected []TargetCandidate
	for _, c := range candidates {
		if c.Detected {
			detected = append(detected, c)
		}
	}
	if len(detected) == 1 {
		only := detected[0]
		return Selection{Agent: only.Agent, AgentLabel: only.Label, Target: only.Target, Source: "auto-detected", Detected: detected}, nil
	}
	if len(detected) == 0 {
		return Selection{}, errs.New(errs.CodeNotFound, "No supported agent detected",
			map[string]any{"hint": "Specify --agent claude, --agent codex, or --target <dir>"})
	}
	return Selection{}, errs.New(errs.CodeConfirmationRequired, "Multiple agents detected. Specify the skill installation target",
		map[string]any{"hint": "Specify --agent claude, --agent codex, or --target <dir>"})
}

// InstallResult 是单个 Skill 的安装结果。
type InstallResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // installed | skipped | removed
	Reason string `json:"reason,omitempty"`
	Dest   string `json:"dest"`
}

// A retired Skill has an empty replacement. Keep the order of cleanup results stable.
var deprecatedBundledSkills = []struct{ name, replacement string }{
	{"yoooclaw-data", "yoooclaw-context-query"},
	{"yoooclaw-lightrule-create", "yoooclaw-light"},
	{"yoooclaw-notification-query", "yoooclaw-context-query"},
	{"yoooclaw-recording-entity-extraction", ""},
	{"yoooclaw-recording-interview", ""},
	{"yoooclaw-recording-meeting-minutes", ""},
	{"yoooclaw-recording-mindmap", ""},
	{"yoooclaw-recording-query", "yoooclaw-context-query"},
	{"yoooclaw-recording-translation", ""},
	{"yoooclaw-recordings-process", ""},
}

// Install 把内嵌 Skill 复制到 target；force 时覆盖已存在目录。
//
// 与 TS 版不同：内嵌资源无法软链回源，故一律复制；升级 CLI 后需重跑本命令刷新。
func Install(target string, force bool, edition Edition) ([]InstallResult, []string, error) {
	if edition != Personal && edition != Enterprise {
		return nil, nil, errs.New(errs.CodeInvalidArgument, "--edition must be personal or enterprise")
	}
	skills, err := List()
	if err != nil {
		return nil, nil, err
	}
	if err := fsutil.EnsureDir(target, fsutil.DirMode); err != nil {
		return nil, nil, err
	}
	var results []InstallResult
	var installed []string
	legacyMemory := filepath.Join(target, "yoooclaw-notification-to-memory")
	legacyRaw, _ := os.ReadFile(filepath.Join(legacyMemory, "SKILL.md"))
	legacyCommand := wuyingCommandRE.Find(legacyRaw)
	for _, old := range deprecatedBundledSkills {
		dest := filepath.Join(target, old.name)
		if !fsutil.Exists(dest) {
			continue
		}
		if err := os.RemoveAll(dest); err != nil {
			return nil, nil, err
		}
		reason := "This skill is no longer bundled with the CLI"
		if old.replacement != "" {
			reason = "Merged into " + old.replacement
		}
		results = append(results, InstallResult{
			Name: old.name, Status: "removed", Reason: reason, Dest: dest,
		})
	}
	for _, s := range skills {
		dest := filepath.Join(target, s.Name)
		if !s.AvailableIn(edition) {
			if !fsutil.Exists(dest) {
				continue
			}
			removed, err := retireExcludedSkill(dest, s.Name)
			if err != nil {
				return nil, nil, err
			}
			if removed {
				results = append(results, InstallResult{Name: s.Name, Status: "removed", Reason: "Skill excluded from " + string(edition) + " edition", Dest: dest})
			} else {
				results = append(results, InstallResult{Name: s.Name, Status: "skipped", Reason: "Unrecognized skill directory left unchanged", Dest: dest})
			}
			continue
		}
		var commandBlock []byte
		if s.Name == "yoooclaw-context-to-memory" {
			commandBlock = legacyCommand
		}
		if fsutil.Exists(dest) {
			if !force {
				results = append(results, InstallResult{Name: s.Name, Status: "skipped", Reason: "Target already exists; use --force to replace it", Dest: dest})
				continue
			}
			old, _ := os.ReadFile(filepath.Join(dest, "SKILL.md"))
			if block := wuyingCommandRE.Find(old); len(block) > 0 {
				commandBlock = block
			}
			if err := os.RemoveAll(dest); err != nil {
				return nil, nil, err
			}
		}
		if err := extractSkill(s.Name, dest); err != nil {
			return nil, nil, err
		}
		if len(commandBlock) > 0 {
			path := filepath.Join(dest, "SKILL.md")
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return nil, nil, err
			}
			_, err = file.Write(append([]byte("\n"), commandBlock...))
			closeErr := file.Close()
			if err != nil {
				return nil, nil, err
			}
			if closeErr != nil {
				return nil, nil, closeErr
			}
		}
		results = append(results, InstallResult{Name: s.Name, Status: "installed", Dest: dest})
		installed = append(installed, s.Name)
	}
	// Remove the former router only after its replacement exists; preserve the
	// bound executable/profile block when migrating an installed Wuying skill.
	if fsutil.Exists(filepath.Join(target, "yoooclaw-context-to-memory", "SKILL.md")) && fsutil.Exists(legacyMemory) {
		if err := os.RemoveAll(legacyMemory); err != nil {
			return nil, nil, err
		}
		results = append(results, InstallResult{Name: "yoooclaw-notification-to-memory", Status: "removed", Reason: "renamed to yoooclaw-context-to-memory", Dest: legacyMemory})
	}
	if err := fsutil.WriteJSON(filepath.Join(target, editionFile), installation{Edition: edition}, fsutil.SecretFileMode); err != nil {
		return nil, nil, err
	}
	return results, installed, nil
}

// skillDirPlaceholder 出现在 SKILL.md frontmatter 的 hook 命令里：宿主执行 hook
// 时不保证提供 skill 目录变量，安装时写入 skill 目录的绝对路径。
const skillDirPlaceholder = "__YOOOCLAW_SKILL_DIR__"

// substituteSkillDir 把占位符替换为 shell 单引号包裹的绝对路径，并按 YAML
// 双引号字符串转义（hook 命令写在双引号里）。
func substituteSkillDir(data []byte, dest string) []byte {
	if !bytes.Contains(data, []byte(skillDirPlaceholder)) {
		return data
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		abs = dest
	}
	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(abs), "'", `'\''`) + "'"
	yamlSafe := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(quoted)
	return bytes.ReplaceAll(data, []byte(skillDirPlaceholder), []byte(yamlSafe))
}

// extractSkill 把内嵌的 skills/<name>/** 写到 dest。
func extractSkill(name, dest string) error {
	srcRoot := embedRoot + "/" + name
	return fs.WalkDir(assets.SkillsFS, srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, srcRoot)
		rel = strings.TrimPrefix(rel, "/")
		outPath := dest
		if rel != "" {
			outPath = filepath.Join(dest, filepath.FromSlash(rel))
		}
		if d.IsDir() {
			return fsutil.EnsureDir(outPath, fsutil.DirMode)
		}
		data, err := fs.ReadFile(assets.SkillsFS, p)
		if err != nil {
			return err
		}
		if path.Base(p) == "SKILL.md" {
			data = substituteSkillDir(data, dest)
		}
		if err := fsutil.EnsureDir(filepath.Dir(outPath), fsutil.DirMode); err != nil {
			return err
		}
		return os.WriteFile(outPath, data, fsutil.ConfigFileMode)
	})
}
