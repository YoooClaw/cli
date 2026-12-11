package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
)

// Client 是 CLI ↔ daemon 的内部 HTTP RPC（localhost）。
type Client struct {
	BaseURL string
	token   string
	timeout time.Duration
}

// NewClient 按 lock / config 推导 base URL，并从 config/keychain 隐式解析 gateway token。
func NewClient(p paths.Paths) *Client {
	cfg, _ := config.Load(p)
	tokenRef, _ := creds.ResolveGatewayToken(cfg)
	return newClient(p, tokenRef.Value)
}

// NewClientWithToken 同 NewClient，但使用**显式传入**的 gateway token，不读 keychain/config。
// 供 library（yclib）按 CredentialSource 注入凭证时使用。token 为空则后续请求不带鉴权头。
func NewClientWithToken(p paths.Paths, token string) *Client {
	return newClient(p, token)
}

// newClient 按 lock / config 推导 base URL，token 由调用方决定。
func newClient(p paths.Paths, token string) *Client {
	cfg, _ := config.Load(p)
	state := State(p)
	bind := cfg.Daemon.Bind
	port := cfg.Daemon.Port
	if state.Lock != nil {
		bind = state.Lock.Bind
		port = state.Lock.Port
	}
	return &Client{
		BaseURL: daemonBaseURL(bind, port),
		token:   token,
		timeout: 10 * time.Second,
	}
}

// WithTimeout 返回使用指定超时的副本（迁移导入等长耗时请求用）。
func (c *Client) WithTimeout(d time.Duration) *Client {
	copied := *c
	copied.timeout = d
	return &copied
}

// Request 调 daemon；localhost 连接失败（refused/reset/EOF）报 DAEMON_NOT_RUNNING，
// 让生命周期监管可以清理陈旧 lock 并重启 daemon。**超时除外**：超时只说明 daemon
// 忙或慢，进程多半还活着，报 DAEMON_UNRESPONSIVE——监管方拿到它应该退避重试，
// 而不是删 lock 重启一个活着的进程（那会造成新旧进程并存、端口漂移）。
func (c *Client) Request(method, path string, body any) (int, any, error) {
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return 0, nil, errs.New(errs.CodeNetworkError, "Cannot construct request")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if isTimeoutErr(err) {
			return 0, nil, errs.New(errs.CodeDaemonUnresponsive, "Daemon request timed out (the process may be busy)",
				map[string]any{"hint": "Retry later. If timeouts persist, run yoooclaw daemon restart", "baseUrl": c.BaseURL, "cause": err.Error()})
		}
		return 0, nil, errs.New(errs.CodeDaemonNotRunning, "Daemon is stopped or unresponsive",
			map[string]any{"hint": "Run yoooclaw daemon start first", "baseUrl": c.BaseURL, "cause": err.Error()})
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	var parsed any
	if len(text) > 0 {
		if json.Unmarshal(text, &parsed) != nil {
			parsed = string(text)
		}
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return resp.StatusCode, parsed, errs.New(errs.CodeUnauthorized, "Daemon rejected authentication (token mismatch)",
			map[string]any{"status": resp.StatusCode})
	}
	return resp.StatusCode, parsed, nil
}

// isTimeoutErr 识别请求超时（context deadline / net timeout）。
// 连接建立失败（refused/reset）不算：那些才是「daemon 不在」的信号。
func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func daemonBaseURL(bind string, port int) string {
	host := bind
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// AssertRunning 确保 daemon 在运行，否则报 DAEMON_NOT_RUNNING（🟡 命令前置检查）。
func AssertRunning(p paths.Paths) error {
	state := State(p)
	if !state.Running {
		return errs.New(errs.CodeDaemonNotRunning, "Daemon is not running",
			map[string]any{"hint": "Run yoooclaw daemon start first", "stale": state.Stale})
	}
	return nil
}

// RequestRaw streams opaque content without JSON marshaling or auto-starting daemon.
func (c *Client) RequestRaw(path string, body io.Reader, mimeType, key string) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, body)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", mimeType)
	req.Header.Set("Idempotency-Key", key)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		if isTimeoutErr(e) {
			return nil, errs.New(errs.CodeDaemonUnresponsive, "Daemon request timed out")
		}
		return nil, errs.New(errs.CodeDaemonNotRunning, "Daemon stopped. Run yc daemon start")
	}
	defer resp.Body.Close()
	var result any
	if e = json.NewDecoder(resp.Body).Decode(&result); e != nil {
		return nil, e
	}
	return CheckedResponse(resp.StatusCode, result)
}

// CheckedResponse preserves daemon error codes and a nonzero CLI exit status.
func CheckedResponse(status int, result any) (any, error) {
	if status >= 400 {
		if m, ok := result.(map[string]any); ok {
			if v, ok := m["error"].(map[string]any); ok {
				code, _ := v["code"].(string)
				message, _ := v["message"].(string)
				return nil, errs.New(code, message)
			}
		}
		return nil, errs.New(errs.CodeNetworkError, "daemon request failed")
	}
	return result, nil
}
