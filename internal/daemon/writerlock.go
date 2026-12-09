package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
)

// writerLockFileName 是 hermes 插件的 profile 写者锁文件名。
// 插件模式下插件直写通知存储并全程持有该锁（OS 建议锁，进程退出自动释放）；
// standalone daemon 与插件互斥，启动前必须探测。
const writerLockFileName = "writer.lock"

// PrecheckStart 在 spawn / 前台运行前做启动前校验：standalone（非 proxied）
// 模式与 hermes 插件的写者锁互斥。proxied 模式豁免——那是插件自己托管的
// daemon，不写通知、不拨隧道。
func PrecheckStart(ctx *clictx.Context, opts StartOpts) error {
	return PrecheckStartFor(ctx.Paths, opts)
}

// PrecheckStartFor is the explicit-path variant used by yclib before it
// re-execs an embedding host. Keeping the check in the parent process lets
// callers receive YOOOCLAW_DAEMON_DISABLED_BY_PLUGIN directly instead of a
// misleading three-second "daemon.lock was not written" timeout.
func PrecheckStartFor(p paths.Paths, opts StartOpts) error {
	cfg, err := config.Load(p)
	if err != nil {
		return err
	}
	mode := resolveIngressMode(opts, cfg)
	if mode != config.IngressProxied {
		if err := checkWriterLock(p); err != nil {
			return err
		}
	}
	if needsRelayConsumerLock(mode, cfg) {
		return checkRelayConsumerLock(p)
	}
	return nil
}

// checkWriterLock 探测写者锁；被其他进程持有时返回结构化错误。
// 探测失败时必须 fail closed：无法证明插件未持锁就启动 standalone daemon，
// 会重新引入双写与双 Relay consumer。
func checkWriterLock(p paths.Paths) error {
	held, owner, err := WriterLockStatus(p)
	if err != nil {
		return errs.New(errs.CodeStorageUnavailable, "Cannot inspect Hermes plugin writer lock: "+err.Error()).
			WithHint("Check writer.lock permissions before retrying. Standalone startup requires a known lock state")
	}
	if !held {
		return nil
	}
	return errs.New(errs.CodeDaemonDisabledByPlugin,
		"Notification store held exclusively by "+owner+"; standalone daemon disabled").
		WithHint("Disable the Hermes plugin before retrying. It writes notifications directly while active")
}

// WriterLockStatus reports whether the profile writer lock is currently held
// and returns the diagnostic owner stored beside the OS lock. Installers use
// this to perform an explicit Hermes -> standalone ownership handoff without
// guessing from a stale JSON file.
func WriterLockStatus(p paths.Paths) (held bool, owner string, err error) {
	path := filepath.Join(p.Dir, writerLockFileName)
	held, err = probeWriterFileLock(path)
	if err != nil {
		return false, "", err
	}
	return held, writerLockOwnerHint(path), nil
}

// writerLockOwnerHint 读取锁文件元数据拼诊断信息；内容仅供展示，
// 互斥语义完全由 OS 锁保证。
func writerLockOwnerHint(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "Hermes plugin"
	}
	var meta struct {
		Owner string `json:"owner"`
		PID   int    `json:"pid"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Owner == "" {
		return "Hermes plugin"
	}
	hint := meta.Owner
	if meta.PID > 0 {
		hint += " (pid " + strconv.Itoa(meta.PID) + ")"
	}
	return hint
}
