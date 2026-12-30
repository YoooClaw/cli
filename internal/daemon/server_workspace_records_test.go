package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/paths"
)

func newWorkspaceServer(t *testing.T) (*server, string) {
	t.Helper()
	s, _ := newTestServer(t, "owner")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	enabled := true
	s.cfg.Data.ContextRecords = &enabled
	s.credentialSet = creds.CredentialSet{Entries: []creds.ApiKeyEntry{{Label: "a", Key: "key-a"}}}
	return s, filepath.Join(home, "Context")
}

func TestWorkspaceRoundTrip(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	call := func(method string, body any) map[string]any {
		return recordData(t, recordCall(t, s, "a", method, body, true))
	}
	list := func(query, cursor string) map[string]any {
		return call("data.list", map[string]any{"source": data.RecordSource, "limit": 1, "query": query, "cursor": cursor})
	}
	get := func(id string) map[string]any { return call("data.get", map[string]string{"id": id}) }
	// Linux includes legacy records in reads, but a gateway request never moves them.
	old, err := s.dataStore().Put(strings.NewReader("private"), data.Metadata{Source: data.RecordSource, Name: "old.txt"}, "a")
	if err != nil {
		t.Fatal(err)
	}
	legacyCount := 0
	if runtime.GOOS == "linux" {
		legacyCount = 1
	}
	if len(list("", "")["items"].([]any)) != legacyCount {
		t.Fatal("unexpected legacy record visibility")
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = s.dataStore().Show(old.Data.ID, "a"); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 16, 9, 18, 31, 0, time.Local)
	name := when.Format("2006-01-02-150405") + ".md"
	body := strings.Repeat("字", 900) + "正文关键字"
	m := map[string]any{"source": data.RecordSource, "name": "record.txt", "idempotencyKey": "first", "capturedAt": when, "contentBase64": base64.StdEncoding.EncodeToString([]byte(body)), "meta": map[string]any{"kind": "text", "batchId": "b"}}
	o := call("data.write", m)
	id := o["id"].(string)
	if id != fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:16] || o["name"] != name || o["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) || o["sizeBytes"] != float64(len(body)) {
		t.Fatal(o)
	}
	if call("data.write", m)["id"] != id {
		t.Fatal("retry duplicated")
	}
	if got := get(id); got["meta"].(map[string]any)["batchId"] != "b" || got["blobPath"] != nil {
		t.Fatal(got)
	}
	m["idempotencyKey"] = "second"
	if o2 := call("data.write", m); o2["name"] != strings.TrimSuffix(name, ".md")+" (1).md" {
		t.Fatal(o2)
	}
	if err = os.WriteFile(filepath.Join(dir, "web.txt"), []byte("正文关键字"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, ".hidden"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err = os.Symlink(filepath.Join(dir, name), filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	first := list("正文关键字", "")
	if first["nextCursor"] == "" {
		t.Fatal(first)
	}
	last := list("正文关键字", first["nextCursor"].(string))
	if last["nextCursor"] != "" || len(last["items"].([]any)) != 1 {
		t.Fatal(last)
	}
	web := list("WEB", "")["items"].([]any)[0].(map[string]any)
	if web["name"] != "web.txt" || web["mediaType"] == "" || web["meta"].(map[string]any)["kind"] != "file" {
		t.Fatal(web)
	}
	if web["sha256"] != get(web["id"].(string))["sha256"] {
		t.Fatal(web)
	}
	page := call("data.list", map[string]string{"source": data.RecordSource})
	want := 4 + legacyCount
	if runtime.GOOS != "windows" {
		want++
	}
	if len(page["items"].([]any)) != want {
		t.Fatal("unexpected files visible")
	}
	if w := recordCall(t, s, "other", "data.get", map[string]any{"id": id}, false); w.Code != 404 {
		t.Fatal("cross label")
	}
	for _, other := range []string{"other", "local", "default"} {
		p := recordData(t, recordCall(t, s, other, "data.list", map[string]string{"source": data.RecordSource}, false))
		if len(p["items"].([]any)) != 0 {
			t.Fatal("cross label list")
		}
	}
	if err = os.WriteFile(filepath.Join(dir, name), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if o := get(id); o["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("edited"))) {
		t.Fatal(o)
	}
	if call("data.resolve", map[string]string{"idempotencyKey": "first"})["object"] != nil {
		t.Fatal("stale receipt")
	}
	if err = os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if w := recordCall(t, s, "a", "data.get", map[string]string{"id": id}, false); w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestWorkspaceUpload(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Report.pdf"), []byte("web"), 0600); err != nil {
		t.Fatal(err)
	}
	raw := bytes.Repeat([]byte{0x55, 0xfe}, data.ChunkBytes/2+10)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	call := func(method string, body any) map[string]any {
		return recordData(t, recordCall(t, s, "a", method, body, true))
	}
	begin := map[string]any{"source": data.RecordSource, "name": "report.pdf", "meta": map[string]any{"kind": "file"}, "sizeBytes": len(raw), "sha256": digest, "idempotencyKey": "k"}
	st := call("data.upload.begin", begin)
	id := st["uploadId"]
	req := map[string]any{"uploadId": id}
	chunk := map[string]any{"uploadId": id, "offset": 0, "contentBase64": base64.StdEncoding.EncodeToString(raw[:data.ChunkBytes])}
	if call("data.upload.chunk", chunk)["offset"] != float64(data.ChunkBytes) {
		t.Fatal("offset")
	}
	if w := recordCall(t, s, "a", "data.upload.chunk", chunk, true); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w := recordCall(t, s, "a", "data.upload.commit", req, true); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatal("partial visible", entries)
	}
	resolve := func() map[string]any { return call("data.resolve", map[string]string{"idempotencyKey": "k"}) }
	if resolve()["upload"].(map[string]any)["offset"] != float64(data.ChunkBytes) {
		t.Fatal("lost offset")
	}
	chunk["offset"] = data.ChunkBytes
	chunk["contentBase64"] = base64.StdEncoding.EncodeToString(raw[data.ChunkBytes:])
	call("data.upload.chunk", chunk)
	done := call("data.upload.commit", req)
	if done["state"] != "succeeded" || done["offset"] != float64(len(raw)) {
		t.Fatal(done)
	}
	oid := done["objectId"]
	if call("data.upload.commit", req)["objectId"] != oid || call("data.upload.begin", begin)["objectId"] != oid {
		t.Fatal("retry")
	}
	if resolve()["object"].(map[string]any)["id"] != oid {
		t.Fatal("lost object")
	}
	if got := call("data.get", map[string]any{"id": oid}); got["sha256"] != digest || got["name"] != "report (1).pdf" {
		t.Fatal(got)
	}
	var actual []byte
	for i := 0; i < 2; i++ {
		p := call("data.content", map[string]any{"id": oid, "offset": len(actual), "limit": data.ChunkBytes})
		b, err := base64.StdEncoding.DecodeString(p["contentBase64"].(string))
		if err != nil || p["sha256"] != digest || p["eof"] != (i == 1) || p["nextOffset"] != float64(len(actual)+len(b)) {
			t.Fatal(err, p["nextOffset"])
		}
		actual = append(actual, b...)
	}
	if !bytes.Equal(raw, actual) {
		t.Fatal("different bytes")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatal("orphaned files", entries)
	}
	if err := os.Remove(filepath.Join(dir, "report (1).pdf")); err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p["object"] != nil || p["upload"] != nil {
		t.Fatal("stale upload", p)
	}
}

func TestWorkspaceGatewayBoundaries(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	// Use auto-detection when this suite runs on a Wuying host.
	if runtime.GOOS == "linux" && wuyingRecordHost("/") {
		s.cfg.Data.ContextRecords = nil
	}
	call := func(method string, b any) map[string]any {
		return recordData(t, recordCall(t, s, "a", method, b, false))
	}
	write := map[string]any{"name": "raw.txt", "source": "other", "contentBase64": "YQ=="}
	ordinary := call("data.write", write)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("unexpected Context")
	}
	write["source"] = data.RecordSource
	write["capturedAt"] = "bad-date"
	write["meta"] = map[string]any{"kind": "text"}
	item := call("data.write", write)
	if !strings.HasSuffix(item["name"].(string), ".md") {
		t.Fatal(item)
	}
	if _, err := os.Stat(filepath.Join(dir, item["name"].(string))); err != nil {
		t.Fatal(err)
	}
	if call("data.get", map[string]any{"id": ordinary["id"]})["name"] != "raw.txt" {
		t.Fatal("generic object changed")
	}
	begin := map[string]any{"name": "bad.pdf", "source": data.RecordSource, "sizeBytes": 1, "sha256": strings.Repeat("0", 64), "idempotencyKey": "bad"}
	upload := call("data.upload.begin", begin)
	req := map[string]any{"uploadId": upload["uploadId"], "offset": 0, "contentBase64": "YQ=="}
	call("data.upload.chunk", req)
	if w := recordCall(t, s, "a", "data.upload.commit", req, false); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	call("data.upload.abort", req)
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatal(entries)
	}
	s.credentialSet.Entries = append(s.credentialSet.Entries, creds.ApiKeyEntry{Label: "b", Key: "key-b"})
	s.credentialSet.DefaultEntry = &s.credentialSet.Entries[0]
	if w := recordCall(t, s, "a", "data.content", map[string]any{"id": item["id"]}, false); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	for _, active := range []int{0, 1} {
		s.credentialSet.DefaultEntry = &s.credentialSet.Entries[active]
		if w := recordCall(t, s, "b", "data.content", map[string]any{"id": item["id"]}, false); w.Code != 404 {
			t.Fatal("cross-account access", w.Body.String())
		}
	}
}

func TestWorkspaceAcrossProfiles(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	root := t.TempDir()
	s.ctx.Paths = paths.ForRoot(root, "test")
	item := recordData(t, recordCall(t, s, "a", "data.write", map[string]any{"source": data.RecordSource, "name": "shared.pdf", "contentBase64": "YQ=="}, false))
	path := filepath.Join(dir, "shared.pdf")
	if b, err := os.ReadFile(path); err != nil || string(b) != "a" {
		t.Fatal(err, string(b))
	}
	for _, profile := range []string{"prod", "default"} {
		s.ctx.Paths = paths.ForRoot(root, profile)
		got := recordData(t, recordCall(t, s, "a", "data.content", map[string]any{"id": item["id"]}, false))
		if got["contentBase64"] != "YQ==" {
			t.Fatal(profile, got)
		}
	}
}

func TestWorkspaceAppRecordPageLimit(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 51 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.txt", i)), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method string, body any) map[string]any {
		return recordData(t, recordCall(t, s, "a", method, body, true))
	}
	if got := call("data.capabilities", map[string]any{})["maxListLimit"]; fmt.Sprint(got) != "50" {
		t.Fatal(got)
	}
	params := map[string]any{"source": data.RecordSource, "limit": 501}
	first := call("data.list", params)
	if len(first["items"].([]any)) != 50 || first["nextCursor"] == "" {
		t.Fatal("expected 50 and a cursor")
	}
	params["cursor"] = first["nextCursor"]
	if len(call("data.list", params)["items"].([]any)) != 1 {
		t.Fatal("missing final record")
	}
}
