package transfercloud

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YoooClaw/cli/internal/errs"
)

func shareServer(t *testing.T, h http.HandlerFunc) *ShareClient {
	t.Helper()
	c := NewShareClient("cli-key", "api.example")
	c.client.http = mockOSSClient(t, h).http
	return c
}

const sentText = `{"id":"ast_1","kind":"share","category":"text","share_scope":"members","title":"review","preview":"private body","uploader":"Li","content":"private body","created_at":"2026-12-14T08:30:00Z","shared_at":"2026-12-15T01:30:00Z","template_id":"internal","share_to":[{"id":"mem_hidden","name":"Sun"}],"source_agent":"app","can_reshare":true}`

func TestUntitledShare(t *testing.T) {
	const rid = "550e8400-e29b-41d4-a716-446655440000"
	asset := strings.Replace(sentText, `"title":"review","preview":"private body"`, `"preview":"周五见"`, 1)
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["content"] != "周五见" {
				t.Error(err, in)
			}
			if _, ok := in["title"]; ok {
				t.Error("blank title should be omitted")
			}
			fmt.Fprintf(w, `{"request_id":"%s","id":"ast_1","created_at":"2026-12-15T10:20:00Z"}`, rid)
		case r.URL.Path == "/pixiu/agent/v1/assets":
			if r.URL.Query().Get("keyword") != "Li" {
				t.Error("missing sender keyword")
			}
			fmt.Fprintf(w, `{"scope":"received","assets":[%s],"has_more":false}`, asset)
		default:
			io.WriteString(w, asset)
		}
	})
	if _, err := c.ShareSummary(t.Context(), rid, "  ", "周五见", Targets{Scope: "organization"}); err != nil {
		t.Fatal(err)
	}
	list, err := c.ListShares(t.Context(), ShareFilter{Scope: "received", Keyword: " Li ", Limit: 1})
	raw, _ := json.Marshal(list)
	if err != nil || string(raw) != `{"items":[{"canReshare":true,"id":"ast_1","preview":"周五见","sender":"Li","time":"2026-12-15T01:30:00Z","category":"text"}]}` {
		t.Fatal(err, string(raw))
	}
	d, err := c.GetShare(t.Context(), "ast_1", false, false)
	raw, _ = json.Marshal(d)
	if err != nil || string(raw) != `{"canReshare":true,"sender":"Li","content":"private body"}` {
		t.Fatal(err, string(raw))
	}
}

func TestShareReadAcrossPages(t *testing.T) {
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("X-Api-Key-Id") != "cli-key" {
			t.Error("missing Pixiu auth")
		}
		q := r.URL.Query()
		if r.URL.Path != "/pixiu/agent/v1/assets" || q.Get("scope") != "received" || q.Get("category") != "text" || q.Get("keyword") != "VIEW" || q.Get("from") != "2026-12-14T16:00:00Z" || q.Get("to") != "2026-12-15T16:00:00Z" {
			t.Error(r.URL.Path, q)
		}
		switch q.Get("cursor") {
		case "":
			fmt.Fprintf(w, `{"scope":"received","assets":[%s,%s],"has_more":true,"next_cursor":"private+/="}`, strings.ReplaceAll(strings.Replace(sentText, "ast_1", "ast_2", 1), "Li", "Wu"), sentText)
		case "private+/=":
			fmt.Fprintf(w, `{"scope":"received","assets":[%s],"has_more":false}`, strings.Replace(sentText, "ast_1", "ast_3", 1))
		default:
			t.Errorf("bad cursor %s", r.URL.RawQuery)
		}
	})
	start := time.Date(2026, 12, 15, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	f := ShareFilter{Scope: "received", Category: "text", Sender: "li", Keyword: "VIEW", From: start, To: start.AddDate(0, 0, 1), Limit: 1}
	result, err := c.ListShares(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if string(raw) != `{"items":[{"canReshare":true,"id":"ast_1","title":"review","preview":"private body","sender":"Li","time":"2026-12-15T01:30:00Z","category":"text"}],"more":true}` {
		t.Fatal(string(raw))
	}
	f.Offset = 1
	result, err = c.ListShares(t.Context(), f)
	if err != nil || len(result.Items) != 1 || result.Items[0].ID != "ast_3" || result.More {
		t.Fatal(result, err)
	}
	if n, err := c.CountShares(t.Context(), f); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestShareOrganizationScope(t *testing.T) {
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "organization" {
			t.Error("lost organization scope", r.URL)
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			fmt.Fprintf(w, `{"scope":"organization","assets":[%s],"has_more":true,"next_cursor":"next"}`, sentText)
		case "next":
			own := strings.NewReplacer(`"ast_1"`, `"ast_2","mine":true`, `"members"`, `"organization"`).Replace(sentText)
			fmt.Fprintf(w, `{"scope":"organization","assets":[%s],"has_more":false}`, own)
		default:
			t.Error("unexpected cursor", r.URL)
		}
	})
	f := ShareFilter{Scope: "organization"}
	list, err := c.ListShares(t.Context(), f)
	if err != nil || len(list.Items) != 2 || list.Items[0].ID != "ast_1" || list.Items[1].ID != "ast_2" || list.More {
		t.Fatal(list, err)
	}
	if n, err := c.CountShares(t.Context(), f); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestShareOrganizationDenied(t *testing.T) {
	for reason, code := range map[string]string{
		"需要本组织管理员身份":  "YOOOCLAW_SHARE_ADMIN_REQUIRED",
		"当前账号未加入任何组织": "YOOOCLAW_SHARE_NO_ORGANIZATION",
		"其他原因":        "YOOOCLAW_SHARE_FORBIDDEN",
	} {
		c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("scope") != "organization" {
				t.Error("must not silently change scope", r.URL)
			}
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"error":%q}`, reason)
		})
		_, err := c.CountShares(t.Context(), ShareFilter{Scope: "organization"})
		var failure *errs.Error
		if !errors.As(err, &failure) || failure.Code != code {
			t.Errorf("expected %s for %q, got %v", code, reason, err)
		}
	}
}

func TestShareReadDetailAndProgress(t *testing.T) {
	const id = "550e8400-e29b-41d4-a716-446655440000"
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pixiu/agent/v1/assets/ast_1":
			if r.URL.Query().Get("scope") != "organization" {
				t.Error("missing admin scope")
			}
			io.WriteString(w, sentText)
		case "/pixiu/agent/v1/share-tasks/" + id:
			fmt.Fprintf(w, `{"request_id":"%s","status":"completed","asset_id":"ast_1","reused":true,"challenge":"hidden"}`, id)
		default:
			t.Error("unexpected request")
		}
	})
	for _, wantNames := range []bool{false, true} {
		d, e := c.GetShare(t.Context(), "ast_1", true, wantNames)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(d)
		expected := `{"canReshare":true,"title":"review","sender":"Li","content":"private body"}`
		if wantNames {
			expected = `{"canReshare":true,"title":"review","sender":"Li","audience":"members","recipients":["Sun"]}`
		}
		if string(b) != expected {
			t.Fatal(string(b))
		}
	}
	st, e := c.ShareStatus(t.Context(), id)
	b, _ := json.Marshal(st)
	if e != nil || string(b) != `{"status":"completed","assetId":"ast_1"}` {
		t.Fatal(string(b), e)
	}
	if _, e = c.GetShare(t.Context(), "ast_1/../bad", false, false); e == nil {
		t.Fatal("accepted path")
	}
	if _, e = c.ShareStatus(t.Context(), "ast_1"); e == nil {
		t.Fatal("accepted asset id")
	}
}

func TestShareNeverReturnsPartialOrUnscopedRows(t *testing.T) {
	for _, body := range []string{`{"assets":[]}`, `{"scope":"sent","assets":[],"has_more":false}`, `{"scope":"received","has_more":true,"next_cursor":"stuck","assets":[` + sentText + `]}`} {
		c := shareServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		if n, e := c.CountShares(t.Context(), ShareFilter{Scope: "received"}); e == nil || n != 0 {
			t.Fatal(n, e)
		}
	}
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"error":"secret untrusted text"}`)
	})
	if _, err := c.ListShares(t.Context(), ShareFilter{Scope: "received"}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}

func TestShareDownloadIdleTimeoutResetsOnProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		expired := make(chan struct{})
		timer := time.AfterFunc(downloadIdleTimeout, func() { close(expired) })
		defer timer.Stop()
		r := idleReader{strings.NewReader("ab"), timer}
		for range 2 {
			time.Sleep(4*time.Minute + 59*time.Second)
			synctest.Wait()
			select {
			case <-expired:
				t.Fatal("transfer cancelled despite progress")
			default:
			}
			if n, err := r.Read(make([]byte, 1)); err != nil || n != 1 {
				t.Fatal(n, err)
			}
		}
		last := time.Now()
		<-expired
		if elapsed := time.Since(last); elapsed != 5*time.Minute {
			t.Fatalf("idle timeout after %v", elapsed)
		}
	})
}

func TestShareFileDownload(t *testing.T) {
	var signed, downloaded atomic.Int32
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pixiu/agent/v1/assets/ast_1" {
			if r.Header.Get("X-Api-Key-Id") != "cli-key" {
				t.Error("missing API key")
			}
			fmt.Fprintf(w, `{"id":"ast_1","kind":"share","title":"doc","category":"file","share_scope":"all","file":{"name":"../../outside.pdf","size":5,"sha256":"%x","download_url":"https://example.oss-cn-hangzhou.aliyuncs.com/doc?signature=secret%d"}}`, sha256.Sum256([]byte("hello")), signed.Add(1))
			return
		}
		if r.Header.Get("X-Api-Key-Id") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("leaked credentials")
		}
		if downloaded.Add(1) == 1 {
			w.WriteHeader(403)
			return
		}
		if r.URL.Query().Get("signature") != "secret3" {
			t.Error("link not renewed")
		}
		io.WriteString(w, "hello")
	})
	d, e := c.GetShare(t.Context(), "ast_1", false, false)
	b, _ := json.Marshal(d)
	if e != nil || strings.Contains(string(b), "secret") || downloaded.Load() != 0 {
		t.Fatal(e, string(b))
	}
	// Inspect both signed GETs, including the one after renewing the link.
	sharedTimeout := c.client.http.Timeout
	transport := c.client.http.Transport
	c.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/doc" {
			if _, ok := r.Context().Deadline(); ok || r.Context().Done() == nil {
				t.Error("download should use cancellable idle timeout, not a fixed deadline")
			}
		}
		return transport.RoundTrip(r)
	})
	path, e := c.DownloadShare(t.Context(), "ast_1", false, "")
	if e != nil {
		t.Fatal(e)
	}
	defer os.Remove(path)
	if c.client.http.Timeout != sharedTimeout {
		t.Fatal("download changed the shared HTTP client timeout")
	}
	raw, e := os.ReadFile(path)
	if e != nil || string(raw) != "hello" || filepath.Ext(path) != ".pdf" || !strings.HasPrefix(filepath.Base(path), "yc-share-") {
		t.Fatal(path, e)
	}
	if signed.Load() != 3 || downloaded.Load() != 2 {
		t.Fatal("bad request counts")
	}
}
func TestShareDownloadRejectsPartialCorruptAndExisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "doc")
	for _, body := range []string{"short", "larger than allowed", "broken"} {
		if _, err := saveShare(strings.NewReader(body), path, "ignored", 6, fmt.Sprintf("%x", sha256.Sum256([]byte("legit!")))); err == nil {
			t.Fatal("accepted corrupt file")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("left partial file")
		}
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := saveShare(strings.NewReader("new"), path, "", 3, ""); err == nil {
		t.Fatal("overwrote existing file")
	}
	if b, _ := os.ReadFile(path); string(b) != "keep" {
		t.Fatal("existing file changed")
	}
}

func TestCountFileSharesKeepsCategoryOnEveryPage(t *testing.T) {
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("category") != "file" || q.Get("scope") != "received" {
			t.Errorf("unexpected filters: %v", q)
		}
		const file = `{"kind":"share","category":"file","share_scope":"members","id":"%s","file":{"name":"report.pdf"}}`
		switch q.Get("cursor") {
		case "":
			fmt.Fprintf(w, `{"scope":"received","assets":[%s],"has_more":true,"next_cursor":"second"}`, fmt.Sprintf(file, "ast_1"))
		case "second":
			fmt.Fprintf(w, `{"scope":"received","assets":[%s],"has_more":false}`, fmt.Sprintf(file, "ast_2"))
		default:
			t.Error("unexpected cursor")
		}
	})
	n, err := c.CountShares(t.Context(), ShareFilter{Scope: "received", Category: "file"})
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestLargeShareDetail(t *testing.T) {
	text := strings.Repeat("x", (8<<20)+1)
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Replace(sentText, `"content":"private body"`, `"content":"`+text+`"`, 1))
	})
	d, err := c.GetShare(t.Context(), "ast_1", false, false)
	if err != nil || d.Content != text {
		t.Fatal(err, len(d.Content))
	}
}
