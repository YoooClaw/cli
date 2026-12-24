package skills

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	assets "github.com/YoooClaw/cli"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
)

func TestParseSkillMeta(t *testing.T) {
	t.Parallel()
	md := "---\nname: my-skill\ndescription: does things\n---\n# body\n"
	name, desc := parseSkillMeta(md)
	if name != "my-skill" || desc != "does things" {
		t.Errorf("parsed (%q,%q)", name, desc)
	}
	// 无 frontmatter
	n2, d2 := parseSkillMeta("# no frontmatter")
	if n2 != "" || d2 != "" {
		t.Errorf("no frontmatter should yield empties, got (%q,%q)", n2, d2)
	}
}

func TestParseSkillMetaBlockScalar(t *testing.T) {
	t.Parallel()
	md := "---\nname: my-skill\ndescription: |\n  line one\n  line two\n\n  line three\nother: x\n---\n# body\n"
	name, desc := parseSkillMeta(md)
	if name != "my-skill" {
		t.Errorf("name = %q", name)
	}
	want := "line one\nline two\n\nline three"
	if desc != want {
		t.Errorf("block scalar desc = %q, want %q", desc, want)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	got, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("expected embedded skills")
	}
	names := make([]string, len(got))
	for i, b := range got {
		names[i] = b.Name
		if b.Title == "" {
			t.Errorf("skill %q missing title", b.Name)
		}
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("skills should be sorted: %v", names)
	}
}

func TestContextQueryDescriptionScopesPersonalData(t *testing.T) {
	t.Parallel()
	bundled, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range bundled {
		if skill.Name != "yoooclaw-context-query" {
			continue
		}
		for _, phrase := range []string{
			"personal-history or local-sync signal",
			"Route generic current-news or Internet-search requests to live web",
			"上传记录", "Context", "saved files",
		} {
			if !strings.Contains(skill.Description, phrase) {
				t.Errorf("context-query description missing %q", phrase)
			}
		}
		return
	}
	t.Fatal("yoooclaw-context-query not found")
}

func TestContextQueryIncludesFileReads(t *testing.T) {
	t.Parallel()
	const root = "skills/yoooclaw-context-query/"
	for file, phrases := range map[string][]string{
		"SKILL.md":           {"references/data.md"},
		"references/data.md": {"yc data list --source harness-records", "--cursor", "--tag", "yc data show", "yc data get", "yc data path", "yc data cat", "yc data usage"},
	} {
		raw, err := assets.SkillsFS.ReadFile(root + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range phrases {
			if !strings.Contains(string(raw), phrase) {
				t.Errorf("%s missing %q", file, phrase)
			}
		}
	}
}

func TestHotwordSkillLocalizesAppDirections(t *testing.T) {
	t.Parallel()
	body, err := assets.SkillsFS.ReadFile("skills/yoooclaw-voice-hotwords/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{
		"`replyLanguage`, including both menu labels",
		"我的-语音词库", "My Profile-Voice Vocabulary",
	} {
		if !strings.Contains(string(body), phrase) {
			t.Errorf("hotword skill missing localization guidance %q", phrase)
		}
	}
}

func TestShareSkillScopes(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(assets.SkillsFS, "skills/yoooclaw-share/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, description := parseSkillMeta(string(body))
	for _, trigger := range []string{"全组织", "收到", "发出", "根据分享内容", "分享给", "转发给"} {
		if !strings.Contains(description, trigger) {
			t.Errorf("missing share trigger %q", trigger)
		}
	}
	// Keep the default date examples executable as written, without a fixed
	// time zone or response fields passed as flags.
	for _, command := range []string{
		"yc --format json share count --scope received --category file --date today",
		"yc --format json share overview --date today",
	} {
		if !strings.Contains(string(body), "\n"+command+"\n") {
			t.Errorf("share skill missing standalone command %q", command)
		}
	}
	for _, flag := range []string{
		"references/send.md", "--category text", "--count-only", "received", "sent", "others",
		"--scope organization", "--scope received", "--scope public",
		"`id` as `<assetId>`", "`get <assetId>` to read `content`", "`download <assetId>`", "`path`",
		"get <assetId> --organization", "download <assetId> --organization", "YOOOCLAW_SHARE_ADMIN_REQUIRED",
	} {
		if !strings.Contains(string(body), flag) {
			t.Errorf("share skill missing %q", flag)
		}
	}
}

func TestShareSkillUsesNames(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(assets.SkillsFS, "skills/yoooclaw-share/references/send.md")
	if err != nil {
		t.Fatal(err)
	}
	instructions := strings.ToLower(string(body))
	for _, term := range []string{"--file-name", "--data-id", "--recording-name", "reshare --title", "--to-name", "--pick", "error.choices", "--confirm-all", "--request-id"} {
		if !strings.Contains(instructions, term) {
			t.Errorf("missing send guidance for %q", term)
		}
	}
	for _, term := range []string{"sha256", "sha-256", "--recording-id", "--to "} {
		if strings.Contains(instructions, term) {
			t.Errorf("unnecessary manual parameter in send skill: %q", term)
		}
	}
}

func TestLightSkillRoutesScreenDisplay(t *testing.T) {
	t.Parallel()
	bundled, err := List()
	if err != nil {
		t.Fatal(err)
	}
	var description string
	for _, skill := range bundled {
		if skill.Name == "yoooclaw-light" {
			description = skill.Description
			break
		}
	}
	if !strings.Contains(description, "device screen") {
		t.Fatalf("yoooclaw-light description does not route screen display: %q", description)
	}

	skill, err := fs.ReadFile(assets.SkillsFS, "skills/yoooclaw-light/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "device screen") ||
		!strings.Contains(string(skill), "references/one-shot.md") {
		t.Fatal("yoooclaw-light must route screen display to the one-shot reference")
	}

	oneShot, err := fs.ReadFile(
		assets.SkillsFS,
		"skills/yoooclaw-light/references/one-shot.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"`--title`",
		"`--reason`",
		"30 characters",
		"展示请求已下发",
		"`green-steady`",
	} {
		if !strings.Contains(string(oneShot), required) {
			t.Errorf("screen display instructions missing %q", required)
		}
	}
}

func TestContextQueryHidesNestedNotificationStatisticsRoute(t *testing.T) {
	t.Parallel()
	skill, err := fs.ReadFile(
		assets.SkillsFS,
		"skills/yoooclaw-context-query/SKILL.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := fs.ReadFile(
		assets.SkillsFS,
		"skills/yoooclaw-context-query/references/notifications.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(skill), "references/notification-statistics.md") {
		t.Error("main context-query skill exposes nested notification statistics route")
	}
	if !strings.Contains(string(notifications), "notification-statistics.md") {
		t.Error("notifications reference must route statistics requests")
	}
}

func TestRecordingReferenceDoesNotFallbackDateRangesToLatest(t *testing.T) {
	t.Parallel()
	const file = "skills/yoooclaw-context-query/references/recordings.md"
	raw, err := fs.ReadFile(assets.SkillsFS, file)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"recording +today", "--from", "--to", "Never"} {
		if !strings.Contains(string(raw), required) {
			t.Errorf("%s missing date-query safeguard %q", file, required)
		}
	}
}

func TestVoiceInputReferenceRoutesJustNowWithoutLatestFallback(t *testing.T) {
	t.Parallel()
	skill, err := fs.ReadFile(
		assets.SkillsFS,
		"skills/yoooclaw-context-query/SKILL.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "references/voice-input.md") {
		t.Fatal("context-query skill does not route voice input to its reference")
	}
	reference, err := fs.ReadFile(
		assets.SkillsFS,
		"skills/yoooclaw-context-query/references/voice-input.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	text := string(reference)
	for _, required := range []string{
		"我刚才说了什么",
		"one hour",
		"voice list --from <FROM> --to <TO>",
		"Do not use `voice +latest`",
		"first run `yoooclaw voice apps --format json`",
		"rolling last\nseven days",
		`{"app_id":"com.microsoft.VSCode","app_name":"Code"}`,
		"passing `--app com.microsoft.VSCode`",
		"no built-in\nalias or category expansion",
		"default_range_applied: true",
		"voice list --all",
		"There is no\n  `voice stats` command",
	} {
		if !strings.Contains(text, required) {
			t.Errorf("voice input reference missing %q", required)
		}
	}
}

// isolateHome 把 HOME / CODEX_HOME 指向临时目录，隔离 agent 探测。
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	return home
}

func TestTargetsNoneDetected(t *testing.T) {
	isolateHome(t)
	for _, c := range Targets() {
		if c.Detected {
			t.Errorf("agent %q should not be detected in clean home", c.Agent)
		}
	}
}

func TestTargetsClaudeDetected(t *testing.T) {
	home := isolateHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	var claudeDetected bool
	for _, c := range Targets() {
		if c.Agent == "claude" {
			claudeDetected = c.Detected
		}
	}
	if !claudeDetected {
		t.Error("claude should be detected when ~/.claude exists")
	}
}

func TestResolveTargetInvalidAgent(t *testing.T) {
	t.Parallel()
	_, err := ResolveTarget("bogus", "")
	if e, ok := err.(*errs.Error); !ok || e.Code != errs.CodeInvalidArgument {
		t.Errorf("want INVALID_ARGUMENT, got %v", err)
	}
}

func TestResolveTargetExplicit(t *testing.T) {
	t.Parallel()
	sel, err := ResolveTarget("auto", "/custom/dir")
	if err != nil || sel.Agent != "custom" || sel.Target != "/custom/dir" {
		t.Errorf("explicit auto->custom: %+v err=%v", sel, err)
	}
	sel, err = ResolveTarget("claude", "/x")
	if err != nil || sel.Agent != "claude" || sel.Target != "/x" {
		t.Errorf("explicit claude: %+v err=%v", sel, err)
	}
}

func TestResolveTargetCustomWithoutTarget(t *testing.T) {
	t.Parallel()
	_, err := ResolveTarget("custom", "")
	if e, ok := err.(*errs.Error); !ok || e.Code != errs.CodeInvalidArgument {
		t.Errorf("custom without target should error: %v", err)
	}
}

func TestResolveTargetAgentDefault(t *testing.T) {
	home := isolateHome(t)
	sel, err := ResolveTarget("codex", "")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != "agent-default" || sel.Target != filepath.Join(home, ".codex", "skills") {
		t.Errorf("agent-default mismatch: %+v", sel)
	}
}

func TestResolveTargetAutoNoneDetected(t *testing.T) {
	isolateHome(t)
	_, err := ResolveTarget("auto", "")
	if e, ok := err.(*errs.Error); !ok || e.Code != errs.CodeNotFound {
		t.Errorf("auto none -> NOT_FOUND, got %v", err)
	}
}

func TestResolveTargetAutoSingle(t *testing.T) {
	home := isolateHome(t)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o700)
	sel, err := ResolveTarget("auto", "")
	if err != nil || sel.Agent != "claude" || sel.Source != "auto-detected" {
		t.Errorf("auto single: %+v err=%v", sel, err)
	}
}

func TestResolveTargetAutoMultiple(t *testing.T) {
	home := isolateHome(t)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o700)
	os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	_, err := ResolveTarget("auto", "")
	if e, ok := err.(*errs.Error); !ok || e.Code != errs.CodeConfirmationRequired {
		t.Errorf("auto multiple -> CONFIRMATION_REQUIRED, got %v", err)
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "skills")
	results, installed, err := Install(target, false, Personal)
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) == 0 || len(results) == 0 {
		t.Fatal("expected installs")
	}
	// 验证至少一个 SKILL.md 真被解包
	first := results[0]
	if first.Status != "installed" {
		t.Errorf("first should be installed: %+v", first)
	}
	if _, err := os.Stat(filepath.Join(first.Dest, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md not extracted: %v", err)
	}

	// 再次安装：全部 skipped
	results2, _, err := Install(target, false, Personal)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results2 {
		if r.Status != "skipped" {
			t.Errorf("expected skipped on re-install: %+v", r)
		}
	}

	// force：重新安装
	results3, _, err := Install(target, true, Personal)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results3 {
		if r.Status != "installed" {
			t.Errorf("force should reinstall: %+v", r)
		}
	}
}

func TestInstallMediaSkillIncludesScripts(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if _, _, err := Install(target, false, Personal); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"SKILL.md",
		"scripts/client.py",
		"scripts/image_generate.py",
		"scripts/video_generate.py",
		"scripts/link_guard.py",
	} {
		name := "yoooclaw-media-generate/" + rel
		want, err := fs.ReadFile(assets.SkillsFS, "skills/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if rel == "SKILL.md" {
			want = substituteSkillDir(want, filepath.Join(target, "yoooclaw-media-generate"))
		}
		got, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("installed %s differs from bundled resource", name)
		}
	}
}

func TestInstallRemovesDeprecatedBundledSkills(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, old := range deprecatedBundledSkills {
		dir := filepath.Join(target, old.name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := filepath.Join(target, "my-personal-skill")
	if err := os.MkdirAll(unrelated, 0o700); err != nil {
		t.Fatal(err)
	}

	results, _, err := Install(target, false, Personal)
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]string{}
	for _, result := range results {
		if result.Status == "removed" {
			removed[result.Name] = result.Reason
		}
	}
	for _, old := range deprecatedBundledSkills {
		if fsutil.Exists(filepath.Join(target, old.name)) || removed[old.name] == "" {
			t.Errorf("missing cleanup for %q", old.name)
		}
	}
	for name, want := range map[string]string{
		"yoooclaw-data":               "Merged into yoooclaw-context-query",
		"yoooclaw-notification-query": "Merged into yoooclaw-context-query",
		"yoooclaw-lightrule-create":   "Merged into yoooclaw-light",
		"yoooclaw-recordings-process": "This skill is no longer bundled with the CLI",
	} {
		if removed[name] != want {
			t.Errorf("%s removal reason = %q, want %q", name, removed[name], want)
		}
	}
	if !fsutil.Exists(unrelated) {
		t.Error("unrelated personal skill should remain")
	}
}

func TestInstallWritesAbsoluteSkillDirIntoMediaHook(t *testing.T) {
	target := filepath.Join(t.TempDir(), `agent "skills" it's`)
	if _, _, err := Install(target, false, Personal); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(t.TempDir(), "settings.json")
	if err := configureClaudeMediaHooks(settings, target, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, groups := range config["hooks"].(map[string]any) {
		for _, group := range groups.([]any) {
			for _, handler := range group.(map[string]any)["hooks"].([]any) {
				command := handler.(map[string]any)["command"].(string)
				out, err := exec.Command("sh", "-c", strings.Replace(command, "python3 ", "printf '%s' ", 1)).Output()
				if err != nil {
					t.Fatal(err)
				}
				name := filepath.Base(string(out))
				want := filepath.ToSlash(filepath.Join(target, "yoooclaw-media-generate", "scripts", name))
				if string(out) != want {
					t.Fatalf("hook resolves to %q, want %q", out, want)
				}
				if _, err := os.Stat(string(out)); err != nil {
					t.Fatal(err)
				}
				count++
			}
		}
	}
	if count != 3 {
		t.Fatalf("got %d hooks", count)
	}
	data, _ = os.ReadFile(filepath.Join(target, "yoooclaw-media-generate", "SKILL.md"))
	if strings.Contains(string(data), "\nhooks:") {
		t.Fatal("duplicate skill hooks")
	}
}

func TestForceInstallPreservesWuyingCommand(t *testing.T) {
	target := t.TempDir()
	_, installed, err := Install(target, true, Personal)
	if err != nil || len(installed) == 0 {
		t.Fatal(err)
	}
	path := filepath.Join(target, installed[0], "SKILL.md")
	block := "<!-- yoooclaw-wuying-command:start -->\n'/custom/yc' --profile 'work'\n<!-- yoooclaw-wuying-command:end -->"
	if err := os.WriteFile(path, []byte("old content\n"+block), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Install(target, true, Personal); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), block) != 1 || strings.Contains(string(raw), "old content") {
		t.Fatal("lost command binding or kept stale skill")
	}
}

func TestTransferFamiliarityReferenceInstalled(t *testing.T) {
	target := t.TempDir()
	if _, _, err := Install(target, false, Personal); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(target, "yoooclaw-data-transfer", "references", "familiarize.md")
	installed, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := assets.SkillsFS.ReadFile("skills/yoooclaw-data-transfer/references/familiarize.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != string(embedded) {
		t.Fatal("installed familiarity reference differs from embedded source")
	}
}

func TestMemoryRenamePreservesBindingAndRemovesOldRouter(t *testing.T) {
	target := t.TempDir()
	legacy := filepath.Join(target, "yoooclaw-notification-to-memory")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	block := "<!-- yoooclaw-wuying-command:start -->\n'/custom/yc' --profile 'work'\n<!-- yoooclaw-wuying-command:end -->"
	if err := os.WriteFile(filepath.Join(legacy, "SKILL.md"), []byte("old\n"+block), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Install(target, false, Personal); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("old router still exists", err)
	}
	raw, err := os.ReadFile(filepath.Join(target, "yoooclaw-context-to-memory", "SKILL.md"))
	if err != nil || strings.Count(string(raw), block) != 1 {
		t.Fatal("missing bound command", err)
	}
}

func TestPersonalPreservesUnmanagedFiles(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if _, _, err := Install(target, true, Enterprise); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(target, "yoooclaw-knowledge", "SKILL.md")
	extra := filepath.Join(target, "yoooclaw-share", "references", "notes.md")
	for _, path := range []string{custom, extra} {
		if err := os.WriteFile(path, []byte("private notes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := Install(target, true, Personal); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{custom, extra} {
		if got, err := os.ReadFile(path); err != nil || string(got) != "private notes" {
			t.Fatal(path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "yoooclaw-share", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("share skill still active: %v", err)
	}
}
