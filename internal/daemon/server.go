package daemon

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/YoooClaw/cli/internal/diagnostics"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/YoooClaw/cli/internal/assets"
	"github.com/YoooClaw/cli/internal/calendar"
	"github.com/YoooClaw/cli/internal/capturerecording"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/contextevent"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/envhost"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/healthdata"
	"github.com/YoooClaw/cli/internal/light"
	"github.com/YoooClaw/cli/internal/lightrule"
	"github.com/YoooClaw/cli/internal/location"
	"github.com/YoooClaw/cli/internal/notif"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/YoooClaw/cli/internal/reminders"
	"github.com/YoooClaw/cli/internal/transfer"
	"github.com/YoooClaw/cli/internal/transferjob"
	updater "github.com/YoooClaw/cli/internal/update"
	"github.com/YoooClaw/cli/internal/version"
	"github.com/YoooClaw/cli/internal/voice"
)

// ProtocolVersion 是手机端协议协商版本。
const ProtocolVersion = 1

// Capabilities 是本 build 支持的 daemon/Relay 能力。
var Capabilities = []string{"data", "data-oss-import", "notifications", "recordings", "locations", "calendars", "reminders", "health-data", "health-data-daily-v3", "health-data-details-v1", "images", "lightrules", "multi-apikey", "transfer", "voice-history"}

// StartOpts 是 daemon 启动参数。
type StartOpts struct {
	Bind       string
	Port       int
	LogLevel   string
	Owner      string
	Generation string
	// IngressMode 覆盖 config.ingress.mode（standalone|proxied|direct）；空则回退 env/config。
	IngressMode string
	// EgressCallbackURL/Token 覆盖 config.ingress.egressCallback（proxied 模式出站回投）。
	EgressCallbackURL   string
	EgressCallbackToken string
}

type runtimeState struct {
	startedAt   string
	mu          sync.Mutex
	lastIngest  string
	ingestCount int
}

// RunForeground 前台运行 daemon 主循环（detach 子进程入口）。永不正常返回。
func RunForeground(ctx *clictx.Context, opts StartOpts) (runErr error) {
	root := filepath.Dir(filepath.Dir(ctx.Paths.Dir))
	diagnostics.Write(root, "info", "daemon.start_requested", map[string]any{"profile": ctx.Profile, "configPath": ctx.Paths.Config, "lockPath": ctx.Paths.DaemonLock})
	defer func() {
		if runErr != nil {
			diagnostics.Write(root, "error", "daemon.start_or_run_failed", map[string]any{"profile": ctx.Profile, "error": diagnostics.SafeError(runErr)})
		}
	}()
	if State(ctx.Paths).Running {
		return errs.New(errs.CodeDaemonAlreadyRunning, "Daemon already running")
	}
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return err
	}
	bind := firstNonEmptyStr(opts.Bind, cfg.Daemon.Bind)
	port := opts.Port
	if port == 0 {
		port = cfg.Daemon.Port
	}
	logLevel := firstNonEmptyStr(opts.LogLevel, cfg.Daemon.LogLevel)
	tokenRef, _ := creds.ResolveGatewayToken(cfg)
	token := tokenRef.Value
	credentialSet := creds.ResolveAPIKeyEntries()
	executable, _ := os.Executable()
	mode := resolveIngressMode(opts, cfg)

	loopback := bind == "127.0.0.1" || bind == "::1" || bind == "localhost"
	if !loopback && token == "" {
		return errs.New(errs.CodeUnauthorized, "Binding to "+bind+" requires a gateway token").
			WithHint("Run yoooclaw auth token-rotate or bind to 127.0.0.1")
	}

	_ = fsutil.EnsureDir(ctx.Paths.Dir, fsutil.DirMode)
	// OS 级单例互斥。仅靠 daemon.lock 的 check-then-write 有竞态：两个 daemon
	// 并发启动时端口 +1 回退让双方都能起来，后者的 lock 覆盖前者，之后退出时
	// 再互删对方的锁。flock 拿不到直接拒绝启动；获取本身出错（受限文件系统等）
	// 按未持有处理，退回原有 lock 文件语义，不把 daemon 卡死。
	releaseSingleton, lockErr := acquireProcessLock(filepath.Join(ctx.Paths.Dir, daemonSingletonName))
	if errors.Is(lockErr, errProcessLockHeld) {
		return errs.New(errs.CodeDaemonAlreadyRunning, "Another daemon holds the singleton lock")
	}
	if releaseSingleton != nil {
		defer releaseSingleton()
	}
	ctx.Paths.MigrateLogs()
	logger := NewLogger(ctx.Paths.DaemonLog, logLevel, false)
	defer logger.Close()
	logger.Info(diagnostics.Message("daemon.start_context", map[string]any{"profile": ctx.Profile, "version": version.Version, "executable": executable, "configPath": ctx.Paths.Config, "lockPath": ctx.Paths.DaemonLock, "ingress": mode, "relayEnabled": cfg.Relay.Enabled, "credentials": credentialSummary(credentialSet), "gatewayTokenSource": tokenRef.Source, "gatewayTokenPresent": token != ""}))
	if lockErr != nil {
		logger.Warn(diagnostics.Message("daemon.singleton_lock_unavailable", map[string]any{"error": diagnostics.SafeError(lockErr)}))
	}
	st := &runtimeState{startedAt: time.Now().UTC().Format(time.RFC3339)}
	// Validate all prerequisites before publishing daemon.lock. Previously a
	// proxied start without an api-key wrote the lock and then exited, leaving
	// callers (especially after WSL restarts) talking to a dead or reused PID.
	if mode == config.IngressProxied && len(credentialSet.Entries) == 0 {
		return errs.New(errs.CodeUnauthorized, "Proxied mode requires at least one API key for host authentication").
			WithHint("Configure an API key or use --ingress=standalone")
	}
	// standalone daemon 与 hermes 插件的存储写者锁互斥（daemonless plugin
	// mode）；proxied 模式豁免——那是插件自己托管的 daemon。
	if mode != config.IngressProxied {
		if err := checkWriterLock(ctx.Paths); err != nil {
			return err
		}
	}
	if needsRelayConsumerLock(mode, cfg) {
		releaseRelayConsumer, err := acquireRelayConsumerLock(ctx.Paths)
		if err != nil {
			return err
		}
		defer releaseRelayConsumer()
	}

	recordCache := new(data.RecordCache)
	if err := data.New(ctx.Paths.Data, cfg.Data).InitWithRecordCache(recordCache); err != nil {
		return err
	}
	storage := notif.NewStorage(ctx.Paths.Notifications, notif.PluginConfig{
		RetentionDays: cfg.Notification.RetentionDays, IgnoredApps: cfg.Notification.IgnoredApps,
	}, logger)
	if err := storage.Init(); err != nil {
		return err
	}
	recordingStorage := recording.NewStorage(ctx.Paths.Recordings, logger)
	if err := recordingStorage.Init(); err != nil {
		return err
	}
	recordingEventLog := recording.NewEventLog(ctx.Paths.Recordings)
	captureRoot := capturerecording.RecordingsPath(ctx.Paths.Voice)
	captureRecordingStorage := recording.NewCaptureStorage(captureRoot, logger)
	if err := captureRecordingStorage.Init(); err != nil {
		return err
	}
	ignored := map[string]bool{}
	for _, a := range cfg.Notification.IgnoredApps {
		ignored[a] = true
	}

	srv := &server{
		ctx: ctx, cfg: cfg, logger: logger, st: st, storage: storage, recordCache: recordCache,
		recordingStorage: recordingStorage, recordingEventLog: recordingEventLog,
		captureRecordingStorage: captureRecordingStorage, captureRecordingEventLog: recording.NewEventLog(captureRoot),
		locationStorage:   location.NewStorage(ctx.Paths.Locations),
		calendarStorage:   calendar.NewStorage(ctx.Paths.Calendars),
		reminderStorage:   reminders.NewStorage(ctx.Paths.Reminders),
		healthDataStorage: healthdata.NewStorage(ctx.Paths.HealthData),
		voiceStorage:      voice.NewStorage(ctx.Paths.Voice),
		token:             token, credentialSet: credentialSet, ignored: ignored, bind: bind,
		owner: opts.Owner, generation: opts.Generation, executable: executable,
		ingressMode: mode, egress: NoopEgress{},
		transfer: &transfer.Service{
			Warn: logger.Warn,
			Dir:  filepath.Join(ctx.Paths.Dir, "transfers"),
			Roots: transfer.Roots{
				transfer.TypeNotifications: ctx.Paths.Notifications,
				transfer.TypeRecordings:    ctx.Paths.Recordings,
				transfer.TypeWebPages:      ctx.Paths.WebPages,
				transfer.TypeImages:        ctx.Paths.Images,
			},
			Notifications: storage,
			Recordings:    recordingStorage,
		},
	}
	if _, err := srv.contextJournal(); err != nil {
		srv.logger.Error("context.event.unavailable: journal initialization failed; restart after repairing storage")
	}
	srv.initRecordingExports()
	if err := srv.startTransferImports(); err != nil {
		srv.logger.Warn("[transfer] automatic import unavailable: invalid fulfillment configuration; check cloud host and report URL override")
	}
	if srv.transferImports != nil {
		defer srv.transferImports.Stop()
	}
	if mode == config.IngressProxied {
		srv.egress = resolveProxyEgress(opts, cfg, logger)
	}

	// 监听；端口被占自动 +1（最多 64 次）。
	ln, actualPort, err := listenWithFallback(bind, port, logger)
	if err != nil {
		return err
	}
	defer ln.Close()
	srv.port = actualPort

	// ReadHeaderTimeout/IdleTimeout 防止半开连接把 goroutine/fd 无限攒下去
	// （长期运行后 accept 堆死是「daemon 还在但没响应」的典型来源）。
	// 不设 WriteTimeout/ReadTimeout：慢速手机端上传大 payload 是合法场景，
	// 请求体大小由 ServeHTTP 里的 MaxBytesReader 兜底。
	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	if err := WriteLock(ctx.Paths, Lock{
		PID: os.Getpid(), StartedAt: st.startedAt, Bind: bind, Port: actualPort, LogLevel: logLevel,
		Owner: opts.Owner, Generation: opts.Generation, Executable: executable, Version: version.Version, Profile: ctx.Profile,
	}); err != nil {
		return err
	}
	// Every non-os.Exit return path must retire the lock. This includes startup
	// failures and unexpected http.Server termination. Removal is PID-guarded:
	// a lingering old daemon must never delete a newer daemon's lock.
	selfPID := os.Getpid()
	defer RemoveLockIfOwnedBy(ctx.Paths, selfPID)
	diagnostics.Write(root, "info", "daemon.ready", map[string]any{"profile": ctx.Profile, "bind": bind, "port": actualPort, "lockPath": ctx.Paths.DaemonLock, "version": version.Version})
	logger.Info(fmt.Sprintf("Daemon listening on %s:%d (profile=%s, pid=%d)", bind, actualPort, ctx.Profile, os.Getpid()))
	switch mode {
	case config.IngressProxied:
		// 宿主代理到手机的连接：daemon 不连隧道，只暴露 ingest API。
		logger.Info("ingress=proxied: Relay disabled; waiting for host ingestion")
	case config.IngressDirect:
		logger.Info("ingress=direct: Relay disabled; accepting direct POST only")
	default: // standalone
		if cfg.Relay.Enabled {
			if len(credentialSet.Entries) == 0 {
				logger.Warn("Relay enabled without an API key. Only direct HTTP is available")
			} else {
				srv.tunnelSupervisor = relay.NewSupervisor(relay.SupervisorOptions{
					TunnelURL:          config.ResolveRelayURL(cfg),
					HTTPBaseURL:        "http://127.0.0.1:" + fmt.Sprint(actualPort),
					HTTPToken:          token,
					HeartbeatSec:       cfg.Relay.HeartbeatSec,
					ReconnectBackoffMs: cfg.Relay.ReconnectBackoffMs,
					StateDir:           ctx.Paths.Dir,
					Logger:             logger,
				})
				result := srv.tunnelSupervisor.Apply(credentialSet)
				srv.egress = NewRelayEgress(srv.tunnelSupervisor)
				logger.Info(fmt.Sprintf("Relay tunnels applied: started=%v unchanged=%v", result.Started, result.Unchanged))
			}
		}
	}
	if count := srv.recoverRecordingAudio(); count > 0 {
		logger.Info(fmt.Sprintf("[recording-recovery] recovered %d missing audio jobs", count))
	}

	stopMigration := srv.startRecordMigration()
	defer stopMigration()
	if err := srv.startDataImports(); err != nil {
		return err
	}
	defer srv.dataImports.Stop()

	if mode == config.IngressStandalone {
		srv.lastRecordingActivity.Store(time.Now().UnixNano())
		stopUpdates := updater.StartRuntime(func() (updater.Identity, error) { return updater.NewIdentity(ctx.Paths) }, executable,
			func() bool {
				return srv.updateIdle(time.Now())
			},
			func() bool { return srv.relayStatusPayload()["connected"] == true },
			func() bool { return cfg.AutoUpdate.Enabled }, logger.Warn)
		defer stopUpdates()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	srv.shutdown = func(reason string) {
		srv.shutdownOnce.Do(func() {
			stopMigration()
			logger.Info("Daemon exiting (" + reason + ")")
			diagnostics.Write(root, "info", "daemon.shutdown", map[string]any{"profile": ctx.Profile, "reason": reason})
			if sup := srv.supervisor(); sup != nil {
				sup.StopAll(reason)
			}
			srv.closeRecordingExports()
			if srv.dataImports != nil {
				srv.dataImports.Cancel()
			}
			if srv.transferImports != nil {
				srv.transferImports.Cancel()
			}
			// 给 in-flight 请求 3 秒收尾（正在落盘的 ingest 批次能写完），
			// 超时再硬关，保证退出不会被慢客户端拖死。
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := httpSrv.Shutdown(shutdownCtx); err != nil {
				_ = httpSrv.Close()
			}
			RemoveLockIfOwnedBy(ctx.Paths, selfPID)
			_ = logger.Close()
			os.Exit(0)
		})
	}

	go func() {
		sig := <-stop
		srv.shutdown("signal:" + sig.String())
	}()

	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		logger.Error("HTTP server error: " + err.Error())
		RemoveLockIfOwnedBy(ctx.Paths, selfPID)
		return err
	}
	return nil
}

type server struct {
	wakeRecordMigration     func()
	recordCache             *data.RecordCache
	runningShares           sync.Map
	localeMu                sync.Mutex
	contextOnce             sync.Once
	contextDelivery         chan struct{}
	contextLog              *contextevent.Log
	contextErr              error
	contextStreams          atomic.Int64
	lastRecordingActivity   atomic.Int64
	activeRecordingWrites   atomic.Int64
	activeRequests          atomic.Int64
	ctx                     *clictx.Context
	cfg                     config.Config
	logger                  *Logger
	st                      *runtimeState
	storage                 *notif.Storage
	recordingStorage        *recording.Storage
	recordingEventLog       *recording.EventLog
	recordingExports        *recording.ExportService
	captureRecordingExports *recording.ExportService
	exportOnce              sync.Once
	recordingExportStartMu  sync.Mutex
	exportCloudFn           func(label string) (recording.ExportCloud, error)
	transfer                *transfer.Service
	transferImports         *transferjob.Service
	ingressMode             string
	token                   string
	ignored                 map[string]bool
	bind                    string
	port                    int
	owner                   string
	generation              string
	executable              string
	dataImports             *data.Imports
	shutdown                func(string)
	shutdownOnce            sync.Once
	locationStorage         *location.Storage
	calendarStorage         *calendar.Storage
	reminderStorage         *reminders.Storage
	healthDataStorage       *healthdata.Storage
	voiceStorage            *voice.Storage
	assetReader             *assets.Service
	assetOnce               sync.Once

	captureRecordingStorage  *recording.Storage
	captureRecordingEventLog *recording.EventLog
	recordingResultMu        sync.Mutex

	// shareMu 保护下面三个字段：/daemon/reload 会在请求 goroutine 里整体替换它们，
	// 而每个并发请求都在读（鉴权、status、egress 推送）。
	shareMu          sync.RWMutex
	credentialSet    creds.CredentialSet
	tunnelSupervisor *relay.Supervisor
	egress           Egress
}

func (s *server) snapshotCreds() creds.CredentialSet {
	s.shareMu.RLock()
	defer s.shareMu.RUnlock()
	return s.credentialSet
}

func (s *server) supervisor() *relay.Supervisor {
	s.shareMu.RLock()
	defer s.shareMu.RUnlock()
	return s.tunnelSupervisor
}

// retargetRelayIfStale 把隧道重指到当前配置解析出的 relay 地址。环境切换（reload
// 换 profile/env）之后 s.cfg 已经指向新地址，但既有 client 还拨着旧的；health 探针
// 发现 stale 时调用这里补一次重连，App 下一次探测就能拿到 ok:true。
func (s *server) retargetRelayIfStale() bool {
	sup := s.supervisor()
	if sup == nil {
		return false
	}
	s.shareMu.RLock()
	expected := config.ResolveRelayURL(s.cfg)
	s.shareMu.RUnlock()
	changed, restarted := sup.Retarget(expected)
	if changed {
		s.logger.Info(fmt.Sprintf("Health probe detected a stale Relay address; updated and reconnected: %v", restarted))
	}
	return changed
}

func (s *server) currentEgress() Egress {
	s.shareMu.RLock()
	defer s.shareMu.RUnlock()
	return s.egress
}

// maxRequestBodyBytes 是单请求体上限。最大的合法 payload 是 base64 图片同步
// （config.image.maxBytes 默认 20MB，base64 膨胀 ~1.37x），64MB 足够宽裕；
// 没有上限的话一个恶意/异常的大 POST 就能把 daemon 直接 OOM。
const maxRequestBodyBytes = 64 << 20

// maxIngestFutureSkew 是采集时间允许超前本机时钟的偏差。手机时钟偶有漂移，
// 但一个远在未来的 collectedAt 会让「旧快照不覆盖新快照」的比较把后续正常
// 上报全部挡掉，因此在入口直接拒绝。
const maxIngestFutureSkew = 24 * time.Hour

func collectedAtTooFarInFuture(collected time.Time) bool {
	return !collected.IsZero() && collected.After(time.Now().Add(maxIngestFutureSkew))
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			// 只把 panic 详情（可能带内部路径 / 数据结构）落日志；daemon 可经 Relay
			// 或非 loopback 绑定被外部访问到，回给调用方的必须是不泄露信息的通用文案。
			s.logger.Error(fmt.Sprintf("Request handler error: %v\n%s", rec, debug.Stack()))
			writeJSON(w, 500, map[string]any{"ok": false, "error": map[string]any{"code": "INTERNAL_ERROR", "message": "Internal error"}})
		}
	}()
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	}
	path := r.URL.Path
	if assetKind(path) != "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
	}

	if path == "/health" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"server": "yoooclaw", "version": version.Version, "protocol": ProtocolVersion, "capabilities": s.capabilities()})
		return
	}

	authCtx, ok := s.authContext(r, path)
	if !ok {
		if assetKind(path) != "" {
			writeAssetError(w, &assets.Error{Status: 401, Code: "UNAUTHORIZED", Message: "Token missing or mismatched", Action: "reauth"})
			return
		}
		writeJSON(w, 401, map[string]any{"ok": false, "error": map[string]any{"code": errs.CodeUnauthorized, "message": "Token missing or mismatched"}})
		return
	}

	if path != "/daemon/status" && path != "/health" && !contextEventPath(path) {
		s.activeRequests.Add(1)
		defer s.activeRequests.Add(-1)
	}
	switch {
	case path == "/initial-locale":
		s.handleInitialLocale(w, r)
	case contextEventPath(path):
		s.handleContextEvents(w, r, authCtx)
	case path == "/data" || strings.HasPrefix(path, "/data/") || path == "/gateway/data.write" || dataImportPath(path) || dataRecordPath(path):
		s.handleData(w, r, authCtx)
	case assetKind(path) != "":
		s.handleAssetRequest(w, r, assetKind(path), authCtx)
	case path == "/daemon/status" && r.Method == http.MethodGet:
		s.handleStatus(w)
	case path == "/daemon/stop" && r.Method == http.MethodPost:
		writeJSON(w, 200, map[string]any{"ok": true, "stopping": true})
		s.logger.Info("Received /daemon/stop; shutting down gracefully")
		go func() { time.Sleep(50 * time.Millisecond); s.shutdown("stop-endpoint") }()
	case path == "/daemon/reload" && r.Method == http.MethodPost:
		set, relayResult := s.reloadCredentials()
		writeJSON(w, 200, map[string]any{
			"ok": true, "running": true, "reloaded": true, "mode": set.Mode,
			"defaultLabel": defaultEntryLabel(set), "warnings": set.Warnings,
			"started": relayResult.Started, "stopped": relayResult.Stopped,
			"restarted": relayResult.Restarted, "unchanged": relayResult.Unchanged,
		})
	case path == "/notifications" && r.Method == http.MethodPost:
		s.handleIngest(w, r, authCtx, "notifications")
	case path == "/locations" && r.Method == http.MethodPost:
		s.handleLocationIngest(w, r)
	case path == "/reminders" && r.Method == http.MethodPost:
		s.handleReminderIngest(w, r)
	case path == "/calendars" && r.Method == http.MethodPost:
		s.handleCalendarIngest(w, r)
	case path == "/health-data" && r.Method == http.MethodPost:
		s.handleHealthDataIngest(w, r)
	case path == "/voice-history" && r.Method == http.MethodPost:
		s.handleVoiceHistoryIngest(w, r)
	case path == "/gateway/notifications.push" && r.Method == http.MethodPost:
		s.handleIngest(w, r, authCtx, "items")
	case path == "/local/share" && r.Method == http.MethodPost:
		s.handleLocalShare(w, r, authCtx)
	case (path == "/gateway/files.share" || path == "/gateway/recordings.share") && r.Method == http.MethodPost:
		s.handleShare(w, r, authCtx)
	case strings.HasPrefix(path, "/gateway/recordings.") && r.Method == http.MethodPost:
		s.handleRecordingGateway(w, r, authCtx, path)
	case path == "/images" && r.Method == http.MethodPost:
		s.handleImageHTTP(w, r, authCtx)
	case path == "/gateway/images.sync" && r.Method == http.MethodPost:
		s.handleImageGateway(w, r, authCtx)
	case path == "/web-pages" && r.Method == http.MethodPost:
		s.handleWebPageIngest(w, r, authCtx)
	case path == "/web-pages/status" && r.Method == http.MethodGet:
		s.handleWebPageStatus(w, r, authCtx)
	case path == "/web-pages/index" && r.Method == http.MethodGet:
		s.handleWebPageIndex(w, r, authCtx)
	case path == "/web-pages/tracking" && r.Method == http.MethodPost:
		s.handleWebPageTracking(w, r, authCtx)
	case path == "/transfer/import/start" && r.Method == http.MethodPost:
		s.handleTransferImportStart(w, r, authCtx)
	case path == "/transfer" && r.Method == http.MethodPost:
		s.handleTransfer(w, r, authCtx)
	case path == "/monitors" || strings.HasPrefix(path, "/monitors/"):
		s.handleMonitors(w, r, path)
	case path == "/light/send" && r.Method == http.MethodPost:
		s.handleLightSend(w, r)
	case strings.HasPrefix(path, "/gateway/lightrules."):
		s.handleLightrules(w, r, path)
	case strings.HasPrefix(path, "/gateway/") && r.Method == http.MethodPost:
		s.handleGatewayCompat(w, r, path)
	case strings.HasPrefix(path, "/tunnel/"):
		s.handleTunnel(w, r, path)
	case strings.HasPrefix(path, "/local-services/"):
		s.handleLocalService(w, r, path)
	default:
		writeJSON(w, 404, map[string]any{"ok": false, "error": map[string]any{"code": errs.CodeNotFound, "message": "Unknown path: " + path}})
	}
}

// reloadCredentials 重读凭据并增量刷新隧道。持 shareMu 写锁做整体替换；
// supervisor.Apply 里的网络操作是非阻塞的（隧道在各自 goroutine 建连），
// 不会长时间占住写锁。
// credentialSummary deliberately selects metadata rather than serializing the
// credential set. Short SHA-256 fingerprints correlate rotations without key text.
func credentialSummary(set creds.CredentialSet) map[string]any {
	entries := make([]map[string]any, 0, len(set.Entries))
	for _, entry := range set.Entries {
		sum := sha256.Sum256([]byte(entry.Key))
		entries = append(entries, map[string]any{"label": entry.Label, "source": entry.Source, "default": entry.Default, "fingerprint": fmt.Sprintf("sha256:%x", sum[:6])})
	}
	summary := map[string]any{"mode": set.Mode, "path": set.Location, "count": len(entries), "entries": entries, "legacyPresent": set.LegacyAPIKeyPresent, "shadowedKeychainPresent": set.ShadowedKeychainPresent, "warningCount": len(set.Warnings)}
	if set.Location != "" {
		raw, err := os.ReadFile(set.Location)
		summary["fileReadable"] = err == nil
		if err != nil {
			summary["fileError"] = diagnostics.SafeError(err)
		} else {
			summary["fileValidJSON"] = json.Valid(raw)
		}
		if info, err := os.Stat(set.Location); err == nil {
			summary["fileModifiedAt"] = info.ModTime().UTC().Format(time.RFC3339Nano)
		}
	}
	return summary
}

func (s *server) reloadCredentials() (creds.CredentialSet, relay.ApplyResult) {
	began := time.Now()
	s.logger.Info(diagnostics.Message("credentials.reload_begin", map[string]any{"profile": s.ctx.Profile}))
	set := creds.ResolveAPIKeyEntries()
	if s.wakeRecordMigration != nil {
		defer s.wakeRecordMigration()
	}
	relayResult := relay.ApplyResult{}
	s.shareMu.Lock()
	defer s.shareMu.Unlock()
	before := credentialSummary(s.credentialSet)
	s.credentialSet = set
	if s.ingressMode == config.IngressStandalone && s.cfg.Relay.Enabled {
		if s.tunnelSupervisor == nil && len(set.Entries) > 0 {
			s.tunnelSupervisor = relay.NewSupervisor(relay.SupervisorOptions{
				TunnelURL:          config.ResolveRelayURL(s.cfg),
				HTTPBaseURL:        "http://127.0.0.1:" + fmt.Sprint(s.port),
				HTTPToken:          s.token,
				HeartbeatSec:       s.cfg.Relay.HeartbeatSec,
				ReconnectBackoffMs: s.cfg.Relay.ReconnectBackoffMs,
				StateDir:           s.ctx.Paths.Dir,
				Logger:             s.logger,
			})
			// 启动时没有 api-key 的话 egress 是 Noop；补上隧道后出站事件
			// 必须跟着切到 Relay，否则 recording.status 等推送会一直被丢弃。
			s.egress = NewRelayEgress(s.tunnelSupervisor)
		}
		if s.tunnelSupervisor != nil {
			relayResult = s.tunnelSupervisor.Apply(set)
		}
	}
	s.logger.Info(diagnostics.Message("credentials.reload_applied", map[string]any{"profile": s.ctx.Profile, "elapsedMs": time.Since(began).Milliseconds(), "before": before, "after": credentialSummary(set), "relayEnabled": s.cfg.Relay.Enabled, "ingress": s.ingressMode, "started": relayResult.Started, "stopped": relayResult.Stopped, "restarted": relayResult.Restarted, "unchanged": relayResult.Unchanged, "connectionConfirmed": false}))
	if len(set.Entries) == 0 {
		s.logger.Warn("credentials.reload: no usable API keys; Relay cannot connect")
	}
	return set, relayResult
}

type authResult struct {
	clientLabel string
	authKind    string
}

// scope 返回本次请求在读取侧应被限制到的 client label；空串表示不隔离。
// 只有能确指某个客户端的鉴权方式（Relay 隧道、api-key）才收窄可见范围；
// 本机 loopback 与宿主 gateway token 代表机器主人，看全量。
func (a authResult) scope() string {
	switch a.authKind {
	case "relay-api-key", "http-api-key":
		return a.clientLabel
	}
	return ""
}

func (s *server) authContext(r *http.Request, path string) (authResult, bool) {
	bearer := bearerValue(r)
	internalRelay := r.Header.Get(relay.InternalHTTPHeader) == "1"
	internalLabel := strings.TrimSpace(r.Header.Get(relay.InternalClientLabelHeader))
	gatewayTokenOK := s.token == "" || secretEqual(bearer, s.token)
	if internalRelay && internalLabel != "" && gatewayTokenOK {
		return authResult{clientLabel: internalLabel, authKind: "relay-api-key"}, true
	}
	if s.token != "" && secretEqual(bearer, s.token) {
		return authResult{clientLabel: "local", authKind: "gateway-token"}, true
	}
	if isIngestPath(path) {
		if label := s.labelForAPIKey(bearer); label != "" {
			return authResult{clientLabel: label, authKind: "http-api-key"}, true
		}
	}
	if s.token == "" {
		return authResult{clientLabel: "local", authKind: "local"}, true
	}
	return authResult{}, false
}

func (s *server) labelForAPIKey(apiKey string) string {
	if apiKey == "" {
		return ""
	}
	raw := strings.TrimPrefix(apiKey, "Bearer ")
	for _, e := range s.snapshotCreds().Entries {
		if secretEqual(strings.TrimPrefix(e.Key, "Bearer "), raw) {
			return e.Label
		}
	}
	return ""
}

// secretEqual 常数时间比较 token/api-key，避免逐字节短路造成 timing 侧信道
// （daemon 可经 Relay/非 loopback 暴露，鉴权比较不能用 ==）。
func secretEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *server) handleIngest(w http.ResponseWriter, r *http.Request, auth authResult, field string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, 400, errBody("INVALID_PARAMS", "Cannot read request body"))
		return
	}
	var raw map[string]json.RawMessage
	if len(body) > 0 {
		if json.Unmarshal(body, &raw) != nil {
			writeJSON(w, 400, errBody("INVALID_PARAMS", "Request body must be valid JSON"))
			return
		}
	}
	var items []notif.RawNotification
	// 兼容 {notifications:[]} / {items:[]} / {params:{items:[]}}。
	for _, key := range []string{field, "notifications", "items"} {
		if rawItems, ok := raw[key]; ok {
			_ = json.Unmarshal(rawItems, &items)
			break
		}
	}
	if items == nil {
		if p, ok := raw["params"]; ok {
			var params struct {
				Items []notif.RawNotification `json:"items"`
			}
			_ = json.Unmarshal(p, &params)
			items = params.Items
		}
	}
	// 过滤 ignoredApps。
	filtered := items[:0]
	for _, it := range items {
		if !s.ignored[it.App] {
			filtered = append(filtered, it)
		}
	}
	result := s.storage.Ingest(filtered, auth.clientLabel)
	s.recordIngest(result)
	dates := make([]string, 0, len(result.Inserted))
	for _, item := range result.Inserted {
		if stamp, ok := notif.ParseTime(item.Timestamp); ok {
			dates = append(dates, stamp.In(time.Local).Format("2006-01-02"))
		}
	}
	s.publishContext("notifications", "append", auth.clientLabel, result.Ingested, result.Failed > 0 || result.Invalid > 0, "records", contextevent.Details{ChangedDates: dates})
	writeJSON(w, 200, map[string]any{
		"ok": result.Failed == 0, "received": result.Received, "ingested": result.Ingested,
		"dedupedById": result.DedupedByID, "dedupedByContent": result.DedupedByContent, "invalid": result.Invalid,
		"failed": result.Failed,
	})
}

func (s *server) recordIngest(result notif.IngestResult) {
	s.st.mu.Lock()
	defer s.st.mu.Unlock()
	s.st.lastIngest = time.Now().UTC().Format(time.RFC3339)
	s.st.ingestCount += result.Ingested
}

func (s *server) handleStatus(w http.ResponseWriter) {
	s.st.mu.Lock()
	lastIngest := s.st.lastIngest
	ingestCount := s.st.ingestCount
	s.st.mu.Unlock()
	set := s.snapshotCreds()
	var defaultLabel any
	if set.DefaultEntry != nil {
		defaultLabel = set.DefaultEntry.Label
	}
	relayStatus := s.relayStatusPayload()
	writeJSON(w, 200, map[string]any{
		"ok": true, "server": "yoooclaw", "version": version.Version, "pid": os.Getpid(),
		"executable": nilIfEmptyStr(s.executable),
		"profile":    s.ctx.Profile, "bind": s.bind, "port": s.port, "startedAt": s.st.startedAt,
		"lifecycle": map[string]any{
			"owner":      nilIfEmptyStr(s.owner),
			"generation": nilIfEmptyStr(s.generation),
			"startedAt":  s.st.startedAt,
		},
		"lastIngestAt": nilIfEmptyStr(lastIngest), "ingestCount": ingestCount,
		"ingressMode":    s.ingressMode,
		"cloud":          s.cloudStatusPayload(),
		"activity":       s.activityPayload(),
		"data":           s.dataStatus(),
		"capabilities":   s.capabilities(),
		"relay":          relayStatus,
		"tunnels":        relayStatus["tunnels"],
		"credentialMode": set.Mode, "defaultLabel": defaultLabel,
		"credentialWarnings": set.Warnings,
	})
}

// cloudStatusPayload 暴露灯效 / 灯效规则 / ASR 实际打到的主机。这三条链路曾经只认
// 环境变量、状态里也看不见，出问题时只能看到 relay 是绿的——所以在这里一并吐出来。
func (s *server) cloudStatusPayload() map[string]any {
	host, source := config.ResolveCloudHostSource(s.cfg)
	return map[string]any{
		// source 说明这台主机是谁定的（env|cloud.host|relay.url|default）——
		// 光给 host 不够，排查时最费时间的恰恰是"配置写着 A 为什么打到 B"。
		"env": envhost.NameForHost(host), "host": host, "source": source,
		"lightApiUrl":  light.LightAPIURL(host),
		"lightRuleApi": lightrule.APIURL(host),
	}
}

func (s *server) relayStatusPayload() map[string]any {
	if sup := s.supervisor(); sup != nil {
		status := sup.Status()
		connected := false
		reconnectAttempt := 0
		lastDisconnectReason := ""
		currentURL := ""
		for _, tunnel := range status.Tunnels {
			if tunnel.Default || status.DefaultLabel == "" {
				connected = tunnel.Connected
				reconnectAttempt = tunnel.ReconnectAttempt
				lastDisconnectReason = tunnel.LastDisconnectReason
				currentURL = tunnel.URL
				break
			}
		}
		note := any(nil)
		if !connected {
			note = "Relay reconnecting"
		}
		expectedURL := config.ResolveRelayURL(s.cfg)
		return map[string]any{
			"mode": "relay", "connected": connected, "env": envhost.NameForHost(expectedURL), "url": expectedURL, "enabled": s.cfg.Relay.Enabled,
			"reconnectAttempt": reconnectAttempt, "lastDisconnectReason": nilIfEmptyStr(lastDisconnectReason),
			// stale：默认隧道实际拨的地址与配置解析出的地址不一致，说明正在跟随环境切换重连。
			"stale":      currentURL != "" && currentURL != expectedURL,
			"currentUrl": nilIfEmptyStr(currentURL), "expectedUrl": expectedURL,
			"note": note, "tunnels": status.Tunnels,
		}
	}
	note := "Relay disabled; using direct HTTP"
	switch s.ingressMode {
	case config.IngressProxied:
		note = "ingress=proxied: host manages the tunnel; daemon accepts ingestion only"
	case config.IngressDirect:
		note = "ingress=direct: tunnel disabled; direct POST only"
	default:
		if s.cfg.Relay.Enabled {
			note = "Relay enabled but current CredentialSet has no usable API key"
		}
	}
	return map[string]any{
		"mode": "standalone-http", "connected": false, "env": envhost.NameForHost(config.ResolveRelayURL(s.cfg)), "url": config.ResolveRelayURL(s.cfg), "enabled": s.cfg.Relay.Enabled,
		"reconnectAttempt": 0, "note": note, "tunnels": []any{},
		"stale": false, "currentUrl": nil, "expectedUrl": config.ResolveRelayURL(s.cfg),
	}
}

// ── helpers ──

func isIngestPath(path string) bool {
	if contextEventPath(path) {
		return true
	}
	if path == "/data" || strings.HasPrefix(path, "/data/") || path == "/gateway/data.write" || dataImportPath(path) || dataRecordPath(path) {
		return true
	}
	if assetKind(path) != "" {
		return true
	}
	switch path {
	case "/notifications", "/locations", "/calendars", "/reminders", "/health-data", "/images", "/voice-history",
		// 网页三条路由同属扩展这一个来源：ingest 与它的两条只读回显端点要么
		// 一起能用 api-key，要么一起不能，分开授权只会让 popup 一半功能可用。
		"/web-pages", "/web-pages/status", "/web-pages/index", "/web-pages/tracking",
		"/gateway/notifications.push", "/gateway/recordings.result.write", "/gateway/images.sync":
		return true
	}
	return false
}

func bearerValue(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[len("Bearer "):])
}

func listenWithFallback(bind string, startPort int, logger *Logger) (net.Listener, int, error) {
	port := startPort
	for attempt := 0; attempt < 64; attempt++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bind, port))
		if err == nil {
			actualPort := listenerPort(ln, port)
			if startPort == 0 {
				logger.Info(fmt.Sprintf("System assigned daemon port %d", actualPort))
			} else if actualPort != startPort {
				logger.Info(fmt.Sprintf("Starting port %d unavailable; bound to %d", startPort, actualPort))
			}
			return ln, actualPort, nil
		}
		// errno 判断为主（Windows 的报错文案是 "Only one usage of each socket
		// address"，字符串匹配不到会让端口回退整个失效），字符串匹配只作兜底。
		if !isAddrInUse(err) && !strings.Contains(err.Error(), "address already in use") {
			return nil, 0, err
		}
		logger.Warn(fmt.Sprintf("Port %d unavailable; trying %d", port, port+1))
		port++
	}
	return nil, 0, errs.New(errs.CodeUnknown, "No available port")
}

func listenerPort(ln net.Listener, fallback int) int {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

func errBody(code, msg string) map[string]any {
	return map[string]any{"ok": false, "error": map[string]any{"code": code, "message": msg}}
}

// resolveIngressMode 解析 ingress 模式，优先级：flag > env(YOOOCLAW_INGRESS) > config > standalone。
func resolveIngressMode(opts StartOpts, cfg config.Config) string {
	raw := firstNonEmptyStr(opts.IngressMode, os.Getenv("YOOOCLAW_INGRESS"), cfg.Ingress.Mode)
	return config.NormalizeIngressMode(raw)
}

// resolveProxyEgress 装配 proxied 模式出站端口；未配置回调则丢弃并告警。
func resolveProxyEgress(opts StartOpts, cfg config.Config, logger *Logger) Egress {
	url := firstNonEmptyStr(opts.EgressCallbackURL, cfg.Ingress.EgressCallback.URL)
	token := firstNonEmptyStr(opts.EgressCallbackToken, cfg.Ingress.EgressCallback.Token)
	if url == "" {
		logger.Warn("No proxied egress callback configured. Outbound events will be dropped")
		return NoopEgress{}
	}
	logger.Info("ingress=proxied: forwarding outbound events to " + url)
	return NewProxyEgress(url, token, logger)
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func nilIfEmptyStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func defaultEntryLabel(set creds.CredentialSet) any {
	if set.DefaultEntry == nil {
		return nil
	}
	return set.DefaultEntry.Label
}

func (s *server) activityPayload() map[string]any {
	downloads := s.activeRecordingDownloads()
	importsBusy := s.dataImports != nil && s.dataImports.Busy()
	requests := s.activeRequests.Load()
	return map[string]any{"busy": downloads > 0 || requests > 0 || importsBusy, "dataImports": importsBusy, "activeRequests": requests, "recordingDownloads": downloads}
}

// 更新保护录音与 OSS 导入业务；普通请求计数仅用于状态展示。
func (s *server) updateIdle(now time.Time) bool {
	if (s.dataImports != nil && s.dataImports.Busy()) || s.activeRecordingWrites.Load() > 0 || s.activeRecordingDownloads() > 0 {
		s.lastRecordingActivity.Store(now.UnixNano())
		return false
	}
	return now.Sub(time.Unix(0, s.lastRecordingActivity.Load())) >= 10*time.Minute
}

func (s *server) beginRecordingWrite() func() {
	s.activeRecordingWrites.Add(1)
	return func() {
		s.lastRecordingActivity.Store(time.Now().UnixNano())
		s.activeRecordingWrites.Add(-1)
	}
}
