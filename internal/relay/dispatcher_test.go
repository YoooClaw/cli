package relay

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type testLogger struct{ t *testing.T }

func (l testLogger) Debug(msg string) { l.t.Log("[DEBUG] " + msg) }
func (l testLogger) Info(msg string)  { l.t.Log("[INFO] " + msg) }
func (l testLogger) Warn(msg string)  { l.t.Log("[WARN] " + msg) }
func (l testLogger) Error(msg string) { l.t.Log("[ERROR] " + msg) }

func TestClientDispatcherReqAndRequest(t *testing.T) {
	shares := map[string]struct{ request, response string }{
		"gateway/recordings.share": {
			`{"requestId":"550e8400-e29b-41d4-a716-446655440001","recordingId":"r1","sourceType":"capture_app","shareScope":"organization"}`,
			`{"ok":true,"data":{"requestId":"550e8400-e29b-41d4-a716-446655440001","assetId":"ast_1","category":"text","createdAt":"2026-12-15T12:00:00Z"}}`},
		"gateway/files.share": {
			`{"requestId":"550e8400-e29b-41d4-a716-446655440002","filePath":"/out/t.pdf","shareScope":"organization"}`,
			`{"ok":true,"data":{"requestId":"550e8400-e29b-41d4-a716-446655440002","status":"processing"}}`},
	}

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(InternalHTTPHeader) != "1" {
			t.Fatalf("missing internal relay header on %s", r.URL.Path)
		}
		if r.Header.Get(InternalClientLabelHeader) != "phone-a" {
			t.Fatalf("missing client label on %s: %q", r.URL.Path, r.Header.Get(InternalClientLabelHeader))
		}
		if r.Header.Get("Authorization") != "Bearer gateway-token" {
			t.Fatalf("missing loopback gateway token on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/gateway/notifications.push":
			if r.Header.Get(InternalRequestIDHeader) != "req_1" {
				t.Fatalf("missing relay request id on %s: %q", r.URL.Path, r.Header.Get(InternalRequestIDHeader))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"data":{"ok":true,"echo":"notifications.push"}}`))
		case "/gateway/data.write", "/gateway/data.import", "/gateway/data.import.status", "/gateway/data.import.retry":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["contentBase64"] == "bad" {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"ok":false,"error":{"code":"YOOOCLAW_DATA_IDEMPOTENCY_CONFLICT","message":"conflict"}}`))
			} else {
				_, _ = w.Write([]byte(`{"ok":true,"data":{"id":"object"},"deduped":true}`))
			}
		case "/gateway/recordings.share", "/gateway/files.share":
			tc := shares[strings.TrimPrefix(r.URL.Path, "/")]
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != http.MethodPost || string(body) != tc.request || r.Header.Get(InternalRequestIDHeader) != "bridge_share" {
				t.Errorf("invalid bridge request %s %#v", r.URL.Path, body)
			}
			_, _ = w.Write([]byte(tc.response))
		case "/notifications":
			if r.Header.Get(InternalRequestIDHeader) != "http_1" {
				t.Fatalf("missing relay request id on %s: %q", r.URL.Path, r.Header.Get(InternalRequestIDHeader))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"ingested":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer local.Close()

	done := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	relayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apiKey") != "relay-key" {
			t.Fatalf("unexpected apiKey query: %q", r.URL.Query().Get("apiKey"))
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		if err := conn.WriteJSON(map[string]any{"type": "req", "id": "req_1", "method": "notifications.push", "params": map[string]any{"items": []any{}}}); err != nil {
			done <- err
			return
		}
		msg, err := readNonHeartbeat(conn)
		if err != nil {
			done <- err
			return
		}
		wantPrefix := `{"type":"res","id":"req_1","ok":true,"payload":`
		if !strings.HasPrefix(msg, wantPrefix) {
			t.Fatalf("unexpected req response order/body: %s", msg)
		}
		var reqResp struct {
			Type    string         `json:"type"`
			ID      string         `json:"id"`
			OK      bool           `json:"ok"`
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(msg), &reqResp); err != nil {
			done <- err
			return
		}
		if reqResp.Payload["echo"] != "notifications.push" {
			t.Fatalf("unexpected req payload: %+v", reqResp.Payload)
		}

		for _, dataMethod := range []string{"data.write", "data.import", "data.import.status", "data.import.retry"} {
			for _, content := range []string{"AA==", "bad"} {
				if err := conn.WriteJSON(map[string]any{"type": "req", "id": "data", "method": dataMethod, "params": map[string]any{"contentBase64": content}}); err != nil {
					done <- err
					return
				}
				msg, err := readNonHeartbeat(conn)
				if err != nil {
					done <- err
					return
				}
				var res map[string]any
				if err = json.Unmarshal([]byte(msg), &res); err != nil {
					done <- err
					return
				}
				if content == "bad" {
					if res["ok"] != false || res["error"].(map[string]any)["code"] != "YOOOCLAW_DATA_IDEMPOTENCY_CONFLICT" {
						t.Errorf("data error: %s", msg)
					}
				} else {
					if res["ok"] != true || res["payload"].(map[string]any)["deduped"] != true {
						t.Errorf("data result: %s", msg)
					}
				}
			}

		}
		if err := conn.WriteJSON(map[string]any{
			"type": "request", "id": "http_1", "method": "POST", "path": "/api/message/messageBridge/send",
			"headers": map[string]string{"authorization": "Bearer external"}, "body": `{"notifications":[]}`,
		}); err != nil {
			done <- err
			return
		}
		msg, err = readNonHeartbeat(conn)
		if err != nil {
			done <- err
			return
		}
		wantPrefix = `{"type":"proxy_response","id":"http_1","status":200,`
		if !strings.HasPrefix(msg, wantPrefix) {
			t.Fatalf("unexpected proxy response order/body: %s", msg)
		}
		var httpResp struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			Status int    `json:"status"`
			Body   string `json:"body"`
		}
		if err := json.Unmarshal([]byte(msg), &httpResp); err != nil {
			done <- err
			return
		}
		if !strings.Contains(httpResp.Body, `"ingested":1`) {
			t.Fatalf("unexpected proxy body: %s", httpResp.Body)
		}
		for path, tc := range shares {
			if err := conn.WriteJSON(Frame{"type": "request", "id": "bridge_share", "method": "POST", "path": path, "body": tc.request}); err != nil {
				done <- err
				return
			}
			raw, err := readNonHeartbeat(conn)
			var response ProxyResponseFrame
			if err != nil || json.Unmarshal([]byte(raw), &response) != nil || response.ID != "bridge_share" || response.Status != 200 || response.Body != tc.response {
				t.Errorf("invalid bridge response %s: %v", raw, err)
			}
		}
		done <- nil
	}))
	defer relayServer.Close()

	client := NewClient(ClientOptions{
		TunnelURL:          "ws" + strings.TrimPrefix(relayServer.URL, "http"),
		CredentialProvider: func() (Credential, error) { return relayCredential("relay-key"), nil },
		HeartbeatSec:       60,
		ReconnectBackoffMs: 50,
		Logger:             testLogger{t},
	})
	dispatcher := NewDispatcher(DispatcherOptions{
		Client: client, HTTPBaseURL: local.URL, HTTPToken: "gateway-token", ClientLabel: "phone-a", Logger: testLogger{t},
	})
	dispatcher.Start()
	client.Start()
	defer client.Stop("test done")

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay dispatcher test timed out")
	}
}

func readNonHeartbeat(conn *websocket.Conn) (string, error) {
	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return "", err
		}
		if msgType != websocket.TextMessage {
			continue
		}
		text := string(data)
		if text == "ping" {
			if err := conn.WriteMessage(websocket.TextMessage, []byte("pong")); err != nil {
				return "", err
			}
			continue
		}
		return text, nil
	}
}
