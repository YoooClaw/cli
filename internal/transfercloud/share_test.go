package transfercloud

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
)

func TestShareTaskEndpointMissing(t *testing.T) {
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/pixiu/agent/v1/share-tasks" {
			t.Error("unexpected fallback", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	})
	if _, err := c.Accept(t.Context(), ShareRequest{}); err != ShareError("METHOD_NOT_FOUND") {
		t.Fatalf("unexpected task error: %v", err)
	}
}

func TestShareRefreshStoppedDuringMultipart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "multipart.bin")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, partSize+1); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		c := New("cli-key", "api.example")
		task := uploadTaskFixture(t)
		task.Credentials.Expiration = time.Now().Add(refreshWindow + time.Minute).Format(time.RFC3339)
		var starts, refreshes, confirms atomic.Int32
		c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != "POST" || !r.URL.Query().Has("uploads") {
				t.Errorf("unexpected OSS operation %s", r.Method)
				return nil, errShareRefreshStopped
			}
			starts.Add(1)
			// Advance the fake clock into the refresh window before the SDK signs parts.
			time.Sleep(2 * time.Minute)
			body := `<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>` + testKey + `</Key><UploadId>multipart</UploadId></InitiateMultipartUploadResult>`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		_, err := c.uploadFile(t.Context(), path, uploadFilePlan{
			kind:   "share",
			create: func(context.Context, string) (*UploadTask, error) { return &task, nil },
			refresh: func(context.Context, *UploadTask) (*UploadTask, error) {
				refreshes.Add(1)
				return nil, errShareRefreshStopped
			},
			complete: func(_ context.Context, id, key string) (*uploadCompletion, error) {
				if confirms.Add(1) == 1 {
					// An incomplete object may retry confirmation, never the rejected refresh.
					return nil, errIncomplete
				}
				if id != task.TaskID || key != task.ObjectKey {
					t.Error("changed upload target")
				}
				return &uploadCompletion{fileSize: partSize + 1}, nil
			},
		})
		if err != nil || starts.Load() != 1 || refreshes.Load() != 1 || confirms.Load() != 2 {
			t.Fatalf("err=%v starts=%d refreshes=%d confirmations=%d", err, starts.Load(), refreshes.Load(), confirms.Load())
		}
	})
}

func TestPixiuShare(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		status                   string
		completeCode             int
		progress                 string
		ossError                 bool
		refreshCode              int
		persistent               bool
		wantConfirms, wantChecks int32
	}{
		{name: "uploading", status: "uploading", completeCode: 503, progress: "uploading", wantConfirms: 2, wantChecks: 1},
		{name: "completed", status: "completed"},
		{name: "waiting", status: "waiting"},
		{name: "not_ready", status: "uploading", completeCode: 409, progress: "uploading", wantConfirms: 2, wantChecks: 1},
		{name: "temporary_404", status: "uploading", completeCode: 404, progress: "uploading", wantConfirms: 2, wantChecks: 1},
		{name: "status_unavailable", status: "uploading", completeCode: 409, wantConfirms: 2, wantChecks: 1},
		{name: "status_still_unavailable", status: "uploading", completeCode: 409, persistent: true, wantConfirms: 4, wantChecks: 4},
		{name: "invalid_bytes", status: "uploading", completeCode: 409, progress: "failed", wantConfirms: 1, wantChecks: 1},
		{name: "legacy_invalid_bytes", status: "uploading", completeCode: 400, progress: "failed", wantConfirms: 1, wantChecks: 1},
		{name: "invalid_after_oss_error", status: "uploading", completeCode: 409, progress: "failed", ossError: true, wantConfirms: 1, wantChecks: 1},
		{name: "lost_confirmation", status: "uploading", completeCode: 503, progress: "completed", wantConfirms: 1, wantChecks: 1},
		{name: "refresh_already_completed", status: "uploading", refreshCode: 409, progress: "completed", wantChecks: 1},
		{name: "refresh_already_failed", status: "uploading", refreshCode: 409, progress: "failed", wantChecks: 1},
		{name: "refresh_stopped", status: "uploading", refreshCode: 409, progress: "uploading", wantConfirms: 1, wantChecks: 1},
		{name: "refresh_missing", status: "uploading", refreshCode: 404, progress: "completed", wantChecks: 1},
		{name: "refresh_status_down", status: "uploading", refreshCode: 409, completeCode: 409, persistent: true, wantConfirms: 4, wantChecks: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := tc.status
			const rid = "550e8400-e29b-41d4-a716-446655440000"
			const base = "/pixiu/agent/v1"
			const id = "ast_123456"
			const key = "share-staging/demo1234/" + id
			raw := []byte("hello")
			in := ShareRequest{Targets: Targets{Scope: "all"}, RequestID: rid, Name: "example.txt", Size: int64(len(raw))}
			var accepts, puts, refreshes, confirms, checks atomic.Int32
			grant := func(token string, left time.Duration) map[string]any {
				return map[string]any{"bucket": "example-bucket", "object_key": key, "endpoint": "https://oss-cn-hangzhou.aliyuncs.com", "region": "cn-hangzhou", "credentials": map[string]any{"access_key_id": "temporary-id", "access_key_secret": "temporary-secret", "security_token": token, "expiration": time.Now().Add(left).UTC().Format(time.RFC3339)}}
			}
			api := mockOSSClient(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, base) && r.Header.Get("X-Api-Key-Id") != "cli-key" {
					t.Error("missing Pixiu credential")
				}
				data, _ := io.ReadAll(r.Body)
				enc := json.NewEncoder(w)
				switch r.URL.Path {
				case base + "/share-tasks":
					if strings.Contains(string(data), "filePath") || strings.Contains(string(data), "sha256") {
						t.Error("unexpected fields before acceptance")
					}
					var request ShareRequest
					if json.Unmarshal(data, &request) != nil || request.RequestID != rid || request.Scope != "all" || strings.Contains(string(data), "share_to") {
						t.Error("accept retried with a different request")
					}
					if accepts.Add(1) == 1 {
						// Pixiu created the task, but the response body was cut off.
						w.WriteHeader(201)
						io.WriteString(w, "{")
						return
					}
					enc.Encode(Accepted{RequestID: rid, Status: "processing", Challenge: strings.Repeat("a", 32)})
				case base + "/files":
					var v map[string]any
					if json.Unmarshal(data, &v) != nil || v["name"] != in.Name || v["share_scope"] != "all" || v["share_org"] != nil || strings.Contains(string(data), "share_to") || v["share_all"] != nil || v["sha256"] != fmt.Sprintf("%x", sha256.Sum256(raw)) || v["request_id"] != rid || v["proof"] != "0899d8a86b33c460d6e5d0fa2398d0e752ccae5e8d60258537d8894fdff56c41" {
						t.Error("wrong metadata")
					}
					m := map[string]any{"id": id, "status": status, "request_id": rid, "upload_required": status == "uploading"}
					if status == "uploading" {
						m["upload"] = grant("old", time.Minute)
						w.WriteHeader(201)
					}
					if status == "waiting" {
						w.WriteHeader(202)
					}
					enc.Encode(m)
				case base + "/files/" + id + "/refresh":
					refreshes.Add(1)
					if tc.refreshCode != 0 {
						w.WriteHeader(tc.refreshCode)
						return
					}
					enc.Encode(map[string]any{"request_id": rid, "id": id, "upload": grant("fresh", time.Hour)})
				case "/" + key:
					if r.Header.Get("X-Api-Key-Id") != "" || r.Header.Get("x-oss-security-token") != "fresh" || string(data) != "hello" {
						t.Error("invalid OSS request")
					}
					puts.Add(1)
					if tc.ossError {
						w.WriteHeader(400)
						return
					}
					w.Header().Set("ETag", "ok")
				case base + "/share-tasks/" + rid:
					checks.Add(1)
					if r.Method != http.MethodGet {
						t.Error("expected status lookup")
					}
					if tc.progress == "" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					result := map[string]any{"request_id": rid, "status": tc.progress}
					if tc.progress == "completed" {
						result["asset_id"] = id
					}
					if tc.progress == "failed" {
						result["error_code"] = "CONTENT_INVALID"
					}
					enc.Encode(result)
				case base + "/files/" + id + "/complete":
					if tc.refreshCode != 0 && checks.Load() == 0 {
						t.Error("did not look up task before confirming")
					}
					if n := confirms.Add(1); tc.completeCode != 0 && (n == 1 || tc.persistent) {
						w.WriteHeader(tc.completeCode)
						return
					}
					enc.Encode(map[string]any{"id": id, "file": map[string]int{"size": len(raw)}})
				default:
					t.Error("unexpected route", r.URL.Path)
					w.WriteHeader(400)
				}
			})
			c := NewShareClient("cli-key", "api.example")
			c.client.http = api.http
			a, err := c.Accept(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(t.TempDir(), in.Name)
			if err = os.WriteFile(name, raw, 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(name)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			// Unexpected requests (including a redundant /fail) fail the test.
			if tc.persistent || tc.progress == "failed" || tc.progress == "completed" {
				c.RunShare(t.Context(), in, a, f)
			} else if err = c.sendFile(t.Context(), in, a, f); err != nil {
				t.Fatal(err)
			}
			var wantRefreshes, wantPuts int32
			if status == "uploading" {
				wantRefreshes = 1
				if tc.refreshCode == 0 {
					wantPuts = 1
				}
			}
			if accepts.Load() != 2 || puts.Load() != wantPuts || refreshes.Load() != wantRefreshes || checks.Load() != tc.wantChecks || confirms.Load() != tc.wantConfirms {
				t.Errorf("accepts=%d uploads=%d refresh=%d confirmations=%d checks=%d", accepts.Load(), puts.Load(), refreshes.Load(), confirms.Load(), checks.Load())
			}
		})
	}
}

func TestPixiuSummaryScope(t *testing.T) {
	const rid = "550e8400-e29b-41d4-a716-446655440001"
	for _, target := range []Targets{{Scope: "all"}, {Scope: "organization"}, {Scope: "members", To: []string{"mem_b"}}} {
		api := mockOSSClient(t, func(w http.ResponseWriter, r *http.Request) {
			var v map[string]any
			if r.URL.Path != "/pixiu/agent/v1/assets" || json.NewDecoder(r.Body).Decode(&v) != nil || v["request_id"] != rid || v["share_scope"] != target.Scope || v["content"] != "text" {
				t.Errorf("invalid summary: %v", v)
			}
			raw, listed := v["share_to"]
			if listed != (target.Scope == "members") || listed && fmt.Sprint(raw) != "[mem_b]" {
				t.Errorf("wrong recipients: %v", v)
			}
			if target.Scope == "all" {
				w.WriteHeader(http.StatusCreated)
			}
			io.WriteString(w, `{"request_id":"550e8400-e29b-41d4-a716-446655440001","id":"ast_1","created_at":"2026-12-15T10:20:00Z"}`)
		})
		c := NewShareClient("key", "api.example")
		c.client.http = api.http
		if _, err := c.ShareSummary(t.Context(), rid, "subject", "text", target); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSummaryFailedOrMismatchedReceipt(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   ShareError
	}{{409, "REQUEST_CONFLICT"}, {404, "SERVICE_UNAVAILABLE"}, {200, unknown}, {503, "SERVICE_UNAVAILABLE"}} {
		c := NewShareClient("key", "api.example")
		c.client.http = mockOSSClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, `{"id":"ast_1","request_id":"wrong","created_at":"2026-12-15T10:20:00Z"}`)
		}).http
		if _, err := c.ShareSummary(t.Context(), "550e8400-e29b-41d4-a716-446655440001", "t", "summary", Targets{Scope: "all"}); err != tc.want {
			t.Errorf("%d: %v", tc.status, err)
		}
	}
}

func TestShareChangedContextFileDoesNotSubmitBytes(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "data")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("unexpected call", r.URL.Path) })
	if err := c.sendFile(t.Context(), ShareRequest{Size: 3, Name: "test.txt", ExpectedSHA256: strings.Repeat("0", 64)}, Accepted{}, f); err != invalid {
		t.Fatal(err)
	}
}
