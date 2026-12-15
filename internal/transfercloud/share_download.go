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
	// The timeout includes reading up to 1 GiB. Keep the longer deadline
	// local to signed OSS requests, including a renewed link.
	downloadClient := *c.client.http
	downloadClient.Timeout = time.Hour
	for attempt := 0; attempt < 2; attempt++ {
		a, err := c.asset(ctx, id, admin)
		if err != nil {
			return "", err
		}
		f := a.File
		if f == nil {
			return "", errs.New(errs.CodeInvalidArgument, "这是文本分享，请使用 share get 阅读")
		}
		if f.Size < 1 || f.Size > 1<<30 {
			return "", badShareResponse()
		}
		if _, err = validateOSSURL(f.URL); err != nil {
			return "", badShareResponse()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
		if err != nil {
			return "", badShareResponse()
		}
		req.Header.Set("Accept-Encoding", "identity")
		res, err := downloadClient.Do(req)
		if err != nil {
			return "", errs.New(errs.CodeNetworkError, "文件下载失败，请稍后重试")
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			if res.StatusCode == http.StatusForbidden && attempt == 0 {
				continue
			}
			return "", errs.New(errs.CodeNetworkError, "无法下载分享文件，请重新检查访问权限")
		}
		defer res.Body.Close()
		if res.ContentLength >= 0 && res.ContentLength != f.Size {
			return "", badShareResponse()
		}
		return saveShare(res.Body, dest, f.Name, f.Size, f.SHA256)
	}
	return "", badShareResponse()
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
		return "", errs.New(errs.CodeAlreadyExists, "目标文件已存在，请换一个文件名")
	}
	if err != nil {
		return "", errs.New(errs.CodeStorageUnavailable, "无法创建下载文件")
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, h), io.LimitReader(src, size+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n != size || (digest != "" && !strings.EqualFold(digest, hex.EncodeToString(h.Sum(nil)))) {
		_ = os.Remove(file.Name())
		return "", errs.New("YOOOCLAW_SHARE_DOWNLOAD_FAILED", "下载未完成或文件校验失败")
	}
	return file.Name(), nil
}
