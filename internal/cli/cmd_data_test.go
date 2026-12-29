package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/paths"
)

func TestDataCLIPutReadAndOffline(t *testing.T) {
	sandbox(t)
	p := paths.For("default")
	cfg := config.Default(p.Credentials)
	config.Save(p, cfg)
	store := data.New(p.Data, cfg.Data)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		result, e := store.Put(r.Body, data.Metadata{Name: q.Get("name"), Title: q.Get("title"), Tags: q["tag"], Source: q.Get("source"), Meta: json.RawMessage(q.Get("meta")), MIME: r.Header.Get("Content-Type")}, "local")
		if e != nil {
			t.Error(e)
			w.WriteHeader(500)
			return
		}
		json.NewEncoder(w).Encode(result)
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())
	daemon.WriteLock(p, daemon.Lock{PID: os.Getpid(), Bind: "127.0.0.1", Port: port})
	meta := filepath.Join(t.TempDir(), "meta.json")
	os.WriteFile(meta, []byte(`{"owner":"test"}`), 0600)
	out, code := execCLI(t, "data", "put", "--text", "hello", "--meta", "@"+meta, "--tag", "work", "--format", "json")
	if code != 0 {
		t.Fatal(out)
	}
	id := decode(t, out)["data"].(map[string]any)["id"].(string)
	raw := []byte{0, 255, 1, 13, 10}
	root := newRootCmd()
	root.SetIn(bytes.NewReader(raw))
	root.SetOut(io.Discard)
	root.SetArgs([]string{"data", "put", "-", "--name", "raw.bin"})
	old := os.Stdout
	rd, wr, _ := os.Pipe()
	os.Stdout = wr
	exitCode = 0
	e := root.Execute()
	wr.Close()
	os.Stdout = old
	b, _ := io.ReadAll(rd)
	rd.Close()
	if e != nil || exitCode != 0 {
		t.Fatal(e, string(b))
	}
	binaryID := decode(t, string(b))["data"].(map[string]any)["id"].(string)
	daemon.RemoveLock(p)
	ts.Close()
	out, code = execCLI(t, "data", "show", id, "--format", "json")
	if code != 0 {
		t.Fatal(out)
	}
	out, code = execCLI(t, "data", "list", "--tag", "work", "--format", "json")
	if code != 0 || len(decode(t, out)["items"].([]any)) != 1 {
		t.Fatal(out)
	}
	dest := filepath.Join(t.TempDir(), "copy.bin")
	out, code = execCLI(t, "data", "get", binaryID, "--out", dest)
	got, _ := os.ReadFile(dest)
	if code != 0 || !bytes.Equal(raw, got) {
		t.Fatal(out, got)
	}
	root = newRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetArgs([]string{"data", "cat", binaryID})
	exitCode = 0
	if e = root.Execute(); e != nil || exitCode != 0 || !bytes.Equal(buf.Bytes(), raw) {
		t.Fatal(e, buf.Bytes())
	}
	buf.Reset()
	root.SetArgs([]string{"data", "path", binaryID})
	if e = root.Execute(); e != nil || !filepath.IsAbs(strings.TrimSpace(buf.String())) {
		t.Fatal(e, buf.String())
	}
	out, code = execCLI(t, "data", "put", "--text", "offline")
	if code == 0 || !strings.Contains(out, "YOOOCLAW_DAEMON_NOT_RUNNING") {
		t.Fatal(out)
	}
	out, code = execCLI(t, "data", "rm", id)
	if code == 0 || !strings.Contains(out, "CONFIRMATION_REQUIRED") {
		t.Fatal(out)
	}
}
func TestDataTTYDetection(t *testing.T) {
	f, e := os.OpenFile(os.DevNull, os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if !dataOutputTTY(f) {
		t.Fatal("character device must be guarded")
	}
	if dataOutputTTY(&bytes.Buffer{}) {
		t.Fatal("pipe must allow bytes")
	}
}

func TestOfflineContextReads(t *testing.T) {
	home := sandbox(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p := paths.For("default")
	cfg := config.Default(p.Credentials)
	enabled := true
	cfg.Data.ContextRecords = &enabled
	if err := config.Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	setKeys := func(body string) {
		t.Helper()
		if err := os.WriteFile(paths.SharedCredentialsPath(), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setKeys(`{"apiKey":"offline-owner"}`)
	store := data.New(p.Data, cfg.Data)
	private, err := store.Put(strings.NewReader("private"), data.Metadata{Name: "private.txt", Source: "cli"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Context")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "上传.txt")
	content := "uploaded"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	list := func(args ...string) []any {
		t.Helper()
		out, code := execCLI(t, append([]string{"data", "list", "--format", "json"}, args...)...)
		if code != 0 {
			t.Fatal(out)
		}
		return decode(t, out)["items"].([]any)
	}
	if len(list()) != 2 || len(list("--source", "cli")) != 1 {
		t.Fatal("missing saved or Context data")
	}
	items := list("--source", data.RecordSource, "--query", "上传")
	if len(items) != 1 {
		t.Fatal(items)
	}
	id := items[0].(map[string]any)["id"].(string)
	if out, code := execCLI(t, "data", "show", id); code != 0 || !strings.Contains(out, "上传.txt") {
		t.Fatal(out)
	}
	for mode, want := range map[string]string{"cat": content, "path": path + "\n"} {
		root := newRootCmd()
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetArgs([]string{"data", mode, id})
		exitCode = 0
		if err := root.Execute(); err != nil || exitCode != 0 || buf.String() != want {
			t.Fatal(mode, err, buf.String())
		}
	}
	outFile := filepath.Join(home, "copy.txt")
	if out, code := execCLI(t, "data", "get", id, "--out", outFile); code != 0 {
		t.Fatal(out)
	}
	if b, err := os.ReadFile(outFile); err != nil || string(b) != content {
		t.Fatal(err, string(b))
	}
	if _, code := execCLI(t, "data", "get", id, "--out", outFile); code == 0 {
		t.Fatal("overwrote existing file")
	}
	if err := config.Save(paths.For("test"), cfg); err != nil {
		t.Fatal(err)
	}
	if out, code := execCLI(t, "--profile", "test", "data", "show", id); code != 0 || !strings.Contains(out, "上传.txt") {
		t.Fatal("test profile cannot see Thread file", out)
	}
	enabled = false
	if err := config.Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	if len(list()) != 1 || len(list("--source", data.RecordSource)) != 0 {
		t.Fatal("disabled workspace listed")
	}
	enabled = true
	if err := config.Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	setKeys(`{"apiKeys":[{"label":"a","key":"one"},{"label":"b","key":"two"}]}`)
	saved := list("--source", "cli")
	if len(list()) != 2 || len(saved) != 1 || saved[0].(map[string]any)["id"] != private.Data.ID {
		t.Fatal("expected private and desktop files")
	}
	if out, code := execCLI(t, "data", "show", id); code != 0 || !strings.Contains(out, "上传.txt") {
		t.Fatal(out)
	}
}

func TestDataCLIMigrateContext(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body, errCode string
	}{
		{"completed", 200, `{"ok":true,"status":"completed","moved":2}`, ""},
		{"partial", 200, `{"ok":false,"status":"completed_with_errors","failed":1,"reasons":{"io":1}}`, "YOOOCLAW_DATA_MIGRATION_INCOMPLETE"},
		{"late", 200, `{"ok":false,"status":"running","queued":1}`, "YOOOCLAW_DATA_MIGRATION_INCOMPLETE"},
		{"old daemon", 404, `{"ok":false}`, "YOOOCLAW_DATA_MIGRATION_UNSUPPORTED"},
		{"busy", 409, `{"error":{"code":"YOOOCLAW_DATA_MIGRATION_BUSY","message":"Busy"}}`, "YOOOCLAW_DATA_MIGRATION_BUSY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox(t)
			p := paths.For("work")
			if err := config.Save(p, config.Default(p.Credentials)); err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/data/migrate-context" {
					t.Error(r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer ts.Close()
			u, _ := url.Parse(ts.URL)
			port, _ := strconv.Atoi(u.Port())
			if err := daemon.WriteLock(p, daemon.Lock{PID: os.Getpid(), Bind: "127.0.0.1", Port: port}); err != nil {
				t.Fatal(err)
			}
			out, code := execCLI(t, "--profile", "work", "data", "migrate-context", "--format", "json")
			m := decode(t, out)
			if tc.errCode == "" {
				if code != 0 || m["moved"] != float64(2) {
					t.Fatal(out)
				}
				return
			}
			e, _ := m["error"].(map[string]any)
			if code == 0 || e["code"] != tc.errCode {
				t.Fatal(out)
			}
			if tc.status == 200 && e["summary"] == nil {
				t.Fatal(out)
			}
		})
	}
}
