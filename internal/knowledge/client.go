// Package knowledge 查询当前账号所在组织的知识库（Pixiu agent API，只读）。
package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/errs"
)

const (
	// The server gives one question up to 120 seconds.
	queryTimeout = 150 * time.Second
	listTimeout  = 25 * time.Second

	maxQuestionRunes = 500

	codeBusy        = "YOOOCLAW_KNOWLEDGE_BUSY"
	codeForbidden   = "YOOOCLAW_KNOWLEDGE_FORBIDDEN"
	codeUnavailable = "YOOOCLAW_KNOWLEDGE_UNAVAILABLE"
	codeUnsupported = "YOOOCLAW_KNOWLEDGE_UNSUPPORTED"
	codeBadResponse = "YOOOCLAW_KNOWLEDGE_INVALID_RESPONSE"
)

// Client 的组织由服务端按 API Key 判定，请求中没有组织参数。
type Client struct {
	Host      string
	APIKey    string
	Transport http.RoundTripper // nil 用默认
}

// Citation 是已由服务端核对过原文的出处。
type Citation struct {
	File   string `json:"file"`
	Quote  string `json:"quote,omitempty"`
	Source string `json:"source,omitempty"`
	AsOf   string `json:"as_of,omitempty"`
}

type Answer struct {
	Found      bool       `json:"found"`
	Answer     string     `json:"answer"`
	Confidence string     `json:"confidence"`
	Needed     string     `json:"needed,omitempty"`
	Citations  []Citation `json:"citations"`
}

type Document struct {
	Filename  string `json:"filename"`
	UpdatedAt string `json:"updated_at"`
}

// Query 提一个问题。每次提问相互独立，服务端不保留上文。
func (c Client) Query(ctx context.Context, question string) (Answer, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return Answer{}, errs.New(errs.CodeInvalidArgument, "请提供要查询的问题")
	}
	if utf8.RuneCountInString(question) > maxQuestionRunes {
		return Answer{}, errs.Newf(errs.CodeInvalidArgument, "问题不能超过 %d 字，请精简或拆成几个问题", maxQuestionRunes)
	}
	body, err := json.Marshal(map[string]string{"question": question})
	if err != nil {
		return Answer{}, errs.New(errs.CodeInvalidArgument, err.Error())
	}
	var out struct {
		Found *bool `json:"found"`
		Answer
	}
	if err := c.call(ctx, http.MethodPost, "query", body, queryTimeout, &out); err != nil {
		return Answer{}, err
	}
	if out.Found == nil || out.Answer.Answer == "" || *out.Found && len(out.Citations) == 0 {
		return Answer{}, badResponse()
	}
	out.Answer.Found = *out.Found
	if out.Citations == nil {
		out.Citations = []Citation{}
	}
	return out.Answer, nil
}

// Documents 列出已归档的文档，最新上传的在前。
func (c Client) Documents(ctx context.Context) ([]Document, error) {
	var out struct {
		Documents []Document `json:"documents"`
	}
	if err := c.call(ctx, http.MethodGet, "documents", nil, listTimeout, &out); err != nil {
		return nil, err
	}
	if out.Documents == nil {
		return nil, badResponse()
	}
	return out.Documents, nil
}

func badResponse() error {
	return errs.New(codeBadResponse, "知识库服务返回的数据不完整，请检查服务版本")
}

func (c Client) call(ctx context.Context, method, path string, body []byte, timeout time.Duration, out any) error {
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.APIKey), "Bearer "))
	if key == "" {
		return errs.New(errs.CodeCredentialMissing, "请先配置企业账号凭据").
			WithHint("用 yoooclaw auth set-api-key - 配置默认 API Key")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.Host+"/pixiu/agent/v1/knowledge/"+path, bytes.NewReader(body))
	if err != nil {
		return errs.New(errs.CodeConfigInvalid, "知识库服务地址无效，请检查 yoooclaw env show")
	}
	req.Header.Set("X-Api-Key-Id", key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// A redirect would carry the key to another host.
	client := http.Client{Transport: c.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return requestFailure(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return statusFailure(res, key)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return requestFailure(err)
	}
	if json.Unmarshal(raw, out) != nil {
		return badResponse()
	}
	return nil
}

func requestFailure(err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return errs.New(codeUnavailable, "知识库查询超时，请缩小问题范围后重试")
	}
	return errs.New(errs.CodeNetworkError, "连接知识库服务失败，请检查网络后重试")
}

// statusFailure 保留服务端给出的原因：未配置模型、繁忙、未加入组织等都由它说明。
func statusFailure(res *http.Response, key string) error {
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&body)
	reason := strings.ReplaceAll(strings.TrimSpace(body.Error), key, "[redacted]")
	fail := func(code, fallback string) error {
		if reason == "" {
			reason = fallback
		}
		return errs.New(code, reason, map[string]any{"http_status": res.StatusCode})
	}
	switch res.StatusCode {
	case http.StatusBadRequest:
		return fail(errs.CodeInvalidArgument, "问题格式无效")
	case http.StatusUnauthorized:
		reason = ""
		return fail(errs.CodeUnauthorized, "企业登录已失效，请重新登录")
	case http.StatusForbidden:
		return fail(codeForbidden, "当前账号无权查询知识库，请检查成员状态")
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		reason = ""
		return fail(codeUnsupported, "当前服务版本不支持知识库查询")
	case http.StatusTooManyRequests:
		return fail(codeBusy, "知识库查询繁忙，请稍后重试")
	case http.StatusServiceUnavailable:
		return fail(codeUnavailable, "知识库服务暂不可用，请稍后重试")
	case http.StatusGatewayTimeout:
		reason = ""
		return fail(codeUnavailable, "知识库查询超时，请缩小问题范围后重试")
	}
	reason = ""
	return fail(errs.CodeNetworkError, "知识库服务异常，请稍后重试")
}
