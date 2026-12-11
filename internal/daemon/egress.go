package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/relay"
)

// Egress 是 daemon 出站事件端口（core → 手机）。不同传输模式有不同实现：
// standalone 走 Relay 隧道；proxied 回投宿主 HTTP 回调；direct 丢弃。
// 见 docs/design/ingress-layering.md。
type Egress interface {
	PushEvent(event string, payload any) error
	// PushEventTo 只投给指定 client label 的客户端。label 为空退化成广播；
	// 传了 label 但对应通道不在时事件直接丢弃，不回退广播——那条数据属于
	// 那个客户端，广播就是把它漏给别人。
	PushEventTo(label string, event string, payload any) error
}

// RelayEgress 把事件经 Relay 隧道广播给手机端（standalone 模式）。
type RelayEgress struct {
	sup *relay.Supervisor
}

// NewRelayEgress 构造基于隧道 supervisor 的出站端口。
func NewRelayEgress(sup *relay.Supervisor) *RelayEgress {
	return &RelayEgress{sup: sup}
}

// PushEvent 经隧道广播事件。
func (e *RelayEgress) PushEvent(event string, payload any) error {
	if e.sup == nil {
		return nil
	}
	e.sup.PushEvent(event, payload)
	return nil
}

// PushEventTo 只经 label 对应的那条隧道投递。
func (e *RelayEgress) PushEventTo(label string, event string, payload any) error {
	if e.sup == nil {
		return nil
	}
	if strings.TrimSpace(label) == "" {
		e.sup.PushEvent(event, payload)
		return nil
	}
	if !e.sup.PushEventTo(label, event, payload) {
		return fmt.Errorf("Client %q has no online tunnel; event dropped", label)
	}
	return nil
}

// ProxyEgress 把事件 POST 给宿主 egress 回调（proxied 模式），由宿主再转发给手机端。
type ProxyEgress struct {
	url    string
	token  string
	client *http.Client
	logger *Logger
	// retryDelays 是本实例的重试间隔，构造时从 proxyEgressRetryDelays 取默认值。
	// 做成实例字段而不是直接读全局：deliver 在后台 goroutine 里读它，若测试去改
	// 全局，就会和上一个用例遗留的 deliver goroutine 撞成 data race。
	retryDelays []time.Duration
}

// NewProxyEgress 构造回投宿主回调的出站端口。
func NewProxyEgress(url, token string, logger *Logger) *ProxyEgress {
	return &ProxyEgress{
		url:         url,
		token:       token,
		client:      &http.Client{Timeout: 10 * time.Second},
		logger:      logger,
		retryDelays: proxyEgressRetryDelays,
	}
}

// proxyEgressRetryDelays 是回投失败后的重试间隔默认值。宿主插件可能正在整组重启
// （回调服务短暂不可达），带退避多试几次能把重启窗口内的事件送达而不是丢掉。
// 这里只作默认值使用，构造后不再改动——要换间隔请改 ProxyEgress.retryDelays。
var proxyEgressRetryDelays = []time.Duration{time.Second, 3 * time.Second, 9 * time.Second}

// PushEvent 异步把 {event, payload} POST 给宿主回调。请求会保留自身的 10s
// 超时，但调用方只负责排队，不会被宿主回调的延迟阻塞 ingest 响应。
func (e *ProxyEgress) PushEvent(event string, payload any) error {
	return e.PushEventTo("", event, payload)
}

// PushEventTo 带上 clientLabel 回投，定向投递由宿主按 label 转发；
// label 为空时字段省略，回调体与旧版一致。
func (e *ProxyEgress) PushEventTo(label string, event string, payload any) error {
	frame := map[string]any{"event": event, "payload": payload}
	if strings.TrimSpace(label) != "" {
		frame["clientLabel"] = label
	}
	body, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	go e.deliver(event, body)
	return nil
}

// deliver 投递事件，网络错误与 5xx 按 e.retryDelays 重试；4xx 属
// 配置性失败（token 不符、路径不对），重试无意义，立即放弃。
func (e *ProxyEgress) deliver(event string, body []byte) {
	for attempt := 0; ; attempt++ {
		retryable, err := e.post(body)
		if err == nil {
			return
		}
		if !retryable || attempt >= len(e.retryDelays) {
			if e.logger != nil {
				e.logger.Warn(fmt.Sprintf("Egress callback abandoned event=%s attempts=%d: %v", event, attempt+1, err))
			}
			return
		}
		delay := e.retryDelays[attempt]
		if e.logger != nil {
			e.logger.Warn(fmt.Sprintf("Egress callback failed event=%s attempt=%d; retry after %s: %v", event, attempt+1, delay, err))
		}
		time.Sleep(delay)
	}
}

func (e *ProxyEgress) post(body []byte) (retryable bool, err error) {
	req, err := http.NewRequest(http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode >= 500, fmt.Errorf("Egress callback returned %d", resp.StatusCode)
	}
	return false, nil
}

// NoopEgress 丢弃出站事件（direct 模式，或 proxied 未配置回调时）。
type NoopEgress struct{}

// PushEvent 丢弃事件。
func (NoopEgress) PushEvent(string, any) error { return nil }

// PushEventTo 丢弃事件。
func (NoopEgress) PushEventTo(string, string, any) error { return nil }
