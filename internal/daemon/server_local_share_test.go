package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

func TestLocalShareOnlyAndBoundAccount(t *testing.T) {
	s, _ := newTestServer(t, "token")
	req := func(remote, token string, relayed bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/local/share", strings.NewReader("{}"))
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+token)
		if relayed {
			r.Header.Set(relay.InternalHTTPHeader, "1")
			r.Header.Set(relay.InternalClientLabelHeader, "default")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := req("127.0.0.1:3000", "token", true); w.Code != 403 {
		t.Fatal(w)
	}
	if w := req("192.0.2.1:1234", "token", false); w.Code != 403 {
		t.Fatal(w)
	}
	if w := req("127.0.0.1:3000", "wrong", false); w.Code != 401 {
		t.Fatal(w)
	}
	if w := req("127.0.0.1:3000", "token", false); !strings.Contains(w.Body.String(), "INVALID_PARAMS") {
		t.Fatal(w)
	}
}

func TestLocalShareFile(t *testing.T) {
	s, _ := newTestServer(t, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, "Context")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	enabled := true
	s.cfg.Data.ContextRecords = &enabled
	entry := creds.ApiKeyEntry{Key: "local-key", Label: "phone-a"}
	s.credentialSet = creds.CredentialSet{DefaultEntry: &entry, Entries: []creds.ApiKeyEntry{entry}}
	name := "report.pdf"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	st := s.dataStore()
	st.Workspace = &data.Workspace{Dir: dir, Label: entry.Label}
	page, err := st.ListLocal(data.Filter{Source: data.RecordSource, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	o := page.Items[0]
	p := LocalShare{Request: shareintent.Request{Owner: shareintent.Owner(entry.Label, entry.Key, config.ResolveCloudHost(s.cfg)), RequestID: shareintent.NewID(), Targets: transfercloud.Targets{Scope: "members", To: []string{"mem_b"}}}, DataID: o.ID, SHA256: o.SHA256}
	calls := 0
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if r.URL.Path != "/pixiu/agent/v1/share-tasks" || r.Header.Get("X-Api-Key-Id") != entry.Key || json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != name || body["size"] != float64(7) || body["share_scope"] != "members" || body["sha256"] != nil || body["owner"] != nil || body["request_id"] != p.RequestID {
			t.Fatal(r.URL, body)
		}
		w := httptest.NewRecorder()
		fmt.Fprintf(w, `{"request_id":%q,"status":"waiting"}`, p.RequestID)
		return w.Result(), nil
	})
	check := func(in LocalShare, want string) {
		t.Helper()
		payload, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", "/local/share", bytes.NewReader(payload))
		r.RemoteAddr = "127.0.0.1:1001"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), entry.Key) {
			t.Fatalf("want %s: %s", want, w.Body.String())
		}
	}
	wrong := p
	wrong.Owner = "another-user"
	check(wrong, "AUTH_REQUIRED")
	wrong = p
	wrong.Targets = transfercloud.Targets{Scope: "all"}
	check(wrong, "INVALID_PARAMS")
	check(p, "waiting")
	p.Retry = true
	check(p, "waiting")
	if err := os.WriteFile(path, []byte("changed file"), 0600); err != nil {
		t.Fatal(err)
	}
	check(p, "RECORD_CONFLICT")
	p.SHA256 = ""
	check(p, "REQUEST_CONFLICT")
	s.credentialSet.Entries = append(s.credentialSet.Entries, creds.ApiKeyEntry{Label: "other", Key: "other-key"})
	if err := os.WriteFile(path, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	check(p, "waiting")
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestPrivateRecordShareWithoutContext(t *testing.T) {
	s, _ := newTestServer(t, "")
	off := false
	s.cfg.Data.ContextRecords = &off
	entry := creds.ApiKeyEntry{Key: "local-key", Label: "phone-a"}
	s.credentialSet = creds.CredentialSet{DefaultEntry: &entry, Entries: []creds.ApiKeyEntry{entry, {Label: "phone-b", Key: "other-key"}}}
	st := s.dataStore()
	name := "example.pdf"
	put := func(label string) data.Object {
		result, err := st.Put(strings.NewReader("file "+label), data.Metadata{Name: name, Source: data.RecordSource}, label)
		if err != nil {
			t.Fatal(err)
		}
		return result.Data
	}
	mine, other := put("phone-a"), put("phone-b")
	// A blob's display name can exceed the host filesystem component limit.
	// Seed that metadata directly to exercise sharing independently of ingestion.
	index := filepath.Join(st.Dir, "index.json")
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	longName := strings.Repeat("x", 252) + ".pdf"
	if err := os.WriteFile(index, bytes.ReplaceAll(raw, []byte(name), []byte(longName)), 0600); err != nil {
		t.Fatal(err)
	}
	name = longName
	matches, err := st.RecordFilesByName(name, entry.Label)
	if err != nil || len(matches) != 1 || matches[0].ID != mine.ID {
		t.Fatal(matches, err)
	}
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	calls := 0
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != name || body["size"] != float64(mine.SizeBytes) {
			t.Fatal(body)
		}
		w := httptest.NewRecorder()
		fmt.Fprintf(w, `{"request_id":%q,"status":"waiting"}`, body["request_id"])
		return w.Result(), nil
	})
	for _, tc := range []struct{ id, sha, want string }{{other.ID, "", "NOT_FOUND"}, {mine.ID, other.SHA256, "RECORD_CONFLICT"}, {mine.ID, mine.SHA256, "waiting"}} {
		p := LocalShare{Request: shareintent.Request{Owner: shareintent.Owner(entry.Label, entry.Key, config.ResolveCloudHost(s.cfg)), RequestID: shareintent.NewID(), Targets: transfercloud.Targets{Scope: "organization"}}, DataID: tc.id, SHA256: tc.sha}
		body, _ := json.Marshal(p)
		r := httptest.NewRequest("POST", "/local/share", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1001"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("want %s: %s", tc.want, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}
