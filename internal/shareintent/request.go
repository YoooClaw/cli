// Package shareintent binds share retries to the original account, content and recipients.
package shareintent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

type Request struct {
	// Gateway retries carry the same UUID without the CLI's explicit retry flag.
	Gateway    bool                  `json:"-"`
	RequestID  string                `json:"requestId"`
	Owner      string                `json:"owner"`
	Targets    transfercloud.Targets `json:"targets"`
	Retry      bool                  `json:"retry,omitempty"`
	ConfirmAll bool                  `json:"confirmAll,omitempty"`
}

func Owner(label, key, host string) string {
	sum := sha256.Sum256([]byte(label + "\x00" + key + "\x00" + host))
	return hex.EncodeToString(sum[:])
}

func NewID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0xf | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

var uuid = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")

func (r *Request) Validate() error {
	if !uuid.MatchString(r.RequestID) {
		return errs.New(errs.CodeInvalidArgument, "Use the UUID returned by the original share")
	}
	if r.Targets.Scope == "all" && !r.ConfirmAll {
		return errs.New(errs.CodeConfirmationRequired, "Confirm sharing with every member before using --confirm-all")
	}
	bad := errs.New(errs.CodeInvalidArgument, "Choose --to-name, --to with recipients, --scope organization, or --scope all with --confirm-all")
	if r.ConfirmAll && r.Targets.Scope != "all" {
		return bad
	}
	switch r.Targets.Scope {
	case "members":
		for i, id := range r.Targets.To {
			r.Targets.To[i] = strings.TrimSpace(id)
			if r.Targets.To[i] == "" {
				return errs.New(errs.CodeInvalidArgument, "Provide a nonempty recipient for --to")
			}
		}
		slices.Sort(r.Targets.To)
		r.Targets.To = slices.Compact(r.Targets.To)
		if len(r.Targets.To) < 1 {
			return bad
		}
	case "all", "organization":
		if len(r.Targets.To) > 0 {
			return bad
		}
		r.Targets.To = nil
	default:
		return bad
	}
	return nil
}

// Bind writes only a digest. A changed account, source or recipient must not
// turn a retry into a second share. Never overwrite a previous request.
func (r Request) Bind(state, kind string, snapshot ...string) error {
	if r.Gateway {
		// Validate sorts and deduplicates in place. Keep the wire request intact.
		r.Targets.To = slices.Clone(r.Targets.To)
		r.RequestID = strings.ToLower(r.RequestID) // only the local lookup is case-insensitive
	}
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal([]any{r.Owner, r.Targets, kind, snapshot})
	if err != nil || r.Owner == "" {
		return errs.New(errs.CodeInvalidArgument, "Missing share identity")
	}
	digest := sha256.Sum256(raw)
	dir := filepath.Join(state, "share-requests")
	if r.Gateway {
		return r.bindGateway(dir, hex.EncodeToString(digest[:]))
	}
	name := filepath.Join(dir, r.RequestID)
	if r.Retry {
		stored, err := os.ReadFile(name)
		if err != nil || string(stored) != hex.EncodeToString(digest[:]) {
			return errs.New("YOOOCLAW_SHARE_REQUEST_CONFLICT", "The original share is missing or changed. Check sent shares before starting a new one")
		}
		return nil
	}
	storage := errs.New(errs.CodeStorageUnavailable, "Cannot save the share request for retry")
	if fsutil.EnsureDir(dir, fsutil.DirMode) != nil {
		return storage
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fsutil.SecretFileMode)
	if err != nil {
		return storage
	}
	_, err = f.WriteString(hex.EncodeToString(digest[:]))
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return storage
	}
	return nil
}

// The daemon is the sole writer for its profile. Serialize only the local
// read/create pair, never the RPC or upload. Different accounts may reuse a UUID.
var gatewayMu sync.Mutex

func (r Request) bindGateway(dir, digest string) error {
	key := sha256.Sum256([]byte(r.Owner + "\x00" + r.RequestID))
	name := filepath.Join(dir, "gateway", hex.EncodeToString(key[:]))
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	stored, err := os.ReadFile(name)
	if err == nil {
		if string(stored) != digest {
			return errs.New("REQUEST_CONFLICT", "This requestId was used with a different record, content or recipients")
		}
		return nil
	}
	if !os.IsNotExist(err) || fsutil.WriteAtomic(name, []byte(digest), fsutil.SecretFileMode) != nil {
		return errs.New("STORAGE_UNAVAILABLE", "Cannot save this share for retry")
	}
	return nil
}
