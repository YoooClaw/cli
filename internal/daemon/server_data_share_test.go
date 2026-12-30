package daemon

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/shareintent"
)

func recordShareFailure(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	var body struct {
		OK    bool                           `json:"ok"`
		Error struct{ Code, Message string } `json:"error"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.OK || body.Error.Code != code || body.Error.Message == "" {
		t.Fatalf("want gateway error %s, got %d %s", code, w.Code, w.Body)
	}
}

func TestDataShareSelection(t *testing.T) {
	s, _ := newTestServer(t, "owner")
	methods := recordData(t, recordCall(t, s, "a", "data.capabilities", map[string]any{}, false))["methods"].([]any)
	if !slices.Contains(methods, any("data.share")) || !slices.Contains(gatewayMethodNames(), "data.share") {
		t.Fatal("missing data.share capability")
	}
	invalid := []map[string]any{
		{"shareScope": "all"}, {"shareTo": []string{}}, {"shareTo": nil}, {"shareScope": "members"}, {"shareScope": "members", "shareTo": []string{"13900000009"}},
		{"shareScope": "members", "shareTo": []string{"mem_a b"}}, {"shareScope": "members", "shareTo": strings.Fields(strings.Repeat("mem_a ", 101))},
		{"requestId": "bad"}, {"dataId": "   "}, {"sourceType": "mobile_app"}, {"filePath": "/tmp/test"}, {"artifactPrefix": "/"}, {"content": "message"}, {"owner": "b"}, {"retry": true}, {"params": map[string]any{}},
	}
	for i, extra := range invalid {
		p := map[string]any{"dataId": "record", "requestId": shareintent.NewID(), "shareScope": "organization"}
		for k, v := range extra {
			p[k] = v
		}
		recordShareFailure(t, recordCall(t, s, "a", "data.share", p, i%2 == 0), "INVALID_PARAMS")
	}
}

func TestDataShareTextRelayIdentityAndRetry(t *testing.T) {
	s, _ := newTestServer(t, "owner")
	primary := creds.ApiKeyEntry{Label: "a", Key: "key-a"}
	s.credentialSet = creds.CredentialSet{DefaultEntry: &primary, Entries: []creds.ApiKeyEntry{primary, {Label: "b", Key: "key-b"}}}
	full := strings.Repeat("全文", 350000) + "最后一行" // Over the old text and JSON limits.
	put := func(body, source string) string {
		o, err := s.dataStore().Put(strings.NewReader(body), data.Metadata{Source: source, Meta: json.RawMessage(`{"kind":"text"}`), Title: "拜访", Name: "message.txt"}, "b")
		if err != nil {
			t.Fatal(err)
		}
		return o.Data.ID
	}
	id := put(full, data.RecordSource)
	rid := strings.ToUpper(shareintent.NewID())
	p := map[string]any{"dataId": id, "requestId": rid, "shareScope": "members", "shareTo": []string{"mem_y", "mem_x", "mem_y"}}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	calls := 0
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var q map[string]any
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path != "/pixiu/agent/v1/assets" || r.Header.Get("X-Api-Key-Id") != "key-b" || q["title"] != "拜访" || q["content"] != full || q["request_id"] != rid || q["share_scope"] != "members" || fmt.Sprint(q["share_to"]) != "[mem_x mem_y]" || q["source_agent"] != "cli" || q["kind"] != "share" || len(q) != 7 {
			t.Fatalf("unexpected text request at %s", r.URL.Path)
		}
		w := httptest.NewRecorder()
		if calls == 1 {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"code":"member_sharing_off"}`)
		} else {
			fmt.Fprintf(w, `{"request_id":%q,"id":"ast_saved","created_at":"2026-12-29T11:30:00Z"}`, rid)
		}
		return w.Result(), nil
	})
	recordShareFailure(t, recordCall(t, s, "a", "data.share", p, true), "NOT_FOUND")
	recordShareFailure(t, recordCall(t, s, "other", "data.share", p, false), "AUTH_REQUIRED")
	recordShareFailure(t, recordCall(t, s, "b", "data.share", p, true), "MEMBER_SHARING_OFF")
	p["shareTo"] = []string{"mem_x", "mem_y"}
	for _, envelope := range []bool{true, false} {
		got := recordData(t, recordCall(t, s, "b", "data.share", p, envelope))
		if got["status"] != "completed" || got["category"] != "text" || got["requestId"] != rid || got["assetId"] != "ast_saved" || got["createdAt"] != "2026-12-29T11:30:00Z" || len(got) != 5 {
			t.Fatal(got)
		}
	}
	p["shareTo"] = []string{"mem_x"}
	recordShareFailure(t, recordCall(t, s, "b", "data.share", p, false), "REQUEST_CONFLICT")
	p["shareTo"] = []string{"mem_y", "mem_x"}
	p["dataId"] = put(full+"2", data.RecordSource)
	recordShareFailure(t, recordCall(t, s, "b", "data.share", p, false), "REQUEST_CONFLICT")
	p["dataId"] = put("unrelated", "other")
	recordShareFailure(t, recordCall(t, s, "b", "data.share", p, false), "NOT_FOUND")
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestDataShareFileSnapshotAndReplay(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	content := []byte("plain text attachment")
	created := recordData(t, recordCall(t, s, "a", "data.write", map[string]any{
		"source": data.RecordSource, "name": "report.txt", "meta": map[string]any{"kind": "file"}, "contentBase64": base64.StdEncoding.EncodeToString(content),
	}, true))
	rid := shareintent.NewID()
	p := map[string]any{"dataId": created["id"], "requestId": rid, "shareScope": "organization"}
	const challenge = "0123456789abcdef0123456789abcdef"
	submitted := make(chan map[string]any, 1)
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	accepted := 0
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		var q map[string]any
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
		}
		if r.Header.Get("X-Api-Key-Id") != "key-a" || q["request_id"] != rid || q["name"] != "report.txt" || q["share_scope"] != "organization" || q["share_to"] != nil || q["size"] != float64(len(content)) {
			t.Error("invalid upload request")
		}
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/pixiu/agent/v1/share-tasks":
			accepted++
			if accepted == 1 {
				fmt.Fprintf(w, `{"request_id":%q,"status":"processing","challenge":%q}`, rid, challenge)
			} else {
				fmt.Fprintf(w, `{"request_id":%q,"status":"waiting"}`, rid)
			}
		case "/pixiu/agent/v1/files":
			submitted <- q
			fmt.Fprintf(w, `{"request_id":%q,"status":"waiting","upload_required":false}`, rid)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(400)
		}
		return w.Result(), nil
	})
	for _, want := range []string{"processing", "waiting"} {
		got := recordData(t, recordCall(t, s, "a", "data.share", p, false))
		if len(got) != 2 || got["status"] != want || got["requestId"] != rid {
			t.Fatal(got)
		}
	}
	select {
	case q := <-submitted:
		if q["sha256"] != fmt.Sprintf("%x", sha256.Sum256(content)) || q["proof"] == nil || q["source_agent"] != "cli" {
			t.Fatal("invalid attachment metadata")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no file digest")
	}
	name := filepath.Join(dir, "report.txt")
	if b, err := os.ReadFile(name); err != nil || string(b) != string(content) {
		t.Fatalf("source file not preserved: %v", err)
	}
	if err := os.WriteFile(name, []byte("changed!"), 0600); err != nil {
		t.Fatal(err)
	}
	recordShareFailure(t, recordCall(t, s, "a", "data.share", p, true), "REQUEST_CONFLICT")
}

func TestDataShareRejectsInvalidContentAndUnknownReceipt(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	call := func(name string, code string) {
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:16]
		p := map[string]any{"dataId": id, "requestId": shareintent.NewID(), "shareScope": "organization"}
		recordShareFailure(t, recordCall(t, s, "a", "data.share", p, false), code)
	}
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	posted := 0
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		posted++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		fmt.Fprintf(w, `{"request_id":%q,"id":"ast_1","created_at":"not-a-time"}`, body["request_id"])
		return w.Result(), nil
	})
	for i, raw := range []string{"", "  \n ", "\xff\xfe", "OK"} {
		name := fmt.Sprintf("2026-12-29-12340%d.md", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if raw == "OK" {
			call(name, "SHARE_RESULT_UNKNOWN")
		} else {
			call(name, "CONTENT_INVALID")
		}
	}
	if posted != 1 {
		t.Fatalf("invalid content resulted in %d extra requests", posted-1)
	}
}

func TestDataShareLargeFileDelegatesLimitToPixiu(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const name, size = "large.bin", (1 << 30) + 1
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	calls := 0
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct {
			RequestID string `json:"request_id"`
			Size      int64  `json:"size"`
		}
		if r.URL.Path != "/pixiu/agent/v1/share-tasks" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Size != size {
			t.Fatal("expected the original byte count in the task request")
		}
		w := httptest.NewRecorder()
		if calls == 1 {
			w.WriteHeader(http.StatusBadRequest)
		} else {
			fmt.Fprintf(w, `{"request_id":%q,"status":"completed"}`, body.RequestID)
		}
		return w.Result(), nil
	})
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:16]
	p := map[string]any{"dataId": id, "requestId": shareintent.NewID(), "shareScope": "organization"}
	recordShareFailure(t, recordCall(t, s, "a", "data.share", p, true), "SHARE_REJECTED")
	if got := recordData(t, recordCall(t, s, "a", "data.share", p, false)); got["status"] != "completed" || calls != 2 {
		t.Fatal(got, calls)
	}
}
