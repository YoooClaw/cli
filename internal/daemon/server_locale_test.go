package daemon

import "testing"

func TestGatewayAppLocale(t *testing.T) {
	_, ts := newTestServer(t, "")
	call := func(method, body string) map[string]any {
		return asClient(t, "POST", ts.URL+"/gateway/plugin.locale."+method, "test-phone", body)
	}
	get := func() map[string]any { return gatewayData(t, call("get", "{}")) }
	if r := get(); r["locale"] != nil || r["source"] != "unset" {
		t.Fatal(r)
	}
	for _, tc := range []struct {
		body, want string
		previous   any
		changed    bool
	}{
		{`{"locale":"zh-Hans"}`, "zh-Hans", nil, true},
		{`{"locale":"zh-Hans"}`, "zh-Hans", "zh-Hans", false},
		{`{"locale":"ja"}`, "ja", "zh-Hans", true},
	} {
		r := gatewayData(t, call("set", tc.body))
		if r["locale"] != tc.want || r["previous"] != tc.previous || r["changed"] != tc.changed {
			t.Fatal(r)
		}
	}
	for _, body := range []string{`{}`, `{"locale":""}`, `{"locale":"en,fr;q=0.5"}`, `{"locale":"en\r\nBad: value"}`} {
		if r := call("set", body); r["ok"] != false {
			t.Fatal(r)
		}
	}
	if r := get(); r["locale"] != "ja" || r["source"] != "app" {
		t.Fatal(r)
	}
}
