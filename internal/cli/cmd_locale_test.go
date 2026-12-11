package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/applocale"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/paths"
)

func TestLocaleAndTodoUseSelectedProfile(t *testing.T) {
	sandbox(t)
	t.Setenv("LANG", "en_US.UTF-8")
	if _, err := creds.SetAPIKey("test-key", false); err != nil {
		t.Fatal(err)
	}
	if err := applocale.Save(paths.For("phone").State, "zh-Hant"); err != nil {
		t.Fatal(err)
	}
	var seen []string
	old := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Values("Accept-Language")
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"000000","data":{"items":[],"isLastPage":true,"pageNo":1}}`))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, tc := range []struct {
		profile string
		tag     any
	}{{"phone", "zh-Hant"}, {"other", nil}} {
		out, code := execCLI(t, "--profile", tc.profile, "language", "get", "--format", "json")
		if code != 0 || decode(t, out)["locale"] != tc.tag {
			t.Fatal(out)
		}
		seen = []string{"request did not run"}
		out, code = execCLI(t, "--profile", tc.profile, "todo", "list", "--format", "json")
		if code != 0 || (tc.tag == nil && len(seen) != 0) || (tc.tag != nil && (len(seen) != 1 || seen[0] != tc.tag)) {
			t.Fatalf("%s: header %v, output %s", tc.profile, seen, out)
		}
	}
}
