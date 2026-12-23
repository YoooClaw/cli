package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInitialLocaleCommand(t *testing.T) {
	home := sandbox(t)

	out, code := execCLI(t, "--format", "json", "initial-locale", "set", "en-US")
	if code != 0 {
		t.Fatalf("set exit code = %d: %s", code, out)
	}
	created := decode(t, out)
	if created["locale"] != "en" || created["changed"] != true {
		t.Fatalf("set result = %v", created)
	}
	if _, err := os.Stat(filepath.Join(home, "initial-locale.json")); err != nil {
		t.Fatal(err)
	}

	out, code = execCLI(t, "--format", "json", "initial-locale", "get")
	if code != 0 {
		t.Fatalf("get exit code = %d: %s", code, out)
	}
	if got := decode(t, out); got["locale"] != "en" {
		t.Fatalf("get result = %v", got)
	}

	out, code = execCLI(t, "--format", "json", "initial-locale", "set", "ja-JP")
	if code == 0 {
		t.Fatalf("unsupported locale succeeded: %s", out)
	}

	out, code = execCLI(t, "--format", "json", "initial-locale", "set", "zh_CN")
	if code != 0 {
		t.Fatalf("chinese set exit code = %d: %s", code, out)
	}
	if got := decode(t, out); got["locale"] != "zh-CN" {
		t.Fatalf("chinese set result = %v", got)
	}

	out, code = execCLI(t, "--format", "json", "initial-locale", "clear")
	if code != 0 {
		t.Fatalf("clear exit code = %d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, "initial-locale.json")); !os.IsNotExist(err) {
		t.Fatalf("clear left a file: %v", err)
	}
}
