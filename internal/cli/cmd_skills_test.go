package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillsEditionUpgrade(t *testing.T) {
	home := sandbox(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	run := func(want string, args ...string) map[string]any {
		t.Helper()
		out, code := execCLI(t, append([]string{"--format", "json", "skills"}, args...)...)
		got := decode(t, out)
		if code != 0 || got["edition"] != want {
			t.Fatalf("%v: %s", args, out)
		}
		return got
	}
	target := filepath.Join(home, ".claude", "skills")
	check := func(enterprise bool) {
		t.Helper()
		for _, name := range []string{"yoooclaw-knowledge", "yoooclaw-share"} {
			_, err := os.Stat(filepath.Join(target, name, "SKILL.md"))
			if enterprise && err != nil || !enterprise && !os.IsNotExist(err) {
				t.Fatalf("%s enterprise=%v err=%v", name, enterprise, err)
			}
		}
	}
	run("enterprise", "list", "--agent", "claude", "--edition", "enterprise")
	run("personal", "install", "--agent", "claude")
	check(false)
	run("enterprise", "install", "--agent", "claude", "--edition", "enterprise")
	check(true)
	run("personal", "install", "--agent", "codex")
	run("enterprise", "list", "--agent", "claude")
	run("personal", "list", "--agent", "codex")
	// Match the exact command invoked by the OTA updater.
	run("enterprise", "install", "--agent", "claude", "--force")
	check(true)
	for _, edition := range []string{"", "unknown"} {
		if out, code := execCLI(t, "skills", "install", "--agent", "claude", "--force", "--edition="+edition); code == 0 {
			t.Fatal(out)
		}
	}
	check(true)
	run("enterprise", "list", "--agent", "claude")
	// Simulate the old, unconfigured full bundle.
	state := filepath.Join(target, ".yoooclaw-skills.json")
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	got := run("personal", "install", "--agent", "claude", "--force")
	if len(got["removed"].([]any)) == 0 {
		t.Fatal(got["removed"])
	}
	check(false)
	run("enterprise", "install", "--agent", "claude", "--edition", "enterprise", "--force")
	if err := os.WriteFile(state, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, code := execCLI(t, "skills", "install", "--agent", "claude", "--force"); code == 0 {
		t.Fatal("malformed state silently reset the edition")
	}
	check(true)
	run("personal", "install", "--agent", "claude", "--edition", "personal")
	check(false)
	run("personal", "install", "--agent", "claude", "--force")
}
