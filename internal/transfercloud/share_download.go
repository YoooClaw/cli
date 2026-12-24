package transfercloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/errs"
)

var safeShareExt = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,12}$`)

// DownloadShare never uses the original filename as a destination, and keeps
// the credentials for Pixiu off the signed request. Renew an expired link once.
func (c *ShareClient) DownloadShare(ctx context.Context, id string, admin bool, dest string) (string, error) {
	// Long downloads may keep going while data arrives. Still cancel a stalled
	// connection and respect the caller's cancellation.
	downloadClient := *c.client.http
	downloadClient.Timeout = 0
	for attempt := 0; attempt < 2; attempt++ {
		a, err := c.asset(ctx, id, admin)
		if err != nil {
			return "", err
		}
		f := a.File
		if f == nil {
			return "", errs.New(errs.CodeInvalidArgument, "Use share get to read this text share")
		}
		if f.Size < 0 {
			return "", badShareResponse()
		}
		if _, err = validateOSSURL(f.URL); err != nil {
			return "", badShareResponse()
		}
		downloadCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		req, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, f.URL, nil)
		if err != nil {
			return "", badShareResponse()
		}
		req.Header.Set("Accept-Encoding", "identity")
		timer := time.AfterFunc(downloadIdleTimeout, cancel)
		defer timer.Stop()
		res, err := downloadClient.Do(req)
		if err != nil {
			return "", errs.New(errs.CodeNetworkError, "Download failed. Try again later")
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			if res.StatusCode == http.StatusForbidden && attempt == 0 {
				continue
			}
			return "", errs.New(errs.CodeNetworkError, "Cannot download the shared file. Check your access permissions")
		}
		defer res.Body.Close()
		if res.ContentLength >= 0 && res.ContentLength != f.Size {
			return "", badShareResponse()
		}
		return saveShare(idleReader{res.Body, timer}, dest, f.Name, f.Size, f.SHA256)
	}
	return "", badShareResponse()
}

const downloadIdleTimeout = 5 * time.Minute

type idleReader struct {
	io.Reader
	timer *time.Timer
}

func (r idleReader) Read(buf []byte) (int, error) {
	n, err := r.Reader.Read(buf)
	if n > 0 {
		r.timer.Reset(downloadIdleTimeout)
	}
	return n, err
}

func saveShare(src io.Reader, dest, name string, size int64, digest string) (string, error) {
	var file *os.File
	var err error
	if dest == "" {
		ext := filepath.Ext(name)
		if !safeShareExt.MatchString(ext) {
			ext = ""
		}
		file, err = os.CreateTemp("", "yc-share-*"+ext)
	} else {
		file, err = os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	}
	if errors.Is(err, os.ErrExist) {
		return "", errs.New(errs.CodeAlreadyExists, "The destination already exists. Choose a different filename")
	}
	if err != nil {
		return "", errs.New(errs.CodeStorageUnavailable, "Cannot create the download file")
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, h), io.LimitReader(src, size+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n != size || (digest != "" && !strings.EqualFold(digest, hex.EncodeToString(h.Sum(nil)))) {
		_ = os.Remove(file.Name())
		return "", errs.New("YOOOCLAW_SHARE_DOWNLOAD_FAILED", "The download was incomplete or the file failed verification")
	}
	return file.Name(), nil
}
