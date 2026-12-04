package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/assets"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/gorilla/websocket"
)

func TestAssetsVoiceHistoryListAndSummaryRoundTrip(t *testing.T) {
	s, _ := newTestServer(t, "gateway-secret")
	s.credentialSet = creds.CredentialSet{Entries: []creds.ApiKeyEntry{{Label: "phone-a", Key: "phone-key"}}}

	// 1. Ingest voice history via POST /voice-history.
	ingestBody := `{"items":[` +
		`{"voice_id":"v-latest","started_at":"2026-12-02T15:30:00+08:00","ended_at":"2026-12-02T15:30:04+08:00","timezone_offset_min":480,"duration_ms":4000,"platform":"windows","app_id":"Code.exe","app_name":"Code","window_title":"PR","text":"下午最新口述","language":"zh","char_count":6,"result_status":"success"},` +
		`{"voice_id":"v-early","started_at":"2026-12-02T09:00:00+08:00","ended_at":"2026-12-02T09:00:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"com.apple.Notes","app_name":"Notes","window_title":"晨会","text":"早上口述","language":"zh","char_count":4,"result_status":"success"},` +
		`{"voice_id":"v-prev-day","started_at":"2026-12-01T20:00:00+08:00","ended_at":"2026-12-01T20:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","app_id":"com.tencent.xinWeChat","app_name":"WeChat","window_title":null,"text":"昨天口述","language":"zh","char_count":4,"result_status":"success"}` +
		`]}`
	ingestReq := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(ingestBody))
	ingestReq.Header.Set("Authorization", "Bearer phone-key")
	ingestW := httptest.NewRecorder()
	s.ServeHTTP(ingestW, ingestReq)
	if ingestW.Code != http.StatusOK || !strings.Contains(ingestW.Body.String(), `"ingested":3`) {
		t.Fatalf("ingest failed: %d %s", ingestW.Code, ingestW.Body.String())
	}

	// 2. Capabilities advertise voice-history read & summary support.
	for _, path := range []string{"/health", "/gateway/health"} {
		method := http.MethodGet
		if path == "/gateway/health" {
			method = http.MethodPost
		}
		w := assetHTTP(s, method, path, "gateway-secret")
		if !strings.Contains(w.Body.String(), "assets.voice-history.read.v1") || !strings.Contains(w.Body.String(), "assets.summary.voice-history.v1") {
			t.Fatalf("missing voice-history asset capabilities on %s: %s", path, w.Body.String())
		}
	}

	// 3. Summary endpoint returns today's count=2 and latest=v-latest for both GET and POST GET-envelope.
	for _, w := range []*httptest.ResponseRecorder{
		assetHTTP(s, "GET", "/assets/summary?date=2026-12-02&types=voice-history", "phone-key"),
		assetBridge(s, "/assets/summary?date=2026-12-02&types=voice-history", `{"method":"GET","body":null}`, "phone-key"),
	} {
		out := decodeSummaryHTTP(t, w.Code, w.Header(), w.Body.Bytes())
		v := out.Assets["voice-history"]
		if out.Partial || v.Status != "ok" || v.Count == nil || *v.Count != 2 || v.LatestBy != "startedAt" ||
			v.Latest == nil || v.Latest.Data["voiceId"] != "v-latest" || v.Latest.Data["text"] != "下午最新口述" {
			t.Fatalf("unexpected voice-history summary: %+v", out)
		}
	}

	// 4. Dedicated list endpoint supports GET & messageBridge POST envelope with cursor pagination.
	page1 := assetResponse(t, assetBridge(s, "/assets/voice-history?limit=1", `{"method":"GET","body":null}`, "phone-key"))
	if len(page1.Items) != 1 || page1.Items[0].Data["voiceId"] != "v-latest" || page1.NextCursor == nil {
		t.Fatalf("page1 unexpected: %+v", page1)
	}
	page2 := assetResponse(t, assetHTTP(s, "GET", "/assets/voice-history?limit=5&cursor="+*page1.NextCursor, "phone-key"))
	if len(page2.Items) != 1 || page2.Items[0].Data["voiceId"] != "v-early" || page2.NextCursor == nil {
		t.Fatalf("page2 unexpected: %+v", page2)
	}
	page3 := assetResponse(t, assetHTTP(s, "GET", "/assets/voice-history?limit=5&cursor="+*page2.NextCursor, "phone-key"))
	if len(page3.Items) != 1 || page3.Items[0].Data["voiceId"] != "v-prev-day" || page3.NextCursor != nil {
		t.Fatalf("page3 unexpected: %+v", page3)
	}

	// 5. Unauthorized caller rejected with 401.
	if w := assetHTTP(s, "GET", "/assets/voice-history", "wrong-key"); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestAssetsVoiceHistoryRelayBridge(t *testing.T) {
	srv, local := newTestServer(t, "gateway-secret")
	srv.voiceStorage.Ingest([]json.RawMessage{
		json.RawMessage(`{"voice_id":"v-relay-asset","started_at":"2026-12-02T16:00:00+08:00","ended_at":"2026-12-02T16:00:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"com.apple.Notes","app_name":"Notes","window_title":"demo","text":"移动端拉取口述","language":"zh","char_count":7,"result_status":"success"}`),
	})

	type result struct {
		response relay.ProxyResponseFrame
		err      error
	}
	done := make(chan result, 1)
	upgrader := websocket.Upgrader{}
	fakeRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		err = conn.WriteJSON(relay.Frame{
			"type": "request", "id": "voice-asset-1", "method": "POST", "path": "/assets/voice-history?limit=10",
			"body": `{"method":"GET","body":null}`,
		})
		if err != nil {
			done <- result{err: err}
			return
		}
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				done <- result{err: err}
				return
			}
			if string(raw) == "ping" {
				_ = conn.WriteMessage(websocket.TextMessage, []byte("pong"))
				continue
			}
			var response relay.ProxyResponseFrame
			err = json.Unmarshal(raw, &response)
			done <- result{response: response, err: err}
			return
		}
	}))
	defer fakeRelay.Close()

	client := relay.NewClient(relay.ClientOptions{
		TunnelURL:          "ws" + strings.TrimPrefix(fakeRelay.URL, "http"),
		CredentialProvider: func() (relay.Credential, error) { return relay.Credential{}, nil },
		Logger:             srv.logger,
	})
	dispatcher := relay.NewDispatcher(relay.DispatcherOptions{
		Client: client, HTTPBaseURL: local.URL, HTTPToken: "gateway-secret", ClientLabel: "phone-a", Logger: srv.logger,
	})
	dispatcher.Start()
	client.Start()
	defer client.Stop("test complete")

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.response.Status != http.StatusOK {
			t.Fatalf("unexpected relay status: %+v", got.response)
		}
		var out assets.Response
		if err := json.Unmarshal([]byte(got.response.Body), &out); err != nil {
			t.Fatal(err)
		}
		if !out.OK || len(out.Items) != 1 || out.Items[0].Data["voiceId"] != "v-relay-asset" || out.Items[0].Data["text"] != "移动端拉取口述" {
			t.Fatalf("unexpected relay voice-history list: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay response timed out")
	}
}
