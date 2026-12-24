package initiallocale

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"en":           English,
		"EN":           English,
		"en-US":        English,
		"en_us":        English,
		"en-US.UTF-8":  English,
		"zh":           Chinese,
		"zh-CN":        Chinese,
		"zh-cn":        Chinese,
		"zh_CN":        Chinese,
		"zh-Hans":      Chinese,
		"zh-Hans-CN":   Chinese,
		"zh-Hant-TW":   Chinese,
		"ZH_CN.UTF-8":  Chinese,
		" ja":          "",
		"ja-JP":        "",
		"":             "",
		"not-a-locale": "",
	}
	for raw, want := range cases {
		if got := Normalize(raw); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestWriteReadAndClear(t *testing.T) {
	root := t.TempDir()
	if state, found, err := Read(root); err != nil || found || state.Locale != "" {
		t.Fatalf("missing hint = %+v %v %v", state, found, err)
	}
	if _, _, err := Write(root, "ja-JP"); err == nil {
		t.Fatal("unsupported locale was accepted")
	}
	state, changed, err := Write(root, "en-US")
	if err != nil || !changed || state.Locale != English || state.UpdatedAt == "" {
		t.Fatalf("write = %+v %v %v", state, changed, err)
	}
	info, err := os.Stat(Path(root))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v %v", info, err)
	}
	got, found, err := Read(root)
	if err != nil || !found || got.Locale != English {
		t.Fatalf("read = %+v %v %v", got, found, err)
	}
	if _, changed, err := Write(root, "en"); err != nil || changed {
		t.Fatalf("idempotent write changed=%v err=%v", changed, err)
	}
	state, changed, err = Write(root, "zh_CN")
	if err != nil || !changed || state.Locale != Chinese {
		t.Fatalf("chinese write = %+v %v %v", state, changed, err)
	}
	if err := Clear(root); err != nil {
		t.Fatal(err)
	}
	if _, found, err := Read(root); err != nil || found {
		t.Fatalf("clear left a hint: found=%v err=%v", found, err)
	}
	if err := Clear(root); err != nil {
		t.Fatal(err)
	}
}

func TestReadRejectsInvalidFiles(t *testing.T) {
	root := t.TempDir()
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(Path(root), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{
		"invalid json":     `{`,
		"unsupported lang": `{"version":1,"locale":"ja-JP"}`,
		"unknown version":  `{"version":2,"locale":"en"}`,
		"oversized":        `{"version":1,"locale":"en","pad":"` + strings.Repeat("x", MaxBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			write(text)
			if _, _, err := Read(root); err == nil {
				t.Fatalf("Read accepted %s", name)
			}
		})
	}
}

func TestReadWithoutVersion(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, FileName), []byte(`{"locale":"zh-CN"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, found, err := Read(root)
	if err != nil || !found || state.Locale != Chinese || state.Version != Version {
		t.Fatalf("legacy read = %+v %v %v", state, found, err)
	}
}
