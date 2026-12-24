package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/paths"
)

func shareTransport(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	sandbox(t)
	if _, err := creds.SetAPIKey("share-test-key", false); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == "https" && req.Header.Get("X-Api-Key-Id") != "share-test-key" {
			t.Fatal("wrong identity")
		}
		w := httptest.NewRecorder()
		h(w, req)
		return w.Result(), nil
	})
}

func runShare(t *testing.T, ok bool, args ...string) map[string]any {
	t.Helper()
	out, code := execCLI(t, append([]string{"--format", "json", "share"}, args...)...)
	if (code == 0) != ok {
		t.Fatalf("%v => %d %s", args, code, out)
	}
	return decode(t, out)
}

func TestShareSendAndForward(t *testing.T) {
	calls := 0
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/pixiu/agent/v1/share-targets":
			if r.URL.Query().Get("q") != "张 三" || r.URL.Query().Get("page") != "2" {
				t.Fatal(r.URL)
			}
			io.WriteString(w, `{"org_name":"Example","buid":"secret","member_id":"me","members":[{"id":"mem_b","name":"张 三","phone":"hidden"}],"has_more":true,"page":2}`)
		case "/pixiu/agent/v1/assets/ast_in/reshare":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 3 || body["share_scope"] != "members" || fmt.Sprint(body["share_to"]) != "[mem_b mem_c]" {
				t.Fatal(err, body)
			}
			fmt.Fprintf(w, `{"request_id":%q,"id":"ast_out","created_at":"2026-12-21T12:00:00Z","added_count":0,"download_url":"secret"}`, body["request_id"])
		default:
			t.Fatal("unexpected call", r.URL)
		}
	})
	got := runShare(t, true, "targets", "--query", "张 三", "--page", "2")
	if got["organization"] != "Example" || got["more"] != true || strings.Contains(fmt.Sprint(got), "secret") || strings.Contains(fmt.Sprint(got), "hidden") {
		t.Fatal(got)
	}
	out := runShare(t, true, "reshare", "ast_in", "--to", "mem_c", "--to", "mem_b", "--to", "mem_c")
	if out["assetId"] != "ast_out" || out["status"] != "completed" || out["addedCount"] != float64(0) || strings.Contains(fmt.Sprint(out), "secret") {
		t.Fatal(out)
	}
	rid := out["requestId"].(string)
	runShare(t, true, "reshare", "ast_in", "--to", "mem_b", "--to", "mem_c", "--request-id", rid)
	for _, args := range [][]string{
		{"reshare", "ast_in", "--to", "mem_b", "--request-id", rid},
		{"reshare", "ast_other", "--to", "mem_c", "--to", "mem_b", "--request-id", rid},
		{"reshare", "ast_in", "--scope", "all"},
		{"reshare", "ast_in", "--scope", "organization", "--confirm-all"},
		{"reshare", "ast_in", "--to", "  "},
		{"send", "--data-id", "f", "--artifact", "/a", "--to", "mem_x"},
		{"send", "--data-id", "f", "--scope", "all", "--confirm-all", "--to", "mem_b"},
		{"send", "--data-id", "f", "--scope", "organization", "--to", "mem_b"},
		{"send", "--recording-id", "r", "--scope", "organization"},
		{"send", "--artifact", "/a"},
		{"send", "--data-id", "f", "--scope", "all"},
		{"send", "--data-id", "f", "--title", "abc", "--scope", "organization"},
	} {
		runShare(t, false, args...)
	}
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestShareTextRetryAndAccess(t *testing.T) {
	longText, longTitle := strings.Repeat("x", 1<<20+1), strings.Repeat("字", 201)
	calls := 0
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var b map[string]any
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Fatal(err)
		}
		if calls == 4 {
			if b["content"] != longText || b["title"] != longTitle {
				t.Fatal("truncated payload")
			}
			w.WriteHeader(400)
			io.WriteString(w, `{"code":"content_invalid"}`)
			return
		}
		if r.URL.Path != "/pixiu/agent/v1/assets" || b["content"] != "selected only" || b["share_scope"] != "all" || b["source_agent"] != "cli" || b["share_to"] != nil || b["title"] != nil {
			t.Fatal(b)
		}
		if calls == 1 {
			w.WriteHeader(502)
			return
		}
		if calls == 3 {
			w.WriteHeader(403)
			io.WriteString(w, `{"code":"member_sharing_off"}`)
			return
		}
		fmt.Fprintf(w, `{"id":"ast_text","request_id":%q,"created_at":"now"}`, b["request_id"])
	})
	send := func(ok bool, content string, args ...string) map[string]any {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "stdin")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = f.WriteString(content); err != nil {
			t.Fatal(err)
		}
		if _, err = f.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		original := os.Stdin
		os.Stdin = f
		defer func() { os.Stdin = original }()
		return runShare(t, ok, append([]string{"send", "--text-stdin", "--scope", "all", "--confirm-all"}, args...)...)
	}
	bad := send(false, "selected only")["error"].(map[string]any)
	if bad["code"] != "YOOOCLAW_SHARE_RESULT_UNKNOWN" {
		t.Fatal(bad)
	}
	rid := bad["requestId"].(string)
	raw, err := os.ReadFile(filepath.Join(paths.For("default").State, "share-requests", rid))
	if err != nil || len(raw) != 64 || strings.Contains(string(raw), "selected") {
		t.Fatal("invalid retry record", err)
	}
	send(false, "different", "--request-id", rid)
	send(false, " ")
	if got := send(true, "selected only", "--request-id", rid); got["assetId"] != "ast_text" {
		t.Fatal(got)
	}
	if got := send(false, "selected only")["error"].(map[string]any); got["code"] != "YOOOCLAW_SHARE_MEMBER_SHARING_OFF" {
		t.Fatal(got)
	}
	send(false, longText, "--title", longTitle)
	if calls != 4 {
		t.Fatal(calls)
	}
}

func TestShareLocalStatusAndSummary(t *testing.T) {
	var task string
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/local/share":
			var p daemon.LocalShare
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Owner == "" || p.Targets.Scope != "organization" {
				t.Fatal(err, p)
			}
			task = p.RequestID
			if p.RecordingID != "" {
				if p.SourceType != "capture_app" {
					t.Fatal(p)
				}
				fmt.Fprintf(w, `{"ok":true,"data":{"requestId":%q,"assetId":"ast_summary","content":"secret"}}`, task)
			} else {
				fmt.Fprintf(w, `{"ok":true,"data":{"requestId":%q,"status":"processing","challenge":"secret"}}`, task)
			}
		case "/pixiu/agent/v1/share-tasks/" + task:
			fmt.Fprintf(w, `{"request_id":%q,"status":"completed","asset_id":"ast_file"}`, task)
		default:
			t.Fatal(r.URL)
		}
	})
	for _, args := range [][]string{{"--artifact", "/out/a.txt"}, {"--data-id", "1234567890abcdef"}, {"--recording-id", "r", "--source-type", "capture_app"}} {
		got := runShare(t, true, append([]string{"send", "--scope", "organization"}, args...)...)
		if got["requestId"] != task || got["status"] != "completed" || strings.Contains(fmt.Sprint(got), "secret") {
			t.Fatal(got)
		}
	}
}

func TestSharePassesRecipientValuesToService(t *testing.T) {
	calls := 0
	shareTransport(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			To []string `json:"share_to"`
			ID string   `json:"request_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || fmt.Sprint(body.To) != "[13800000000 external_42]" {
			t.Fatal(body, err)
		}
		calls++
		fmt.Fprintf(w, `{"id":"ast_out","request_id":%q,"added_count":2,"created_at":"2026-12-21T12:00:00Z"}`, body.ID)
	})
	runShare(t, true, "reshare", "ast_in", "--to", " external_42 ", "--to", "13800000000", "--to", "external_42")
	if calls != 1 {
		t.Fatal(calls)
	}
}
