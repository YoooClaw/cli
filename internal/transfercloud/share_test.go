package transfercloud

import (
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
	"time"
)

func TestPixiuShare(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		completeCode int
		progress     string
		ossError     bool
	}{
		{"uploading", "uploading", 503, "uploading", false},
		{"completed", "completed", 0, "", false},
		{"waiting", "waiting", 0, "", false},
		{"not_ready", "uploading", 409, "uploading", false},
		{"status_unavailable", "uploading", 409, "", false},
		{"invalid_bytes", "uploading", 409, "failed", false},
		{"legacy_invalid_bytes", "uploading", 400, "failed", false},
		{"invalid_after_oss_error", "uploading", 409, "failed", true},
		{"lost_confirmation", "uploading", 503, "completed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
					if confirms.Add(1) == 1 {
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
			want, wantConfirms := int32(0), int32(0)
			if status == "uploading" {
				want, wantConfirms = 1, 2
			}
			if tc.progress == "failed" || tc.progress == "completed" {
				wantConfirms = 1
				c.RunShare(t.Context(), in, a, f)
			} else if err = c.sendFile(t.Context(), in, a, f); err != nil {
				t.Fatal(err)
			}
			if accepts.Load() != 2 || puts.Load() != want || refreshes.Load() != want || checks.Load() != want || confirms.Load() != wantConfirms {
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
	}{{409, "REQUEST_CONFLICT"}, {200, unknown}, {503, "SERVICE_UNAVAILABLE"}} {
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
