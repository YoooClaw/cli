package daemon

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/YoooClaw/cli/internal/initiallocale"
	"github.com/YoooClaw/cli/internal/paths"
)

// handleInitialLocale stores the pre-install App language before Thread is
// installed. It is independent of the runtime App locale sync; Thread reads
// the same file during its first database initialization.
func (s *server) handleInitialLocale(w http.ResponseWriter, r *http.Request) {
	root := paths.RootDir()
	switch r.Method {
	case http.MethodGet:
		state, found, err := initiallocale.Read(root)
		if err != nil {
			s.logger.Warn("initial-locale: read failed: " + err.Error())
			writeJSON(w, http.StatusServiceUnavailable, errBody("INITIAL_LOCALE_UNAVAILABLE", "initial locale hint unavailable"))
			return
		}
		body := map[string]any{"ok": true, "locale": nil}
		if found {
			body["locale"] = state.Locale
			body["updatedAt"] = state.UpdatedAt
		}
		writeJSON(w, http.StatusOK, body)
	case http.MethodPost:
		var input struct {
			Locale string `json:"locale"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&input); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("INVALID_PARAMS", "request body requires locale"))
			return
		}
		if initiallocale.Normalize(input.Locale) == "" {
			writeJSON(w, http.StatusBadRequest, errBody("INVALID_PARAMS", "only en or zh-CN and common variants are supported"))
			return
		}
		state, changed, err := initiallocale.Write(root, input.Locale)
		if err != nil {
			s.logger.Error("initial-locale: write failed: " + err.Error())
			writeJSON(w, http.StatusServiceUnavailable, errBody("INITIAL_LOCALE_UNAVAILABLE", "initial locale hint write failed"))
			return
		}
		s.logger.Info("initial-locale: locale=" + state.Locale + " changed=" + boolText(changed))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "locale": state.Locale, "changed": changed})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errBody("METHOD_NOT_ALLOWED", "only GET / POST"))
	}
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
