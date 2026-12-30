package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
)

const appRecordPageSize = 50

var dataRecordMethods = []string{"data.capabilities", "data.list", "data.get", "data.share", "data.content", "data.resolve", "data.upload.begin", "data.upload.chunk", "data.upload.status", "data.upload.commit", "data.upload.abort"}

func dataRecordPath(path string) bool {
	for _, method := range dataRecordMethods {
		if path == "/gateway/"+method {
			return true
		}
	}
	return false
}

// Both raw RPC bodies and messageBridge's POST envelope are supported. Bound the
// outer frame before decoding; the inner operation cannot change HTTP method.
func decodeDataBody(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	if err := parseDataBody(r, out, limit); err != nil {
		writeDataError(w, err)
		return false
	}
	return true
}

// data.share uses the gateway error envelope, unlike the data read and write RPCs.
func parseDataBody(r *http.Request, out any, limit int64) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2*limit+1025))
	if err != nil || int64(len(raw)) > 2*limit+1024 {
		return data.Error("TOO_LARGE", "data request too large")
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return data.Error("INVALID_PARAMS", "invalid JSON request")
	}
	if method, ok := probe["method"]; ok {
		var m string
		if len(probe) != 2 || json.Unmarshal(method, &m) != nil || m != "POST" {
			return data.Error("INVALID_PARAMS", "expected POST envelope")
		}
		var body string
		if json.Unmarshal(probe["body"], &body) != nil {
			return data.Error("INVALID_PARAMS", "envelope body must be a JSON string")
		}
		raw = []byte(body)
	}
	if int64(len(raw)) > limit {
		return data.Error("TOO_LARGE", "data request too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(out); err != nil || dec.Decode(new(any)) != io.EOF || string(bytes.TrimSpace(raw)) == "null" {
		return data.Error("INVALID_PARAMS", "invalid data request fields")
	}
	return nil
}

// App records may omit capturedAt or send an unparsable device time. Keep
// the strict timestamp contract for other data sources and unknown fields.
func recordCapturedAt(raw json.RawMessage, m *data.Metadata, store *data.Store) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &m.CapturedAt); err != nil {
		if store.Workspace == nil || m.Source != data.RecordSource {
			return data.Error("INVALID_PARAMS", "invalid capturedAt")
		}
		m.CapturedAt = nil
	}
	return nil
}

// Public projections retain display metadata but never expose daemon filesystem paths.
func publicDataObject(o data.Object) map[string]json.RawMessage {
	b, _ := json.Marshal(o)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	delete(m, "blobPath")
	return m
}

// Wuying images use either the original agent directory or a versioned
// runner behind a stable executable symlink. An empty runner directory
// left behind by an uninstall is not sufficient to enable migration.
func wuyingRecordHost(root string) bool {
	if info, err := os.Stat(filepath.Join(root, "opt/ac-linux-agent")); err == nil && info.IsDir() {
		return true
	}
	info, err := os.Stat(filepath.Join(root, "opt/wuying-agent-runner/bin/wuying-agent-runner"))
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

// Enabled profiles share the desktop user's directory with Thread.
func recordWorkspaceDir(cfg config.Config) string {
	if enabled := cfg.Data.ContextRecords; enabled != nil {
		if !*enabled {
			return ""
		}
	} else if runtime.GOOS != "linux" || !wuyingRecordHost("/") {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, "Context")
}

// LocalRecordWorkspace resolves the same owner and migration identity as the
// App without a daemon connection. Only the active key sees desktop files.
func LocalRecordWorkspace(cfg config.Config) *data.Workspace {
	dir := recordWorkspaceDir(cfg)
	if dir == "" {
		return nil
	}
	set := creds.ResolveAPIKeyEntries()
	entry := set.DefaultEntry
	if entry == nil || entry.Label == "" || entry.Key == "" {
		return nil
	}
	return &data.Workspace{Dir: dir, Label: entry.Label, Identity: dataIdentity(entry.Label, entry.Key, cfg), PrivateWrites: len(set.Entries) > 1}
}

// Context belongs to the workspace owner, not every key that can reach the
// daemon. Leave secondary clients and generic data on their private store.
func (s *server) bindRecordWorkspace(store *data.Store, a authResult) {
	dir := recordWorkspaceDir(s.cfg)
	if dir == "" {
		return
	}
	set := s.snapshotCreds()
	if a.scope() != "" {
		entry := set.DefaultEntry
		if entry == nil && len(set.Entries) == 1 {
			entry = &set.Entries[0]
		}
		if entry == nil || entry.Label != a.clientLabel || entry.Key == "" {
			return
		}
	}
	store.Workspace = &data.Workspace{Dir: dir, Label: a.clientLabel, Cache: s.recordCache, PrivateWrites: len(set.Entries) > 1}
	// Legacy UUID reads and upload replays need the owner even when
	// no migration has been requested in this daemon session.
	if runtime.GOOS == "linux" && a.scope() != "" {
		store.Workspace.Identity = s.dataImportIdentity(a.clientLabel)
	}
}

func (s *server) handleDataRecords(w http.ResponseWriter, r *http.Request, a authResult) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		if r.URL.Path == "/gateway/data.share" {
			gatewayErr(w, "INVALID_PARAMS", "Expected a POST request")
			return
		}
		writeDataError(w, data.Error("NOT_FOUND", "endpoint not found"))
		return
	}
	store := s.dataStore()
	s.bindRecordWorkspace(store, a)
	method := strings.TrimPrefix(r.URL.Path, "/gateway/")
	respond := func(v any) { writeJSON(w, 200, map[string]any{"ok": true, "data": v}) }
	// Remote reads are strictly client-owned, including historical shared labels.
	owned := func(id string) (data.Object, error) {
		o, e := store.Show(id, a.scope())
		if e == nil && a.scope() != "" && o.ClientLabel != a.clientLabel {
			e = data.Error("NOT_FOUND", "object not found")
		}
		return o, e
	}
	switch method {
	case "data.share":
		s.handleDataShare(w, r, a, store)
	case "data.capabilities":
		var body struct{}
		if !decodeDataBody(w, r, &body, 4096) {
			return
		}
		respond(map[string]any{"protocol": "data-records/1", "methods": append(append([]string{}, dataRecordMethods...), "data.write", "data.import", "data.import.status", "data.import.retry"), "maxInlineBytes": min(store.Config.MaxInlineBytes, int64(data.ChunkBytes)), "maxChunkBytes": data.ChunkBytes, "maxUploadBytes": store.Config.MaxImportBytes, "maxImportBytes": store.Config.MaxImportBytes, "quotaBytes": store.Config.QuotaBytes, "maxPendingUploads": 32, "maxListLimit": appRecordPageSize, "scope": "client", "ossImportAvailable": s.dataImports != nil})
	case "data.list":
		var b struct {
			Source string   `json:"source"`
			Type   string   `json:"type"`
			From   string   `json:"from"`
			To     string   `json:"to"`
			Query  string   `json:"query"`
			Tags   []string `json:"tags"`
			Cursor string   `json:"cursor"`
			Limit  int      `json:"limit"`
		}
		if !decodeDataBody(w, r, &b, 64<<10) {
			return
		}
		if b.Limit == 0 {
			b.Limit = appRecordPageSize
		}
		// Preserve the default and page oversized requests instead of rejecting them.
		b.Limit = min(b.Limit, appRecordPageSize)
		f := data.Filter{Source: b.Source, Type: b.Type, From: b.From, To: b.To, RecordQuery: strings.TrimSpace(b.Query), Tags: b.Tags, Cursor: b.Cursor, Limit: b.Limit, Scope: a.scope()}
		if a.scope() != "" {
			f.Client = a.clientLabel
		}
		p, e := store.List(f)
		if e != nil {
			writeDataError(w, e)
			return
		}
		items := make([]map[string]json.RawMessage, 0, len(p.Items))
		for _, o := range p.Items {
			items = append(items, publicDataObject(o))
		}
		respond(map[string]any{"items": items, "nextCursor": p.NextCursor})
	case "data.get", "data.content":
		var b struct {
			ID     string `json:"id"`
			Offset int64  `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if !decodeDataBody(w, r, &b, 4096) {
			return
		}
		if method == "data.get" {
			o, e := owned(b.ID)
			if e != nil {
				writeDataError(w, e)
				return
			}
			respond(publicDataObject(o))
			return
		}
		if b.Limit == 0 {
			b.Limit = data.ChunkBytes
		}
		chunk, e := store.Content(b.ID, a.scope(), b.Offset, b.Limit)
		if e != nil {
			writeDataError(w, e)
			return
		}
		respond(chunk)
	case "data.resolve":
		var b struct {
			Key string `json:"idempotencyKey"`
		}
		if !decodeDataBody(w, r, &b, 4096) {
			return
		}
		o, e := store.Resolve(b.Key, a.clientLabel)
		if e != nil {
			writeDataError(w, e)
			return
		}
		u, e := data.NewUploads(store).Resolve(b.Key, a.clientLabel, s.dataImportIdentity(a.clientLabel))
		if e != nil {
			writeDataError(w, e)
			return
		}
		var job *data.ImportStatus
		if s.dataImports != nil {
			job, e = s.dataImports.Resolve(b.Key, a.clientLabel)
			if e != nil {
				writeDataError(w, e)
				return
			}
		}
		var object any
		if o != nil {
			object = publicDataObject(*o)
		}
		respond(map[string]any{"object": object, "upload": u, "import": job})
	case "data.upload.begin":
		var b struct {
			data.UploadRequest
			Captured json.RawMessage `json:"capturedAt"`
		}
		if !decodeDataBody(w, r, &b, 128<<10) {
			return
		}
		if err := recordCapturedAt(b.Captured, &b.Metadata, store); err != nil {
			writeDataError(w, err)
			return
		}
		if b.Source == "" {
			b.Source = "relay"
		}
		st, e := data.NewUploads(store).Begin(b.UploadRequest, a.clientLabel, s.dataImportIdentity(a.clientLabel))
		if e != nil {
			writeDataError(w, e)
			return
		}
		respond(st)
	default:
		var b struct {
			UploadID      string `json:"uploadId"`
			Offset        int64  `json:"offset"`
			ContentBase64 string `json:"contentBase64"`
		}
		if !decodeDataBody(w, r, &b, int64(base64.StdEncoding.EncodedLen(data.ChunkBytes)+(16<<10))) {
			return
		}
		u := data.NewUploads(store)
		identity := s.dataImportIdentity(a.clientLabel)
		var st data.UploadStatus
		var e error
		switch method {
		case "data.upload.status":
			st, e = u.Status(b.UploadID, a.clientLabel, identity)
		case "data.upload.commit":
			st, e = u.Commit(b.UploadID, a.clientLabel, identity)
		case "data.upload.abort":
			st, e = u.Abort(b.UploadID, a.clientLabel, identity)
		case "data.upload.chunk":
			if len(b.ContentBase64) > base64.StdEncoding.EncodedLen(data.ChunkBytes) {
				writeDataError(w, data.Error("TOO_LARGE", "chunk too large"))
				return
			}
			var raw []byte
			raw, e = base64.StdEncoding.Strict().DecodeString(b.ContentBase64)
			if e != nil {
				e = data.Error("INVALID_PARAMS", "invalid base64")
			} else {
				st, e = u.Chunk(b.UploadID, a.clientLabel, identity, b.Offset, raw)
			}
		}
		if e != nil {
			writeDataError(w, e)
			return
		}
		respond(st)
	}
}
