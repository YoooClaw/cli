package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/initiallocale"
	"github.com/YoooClaw/cli/internal/paths"
)

func callInitialLocale(t *testing.T, url, method, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url+"/initial-locale", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer gw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestInitialLocaleEndpoint(t *testing.T) {
	_, ts := newTestServer(t, "gw")

	status, body := callInitialLocale(t, ts.URL, http.MethodGet, "")
	if status != http.StatusOK || body["locale"] != nil {
		t.Fatalf("empty GET = %d %v", status, body)
	}

	status, body = callInitialLocale(t, ts.URL, http.MethodPost, `{"locale":"en-US"}`)
	if status != http.StatusOK || body["locale"] != initiallocale.English || body["changed"] != true {
		t.Fatalf("POST = %d %v", status, body)
	}
	state, found, err := initiallocale.Read(paths.RootDir())
	if err != nil || !found || state.Locale != initiallocale.English {
		t.Fatalf("stored = %+v %v %v", state, found, err)
	}
	if info, err := os.Stat(initiallocale.Path(paths.RootDir())); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v %v", info, err)
	}

	status, body = callInitialLocale(t, ts.URL, http.MethodGet, "")
	if status != http.StatusOK || body["locale"] != initiallocale.English {
		t.Fatalf("GET = %d %v", status, body)
	}

	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `{"locale":"ja-JP"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("unsupported POST status = %d", status)
	}
	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `not json`)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid POST status = %d", status)
	}
	status, _ = callInitialLocale(t, ts.URL, http.MethodDelete, "")
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE status = %d", status)
	}
}

// messageBridge delivers the documented {method, body} envelope as the request
// body; the bare {"locale": ...} form stays valid for local callers.
func TestInitialLocaleMessageBridgeEnvelope(t *testing.T) {
	_, ts := newTestServer(t, "gw")

	status, body := callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":"{\"locale\":\"en-US\"}"}`)
	if status != http.StatusOK || body["locale"] != initiallocale.English || body["changed"] != true {
		t.Fatalf("POST envelope = %d %v", status, body)
	}
	state, found, err := initiallocale.Read(paths.RootDir())
	if err != nil || !found || state.Locale != initiallocale.English {
		t.Fatalf("stored envelope = %+v %v %v", state, found, err)
	}

	// Same-value replay keeps the documented changed:false receipt.
	status, body = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":"{\"locale\":\"en-US\"}"}`)
	if status != http.StatusOK || body["changed"] != false {
		t.Fatalf("POST envelope replay = %d %v", status, body)
	}

	status, body = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":"{\"locale\":\"zh-Hans\"}"}`)
	if status != http.StatusOK || body["locale"] != initiallocale.Chinese {
		t.Fatalf("POST envelope zh = %d %v", status, body)
	}

	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":"{\"locale\":\"ja-JP\"}"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("POST envelope unsupported status = %d", status)
	}
	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":"not json"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("POST envelope invalid body status = %d", status)
	}
	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"POST","body":null}`)
	if status != http.StatusBadRequest {
		t.Fatalf("POST envelope missing body status = %d", status)
	}
	status, _ = callInitialLocale(t, ts.URL, http.MethodPost, `{"method":"GET","body":"{\"locale\":\"en-US\"}"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("POST envelope GET method status = %d", status)
	}
}
