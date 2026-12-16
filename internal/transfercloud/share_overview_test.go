package transfercloud

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestShareOverviewGroupsBeforePagination(t *testing.T) {
	// The first item was created yesterday but delivered today. The second is
	// a public share on a later inbox page. Different IDs can have the same title.
	late := sentText
	public := strings.NewReplacer("ast_1", "ast_2", `"members"`, `"all"`).Replace(sentText)
	own := strings.Replace(sentText, `"ast_1"`, `"ast_3","mine":true`, 1)
	other := strings.Replace(sentText, "ast_1", "ast_4", 1)
	review := strings.NewReplacer("ast_1", "ast_5", `"members"`, `"organization"`).Replace(sentText)
	c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("keyword") != "review" || q.Get("category") != "text" || q.Get("from") != "2026-12-15T00:00:00Z" || q.Get("to") != "2026-12-16T00:00:00Z" {
			t.Error("lost filters", q)
		}
		page := func(next string, assets ...string) {
			fmt.Fprintf(w, `{"scope":%q,"assets":[%s],"has_more":%t,"next_cursor":%q}`, q.Get("scope"), strings.Join(assets, ","), next != "", next)
		}
		switch q.Get("scope") + "/" + q.Get("cursor") {
		case "received/":
			page("second", late)
		case "received/second":
			page("", public)
		case "sent/":
			page("", own)
		case "organization/":
			page("next", public, own, other)
		case "organization/next":
			page("", other, review)
		default:
			t.Error(q)
		}
	})
	from := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	f := ShareFilter{Limit: 1, From: from, To: from.Add(24 * time.Hour), Keyword: "review", Category: "text"}
	v, err := c.Overview(t.Context(), f, false)
	if err != nil || v.Total != 5 || v.Others == nil || v.Received.Count != 2 || v.Sent.Count != 1 || v.Others.Count != 2 {
		t.Fatalf("first page %+v %v", v, err)
	}
	if len(v.Received.Items) != 1 || !v.Received.More || v.Received.Items[0].Time != "2026-12-15T01:30:00Z" ||
		len(v.Sent.Items) != 1 || v.Sent.More || v.Sent.Items[0].Sender != "" ||
		len(v.Others.Items) != 1 || !v.Others.More || v.Others.Items[0].ID != "ast_4" {
		t.Fatal(v, v.Others)
	}
	f.Offset = 1
	v, err = c.Overview(t.Context(), f, false)
	if err != nil || v.Total != 5 || v.Others == nil || len(v.Sent.Items) != 0 || len(v.Received.Items) != 1 || v.Received.Items[0].ID != "ast_2" || len(v.Others.Items) != 1 || v.Others.Items[0].ID != "ast_5" || v.Others.More || v.Received.More {
		t.Fatal(v, v.Others, err)
	}
	v, err = c.Overview(t.Context(), f, true)
	raw, _ := json.Marshal(v)
	if err != nil || string(raw) != `{"total":5,"received":{"count":2},"sent":{"count":1},"others":{"count":2}}` {
		t.Fatal(string(raw), err)
	}
}

func TestShareOverviewPermissions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		reason  string
		wantErr bool
	}{
		{"member", 403, "需要本组织管理员身份", false},
		{"admin-empty", 200, "", false},
		{"not-joined", 403, "当前账号未加入任何组织", true},
		{"unrelated-denial", 403, "无权访问", true},
		{"login", 401, "", true},
		{"unavailable", 503, "", true},
		{"revoked-mid-page", 403, "需要本组织管理员身份", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shareServer(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch q.Get("scope") {
				case "received":
					fmt.Fprintf(w, `{"scope":"received","assets":[%s],"has_more":false}`, sentText)
				case "sent":
					fmt.Fprintf(w, `{"scope":"sent","assets":[%s],"has_more":false}`, strings.Replace(sentText, `"ast_1"`, `"ast_2","mine":true`, 1))
				case "organization":
					if tc.name == "revoked-mid-page" && q.Get("cursor") == "" {
						fmt.Fprintf(w, `{"scope":"organization","assets":[%s],"has_more":true,"next_cursor":"next"}`, strings.Replace(sentText, "ast_1", "ast_3", 1))
						return
					}
					if tc.status == 200 {
						io.WriteString(w, `{"scope":"organization","assets":[],"has_more":false}`)
						return
					}
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"error":%q}`, tc.reason)
				default:
					t.Error(q)
				}
			})
			v, err := c.Overview(t.Context(), ShareFilter{}, false)
			if tc.wantErr {
				if err == nil || v.Total != 0 || len(v.Received.Items)+len(v.Sent.Items) != 0 || v.Others != nil {
					t.Fatal("partial result", v, err)
				}
				return
			}
			raw, _ := json.Marshal(v)
			if err != nil || v.Total != 2 || v.Received.Count != 1 || v.Sent.Count != 1 || strings.Contains(string(raw), `"others"`) != (tc.status == 200) {
				t.Fatal(string(raw), err)
			}
		})
	}
}
