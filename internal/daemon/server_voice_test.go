package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/YoooClaw/cli/internal/voice"
	"github.com/gorilla/websocket"
)

func TestVoiceHistoryIngestPartialInvalidAndDedup(t *testing.T) {
	srv, _ := newTestServer(t, "gateway-secret")
	srv.credentialSet = creds.CredentialSet{Entries: []creds.ApiKeyEntry{{Label: "wuying-ac", Key: "ac-key"}}}

	body := `{"items":[` +
		`{"id":1,"voice_id":"v-1","started_at":"2026-12-01T15:00:00+08:00","ended_at":"2026-12-01T15:00:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"com.apple.Notes","app_name":"Notes","window_title":"私密笔记","text":"SECRET_VOICE_BODY","language":"zh","char_count":17,"result_status":"success","audio_rel_path":"audio/local.wav"},` +
		`{"voice_id":"v-bad","started_at":"not-rfc3339","ended_at":"2026-12-01T15:00:02+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"bad","char_count":3,"result_status":"success"}` +
		`]}`

	req := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer ac-key")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var res voice.IngestResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Received != 2 || res.Ingested != 1 || res.Deduped != 0 || res.Invalid != 1 || res.Failed != 0 {
		t.Fatalf("unexpected response: %+v", res)
	}

	// Repeat with gateway token -> deduped cleanly.
	req2 := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(body))
	req2.Header.Set("Authorization", "Bearer gateway-secret")
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("repeat status = %d body = %s", w2.Code, w2.Body.String())
	}
	var res2 voice.IngestResult
	if err := json.Unmarshal(w2.Body.Bytes(), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.OK || res2.Ingested != 0 || res2.Deduped != 1 || res2.Invalid != 1 || res2.Failed != 0 {
		t.Fatalf("unexpected repeat response: %+v", res2)
	}

	// Verify stored record is readable via voice.Repository and strips audio_rel_path.
	repo, err := voice.Open(context.Background(), srv.ctx.Paths.Voice)
	if err != nil {
		t.Fatal(err)
	}
	item, err := repo.Show(context.Background(), "v-1")
	if err != nil || item.Text != "SECRET_VOICE_BODY" || item.HasAudio || item.AudioPath != nil {
		t.Fatalf("unexpected stored item: %+v err=%v", item, err)
	}

	// Verify context event emitted and logs do not leak dictation text.
	page := eventPage(t, srv, "gateway-secret")
	if len(page.Events) != 1 || page.Events[0].Source != "voice" || page.Events[0].Result.CommittedCount != 1 || !page.Events[0].Result.Partial {
		t.Fatalf("unexpected context events: %+v", page.Events)
	}
	if len(page.Events[0].ChangedDates) != 1 || page.Events[0].ChangedDates[0] != "2026-12-01" {
		t.Fatalf("unexpected changed dates: %+v", page.Events[0].ChangedDates)
	}
	logs, err := os.ReadFile(srv.logger.logFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logs), "SECRET_VOICE_BODY") || strings.Contains(string(logs), "私密笔记") {
		t.Fatalf("daemon logs leaked voice content: %s", logs)
	}
}

func TestVoiceHistoryAuthBadEnvelopeAndWriteFailure(t *testing.T) {
	srv, _ := newTestServer(t, "gateway-secret")
	const validBody = `{"items":[{"voice_id":"v-fail","started_at":"2026-12-01T15:00:00+08:00","ended_at":"2026-12-01T15:00:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","text":"retry","char_count":5,"result_status":"success"}]}`

	// Unauthorized tokens rejected.
	for _, token := range []string{"", "wrong-key"} {
		req := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(validBody))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("token %q got %d, want 401", token, w.Code)
		}
	}

	// Malformed outer envelope rejected with 400.
	for _, body := range []string{`{}`, `{"items":null}`, `{"items":"bad"}`, `{`, `null`} {
		req := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer gateway-secret")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s got %d, want 400", body, w.Code)
		}
	}

	// Disk write failure reports ok=false, failed=1 so Capture retries.
	blockingDir := filepath.Join(srv.ctx.Paths.Voice, "audio-jsonl", "2026-12-01.jsonl")
	if err := os.MkdirAll(blockingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(validBody))
	req.Header.Set("Authorization", "Bearer gateway-secret")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("write failure status = %d body = %s", w.Code, w.Body.String())
	}
	var res voice.IngestResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Failed != 1 || res.Ingested != 0 || res.SkippedHistoryDays != 1 {
		t.Fatalf("expected ok=false failed=1, got %+v", res)
	}

	// Remove blocker -> retry succeeds.
	if err := os.Remove(blockingDir); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/voice-history", strings.NewReader(validBody))
	req2.Header.Set("Authorization", "Bearer gateway-secret")
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, req2)
	var res2 voice.IngestResult
	if err := json.Unmarshal(w2.Body.Bytes(), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.OK || res2.Ingested != 1 || res2.Failed != 0 {
		t.Fatalf("retry after write recovery failed: %+v", res2)
	}
}

func TestVoiceHistoryRelayRoundTrip(t *testing.T) {
	srv, local := newTestServer(t, "gateway-secret")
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
			"type": "request", "id": "voice-relay-1", "method": "POST", "path": "/voice-history",
			"body": `{"items":[{"voice_id":"v-relay","started_at":"2026-12-01T16:00:00+08:00","ended_at":"2026-12-01T16:00:03+08:00","timezone_offset_min":480,"duration_ms":3000,"platform":"macos","app_id":"com.apple.Notes","app_name":"Notes","window_title":"demo","text":"经Relay上报的口述","language":"zh","char_count":10,"result_status":"success","audio_rel_path":null}]}`,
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
		Client: client, HTTPBaseURL: local.URL, HTTPToken: "gateway-secret", ClientLabel: "wuying-ac", Logger: srv.logger,
	})
	dispatcher.Start()
	client.Start()
	defer client.Stop("test complete")

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.response.Type != "proxy_response" || got.response.ID != "voice-relay-1" || got.response.Status != 200 ||
			!strings.Contains(got.response.Body, `"ok":true`) || !strings.Contains(got.response.Body, `"ingested":1`) {
			t.Fatalf("unexpected relay response: %+v", got.response)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay response timed out")
	}

	repo, err := voice.Open(context.Background(), srv.ctx.Paths.Voice)
	if err != nil {
		t.Fatal(err)
	}
	item, err := repo.Show(context.Background(), "v-relay")
	if err != nil || item.Text != "经Relay上报的口述" {
		t.Fatalf("relay item not readable: %+v err=%v", item, err)
	}
}
