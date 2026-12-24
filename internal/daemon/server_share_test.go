package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

type mockShare struct {
	released chan struct{}
	finished chan string
	summary  string
}

func (m *mockShare) Accept(_ context.Context, in transfercloud.ShareRequest) (transfercloud.Accepted, error) {
	return transfercloud.Accepted{RequestID: in.RequestID, Status: "processing", Challenge: "one"}, nil
}

func (m *mockShare) RunShare(ctx context.Context, in transfercloud.ShareRequest, a transfercloud.Accepted, f *os.File) {
	<-m.released
	data, _ := io.ReadAll(f)
	if ctx.Err() != nil {
		m.finished <- "cancelled"
		return
	}
	m.finished <- in.Name + ":" + string(data)
}

func (m *mockShare) ShareSummary(_ context.Context, rid, title, text string, to transfercloud.Targets) (transfercloud.TextReceipt, error) {
	m.summary = text
	return transfercloud.TextReceipt{RequestID: rid, ID: "ast_text", Created: "2026-12-15T12:00:00Z"}, nil
}

func TestShareArtifactRoot(t *testing.T) {
	home := t.TempDir()
	allowed := filepath.Join(home, "out")
	if err := os.Mkdir(allowed, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "outside"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(allowed, "link")); err == nil {
		f, _, code := openArtifact(home, "/out/link")
		if code != "" {
			t.Fatal(code)
		}
		f.Close()
		if f, _, code := openArtifact(allowed, "/link"); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Fatal("symlink escaped configured prefix")
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Link(filepath.Join(home, "outside"), filepath.Join(allowed, "hardlink")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"/out/hardlink", "/outside"} {
			f, _, code := openArtifact(home, name)
			if code != "" {
				t.Fatal(name, code)
			}
			raw, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(raw) != "secret" {
				t.Fatal(name, err)
			}
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(t.TempDir(), alias); err == nil {
		if err := os.WriteFile(filepath.Join(alias, "external"), []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
		if f, _, code := openArtifact(home, "/alias/external"); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Fatal("symlinked root escaped")
		}
	}
	for _, p := range []string{"", "/", "https://example.com"} {
		if artifactRelativePath(p) != "" {
			t.Errorf("accepted %q", p)
		}
	}
	for _, p := range []string{"/out", "/../../outside.pdf"} {
		if f, _, code := openArtifact(home, p); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Errorf("expected denial for %q, got %q", p, code)
		}
	}
	for _, p := range []string{"/out/missing", "/missing/file"} {
		if f, _, code := openArtifact(home, p); f != nil || code != "NOT_FOUND" {
			t.Errorf("expected missing file for %q, got %q", p, code)
		}
	}
}

func TestShareArtifactWithoutDirectoryConfig(t *testing.T) {
	home := t.TempDir()
	for _, p := range []string{
		"/report.pdf", "/WuyingArtifacts/session/报告.pdf", "/workspace/output/result.md",
		"/workspace/.cache/output.pdf", "/.hermes/output.pdf", "/.claude/session/.report.pdf",
		"/.result.md", "/output/.report.pdf", "/Context/notes.md", "/context/other.pdf",
	} {
		dest := filepath.Join(home, p[1:])
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, input := range []string{p, "//tmp/./..//" + p[1:], dest} {
			f, size, code := openArtifact(home, input)
			if code != "" || f == nil {
				t.Fatalf("open %q: %s", input, code)
			}
			b, err := io.ReadAll(f)
			f.Close()
			if err != nil || size != 4 || string(b) != "test" {
				t.Fatal(input, err, size)
			}
		}
	}
}

func TestArtifactSymlinkToHiddenOutput(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, ".hermes")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, ".result.md")
	if err := os.WriteFile(file, []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(dir, "result.md")); err != nil {
		t.Skip(err)
	}
	f, _, code := openArtifact(dir, "/result.md")
	if code != "" {
		t.Fatal(code)
	}
	defer f.Close()
	if got, err := io.ReadAll(f); err != nil || string(got) != "report" {
		t.Fatal(err, string(got))
	}
}

func TestFileShareOutlivesRPC(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "out")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "foo.pdf"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &mockShare{released: make(chan struct{}), finished: make(chan string, 2)}
	s := new(server)
	ctx, cancel := context.WithCancel(t.Context())
	for range 2 {
		w := httptest.NewRecorder()
		s.acceptArtifact(ctx, w, c, shareParams{RequestID: "req", FilePath: "/out//work/../foo.pdf"}, transfercloud.Targets{Scope: "organization"}, home)
		var result map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		got := gatewayData(t, result)
		if got["status"] != "processing" || got["requestId"] != "req" || len(got) != 2 {
			t.Fatal(got)
		}
	}
	cancel()
	close(c.released)
	select {
	case got := <-c.finished:
		if got != "foo.pdf:test" {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("did not run")
	}
	select {
	case <-c.finished:
		t.Fatal("duplicate task")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestRecordingShareSummary(t *testing.T) {
	srv, ts := newTestServer(t, "")
	for _, method := range []string{"files.share", "recordings.share"} {
		if !slices.Contains(gatewayMethodNames(), method) {
			t.Fatal(method)
		}
	}
	withCaptureRecordings(t, srv)
	for source, st := range map[string]*recording.Storage{recording.SourceMobileApp: withRecordings(t, srv), recording.SourceCaptureApp: srv.captureRecordingStorage} {
		seedExportableRecording(t, st, "rec_same", "phone-a")
		if err := os.WriteFile(filepath.Join(st.SummariesDir(), "s.md"), []byte("summary-"+source), 0600); err != nil {
			t.Fatal(err)
		}
		if err := st.SetSummaryFile("rec_same", "s.md"); err != nil {
			t.Fatal(err)
		}
	}
	for _, prefix := range []string{"", `"requestId":"bad",`, `"requestId":null,`} {
		r := asClient(t, "POST", ts.URL+"/gateway/recordings.share", "phone-a", `{`+prefix+`"recordingId":"rec_same","sourceType":"mobile_app","shareScope":"all"}`)
		if r["ok"] != false || r["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
			t.Fatal(r)
		}
	}
	for _, source := range []string{"", "all", "bogus"} {
		r := asClient(t, "POST", ts.URL+"/gateway/recordings.share", "phone-a", `{"requestId":"550e8400-e29b-41d4-a716-446655440001","recordingId":"rec_same","sourceType":"`+source+`","shareScope":"organization"}`)
		if r["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
			t.Fatal(r)
		}
	}
	for _, source := range []string{recording.SourceMobileApp, recording.SourceCaptureApp} {
		c := new(mockShare)
		w := httptest.NewRecorder()
		srv.shareRecording(t.Context(), w, authResult{clientLabel: "phone-a", authKind: "relay-api-key"}, shareParams{RequestID: "550e8400-e29b-41d4-a716-446655440001", SourceType: source, RecordingID: "rec_same"}, c, transfercloud.Targets{Scope: "organization"})
		var v struct {
			OK   bool              `json:"ok"`
			Data map[string]string `json:"data"`
		}
		if json.Unmarshal(w.Body.Bytes(), &v) != nil || !v.OK || v.Data["requestId"] != "550e8400-e29b-41d4-a716-446655440001" || v.Data["assetId"] != "ast_text" || c.summary != "summary-"+source {
			t.Fatal(source, w.Body.String())
		}
	}
	r := asClient(t, "POST", ts.URL+"/gateway/recordings.share", "phone-b", `{"requestId":"550e8400-e29b-41d4-a716-446655440001","recordingId":"rec_same","sourceType":"mobile_app","shareScope":"organization"}`)
	if r["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatal(r)
	}
}

func TestShareBridgeTargets(t *testing.T) {
	_, ts := newTestServer(t, "")
	for _, target := range []string{`"shareScope":"all","shareTo":null`, `"shareScope":"organization","shareTo":[]`, `"shareScope":"organization"`, `"shareScope":"all"`, `"shareScope":"members","shareTo":["mem_b"]`} {
		resp := asClient(t, "POST", ts.URL+"/gateway/files.share", "unbound", `{"filePath":"/out/doc","requestId":"550e8400-e29b-41d4-a716-446655440000",`+target+`}`)
		if resp["error"].(map[string]any)["code"] != "AUTH_REQUIRED" {
			t.Fatal(resp)
		}
	}
	for _, fields := range []string{
		`"shareTo":["mem_b"]`, `"shareScope":"members"`, `"shareScope":"members","shareTo":[]`,
		`"shareScope":"all","shareTo":["mem_b"]`,
		`"shareScope":"all","shareOrg":true`, `"shareScope":"other"`, `"shareAll":true`,
	} {
		resp := asClient(t, "POST", ts.URL+"/gateway/recordings.share", "phone-a", `{"requestId":"550e8400-e29b-41d4-a716-446655440001","recordingId":"rec_same","sourceType":"mobile_app",`+fields+`}`)
		if resp["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
			t.Fatal(resp)
		}
	}
}

func TestShareConflictUsesGatewayError(t *testing.T) {
	w := httptest.NewRecorder()
	shareGatewayError(w, transfercloud.ShareError("REQUEST_CONFLICT"))
	var got struct {
		OK    *bool             `json:"ok"`
		Error map[string]string `json:"error"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.OK == nil || *got.OK || got.Error["code"] != "REQUEST_CONFLICT" || got.Error["message"] == "" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestShareMissingTaskEndpointPromptsUpgrade(t *testing.T) {
	w := httptest.NewRecorder()
	shareGatewayError(w, transfercloud.ShareError("METHOD_NOT_FOUND"))
	var got struct {
		OK    *bool             `json:"ok"`
		Error map[string]string `json:"error"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.OK == nil || *got.OK || got.Error["code"] != "METHOD_NOT_FOUND" || !strings.Contains(got.Error["message"], "upgrade Pixiu") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestConfiguredArtifactPrefix(t *testing.T) {
	s := new(server)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if s.artifactPrefix() != home {
		t.Fatal(s.artifactPrefix())
	}
	dir := t.TempDir()
	s.cfg.Data.ArtifactPrefix = dir + string(filepath.Separator)
	file := filepath.Join(dir, "report.pdf")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"/report.pdf", "report.pdf", filepath.ToSlash(file)} {
		f, size, code := openArtifact(s.artifactPrefix(), raw)
		if code != "" || size != 0 {
			t.Fatal(raw, code)
		}
		f.Close()
	}
	root := filepath.VolumeName(dir) + string(filepath.Separator)
	f, _, code := openArtifact(root, file)
	if code != "" {
		t.Fatal("explicit filesystem root", code)
	}
	f.Close()
	if f, _, code := openArtifact("relative", "/report.pdf"); f != nil || code == "" {
		t.Fatal("relative prefix")
	}
}

// The accepting server sees the original metadata, even when it exceeds
// earlier client-side limits. The transport never uploads these test files.
func TestAppForwardsShareMetadataToPixiu(t *testing.T) {
	s, ts := newTestServer(t, "")
	root := t.TempDir()
	s.cfg.Data.ArtifactPrefix = root
	entry := creds.ApiKeyEntry{Label: "phone-a", Key: "test-a"}
	s.credentialSet = creds.CredentialSet{DefaultEntry: &entry, Entries: []creds.ApiKeyEntry{entry, {Label: "phone-b", Key: "test-b"}}}
	members := make([]string, 7500)
	for i := range members {
		members[i] = fmt.Sprintf("mem_%d", i)
	}
	const rid = "550e8400-e29b-41d4-a716-446655440001"
	name := " report.pdf"
	if runtime.GOOS != "windows" {
		name += " "
	}
	if err := os.Mkdir(filepath.Join(root, "Context"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "Context", name)
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	type post struct {
		transfercloud.ShareRequest
		key string
	}
	received := make(chan post, 2)
	http.DefaultTransport = acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme == "http" {
			return saved.RoundTrip(r)
		}
		var body transfercloud.ShareRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		received <- post{body, r.Header.Get("X-Api-Key-Id")}
		w := httptest.NewRecorder()
		w.WriteHeader(400)
		return w.Result(), nil
	})
	override := t.TempDir()
	other := filepath.Join(override, "Context", name)
	if err := os.Mkdir(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("one-off"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, prefix string
		size         int64
		account      int
	}{
		{"/Context/" + name, override, 7, 0},
		{other, override, 7, 1},
		{"/Context/" + name, "relative", -1, 0},
		{"/Context/" + name, "", 0, 0},
		{"/Context/" + name, "", (1 << 30) + 1, 1},
	} {
		sender := s.credentialSet.Entries[tc.account]
		args := map[string]any{"filePath": tc.path, "requestId": rid, "shareScope": "members", "shareTo": members}
		if tc.prefix != "" {
			args["artifactPrefix"] = tc.prefix
		} else if err := os.Truncate(file, tc.size); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(args)
		resp := asClient(t, "POST", ts.URL+"/gateway/files.share", sender.Label, string(payload))
		if tc.size < 0 {
			if resp["ok"] != false || len(received) != 0 {
				t.Fatal("invalid override must not fall back to configured directory", resp)
			}
			continue
		}
		select {
		case got := <-received:
			if got.key != sender.Key || got.Name != name || got.Size != tc.size || len(got.To) != len(members) || resp["ok"] != false {
				t.Fatal(got, resp)
			}
		default:
			t.Fatal("request did not reach Pixiu", resp)
		}
	}
}

func TestRecordingShareDoesNotTruncate(t *testing.T) {
	s, _ := newTestServer(t, "")
	id := strings.Repeat("r", 210)
	st := withRecordings(t, s)
	seedExportableRecording(t, st, id, "phone-a")
	content := strings.Repeat("x", 1<<20+1)
	if err := os.WriteFile(filepath.Join(st.SummariesDir(), "summary.txt"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSummaryFile(id, "summary.txt"); err != nil {
		t.Fatal(err)
	}
	c := new(mockShare)
	w := httptest.NewRecorder()
	s.shareRecording(t.Context(), w, authResult{clientLabel: "phone-a", authKind: "relay-api-key"}, shareParams{RecordingID: id, SourceType: recording.SourceMobileApp}, c, transfercloud.Targets{Scope: "organization"})
	if c.summary != content {
		t.Fatal("expected complete text summary", len(c.summary), w.Body.String())
	}
}

func TestShareRecordStorageScope(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	s.cfg.Data.ContextRecords = nil
	if got := recordWorkspaceDir(s.cfg); (got == dir) != (runtime.GOOS == "linux" && wuyingRecordHost("/")) {
		t.Fatal("auto storage", got)
	}
	on := true
	s.cfg.Data.ContextRecords = &on
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"visible.pdf", ".hidden.pdf", "nested/file.pdf"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	body := map[string]any{"source": data.RecordSource}
	page := recordData(t, recordCall(t, s, "a", "data.list", body, false))
	if items := page["items"].([]any); len(items) != 3 {
		t.Fatal(page)
	}
}

func TestShareKeyRespectsCaller(t *testing.T) {
	s, _ := newTestServer(t, "")
	primary := creds.ApiKeyEntry{Label: "a", Key: "key-a"}
	s.credentialSet = creds.CredentialSet{DefaultEntry: &primary, Entries: []creds.ApiKeyEntry{primary, {Label: "b", Key: "key-b"}}}
	for _, kind := range []string{"relay-api-key", "http-api-key"} {
		for label, want := range map[string]string{"a": "key-a", "b": "key-b", "legacy": "", "default": "", "local": "", "": ""} {
			if s.shareKey(authResult{clientLabel: label, authKind: kind}) != want {
				t.Errorf("unexpected key for %s/%s", kind, label)
			}
		}
	}
	for _, kind := range []string{"local", "gateway-token"} {
		if s.shareKey(authResult{clientLabel: "local", authKind: kind}) != primary.Key {
			t.Errorf("missing local key for %s", kind)
		}
	}
}

func TestShareNestedTextRecord(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	st := s.dataStore()
	st.Workspace = &data.Workspace{Dir: dir, Label: "a"}
	const name = "2026-01-02-030405.md"
	for _, sub := range []string{"nested", ".hidden"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, name), []byte(sub), 0600); err != nil {
			t.Fatal(err)
		}
	}
	items, err := st.RecordFilesByName(name, "a")
	if err != nil || len(items) != 2 || items[0].ID == items[1].ID {
		t.Fatal(items, err)
	}
	got := map[string]bool{}
	for _, item := range items {
		c := new(mockShare)
		w := httptest.NewRecorder()
		s.shareDataFile(t.Context(), w, c, st, "a", LocalShare{Request: shareintent.Request{RequestID: shareintent.NewID(), Owner: "active", Targets: transfercloud.Targets{Scope: "organization"}}, DataID: item.ID})
		if !strings.Contains(w.Body.String(), "ast_text") {
			t.Fatal(w.Body.String())
		}
		got[c.summary] = true
	}
	if !got["nested"] || !got[".hidden"] {
		t.Fatal(got)
	}
}

func TestPrivateUnnamedTextShareByID(t *testing.T) {
	s, _ := newTestServer(t, "")
	st := s.dataStore()
	saved, err := st.Put(strings.NewReader("legacy body"), data.Metadata{Source: data.RecordSource, MIME: "text/plain"}, "a")
	if err != nil {
		t.Fatal(err)
	}
	c := new(mockShare)
	w := httptest.NewRecorder()
	s.shareDataFile(t.Context(), w, c, st, "a", LocalShare{Request: shareintent.Request{RequestID: shareintent.NewID(), Owner: "active", Targets: transfercloud.Targets{Scope: "organization"}}, DataID: saved.Data.ID})
	if c.summary != "legacy body" || !strings.Contains(w.Body.String(), "ast_text") {
		t.Fatal(w.Body.String(), saved.Data)
	}
}
