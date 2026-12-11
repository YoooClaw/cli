package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/creds"
)

// Exercise real Cobra, credential, host and HTTP handling against an isolated Janus endpoint.
func serveHotwords(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	sandbox(t)
	if _, err := creds.SetAPIKey("hotword-test-key", false); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/unauth/janus/asr/v1/words" || r.Header.Get("X-Api-Key-Id") != "hotword-test-key" {
			t.Errorf("unexpected hotword route or credentials")
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("PHONE_NOTIFICATIONS_ENV", "test")
	t.Setenv("OPENCLAW_HOST_TEST", strings.TrimPrefix(srv.URL, "https://"))
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
}

func TestVoiceHotwordWrites(t *testing.T) {
	var writes []map[string]any
	serveHotwords(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected write method or content type")
		}
		var mutation map[string]any
		if err := json.NewDecoder(r.Body).Decode(&mutation); err != nil {
			t.Error(err)
		}
		writes = append(writes, mutation)
		w.WriteHeader(http.StatusNoContent)
	})
	for _, action := range []string{"add", "delete"} {
		out, code := execCLI(t, "voice", "hotwords", action, "星桥", "YoooClaw Capture")
		if code != 0 || decode(t, out)["ok"] != true {
			t.Fatalf("%s: %d %s", action, code, out)
		}
	}
	want := []map[string]any{
		{"action": "add", "text": "星桥"}, {"action": "add", "text": "YoooClaw Capture"},
		{"action": "delete", "text": "星桥"}, {"action": "delete", "text": "YoooClaw Capture"},
	}
	if !reflect.DeepEqual(writes, want) {
		t.Fatalf("unexpected Janus writes: %#v", writes)
	}
}

func TestVoiceHotwordRejectsInvalidInputsBeforeWriting(t *testing.T) {
	serveHotwords(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected HTTP request") })
	for _, args := range [][]string{
		{"add", "", " "},
		{"delete", "word", ""}, {"list", "--limit", "101"}, {"list", "--cursor", "-1"},
	} {
		out, code := execCLI(t, append([]string{"voice", "hotwords"}, args...)...)
		if code == 0 || decode(t, out)["ok"] != false {
			t.Fatalf("%v did not fail: %s", args, out)
		}
	}
	for _, args := range [][]string{{"add", "word", "--weight", "4"}, {"update", "word"}} {
		root := newRootCmd()
		root.SetArgs(append([]string{"voice", "hotwords"}, args...))
		if err := root.Execute(); err == nil {
			t.Fatalf("accepted removed usage: %v", args)
		}
	}
}

func TestVoiceHotwordAddPreflight(t *testing.T) {
	serveHotwords(t, func(http.ResponseWriter, *http.Request) { t.Error("preflight sent an HTTP request") })
	for _, tc := range []struct {
		name, word string
		want       []string
	}{
		{"mixed", strings.Repeat("a", 15) + "中", []string{"16 Unicode code points", "limit 15"}},
		{"combining mark", strings.Repeat("a", 14) + "e\u0301", []string{"16 Unicode code points", "limit 15"}},
		{"ASCII length including spaces", strings.Repeat("a", 49) + " b", []string{"51 characters (limit 50)"}},
		{"ASCII segments", "a b c d e f g h", []string{"8 segments (limit 7)"}},
		{"both ASCII limits", strings.Repeat("a", 37) + " b c d e f g h", []string{"51 characters (limit 50)", "8 segments (limit 7)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, code := execCLI(t, "voice", "hotwords", "add", tc.word)
			var reply struct {
				Error struct{ Code, Message, Hint string }
			}
			if err := json.Unmarshal([]byte(out), &reply); err != nil {
				t.Fatal(err)
			}
			if code == 0 || reply.Error.Code != "YOOOCLAW_INVALID_ARGUMENT" ||
				!strings.Contains(reply.Error.Message, tc.word) ||
				!strings.Contains(reply.Error.Hint, "Split") || !strings.Contains(reply.Error.Hint, "shorten") {
				t.Fatal(out)
			}
			for _, want := range tc.want {
				if !strings.Contains(reply.Error.Message, want) {
					t.Fatalf("missing %q in %s", want, out)
				}
			}
		})
	}
}

func TestVoiceHotwordBatchAddSkipsInvalidTerms(t *testing.T) {
	var submitted []string
	serveHotwords(t, func(w http.ResponseWriter, r *http.Request) {
		var op struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&op); err != nil {
			t.Error(err)
		}
		submitted = append(submitted, op.Text)
		switch op.Text {
		case "冲突":
			http.Error(w, `{"detail":"word conflict"}`, http.StatusConflict)
		case "拒绝":
			http.Error(w, `{"detail":"invalid character"}`, http.StatusUnprocessableEntity)
		case "服务中断":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})

	terms := []string{" ", "星桥", strings.Repeat("长", 16), "冲突", "拒绝", "a b c d e f g h", "云舟", "服务中断", "待提交", strings.Repeat("a", 51)}
	out, code := execCLI(t, append([]string{"voice", "hotwords", "add"}, terms...)...)
	var reply struct {
		Error struct {
			Message, Hint string
			HTTPStatus    int `json:"http_status"`
			Results       []struct {
				Text, Status string
				Error        struct{ Message, Hint string }
			}
		}
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if code == 0 || reply.Error.HTTPStatus != 503 || len(reply.Error.Results) != len(terms) ||
		!strings.Contains(reply.Error.Message, "2 succeeded, 7 failed, 1 not attempted") ||
		!strings.Contains(reply.Error.Message, `Stopped at hotword "服务中断": Hotword service returned HTTP 503`) ||
		!strings.Contains(reply.Error.Hint, "check whether the term took effect") ||
		!reflect.DeepEqual(submitted, []string{"星桥", "冲突", "拒绝", "云舟", "服务中断"}) {
		t.Fatalf("submitted %q: %s", submitted, out)
	}
	want := []struct{ status, cause, hint string }{
		{"error", "whitespace", "Remove blank entries"},
		{"ok", "", ""},
		{"error", "16 Unicode code points", "Split"},
		{"error", "word conflict", "Check"},
		{"error", "invalid character", "retrying this term"},
		{"error", "8 segments", "shorten"},
		{"ok", "", ""},
		{"error", "503", "check whether the term took effect"},
		{"not_attempted", "", ""},
		{"error", "51 characters", "shorten"},
	}
	for i, row := range reply.Error.Results {
		if row.Text != terms[i] || row.Status != want[i].status ||
			!strings.Contains(row.Error.Message, want[i].cause) || !strings.Contains(row.Error.Hint, want[i].hint) {
			t.Fatalf("unexpected result for %q: %+v", terms[i], row)
		}
	}
}

func TestVoiceHotwordBatchAddExplainsHTTPInterruption(t *testing.T) {
	for _, tc := range []struct {
		status int
		hint   string
	}{
		{http.StatusBadRequest, "Check the request parameters"},
		{http.StatusUnauthorized, "default key"},
		{http.StatusNotFound, "hotword endpoint"},
		{http.StatusTooManyRequests, "Retry later"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			requests := 0
			serveHotwords(t, func(w http.ResponseWriter, _ *http.Request) {
				requests++
				http.Error(w, `{"detail":"service detail"}`, tc.status)
			})
			out, code := execCLI(t, "voice", "hotwords", "add", "首词", "后续词")
			var reply struct {
				Error struct {
					Message, Hint string
					HTTPStatus    int `json:"http_status"`
					Results       []struct {
						Status string
						Error  struct{ Message, Hint string }
					}
				}
			}
			if err := json.Unmarshal([]byte(out), &reply); err != nil {
				t.Fatal(err)
			}
			e := reply.Error
			if code == 0 || requests != 1 || e.HTTPStatus != tc.status || len(e.Results) != 2 ||
				e.Results[0].Status != "error" || e.Results[1].Status != "not_attempted" ||
				!strings.Contains(e.Message, "首词") || !strings.Contains(e.Message, "service detail") ||
				!strings.Contains(e.Hint, tc.hint) || e.Hint != e.Results[0].Error.Hint {
				t.Fatal(out)
			}
		})
	}
}

func TestVoiceHotwordAddBoundariesAndLegacyDelete(t *testing.T) {
	var received []string
	serveHotwords(t, func(w http.ResponseWriter, r *http.Request) {
		var op struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&op); err != nil {
			t.Error(err)
		}
		received = append(received, op.Text)
		w.WriteHeader(http.StatusNoContent)
	})
	terms := []string{
		strings.Repeat("a", 14) + "🦊",            // 15 code points
		"甲 a b c d e f g",                        // 15 code points, 8 segments, mixed script
		strings.Repeat("a", 38) + " b c d e f g", // 50 ASCII characters, 7 segments
		"  a  b c d e f  g ",                     // repeated spaces do not add segments
	}
	out, code := execCLI(t, append([]string{"voice", "hotwords", "add"}, terms...)...)
	if code != 0 || !reflect.DeepEqual(received, terms) {
		t.Fatalf("received %q: %s", received, out)
	}
	legacy := strings.Repeat("旧", 16)
	received = nil
	out, code = execCLI(t, "voice", "hotwords", "delete", legacy)
	if code != 0 || !reflect.DeepEqual(received, []string{legacy}) {
		t.Fatalf("legacy delete received %q: %s", received, out)
	}
}

func TestVoiceHotwordBatchReportsEachOutcome(t *testing.T) {
	var seen []string
	serveHotwords(t, func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		seen = append(seen, payload.Text)
		switch payload.Text {
		case "conflict":
			w.WriteHeader(409)
			io.WriteString(w, `{"detail":"word conflict"}`)
		case "reject":
			w.WriteHeader(401)
			io.WriteString(w, `{"detail":"invalid API key"}`)
		default:
			w.WriteHeader(204)
		}
	})
	out, code := execCLI(t, "voice", "hotwords", "delete", "first", "conflict", "next", "reject", "skipped")
	if code == 0 || !reflect.DeepEqual(seen, []string{"first", "conflict", "next", "reject"}) {
		t.Fatalf("code=%d requests=%v: %s", code, seen, out)
	}
	var reply struct {
		Error struct {
			HTTPStatus int `json:"http_status"`
			Results    []struct {
				Text, Status string
				Error        struct{ Message string }
			}
		}
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, row := range reply.Error.Results {
		statuses = append(statuses, row.Text+"/"+row.Status)
	}
	if reply.Error.HTTPStatus != 401 || !reflect.DeepEqual(statuses, []string{"first/ok", "conflict/error", "next/ok", "reject/error", "skipped/not_attempted"}) ||
		!strings.Contains(reply.Error.Results[1].Error.Message, "word conflict") {
		t.Fatal(out)
	}
}

func TestVoiceHotwordPagination(t *testing.T) {
	const cursor = "9007199254740993"
	serveHotwords(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error(r.Method)
		}
		q := r.URL.Query()
		switch q.Get("cursor") {
		case "":
			if q.Get("limit") != "50" {
				t.Error(q)
			}
			io.WriteString(w, `{"items":[{"text":"old","weight":0},{"text":"new","weight":4}],"next_cursor":`+cursor+`}`)
		case cursor:
			if q.Get("limit") != "1" {
				t.Error(q)
			}
			io.WriteString(w, `{"items":[{"text":"last","weight":5}]}`)
		case "9007199254740994":
			io.WriteString(w, `{"items":[]}`)
		default:
			t.Error(q)
		}
	})
	out, code := execCLI(t, "voice", "hotwords", "list", "--format", "json")
	first := decode(t, out)
	wantItems := []any{map[string]any{"text": "old"}, map[string]any{"text": "new"}}
	if code != 0 || first["count"] != 2.0 || !strings.Contains(out, cursor) || !reflect.DeepEqual(first["items"], wantItems) {
		t.Fatal(out)
	}
	out, code = execCLI(t, "voice", "hotwords", "list", "--format", "ndjson")
	if code != 0 || out != "{\"text\":\"old\"}\n{\"text\":\"new\"}\n" {
		t.Fatal(out)
	}
	out, code = execCLI(t, "voice", "hotwords", "list", "--cursor", cursor, "--limit", "1", "--format", "json")
	if code != 0 || decode(t, out)["count"] != 1.0 || strings.Contains(out, "next_cursor") {
		t.Fatal(out)
	}
	out, code = execCLI(t, "voice", "hotwords", "list", "--cursor", "9007199254740994", "--format", "json")
	if code != 0 || decode(t, out)["count"] != 0.0 || !strings.Contains(out, `"items":[]`) || strings.Contains(out, "next_cursor") {
		t.Fatal(out)
	}
}

func TestVoiceHotwordListExplainsInvalidResponses(t *testing.T) {
	for _, tc := range []struct{ body, detail string }{
		{`{"items":[`, "unexpected EOF"},
		{`{}`, "expected an items array"},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			serveHotwords(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, tc.body)
			})
			out, code := execCLI(t, "voice", "hotwords", "list")
			if code == 0 || !strings.Contains(out, tc.detail) {
				t.Fatal(out)
			}
		})
	}
}
