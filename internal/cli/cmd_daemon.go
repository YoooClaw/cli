package cli

import (
	"context"
	"fmt"
	"github.com/YoooClaw/cli/internal/diagnostics"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/spf13/cobra"
)

func newDaemonCmd() *cobra.Command {
	c := &cobra.Command{Use: "daemon", Short: "Manage the daemon 🔵"}

	start := &cobra.Command{Use: "start", Short: "Start the daemon using the user service when autostart is enabled", Args: cobra.NoArgs, RunE: run(daemonStart)}
	start.Flags().String("bind", "", "Bind address (defaults to config.daemon.bind)")
	start.Flags().String("port", "", "Listen port (defaults to config.daemon.port)")
	start.Flags().Bool("no-detach", false, "Run in the foreground (systemd/launchd)")
	start.Flags().String("log-level", "", "error|warn|info|debug|trace")
	addDaemonLifecycleFlags(start)
	addIngressFlags(start)

	stop := &cobra.Command{Use: "stop", Short: "Stop the daemon (SIGTERM, then SIGKILL after 10 seconds)", Args: cobra.NoArgs, RunE: run(daemonStop)}
	stop.Flags().String("owner", "", "Stop only a daemon with this owner")
	stop.Flags().String("generation", "", "Stop only a daemon with this generation")
	stop.Flags().Bool("wait", true, "Wait for the daemon to exit")
	restart := &cobra.Command{Use: "restart", Short: "Restart using the original startup arguments", Args: cobra.NoArgs, RunE: run(daemonRestart)}
	restart.Flags().String("bind", "", "Listen address")
	restart.Flags().String("port", "", "Listen port")
	restart.Flags().Bool("no-detach", false, "Run in the foreground")
	restart.Flags().String("log-level", "", "Log level")
	addDaemonLifecycleFlags(restart)
	addIngressFlags(restart)
	reload := &cobra.Command{Use: "reload", Short: "Reload credentials and refresh Relay connections", Args: cobra.NoArgs, RunE: run(daemonReload)}
	status := &cobra.Command{Use: "status", Short: "Show daemon status, including PID, port, Relay, and rule count", Args: cobra.NoArgs, RunE: run(daemonStatus)}

	logs := &cobra.Command{Use: "logs", Short: "Read daemon logs", Args: cobra.NoArgs, RunE: run(daemonLogs)}
	logs.Flags().BoolP("follow", "f", false, "Follow new lines")
	logs.Flags().String("lines", "100", "Initial number of lines")
	logs.Flags().String("level", "", "Filter by log level")
	logs.Flags().Bool("supervisor", false, "Read user service startup logs")
	logs.Flags().Bool("diagnostics", false, "Collect daemon and startup logs, process status, and Linux service records for this boot")

	runFg := &cobra.Command{Use: "run-foreground", Short: "Internal: run the daemon loop in the foreground", Args: cobra.NoArgs, RunE: run(daemonRunForeground)}
	runFg.Flags().String("bind", "", "Listen address")
	runFg.Flags().String("port", "", "Listen port")
	runFg.Flags().String("log-level", "", "Log level")
	addDaemonLifecycleFlags(runFg)
	addIngressFlags(runFg)
	runService := &cobra.Command{Use: "run-service", Short: "Run the daemon as a user service", Hidden: true, Args: cobra.NoArgs, RunE: run(daemonRunService)}
	runService.Flags().String("root", "", "Internal: service data root")

	c.AddCommand(start, stop, restart, reload, status, logs, runFg, runService, newDaemonAutostartCmd())
	return c
}

func startOptsFromCmd(cmd *cobra.Command) daemon.StartOpts {
	port := 0
	if s := flagStr(cmd, "port"); s != "" {
		port, _ = strconv.Atoi(s)
	}
	return daemon.StartOpts{
		Bind: flagStr(cmd, "bind"), Port: port, LogLevel: flagStr(cmd, "log-level"),
		Owner: flagStr(cmd, "owner"), Generation: flagStr(cmd, "generation"),
		IngressMode:         flagStr(cmd, "ingress"),
		EgressCallbackURL:   flagStr(cmd, "egress-callback-url"),
		EgressCallbackToken: flagStr(cmd, "egress-callback-token"),
	}
}

func addDaemonLifecycleFlags(cmd *cobra.Command) {
	cmd.Flags().String("owner", "", "Lifecycle owner (for example, hermes-plugin)")
	cmd.Flags().String("generation", "", "Lifecycle generation shared by processes started together")
}

func addIngressFlags(cmd *cobra.Command) {
	cmd.Flags().String("ingress", "", "Transport mode: standalone|proxied|direct (defaults to config.ingress.mode)")
	cmd.Flags().String("egress-callback-url", "", "Host URL for outbound events in proxied mode")
	cmd.Flags().String("egress-callback-token", "", "Bearer token for outbound callbacks in proxied mode")
}

func stopOptsFromCmd(cmd *cobra.Command) daemon.StopOpts {
	return daemon.StopOpts{Owner: flagStr(cmd, "owner"), Generation: flagStr(cmd, "generation"), Wait: flagBool(cmd, "wait")}
}

func daemonRunForeground(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if err := daemon.RunForeground(ctx, startOptsFromCmd(cmd)); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func daemonStart(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if _, err := config.Require(ctx.Paths); err != nil {
		return nil, err
	}
	state := daemon.State(ctx.Paths)
	if state.Running {
		return nil, errs.New(errs.CodeDaemonAlreadyRunning, "Daemon already running (pid "+strconv.Itoa(state.Lock.PID)+")",
			map[string]any{"pid": state.Lock.PID})
	}
	if state.Stale {
		daemon.RemoveLock(ctx.Paths)
	}
	if err := rejectManagedOverrides(cmd); err != nil {
		return nil, err
	}
	opts := startOptsFromCmd(cmd)
	// detach 模式下子进程失败只会表现为"等 lock 超时"；先在父进程做
	// 写者锁预检，把 YOOOCLAW_DAEMON_DISABLED_BY_PLUGIN 直接抛给调用方。
	if err := daemon.PrecheckStart(ctx, opts); err != nil {
		return nil, err
	}
	if flagBool(cmd, "no-detach") {
		if err := daemon.RunForeground(ctx, opts); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
	if managed, _ := serviceManaged(); managed {
		lock, err := startStandalone(ctx)
		if err != nil {
			return recoverManagedStart(ctx, opts, runtime.GOOS, err)
		}
		result := map[string]any{"ok": true, "supervised": true, "autostart": true}
		if lock != nil && lock.PID > 0 {
			result["pid"], result["bind"], result["port"] = lock.PID, lock.Bind, lock.Port
		}
		return result, nil
	}
	lock, err := daemon.Spawn(ctx, opts)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "pid": lock.PID, "bind": lock.Bind, "port": lock.Port, "detached": true}, nil
}

func daemonStop(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	return stopManagedDaemon(ctx, stopOptsFromCmd(cmd))
}

// Reconcile the profile process before starting a service reported as stopped.
// Keep the normal precheck after stopping it: another profile or Hermes may own Relay.
func reconcileManagedRestart(profileRunning bool, stop, precheck func() error) error {
	if profileRunning {
		if err := stop(); err != nil {
			return err
		}
	}
	return precheck()
}

func daemonRestart(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if err := rejectManagedOverrides(cmd); err != nil {
		return nil, err
	}
	if _, err := config.Require(ctx.Paths); err != nil {
		return nil, err
	}
	if managed, serviceStatus := serviceManaged(); managed {
		if !serviceStatus.Running {
			// Task Scheduler can report Ready while its daemon child is still alive.
			// Stop that profile's process before checking the account-wide Relay lock.
			state := daemon.State(ctx.Paths)
			err := reconcileManagedRestart(state.Running, func() error {
				_, err := daemon.Stop(ctx.Paths)
				if err == nil && state.Lock != nil {
					waitForProfileDaemonExit(state.Lock.PID)
				}
				return err
			}, func() error {
				return daemon.PrecheckStart(ctx, daemon.StartOpts{})
			})
			if err != nil {
				return nil, err
			}
		}
		return restartManagedDaemon(ctx)
	}
	state := daemon.State(ctx.Paths)
	lock := state.Lock
	opts := startOptsFromCmd(cmd)
	if lock != nil {
		if opts.Bind == "" {
			opts.Bind = lock.Bind
		}
		if opts.Port == 0 {
			opts.Port = lock.Port
		}
		if opts.LogLevel == "" {
			opts.LogLevel = lock.LogLevel
		}
		if state.Running {
			if _, err := daemon.Stop(ctx.Paths); err != nil {
				return nil, err
			}
		}
	}
	if flagBool(cmd, "no-detach") {
		if err := daemon.RunForeground(ctx, opts); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
	newLock, err := daemon.Spawn(ctx, opts)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "pid": newLock.PID, "bind": newLock.Bind, "port": newLock.Port, "detached": true}, nil
}

func logDaemonObservation(ctx *clictx.Context, event string, state daemon.RunningState) {
	fields := map[string]any{"profile": ctx.Profile, "root": paths.RootDir(), "lockPath": ctx.Paths.DaemonLock, "running": state.Running, "stale": state.Stale, "reason": state.Reason, "lockReadError": state.ReadError, "actualExecutable": state.ActualExecutable}
	if state.Lock != nil {
		fields["lockPID"] = state.Lock.PID
		fields["expectedExecutable"] = state.Lock.Executable
		fields["lockProfile"] = state.Lock.Profile
		fields["lockVersion"] = state.Lock.Version
		fields["port"] = state.Lock.Port
	}
	status, err := autostartManager().Status()
	fields["service"] = status
	if err != nil {
		fields["serviceError"] = diagnostics.SafeError(err)
	}
	level := "info"
	if !state.Running {
		level = "warn"
	}
	diagnostics.Write(paths.RootDir(), level, event, fields)
}

func daemonReload(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	state := daemon.State(ctx.Paths)
	logDaemonObservation(ctx, "reload.request", state)
	if !state.Running {
		return map[string]any{"ok": true, "running": false, "reloaded": false, "stale": state.Stale,
			"reason": "No identifiable daemon process. Configuration was not reloaded",
			"hint":   "Run yoooclaw daemon start. If the service appears active, check daemon.lock against the process identity"}, nil
	}
	_, body, err := daemon.NewClient(ctx.Paths).Request("POST", "/daemon/reload", nil)
	if err != nil {
		diagnostics.Write(paths.RootDir(), "error", "reload.request_failed", map[string]any{"profile": ctx.Profile, "error": diagnostics.SafeError(err)})
		return nil, err
	}
	diagnostics.Write(paths.RootDir(), "info", "reload.response_received", map[string]any{"profile": ctx.Profile})
	return body, nil
}

func daemonStatus(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	state := daemon.State(ctx.Paths)
	logDaemonObservation(ctx, "status.observed", state)
	if !state.Running {
		return nil, errs.New(errs.CodeDaemonNotRunning, "Daemon is not running",
			map[string]any{"stale": state.Stale, "reason": state.Reason, "hint": "yoooclaw daemon start"})
	}
	_, body, err := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
	if err != nil {
		return nil, err
	}
	if m, ok := body.(map[string]any); ok {
		if supervision, snapshotErr := autostartSnapshot(); snapshotErr == nil {
			m["supervision"] = supervision
		}
	}
	return body, nil
}

func daemonLogs(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	n := atoiDefault(flagStr(cmd, "lines"), 100)
	if n < 1 || n > 1000 {
		return nil, errs.New(errs.CodeInvalidArgument, "--lines must be between 1 and 1000")
	}
	file := ctx.Paths.DaemonLog
	if flagBool(cmd, "supervisor") {
		file = filepath.Join(paths.RootDir(), "logs", "daemon-supervisor.log")
	}
	lines := tailLines(file, n)
	if level := flagStr(cmd, "level"); level != "" {
		want := "[" + strings.ToUpper(level) + "]"
		filtered := lines[:0]
		for _, l := range lines {
			if strings.Contains(l, want) {
				filtered = append(filtered, l)
			}
		}
		lines = filtered
	}
	// --follow 的实时 tail 暂不实现（Phase 2 标准输出即可）；返回当前快照。
	result := map[string]any{"ok": true, "file": file, "total": len(lines), "lines": lines}
	if flagBool(cmd, "diagnostics") {
		supervisorFile := filepath.Join(paths.RootDir(), "logs", "daemon-supervisor.log")
		result["supervisor"] = map[string]any{"file": supervisorFile, "lines": tailLines(supervisorFile, n)}
		result["process"] = daemon.State(ctx.Paths)
		result["root"] = paths.RootDir()
		result["profile"] = ctx.Profile
		result["configPath"] = ctx.Paths.Config
		status, err := autostartSnapshot()
		result["autostart"] = status
		if err != nil {
			result["autostartError"] = diagnostics.SafeError(err)
		}
		native, _ := autostartManager().Status()
		if runtime.GOOS == "linux" && native.Manager == "systemd" && native.Unit != "" {
			result["systemd"] = readServiceDiagnostic("systemctl", "--user", "show", native.Unit, "--property=ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecMainStartTimestamp,UnitFileState,InvocationID")
			result["userManager"] = readServiceDiagnostic("systemctl", "show", fmt.Sprintf("user@%d.service", os.Getuid()), "--property=ActiveState,SubState,Result,ExecMainStartTimestamp")
			result["userManagerJournal"] = readServiceDiagnostic("journalctl", "-b", "-u", fmt.Sprintf("user@%d.service", os.Getuid()), "--no-pager", "-n", strconv.Itoa(n))
			result["journal"] = readServiceDiagnostic("journalctl", "--user", "-b", "-u", native.Unit, "--no-pager", "-n", strconv.Itoa(n))
		}
	}
	return result, nil
}

// Bound external diagnostics so an unavailable user bus cannot hang logs.
func readServiceDiagnostic(command string, args ...string) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, command, args...).CombinedOutput()
	lines := strings.Split(string(out), "\n")
	for i, line := range lines {
		lines[i] = diagnostics.SafeError(fmt.Errorf("%s", line))
	}
	result := map[string]any{"output": strings.Join(lines, "\n"), "ok": err == nil}
	if err != nil {
		result["error"] = diagnostics.SafeError(err)
	}
	return result
}

func tailLines(file string, n int) []string {
	raw, err := os.ReadFile(file)
	if err != nil {
		return []string{}
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
