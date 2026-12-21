package daemon

import (
	"net/http"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/applocale"
	"github.com/YoooClaw/cli/internal/version"
)

func (s *server) handleGatewayCompat(w http.ResponseWriter, r *http.Request, path string) {
	method := strings.TrimPrefix(path, "/gateway/")
	switch method {
	case "plugin.locale.get":
		tag, err := applocale.Read(s.ctx.Paths.State)
		if err != nil {
			gatewayErr(w, "INTERNAL_ERROR", "Could not read App locale")
			return
		}
		gatewayOK(w, applocale.Result(tag))
	case "plugin.locale.set":
		var body struct {
			Locale string `json:"locale"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		if !applocale.Valid(body.Locale) {
			gatewayErr(w, "INVALID_LOCALE", "Expected a BCP 47 language tag")
			return
		}
		s.localeMu.Lock()
		defer s.localeMu.Unlock()
		previous, err := applocale.Read(s.ctx.Paths.State)
		if err != nil {
			gatewayErr(w, "INTERNAL_ERROR", "Could not read App locale")
			return
		}
		if previous != body.Locale {
			if err := applocale.Save(s.ctx.Paths.State, body.Locale); err != nil {
				gatewayErr(w, "INTERNAL_ERROR", "Could not save App locale")
				return
			}
		}
		gatewayOK(w, map[string]any{"locale": body.Locale, "previous": nilIfEmptyStr(previous), "changed": previous != body.Locale})
	case "health":
		var body map[string]any
		if !decodeBody(w, r, &body) {
			return
		}
		payload := s.gatewayHealthPayload(body["echo"])
		gatewayOK(w, payload)
		// 与 hermes 一致：探针发现隧道拨的还是旧地址时先如实回 ok:false，
		// 再顺手把隧道重指到当前配置地址，App 稍后重试即可探到。
		if healthy, _ := payload["ok"].(bool); !healthy {
			s.retargetRelayIfStale()
		}
	case "channels.status":
		gatewayOK(w, s.gatewayChannelsPayload())
	case "agents.list":
		gatewayOK(w, map[string]any{"total": 0, "agents": []any{}, "items": []any{}})
	case "sessions.list":
		gatewayOK(w, map[string]any{"total": 0, "sessions": []any{}, "items": []any{}})
	case "chat.history":
		var body map[string]any
		if !decodeBody(w, r, &body) {
			return
		}
		sessionKey, _ := body["sessionKey"].(string)
		gatewayOK(w, map[string]any{"sessionKey": nilIfEmptyStr(sessionKey), "total": 0, "messages": []any{}})
	case "usage.cost":
		gatewayOK(w, map[string]any{"totalCost": 0, "cost": 0, "currency": "USD", "items": []any{}, "usage": []any{}})
	case "cron.list":
		gatewayOK(w, map[string]any{"total": 0, "crons": []any{}, "tasks": []any{}, "items": []any{}})
	case "wake":
		gatewayOK(w, map[string]any{"ok": true, "woken": true})
	default:
		gatewayErr(w, "METHOD_NOT_FOUND", "Unregistered gateway method: "+method)
	}
}

// gatewayHealthPayload 是 App 探活口。字段与 hermes-plugin 的 `req`/`health`
// 响应对齐（ok/time/sessionDb/lastInboundAt/relay.{stale,currentUrl,expectedUrl}/echo），
// 其余 yoooclaw 自有字段作为超集保留，老消费者不受影响。
func (s *server) gatewayHealthPayload(echo any) map[string]any {
	relayStatus := s.relayStatusPayload()
	stale, _ := relayStatus["stale"].(bool)
	s.st.mu.Lock()
	lastIngest := s.st.lastIngest
	ingestCount := s.st.ingestCount
	s.st.mu.Unlock()
	payload := map[string]any{
		"ok": !stale, "time": time.Now().UTC().Format(time.RFC3339), "sessionDb": false,
		"lastInboundAt": nilIfEmptyStr(lastIngest),
		"status":        "ok", "healthy": true, "server": "yoooclaw", "version": version.Version,
		"protocol": ProtocolVersion, "capabilities": s.capabilities(), "profile": s.ctx.Profile,
		"bind": s.bind, "port": s.port, "startedAt": s.st.startedAt,
		"lastIngestAt": nilIfEmptyStr(lastIngest), "ingestCount": ingestCount,
		"relay":    relayStatus,
		"features": map[string]any{"methods": gatewayMethodNames(), "capabilities": s.capabilities()},
	}
	if echo != nil {
		payload["echo"] = echo
	}
	return payload
}

func (s *server) gatewayChannelsPayload() map[string]any {
	relayStatus := s.relayStatusPayload()
	account := map[string]any{
		"id": "yoooclaw.daemon/" + s.ctx.Profile, "channel": "yoooclaw.daemon",
		"accountId": s.ctx.Profile, "label": "YoooClaw daemon (" + s.ctx.Profile + ")",
		"enabled": true, "running": true, "connected": relayStatus["connected"],
		"mode": relayStatus["mode"], "url": relayStatus["url"], "lastError": relayStatus["lastDisconnectReason"],
	}
	return map[string]any{
		"channelOrder": []string{"yoooclaw.daemon"},
		"channelMeta":  []map[string]any{{"id": "yoooclaw.daemon", "label": "YoooClaw daemon", "type": "daemon"}},
		"channels": []map[string]any{{
			"id": "yoooclaw.daemon", "label": "YoooClaw daemon", "enabled": true,
			"running": true, "connected": relayStatus["connected"], "accounts": []any{account},
		}},
		"accounts": []any{account},
		"relay":    relayStatus,
	}
}

func gatewayMethodNames() []string {
	return append(append([]string{"data.write", "data.import", "data.import.status", "data.import.retry"}, dataRecordMethods...), []string{
		"agents.list", "channels.status", "chat.history", "cron.list", "health",
		"lightrules.create", "lightrules.delete", "lightrules.list", "lightrules.update",
		"notifications.push", "recordings.asr.init", "recordings.delete", "recordings.export.start",
		"recordings.export.status", "recordings.list", "recordings.share", "files.share",
		"recordings.rename", "recordings.result.write", "recordings.retranscribe", "recordings.status",
		"sessions.list", "usage.cost", "wake",
	}...)
}
