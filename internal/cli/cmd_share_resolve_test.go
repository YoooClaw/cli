package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/paths"
)

func shareChoices(t *testing.T, args ...string) []any {
	t.Helper()
	e := runShare(t, false, args...)["error"].(map[string]any)
	if e["code"] != "YOOOCLAW_SHARE_AMBIGUOUS" || e["requestId"] != nil || strings.Contains(fmt.Sprint(e), "mem_") || strings.Contains(fmt.Sprint(e), "ast_") {
		t.Fatal(e)
	}
	choices := e["choices"].([]any)
	for _, v := range choices {
		if len(v.(map[string]any)["pick"].(string)) != 8 {
			t.Fatal(v)
		}
	}
	return choices
}

func TestShareFileByName(t *testing.T) {
	var sent []daemon.LocalShare
	duplicate := false
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/pixiu/agent/v1/share-targets":
			switch q.Get("q") {
			case "张三":
				if q.Get("page") == "1" {
					fmt.Fprintf(w, `{"org_name":"Org","members":[{"name":"张三丰","id":"mem_other"},{"name":"销售（张三）","id":"mem_abcdef"}],"page":1,"has_more":true}`)
				} else if duplicate {
					io.WriteString(w, `{"org_name":"Org","members":[{"name":"财务（张三）","id":"mem_bcdefg"}],"page":2,"has_more":false}`)
				} else {
					io.WriteString(w, `{"org_name":"Org","members":[],"page":2,"has_more":false}`)
				}
			case "李四":
				io.WriteString(w, `{"org_name":"Org","members":[{"id":"mem_li","name":"李四"}],"page":1,"has_more":false}`)
			default:
				io.WriteString(w, `{"org_name":"Org","members":[{"id":"mem_other","name":"张三丰"}],"page":1,"has_more":false}`)
			}
		case "/local/share":
			var p daemon.LocalShare
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, p)
			fmt.Fprintf(w, `{"ok":true,"data":{"requestId":%q,"status":"completed"}}`, p.RequestID)
		default:
			t.Fatal(r.URL)
		}
	})
	home := os.Getenv("YOOOCLAW_HOME")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p := paths.For("default")
	cfg := config.Default(p.Credentials)
	enabled := true
	cfg.Data.ContextRecords = &enabled
	if err := config.Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Context")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("报价单.pdf", "version one")
	put("2026-01-02-030405.md", "报价单.pdf")
	args := []string{"send", "--file-name", "报价单.pdf", "--to-name", "张三", "--to-name", "李四", "--to-name", "张三"}
	out := runShare(t, true, args...)
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte("version one")))
	if len(sent) != 1 || sent[0].DataID == "" || sent[0].SHA256 != expected || fmt.Sprint(sent[0].Targets.To) != "[mem_abcdef mem_li]" || strings.Contains(fmt.Sprint(out), expected) {
		t.Fatal(sent, out)
	}
	for _, name := range []string{"报价单", "../报价单.pdf"} {
		runShare(t, false, "send", "--file-name", name, "--scope", "organization")
	}
	runShare(t, false, append(args, "--to-name", "张")...)
	duplicate = true
	choices := shareChoices(t, args...)
	if len(choices) != 2 || strings.Contains(fmt.Sprint(choices), expected) {
		t.Fatal(choices)
	}
	pick := choices[1].(map[string]any)["pick"].(string)
	selected := append(args, "--pick", pick)
	runShare(t, false, append(selected, "--pick", pick)...)
	runShare(t, true, selected...)
	if len(sent) != 2 || fmt.Sprint(sent[1].Targets.To) != "[mem_bcdefg mem_li]" {
		t.Fatal(sent)
	}
	put("报价单.pdf", "version two")
	if err := runShare(t, false, selected...)["error"].(map[string]any); err["code"] != "YOOOCLAW_SHARE_INVALID_PICK" {
		t.Fatal(err)
	}
	duplicate = false
	runShare(t, false, selected...)
	if len(sent) != 2 {
		t.Fatal(sent)
	}
	runShare(t, true, "send", "--file-name", "2026-01-02-030405.md", "--scope", "organization")
}

func TestShareRecordingByName(t *testing.T) {
	writes := 0
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		var p daemon.LocalShare
		if r.URL.Path != "/local/share" || json.NewDecoder(r.Body).Decode(&p) != nil || p.RecordingID != "desktop" || p.SourceType != "capture_app" {
			t.Fatal(r.URL, p)
		}
		writes++
		fmt.Fprintf(w, `{"ok":true,"data":{"requestId":%q,"assetId":"ast_summary"}}`, p.RequestID)
	})
	home := os.Getenv("YOOOCLAW_HOME")
	writeUploadedCaptureIndex(t, home, "desktop", "周会", time.Now(), false)
	for _, dir := range []string{paths.For("default").Recordings, filepath.Join(home, "profiles", "default", "voice", "recordings")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		index := filepath.Join(dir, "index.json")
		raw, _ := os.ReadFile(index)
		value := strings.ReplaceAll(string(raw), "wuying", "default")
		if len(raw) == 0 {
			value = `{"recordings":[{"id":"phone","title":"周会","metadata":{"name":"原始名称","created_at":"2026-12-01T10:00:00Z"}},{"id":"other","clientLabel":"another","title":"周会"}]}`
		}
		if err := os.WriteFile(index, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"send", "--recording-name", "周会", "--scope", "organization"}
	choices := shareChoices(t, args...)
	if len(choices) != 2 || choices[0].(map[string]any)["sourceType"] != "capture_app" {
		t.Fatal(choices)
	}
	runShare(t, true, append(args, "--pick", choices[0].(map[string]any)["pick"].(string))...)
	runShare(t, true, append(args, "--source-type", "capture_app")...)
	if err := os.WriteFile(filepath.Join(paths.For("default").Recordings, "index.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	runShare(t, false, args...)
	if writes != 2 {
		t.Fatal(writes)
	}
}

func TestShareForwardByTitle(t *testing.T) {
	writes, denied := 0, 0
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pixiu/agent/v1/assets":
			q := r.URL.Query()
			if q.Get("scope") != "received" || q.Get("keyword") != "培训指南" {
				t.Fatal(q)
			}
			if q.Get("cursor") == "" {
				io.WriteString(w, `{"scope":"received","assets":[{"id":"ast_body","title":"其他","preview":"培训指南","uploader":"培训指南","can_reshare":true,"kind":"share","category":"text","share_scope":"members"},{"id":"ast_old","title":"培训指南","kind":"share","uploader":"甲","category":"text","share_scope":"members"}],"has_more":true,"next_cursor":"next"}`)
			} else {
				io.WriteString(w, `{"scope":"received","assets":[{"id":"ast_new","title":"培训指南","uploader":"乙","kind":"share","category":"text","share_scope":"members","can_reshare":true}],"has_more":false}`)
			}
		case "/pixiu/agent/v1/share-targets":
			io.WriteString(w, `{"org_name":"Org","members":[{"id":"mem_a","name":"销售（张三）"},{"id":"mem_b","name":"运营（张三）"}],"page":1,"has_more":false}`)
		case "/pixiu/agent/v1/assets/ast_old/reshare":
			denied++
			w.WriteHeader(http.StatusForbidden)
		case "/pixiu/agent/v1/assets/ast_new/reshare":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if writes >= 2 {
				if body["share_scope"] != "members" || fmt.Sprint(body["share_to"]) != "[mem_b]" {
					t.Fatal(body)
				}
			} else if body["share_scope"] != "organization" {
				t.Fatal(body)
			}
			writes++
			fmt.Fprintf(w, `{"request_id":%q,"id":"ast_out","created_at":"2026-12-21T12:00:00Z","added_count":0}`, body["request_id"])
		default:
			t.Fatal(r.URL)
		}
	})
	args := []string{"reshare", "--title", "培训指南", "--scope", "organization"}
	choices := shareChoices(t, args...)
	if len(choices) != 2 {
		t.Fatal(choices)
	}
	for _, choice := range choices {
		row := choice.(map[string]any)
		runShare(t, row["sender"] == "乙", append(args, "--pick", row["pick"].(string))...)
	}
	runShare(t, true, append(args, "--sender", "乙")...)
	runShare(t, false, append(args, "--sender", "丙")...)
	// Both source and recipient must be resolved before a forward or retry.
	args = []string{"reshare", "--title", "培训指南", "--to-name", "张三"}
	var source, member string
	for _, choice := range shareChoices(t, args...) {
		row := choice.(map[string]any)
		if row["sender"] == "乙" {
			source = row["pick"].(string)
		}
		if row["name"] == "运营（张三）" {
			member = row["pick"].(string)
		}
	}
	partial := append(args, "--pick", source)
	if remaining := shareChoices(t, partial...); len(remaining) != 2 || remaining[0].(map[string]any)["kind"] != "member" || writes != 2 {
		t.Fatal(remaining, writes)
	}
	complete := append(partial, "--pick", member)
	result := runShare(t, true, complete...)
	runShare(t, true, append(complete, "--request-id", result["requestId"].(string))...)
	if writes != 4 || denied != 1 {
		t.Fatal(writes, denied)
	}
}

func TestShareNameConflicts(t *testing.T) {
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("unexpected call", r.URL) })
	for _, args := range [][]string{
		{"send", "--artifact", "/a", "--to-name", " "},
		{"send", "--artifact", "/a", "--to-name", "张三", "--scope", "organization"},
		{"send", "--file-name", "a", "--data-id", "f", "--to-name", "张三"},
		{"send", "--file-name", "a", "--sha256", "x", "--to-name", "张三"},
		{"send", "--recording-name", "a", "--source-type", "unknown", "--to-name", "张三"},
		{"send", "--text-stdin", "--recording-name", "a", "--to-name", "张三"},
		{"reshare", "--title", "a", "--scope", "all"},
		{"reshare", "ast_a", "--title", "a", "--to-name", "张三"},
		{"reshare", "ast_a", "--scope", "organization", "--pick", "00123456"},
		{"reshare", "--to-name", "张三"},
	} {
		runShare(t, false, args...)
	}
}

func TestSharePrivateFileByName(t *testing.T) {
	var sent daemon.LocalShare
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/local/share" || json.NewDecoder(r.Body).Decode(&sent) != nil {
			t.Fatal("expected local file request")
		}
		fmt.Fprintf(w, `{"ok":true,"data":{"requestId":%q,"status":"completed"}}`, sent.RequestID)
	})
	p := paths.For("default")
	cfg := config.Default(p.Credentials)
	off := false
	cfg.Data.ContextRecords = &off
	if err := config.Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	st := data.New(p.Data, cfg.Data)
	meta := data.Metadata{Name: "original.pdf", Source: data.RecordSource}
	if _, err := st.Put(strings.NewReader("other"), meta, "other"); err != nil {
		t.Fatal(err)
	}
	mine, err := st.Put(strings.NewReader("mine"), meta, creds.ResolveAPIKey().Label)
	if err != nil {
		t.Fatal(err)
	}
	runShare(t, true, "send", "--file-name", meta.Name, "--scope", "organization")
	if sent.DataID != mine.Data.ID || sent.SHA256 != mine.Data.SHA256 {
		t.Fatal("wrong upload")
	}
}

func TestReshareLongTitleDoesNotPickPrefix(t *testing.T) {
	prefix := strings.Repeat("字", 100)
	title := prefix + "乙"
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pixiu/agent/v1/assets":
			if r.URL.Query().Has("keyword") {
				t.Fatal("partial title", r.URL)
			}
			fmt.Fprintf(w, `{"scope":"received","assets":[{"id":"ast_a","title":%q,"kind":"share","category":"text","share_scope":"members"},{"id":"ast_b","title":%q,"kind":"share","category":"text","share_scope":"members"}],"has_more":false}`, prefix+"甲", title)
		case "/pixiu/agent/v1/assets/ast_b/reshare":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(w, `{"request_id":%q,"id":"ast_out","created_at":"2026-12-21T12:00:00Z","added_count":0}`, body["request_id"])
		default:
			t.Fatal(r.URL)
		}
	})
	runShare(t, true, "reshare", "--title", title, "--scope", "organization")
}
