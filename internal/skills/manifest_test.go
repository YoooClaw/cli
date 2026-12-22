package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestManifestEditions(t *testing.T) {
	files := fstest.MapFS{
		manifestPath:        {Data: []byte(`{"shared":["a"],"personal":["b"],"enterprise":["c"]}`)},
		"skills/a/SKILL.md": {},
		"skills/b/SKILL.md": {},
		"skills/c/SKILL.md": {},
	}
	list, err := listBundled(files)
	if err != nil {
		t.Fatal(err)
	}
	for edition, want := range map[Edition]string{Personal: "ab", Enterprise: "ac"} {
		var got string
		for _, s := range list {
			if s.AvailableIn(edition) {
				got += s.Name
			}
		}
		if got != want {
			t.Errorf("%s got %q, want %q", edition, got, want)
		}
	}
}

func TestManifestRejectsInvalidGroups(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`{"shared":[],"personal":[],"enterprise":[]}`, "unclassified skill a"},
		{`{"shared":["a","a"],"personal":[],"enterprise":[]}`, "duplicate skill"},
		{`{"shared":["a"],"personal":[],"enterprise":["a"]}`, "duplicate skill"},
		{`{"shared":["a"],"personal":["b"],"enterprise":[]}`, "unknown skill b"},
		{`{"shared":["a"],"personal":[],"enterprise":[],"typo":[]}`, "unknown group typo"},
		{`{"shared":["a"],"enterprise":[]}`, "missing array personal"},
		{`{"shared":null,"personal":[],"enterprise":[]}`, "missing array shared"},
		{`{`, "manifest.json"},
	} {
		files := fstest.MapFS{
			manifestPath:        {Data: []byte(tc.input)},
			"skills/a/SKILL.md": {},
		}
		if _, err := listBundled(files); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.input, err, tc.want)
		}
	}
}

func TestRetireExcludedSkillWithCompanions(t *testing.T) {
	// This skill's command differs from its directory name. Cleanup should
	// still work if the skill moves from shared to an exclusive group.
	const name = "yoooclaw-context-query"
	dir := filepath.Join(t.TempDir(), name)
	if err := extractSkill(name, dir); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(dir, "SKILL.md")
	body, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	block := "<!-- yoooclaw-wuying-command:start -->\nlocal path\n<!-- yoooclaw-wuying-command:end -->\n"
	configured := strings.Replace(string(body), "---\n\n", "---\n"+block+"\n", 1)
	if configured == string(body) {
		t.Fatal("command block was not inserted")
	}
	if err := os.WriteFile(entry, []byte(configured), 0600); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(dir, "references", "data.md")
	if err := os.WriteFile(custom, []byte("local changes"), 0600); err != nil {
		t.Fatal(err)
	}
	if removed, err := retireExcludedSkill(dir, name); err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(entry); !os.IsNotExist(err) {
		t.Fatal("skill still active", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "references", "calendars.md")); !os.IsNotExist(err) {
		t.Fatal("unchanged reference left behind", err)
	}
	if data, err := os.ReadFile(custom); err != nil || string(data) != "local changes" {
		t.Fatal("modified reference lost", err)
	}
}
