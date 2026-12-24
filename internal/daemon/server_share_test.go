package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/recording"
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
		if f, _, code := openArtifact(home, "/out/link"); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Fatal("symlink escaped")
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Link(filepath.Join(home, "outside"), filepath.Join(allowed, "hardlink")); err != nil {
			t.Fatal(err)
		}
		if f, _, code := openArtifact(home, "/out/hardlink"); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Fatal("hard link bypassed file checks")
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(".", alias); err == nil {
		if f, _, code := openArtifact(home, "/alias/outside"); f != nil || code != "FILE_ACCESS_DENIED" {
			t.Fatal("symlinked root escaped")
		}
	}
	for _, p := range []string{"", "/", "out/a", "/home/admin/out/a", "https://example.com"} {
		if artifactRelativePath(p) != "" {
			t.Errorf("accepted %q", p)
		}
	}
	for _, p := range []string{"/out", "/../../etc/passwd", "/out/../.yoooclaw/credentials.json", "/out/../Context/private.txt"} {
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
	for _, p := range []string{"/report.pdf", "/WuyingArtifacts/session/报告.pdf", "/workspace/output/result.md"} {
		dest := filepath.Join(home, p[1:])
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		f, size, code := openArtifact(home, "//tmp/./..//"+p[1:])
		if code != "" || f == nil {
			t.Fatalf("open %q: %s", p, code)
		}
		f.Close()
		if size != 4 {
			t.Fatalf("size = %d", size)
		}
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
	for _, target := range []string{`"shareScope":"organization"`, `"shareScope":"all"`, `"shareScope":"members","shareTo":["mem_b"]`} {
		resp := asClient(t, "POST", ts.URL+"/gateway/files.share", "unbound", `{"filePath":"/out/doc","requestId":"550e8400-e29b-41d4-a716-446655440000",`+target+`}`)
		if resp["error"].(map[string]any)["code"] != "AUTH_REQUIRED" {
			t.Fatal(resp)
		}
	}
	for _, fields := range []string{
		`"shareTo":["mem_b"]`, `"shareScope":"members"`, `"shareScope":"members","shareTo":[]`,
		`"shareScope":"all","shareTo":null`, `"shareScope":"organization","shareTo":[]`, `"shareScope":"all","shareTo":["mem_b"]`,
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
