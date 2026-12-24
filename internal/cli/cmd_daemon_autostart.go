package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/YoooClaw/cli/internal/autostart"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/diagnostics"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/YoooClaw/cli/internal/version"
	"github.com/spf13/cobra"
)

const managedDaemonReadyTimeout = 15 * time.Second

func newDaemonAutostartCmd() *cobra.Command {
	c := &cobra.Command{Use: "autostart", Short: "Manage startup at login"}
	enable := &cobra.Command{Use: "enable", Short: "Enable autostart and start the daemon now", Args: cobra.NoArgs, RunE: run(daemonAutostartEnable)}
	enable.Flags().Bool("boot", false, "Linux: enable user linger to start at boot without logging in")
	enable.Flags().Bool("no-start", false, "Enable autostart without starting now")
	disable := &cobra.Command{Use: "disable", Short: "Stop the daemon and disable autostart", Args: cobra.NoArgs, RunE: run(daemonAutostartDisable)}
	status := &cobra.Command{Use: "status", Short: "Show desired autostart configuration and actual service status", Args: cobra.NoArgs, RunE: run(daemonAutostartStatus)}
	migrate := &cobra.Command{Use: "migrate", Short: "Migrate legacy daemon autostart settings", Hidden: true, Args: cobra.NoArgs, RunE: run(daemonAutostartMigrate)}
	migrate.Flags().Bool("repair-permissions", false, "Windows: request permission to repair a legacy task if access is denied")
	addTaskRepairCommand(c)
	c.AddCommand(enable, disable, status, migrate)
	return c
}

func autostartError(err error) error {
	if err == nil {
		return nil
	}
	return errs.New(errs.CodeAutostartUnavailable, "Cannot configure daemon autostart: "+err.Error()).
		WithHint("Check the user service manager and retry, or run yoooclaw daemon start manually")
}

func autostartManager() autostart.Manager { return autostart.Current(paths.RootDir()) }

func autostartSpec() (autostart.Spec, error) { return autostart.ResolveSpec(paths.RootDir()) }

func autostartSnapshot() (map[string]any, error) {
	root := paths.RootDir()
	desired, stateErr := autostart.Desired(root)
	manager := autostartManager()
	status, statusErr := manager.Status()
	if statusErr != nil {
		return nil, statusErr
	}
	state, exists, _ := autostart.ReadState(root)
	drift := desired == autostart.DesiredEnabled && !status.Installed
	if desired == autostart.DesiredDisabled && status.Installed {
		drift = true
	}
	if exists && state.Executable != "" && status.Executable != "" && state.Executable != status.Executable {
		drift = true
	}
	if currentSpec, specErr := autostartSpec(); specErr == nil && exists && state.Executable != "" && state.Executable != currentSpec.Executable {
		drift = true
	}
	result := map[string]any{
		"ok": true, "desired": desired, "configured": exists,
		"manager": status.Manager, "unit": status.Unit,
		"installed": status.Installed, "loaded": status.Loaded,
		"running": status.Running, "drift": drift,
		"profile": persistentActiveProfile(),
	}
	if status.Linger != nil {
		result["linger"] = *status.Linger
	}
	if status.UnitEnabled != nil {
		result["unitEnabled"] = *status.UnitEnabled
		if desired == autostart.DesiredEnabled && !*status.UnitEnabled {
			result["drift"] = true
		}
	}
	if status.Linger != nil && status.UnitEnabled != nil {
		result["bootEnabled"] = *status.Linger && *status.UnitEnabled
	}
	if status.BootWarning != "" {
		result["bootWarning"] = status.BootWarning
	}
	if desired == "" {
		result["desired"] = "unknown"
	}
	if status.PID > 0 {
		result["pid"] = status.PID
	}
	if exists && state.Executable != "" {
		result["executable"] = state.Executable
		_, executableErr := os.Stat(state.Executable)
		result["executableExists"] = executableErr == nil
		if os.IsNotExist(executableErr) {
			result["drift"] = true
		}
	}
	if stateErr != nil {
		result["stateError"] = stateErr.Error()
	}
	return result, nil
}

func persistentActiveProfile() string {
	if active := paths.ReadActiveProfile(); active != "" {
		return active
	}
	return paths.DefaultProfile
}

func daemonAutostartStatus(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	result, err := autostartSnapshot()
	if err != nil {
		return nil, autostartError(err)
	}
	return result, nil
}

// daemonAutostartMigrate is called by installers after an upgrade. It only
// supplies the new default for installations that predate autostart.json;
// an explicit user opt-out is never overwritten. Registration is deliberately
// cold: a daemon that was stopped before the upgrade remains stopped until the
// next login, while an installer can separately restore one that was running.
func daemonAutostartMigrate(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	root := paths.RootDir()
	desired, err := autostart.Desired(root)
	if err != nil {
		return nil, err
	}
	if desired == autostart.DesiredDisabled {
		return map[string]any{"ok": true, "migrated": false, "desired": desired, "reason": "Autostart explicitly disabled by user"}, nil
	}
	if ctx.Profile != persistentActiveProfile() {
		return map[string]any{"ok": true, "migrated": false, "desired": desiredOrUnknown(desired), "reason": "Only the active profile is migrated"}, nil
	}
	if !config.Exists(ctx.Paths) {
		return map[string]any{"ok": true, "migrated": false, "desired": desiredOrUnknown(desired), "reason": "Active profile is not initialized"}, nil
	}
	// A running daemon already proves that the active standalone owner is
	// valid. Probing the account Relay lock in that state would mistake the
	// daemon's own lock for a conflicting profile.
	if state := daemon.State(ctx.Paths); !state.Running {
		if err := daemon.PrecheckStart(ctx, daemon.StartOpts{}); err != nil {
			var structured *errs.Error
			if errors.As(err, &structured) && structured.Code == errs.CodeDaemonDisabledByPlugin {
				return map[string]any{"ok": true, "migrated": false, "desired": desiredOrUnknown(desired), "reason": structured.Message}, nil
			}
			return nil, err
		}
	}
	spec, err := autostartSpec()
	if err != nil {
		return nil, autostartError(err)
	}
	spec.RepairPermissions, _ = cmd.Flags().GetBool("repair-permissions")
	status, err := autostart.Enable(autostartManager(), spec, false)
	if err != nil {
		return nil, autostartError(err)
	}
	result, snapshotErr := autostartSnapshot()
	if snapshotErr != nil {
		return nil, autostartError(snapshotErr)
	}
	result["migrated"] = desired == ""
	result["repaired"] = desired == autostart.DesiredEnabled
	result["manager"] = status.Manager
	return result, nil
}

func desiredOrUnknown(desired string) string {
	if desired == "" {
		return "unknown"
	}
	return desired
}

func daemonAutostartEnable(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if ctx.Profile != persistentActiveProfile() {
		return nil, errs.New(errs.CodeInvalidArgument, "The autostart service runs only the active profile `"+persistentActiveProfile()+"`").
			WithHint("First run `yoooclaw profile use " + ctx.Profile + "`")
	}
	if _, err := config.Require(ctx.Paths); err != nil {
		return nil, err
	}
	start := !flagBool(cmd, "no-start")
	manager := autostartManager()
	// Do every non-mutating service-manager check before stopping a healthy
	// daemon. Managed Agent environments can block service operations; finding
	// that out only after Stop leaves the client offline with no persistent
	// replacement. Windows performs this probe through Task Scheduler COM.
	if err := manager.Available(); err != nil {
		return nil, recoverDaemonAfterAutostartFailure(ctx, start, err)
	}
	status, err := manager.Status()
	if err != nil {
		return nil, recoverDaemonAfterAutostartFailure(ctx, start, err)
	}
	spec, err := autostartSpec()
	if err != nil {
		return nil, recoverDaemonAfterAutostartFailure(ctx, start, err)
	}
	// Do this before stopping a healthy service: policy may reject linger.
	if flagBool(cmd, "boot") {
		if err := autostart.EnableBoot(manager); err != nil {
			return nil, autostartError(err)
		}
	}
	if status.Running {
		if err := manager.Stop(); err != nil {
			return nil, recoverDaemonAfterAutostartFailure(ctx, start, err)
		}
	}
	if state := daemon.State(ctx.Paths); state.Running {
		if _, err := daemon.Stop(ctx.Paths); err != nil {
			return nil, err
		}
	}
	if err := daemon.PrecheckStart(ctx, daemon.StartOpts{}); err != nil {
		return nil, err
	}
	status, err = autostart.Enable(manager, spec, start)
	if err != nil {
		return nil, recoverDaemonAfterAutostartFailure(ctx, start, err)
	}
	if start && status.Manager != "test" {
		if err := waitForManagedDaemon(ctx); err != nil {
			return nil, recoverDaemonAfterAutostartFailure(ctx, true, err)
		}
	}
	result, _ := autostartSnapshot()
	return result, nil
}

func recoverDaemonAfterAutostartFailure(ctx *clictx.Context, start bool, cause error) error {
	diagnostics.Write(paths.RootDir(), "warn", "autostart.recovery_requested", map[string]any{"profile": ctx.Profile, "startRequested": start, "error": diagnostics.SafeError(cause)})
	defer func() { logDaemonObservation(ctx, "autostart.recovery_result", daemon.State(ctx.Paths)) }()
	if !start || daemon.State(ctx.Paths).Running {
		return autostartError(cause)
	}
	if _, err := daemon.Spawn(ctx, daemon.StartOpts{}); err != nil {
		return errs.New(errs.CodeAutostartUnavailable,
			"Cannot configure daemon autostart: "+cause.Error()+". Restoring the standalone daemon also failed: "+err.Error()).
			WithHint("Check yoooclaw daemon logs, then run yoooclaw daemon start")
	}
	return errs.New(errs.CodeAutostartUnavailable,
		"Cannot configure daemon autostart: "+cause.Error()+". Standalone daemon restored. Login startup is still unconfigured").
		WithHint("The current connection remains available. Retry yoooclaw daemon autostart enable outside the restricted agent")
}

func daemonAutostartDisable(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	manager := autostartManager()
	if _, err := autostart.Disable(manager, paths.RootDir()); err != nil {
		return nil, autostartError(err)
	}
	// Also retire a legacy detached daemon that is not owned by the manager.
	for _, name := range paths.ListProfileNames() {
		p := paths.For(name)
		if state := daemon.State(p); state.Running {
			if _, err := daemon.Stop(p); err != nil {
				return nil, err
			}
		}
	}
	result, _ := autostartSnapshot()
	return result, nil
}

func serviceManaged() (bool, autostart.Status) {
	desired, _ := autostart.Desired(paths.RootDir())
	status, _ := autostartManager().Status()
	return desired == autostart.DesiredEnabled || status.Installed, status
}

// Starting an existing Windows task requires fewer permissions than updating it.
// Installation and explicit migration own changes to its launch configuration.
func prepareManagedStart(manager autostart.Manager, status autostart.Status, platform string) error {
	if platform == "windows" && status.Installed {
		return nil
	}
	spec, err := autostartSpec()
	if err != nil {
		return autostartError(err)
	}
	_, err = autostart.Enable(manager, spec, false)
	if err != nil {
		return autostartError(err)
	}
	return nil
}

func startStandalone(ctx *clictx.Context) (*daemon.Lock, error) {
	managed, status := serviceManaged()
	if !managed {
		return daemon.Spawn(ctx, daemon.StartOpts{})
	}
	if status.Running {
		state := daemon.State(ctx.Paths)
		if state.Running {
			return state.Lock, nil
		}
	}
	manager := autostartManager()
	if err := prepareManagedStart(manager, status, runtime.GOOS); err != nil {
		return nil, err
	}
	if err := manager.Start(); err != nil {
		return nil, autostartError(err)
	}
	if status.Manager == "test" {
		return &daemon.Lock{}, nil
	}
	if err := waitForManagedDaemon(ctx); err != nil {
		return nil, err
	}
	return daemon.State(ctx.Paths).Lock, nil
}

func waitForManagedDaemon(ctx *clictx.Context) error {
	deadline := time.Now().Add(managedDaemonReadyTimeout)
	for time.Now().Before(deadline) {
		state := daemon.State(ctx.Paths)
		if state.Running {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	logDaemonObservation(ctx, "service.ready_timeout", daemon.State(ctx.Paths))
	return errs.New(errs.CodeDaemonNotRunning, "Service started, but daemon was not ready within "+managedDaemonReadyTimeout.String()+" of startup").
		WithHint("Check yoooclaw daemon logs and yoooclaw daemon logs --supervisor")
}

func stopManagedDaemon(ctx *clictx.Context, opts daemon.StopOpts) (any, error) {
	// Lifecycle-filtered stops target a specific hosted process and must retain
	// the daemon package's owner/generation checks.
	if opts.Owner != "" || opts.Generation != "" {
		return daemon.StopWithOptions(ctx.Paths, opts)
	}
	managed, status := serviceManaged()
	if managed && status.Loaded {
		pid := 0
		if state := daemon.State(ctx.Paths); state.Running {
			pid = state.Lock.PID
		}
		if err := autostartManager().Stop(); err != nil {
			return nil, autostartError(err)
		}
		waitForProfileDaemonExit(pid)
		if state := daemon.State(ctx.Paths); state.Running {
			if _, err := daemon.StopWithOptions(ctx.Paths, opts); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true, "stopped": true, "supervised": true, "autostart": true}, nil
	}
	return daemon.StopWithOptions(ctx.Paths, opts)
}

func restartManagedDaemon(ctx *clictx.Context) (any, error) {
	managed, status := serviceManaged()
	if !managed {
		lock, err := daemon.Spawn(ctx, daemon.StartOpts{})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "pid": lock.PID, "bind": lock.Bind, "port": lock.Port, "detached": true}, nil
	}
	manager := autostartManager()
	if err := prepareManagedStart(manager, status, runtime.GOOS); err != nil {
		return nil, err
	}
	if err := manager.Restart(); err != nil {
		return nil, autostartError(err)
	}
	if status.Manager != "test" {
		if err := waitForManagedDaemon(ctx); err != nil {
			return nil, err
		}
	}
	state := daemon.State(ctx.Paths)
	result := map[string]any{"ok": true, "supervised": true, "autostart": true}
	if state.Lock != nil {
		result["pid"] = state.Lock.PID
		result["port"] = state.Lock.Port
	}
	return result, nil
}

func daemonRunServiceWithRoot(ctx *clictx.Context, cmd *cobra.Command) (*clictx.Context, error) {
	root := flagStr(cmd, "root")
	if root == "" {
		return ctx, nil
	}
	if err := os.Setenv("YOOOCLAW_HOME", root); err != nil {
		return nil, err
	}
	profile := persistentActiveProfile()
	return &clictx.Context{
		Profile: profile, Paths: paths.For(profile), Format: ctx.Format,
		Quiet: ctx.Quiet, Color: ctx.Color,
	}, nil
}

func daemonRunService(ctx *clictx.Context, cmd *cobra.Command, _ []string) (result any, runErr error) {
	began := time.Now()
	defer func() {
		fields := map[string]any{"profile": ctx.Profile, "elapsedMs": time.Since(began).Milliseconds()}
		level := "info"
		if runErr != nil {
			level = "error"
			fields["error"] = diagnostics.SafeError(runErr)
		}
		diagnostics.Write(paths.RootDir(), level, "service.run_returned", fields)
	}()
	serviceCtx, err := daemonRunServiceWithRoot(ctx, cmd)
	if err != nil {
		return nil, err
	}
	ctx = serviceCtx
	exe, _ := os.Executable()
	diagnostics.Write(paths.RootDir(), "info", "service.entry", map[string]any{"root": paths.RootDir(), "profile": ctx.Profile, "configPath": ctx.Paths.Config, "lockPath": ctx.Paths.DaemonLock, "daemonLog": ctx.Paths.DaemonLog, "executable": exe, "version": version.Version, "parentPID": os.Getppid(), "uid": os.Getuid(), "invocationID": os.Getenv("INVOCATION_ID"), "runtimeDir": os.Getenv("XDG_RUNTIME_DIR"), "sessionBusPresent": os.Getenv("DBUS_SESSION_BUS_ADDRESS") != ""})
	if !config.Exists(ctx.Paths) {
		diagnostics.Write(paths.RootDir(), "warn", "service.skipped", map[string]any{"reason": "config_missing", "configPath": ctx.Paths.Config})
		return map[string]any{"ok": true, "running": false, "skipped": "Active profile is not initialized", "profile": ctx.Profile}, nil
	}
	err = daemon.RunForeground(ctx, daemon.StartOpts{})
	if err == nil {
		return map[string]any{"ok": true, "stopped": true}, nil
	}
	var structured *errs.Error
	if errors.As(err, &structured) && (structured.Code == errs.CodeDaemonDisabledByPlugin || structured.Code == errs.CodeDaemonAlreadyRunning) {
		diagnostics.Write(paths.RootDir(), "warn", "service.skipped", map[string]any{"reasonCode": structured.Code, "reason": diagnostics.SafeError(structured)})
		return map[string]any{"ok": true, "running": false, "skipped": structured.Message, "profile": ctx.Profile}, nil
	}
	appendSupervisorLog("ERROR", diagnostics.SafeError(err))
	return nil, err
}

func appendSupervisorLog(level, message string) {
	file := filepath.Join(paths.RootDir(), "logs", "daemon-supervisor.log")
	if err := fsutil.EnsureDir(filepath.Dir(file), fsutil.DirMode); err != nil {
		return
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, fsutil.SecretFileMode)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s [%s] %s\n", time.Now().UTC().Format(time.RFC3339), level, message)
}

func managedOverrides(cmd *cobra.Command) bool {
	return flagStr(cmd, "bind") != "" || flagStr(cmd, "port") != "" || flagStr(cmd, "log-level") != "" ||
		flagStr(cmd, "owner") != "" || flagStr(cmd, "generation") != "" || flagStr(cmd, "ingress") != "" ||
		flagStr(cmd, "egress-callback-url") != "" || flagStr(cmd, "egress-callback-token") != "" || flagBool(cmd, "no-detach")
}

func rejectManagedOverrides(cmd *cobra.Command) error {
	managed, _ := serviceManaged()
	if managed && managedOverrides(cmd) {
		return errs.New(errs.CodeInvalidArgument, "Temporary startup arguments are unavailable under managed autostart").
			WithHint("Save settings with yoooclaw config set daemon.<key> <value> or disable autostart first")
	}
	return nil
}

func removeAutostartForUninstall() ([]string, error) {
	manager := autostartManager()
	status, statusErr := manager.Status()
	if statusErr != nil {
		return nil, autostartError(statusErr)
	}
	if status.Installed || status.Loaded {
		if err := manager.Uninstall(); err != nil {
			return nil, autostartError(err)
		}
	}
	statePath := autostart.StatePath(paths.RootDir())
	if err := os.Remove(statePath); err == nil {
		return []string{statePath}, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return nil, nil
}
