package knowledge

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/errs"
)

type handler http.HandlerFunc

func (h handler) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h(w, r)
	return w.Result(), nil
}

func client(h http.HandlerFunc) Client {
	return Client{Host: "api.example", APIKey: "Bearer cli-key", Transport: handler(h)}
}

func TestQuery(t *testing.T) {
	t.Parallel()
	c := client(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if r.Method != "POST" || r.URL.String() != "https://api.example/pixiu/agent/v1/knowledge/query" || r.Header.Get("X-Api-Key-Id") != "cli-key" {
			t.Errorf("%s %s %v", r.Method, r.URL, r.Header)
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in) != 1 || in["question"] != "退款期限？" {
			t.Error(in, err)
		}
		io.WriteString(w, `{"found":true,"answer":"7 天","confidence":"high","citations":[{"file":"entities/退款政策.md","quote":"签收后 7 天内","source":"退款政策.md","as_of":"2026-03-01"}],"took_ms":9,"usage":{"prompt_tokens":1}}`)
	})
	a, err := c.Query(t.Context(), " 退款期限？ ")
	if err != nil || !a.Found || a.Answer != "7 天" || len(a.Citations) != 1 || a.Citations[0].Source != "退款政策.md" {
		t.Fatalf("%+v %v", a, err)
	}
	c = client(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"found":false,"answer":"知识库里没有相关内容。","confidence":"low","needed":"年度财报","citations":[]}`)
	})
	if a, err = c.Query(t.Context(), "营收？"); err != nil || a.Found || a.Needed != "年度财报" || a.Citations == nil {
		t.Fatalf("a miss is an answer: %+v %v", a, err)
	}
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	c := client(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/pixiu/agent/v1/knowledge/documents" {
			t.Error(r.Method, r.URL)
		}
		io.WriteString(w, `{"documents":[{"doc_id":"kd_1","filename":"政策.md","chars":9,"status":"ready","updated_at":"2026-12-16T00:00:00Z"}]}`)
	})
	docs, err := c.Documents(t.Context())
	if err != nil || len(docs) != 1 || docs[0].Filename != "政策.md" {
		t.Fatal(docs, err)
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status        int
		body, code, m string
	}{
		{400, `{"error":"问题不超过 500 字"}`, errs.CodeInvalidArgument, "500"},
		{401, `{"error":"bad cli-key"}`, errs.CodeUnauthorized, "Sign in again"},
		{403, `{"error":"当前账号未加入任何组织"}`, codeForbidden, "未加入"},
		{404, "404 page not found", codeUnsupported, "does not support"},
		{429, `{"error":"知识库查询繁忙，请稍后重试"}`, codeBusy, "繁忙"},
		{503, `{"error":"未配置知识库模型"}`, codeUnavailable, "未配置"},
		{503, `{"error":"cli-key"}`, codeUnavailable, "[redacted]"},
		{504, "<html>", codeUnavailable, "timed out"},
		{302, "", errs.CodeNetworkError, "service error"},
		{200, "<html>", codeBadResponse, "incomplete response"},
		{200, `{"answer":"x"}`, codeBadResponse, "incomplete response"},
		{200, `{"found":true,"answer":"x","citations":[]}`, codeBadResponse, "incomplete response"},
	} {
		c := client(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status); io.WriteString(w, tc.body) })
		_, err := c.Query(t.Context(), "q")
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != tc.code || !strings.Contains(e.Message, tc.m) || strings.Contains(e.Message, "cli-key") {
			t.Errorf("%d %s: %v", tc.status, tc.body, err)
		}
	}
	never := client(func(http.ResponseWriter, *http.Request) { t.Error("request sent") })
	for _, q := range []string{" ", strings.Repeat("长", 501)} {
		if _, err := never.Query(t.Context(), q); err == nil {
			t.Error("accepted an invalid question")
		}
	}
	never.APIKey = ""
	if _, err := never.Documents(t.Context()); err == nil {
		t.Error("sent a request without a key")
	}
}
