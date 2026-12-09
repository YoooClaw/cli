package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/autostart"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/spf13/cobra"
)

const ownerHandoffTimeout = 20 * time.Second

var (
	findExecutable = exec.LookPath
	runExecutable  = func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).CombinedOutput()
	}
	writerLockStatus      = daemon.WriterLockStatus
	relayConsumerLockHeld = daemon.RelayConsumerLockHeld
)

func newOwnerCmd() *cobra.Command {
	c := &cobra.Command{Use: "owner", Short: "Transfer Relay ownership"}
	activate := &cobra.Command{
		Use:   "activate cli",
		Short: "Disable the Hermes YoooClaw plugin and give Relay ownership to the standalone CLI",
		Args:  cobra.ExactArgs(1),
		RunE:  run(ownerActivate),
	}
	activate.Flags().String("hermes-profile", "", "Hermes profile whose YoooClaw plugin should be disabled")
	activate.Flags().Bool("no-start", false, "Release Hermes ownership without starting the CLI daemon")
	c.AddCommand(activate)
	return c
}

func ownerActivate(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	if args[0] != "cli" {
		return nil, errs.New(errs.CodeInvalidArgument, "Only the cli owner can currently be activated")
	}
	release, err := daemon.AcquireControlLock()
	if err != nil {
		return nil, err
	}
	defer release()
	return activateCLIOwner(ctx, flagStr(cmd, "hermes-profile"), !flagBool(cmd, "no-start"))
}

func activateCLIOwner(ctx *clictx.Context, hermesProfile string, start bool) (map[string]any, error) {
	stoppedProfiles, err := stopAllProfileDaemons(ctx.Profile)
	if err != nil {
		return nil, err
	}

	heldBefore, ownerBefore, err := writerLockStatus(ctx.Paths)
	if err != nil {
		return nil, errs.New(errs.CodeStorageUnavailable, "Cannot inspect current writer owner: "+err.Error())
	}
	relayHeldBefore, err := relayConsumerLockHeld(ctx.Paths)
	if err != nil {
		return nil, errs.New(errs.CodeStorageUnavailable, "Cannot inspect current Relay owner: "+err.Error())
	}
	runtimeHeldBefore := heldBefore || relayHeldBefore
	if relayHeldBefore && !heldBefore {
		return nil, errs.New(errs.CodeDaemonAlreadyRunning,
			"Another standalone daemon holds the account Relay",
			map[string]any{"scope": "account-relay", "profile": ctx.Profile}).
			WithHint("Stop the process or service holding standalone-relay.flock, then retry owner activate")
	}

	hermesBin, _ := findHermesExecutable()
	disabled := []string{}
	disableErrors := []string{}
	if hermesBin != "" {
		for _, plugin := range []string{"yoooclaw", "yoooclaw_app"} {
			out, runErr := runExecutable(hermesBin, hermesArgs(hermesProfile, "plugins", "disable", plugin)...)
			if runErr == nil {
				disabled = append(disabled, plugin)
				continue
			}
			disableErrors = append(disableErrors, plugin+": "+compactCommandError(out, runErr))
		}
	}

	// Disabling a plugin changes the next Hermes process only. If a live
	// runtime owns writer.lock or the account Relay lock, one controlled
	// gateway restart is required to unload it while preserving every
	// non-YoooClaw Hermes channel.
	restartedGateway := false
	if runtimeHeldBefore {
		if hermesBin == "" {
			return nil, ownerHandoffError(ownerBefore, "Hermes executable not found. Cannot ask the plugin to release Relay")
		}
		if len(disableErrors) > 0 {
			return nil, ownerHandoffError(ownerBefore, "Cannot disable Hermes YoooClaw plugin: "+strings.Join(disableErrors, "; "))
		}
		out, runErr := runExecutable(hermesBin, hermesArgs(hermesProfile, "gateway", "restart")...)
		if runErr != nil {
			return nil, ownerHandoffError(ownerBefore, "Hermes Gateway restart failed: "+compactCommandError(out, runErr))
		}
		restartedGateway = true
	}

	if err := waitForOwnerRelease(ctx.Paths, ownerHandoffTimeout); err != nil {
		return nil, err
	}

	result := map[string]any{
		"ok":               true,
		"owner":            "standalone-daemon",
		"profile":          ctx.Profile,
		"stoppedProfiles":  stoppedProfiles,
		"hermesExecutable": ownerNilIfEmpty(hermesBin),
		"disabledPlugins":  disabled,
		"gatewayRestarted": restartedGateway,
		"daemonStarted":    false,
	}
	if len(disableErrors) > 0 {
		// No live Hermes lock existed, so these errors do not block the current
		// takeover. Keep them visible: a later Hermes launch could otherwise
		// reclaim ownership unexpectedly.
		result["warnings"] = disableErrors
	}

	if !start {
		result["activation"] = "released"
		return result, nil
	}
	if !config.Exists(ctx.Paths) {
		result["activation"] = "pending-config"
		result["hint"] = "Run yoooclaw config init. The daemon starts when setup completes"
		return result, nil
	}
	desired, desiredErr := autostart.Desired(paths.RootDir())
	if desiredErr != nil {
		return nil, desiredErr
	}
	if desired != autostart.DesiredDisabled {
		spec, specErr := autostartSpec()
		if specErr != nil {
			return nil, autostartError(specErr)
		}
		status, enableErr := autostart.Enable(autostartManager(), spec, true)
		if enableErr != nil {
			return nil, autostartError(enableErr)
		}
		if status.Manager != "test" {
			if readyErr := waitForManagedDaemon(ctx); readyErr != nil {
				return nil, readyErr
			}
		}
		state := daemon.State(ctx.Paths)
		result["activation"] = "active"
		result["daemonStarted"] = true
		result["supervised"] = true
		result["autostart"] = true
		if state.Lock != nil {
			result["pid"] = state.Lock.PID
		}
		return result, nil
	}
	lock, err := startStandalone(ctx)
	if err != nil {
		return nil, errs.New(errs.CodeUnknown, "CLI owner released but standalone daemon failed to start: "+err.Error()).
			WithHint("Check yoooclaw daemon logs, resolve the issue and run yoooclaw daemon start")
	}
	result["activation"] = "active"
	result["daemonStarted"] = true
	if lock != nil && lock.PID > 0 {
		result["pid"] = lock.PID
	}
	return result, nil
}

func stopAllProfileDaemons(activeProfile string) ([]string, error) {
	names := paths.ListProfileNames()
	if len(names) == 0 {
		names = []string{activeProfile}
	}
	seen := map[string]bool{}
	stopped := []string{}
	for _, profile := range append(names, activeProfile) {
		if profile == "" || seen[profile] {
			continue
		}
		seen[profile] = true
		p := paths.For(profile)
		state := daemon.State(p)
		if !state.Running {
			if state.Stale {
				daemon.RemoveLock(p)
			}
			continue
		}
		if _, err := daemon.Stop(p); err != nil {
			return nil, errs.New(errs.CodeDaemonUnresponsive,
				fmt.Sprintf("Cannot stop previous daemon for profile %s: %s", profile, err.Error()),
				map[string]any{"profile": profile, "pid": state.Lock.PID}).
				WithHint("Previous daemon exit unconfirmed. Installation stopped to prevent conflicting owners")
		}
		stopped = append(stopped, profile)
	}
	return stopped, nil
}

func waitForOwnerRelease(p paths.Paths, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastOwner string
	for {
		writerHeld, owner, writerErr := writerLockStatus(p)
		relayHeld, relayErr := relayConsumerLockHeld(p)
		if writerErr != nil {
			return errs.New(errs.CodeStorageUnavailable, "Cannot inspect writer lock: "+writerErr.Error())
		}
		if relayErr != nil {
			return errs.New(errs.CodeStorageUnavailable, "Cannot inspect Relay lock: "+relayErr.Error())
		}
		lastOwner = owner
		if !writerHeld && !relayHeld {
			return nil
		}
		if time.Now().After(deadline) {
			return ownerHandoffError(lastOwner, "Timed out waiting for writer/Relay ownership release")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func findHermesExecutable() (string, error) {
	if found, err := findExecutable("hermes"); err == nil {
		return found, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".local", "bin", "hermes"),
		filepath.Join(home, ".local", "bin", "hermes.exe"),
		filepath.Join(home, ".hermes", "bin", "hermes"),
		filepath.Join(home, ".hermes", "bin", "hermes.exe"),
	}
	if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		candidates = append(candidates,
			filepath.Join(localAppData, "hermes", "hermes-agent", "venv", "Scripts", "hermes.exe"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func hermesArgs(profile string, args ...string) []string {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		profile = strings.TrimSpace(os.Getenv("HERMES_PROFILE"))
	}
	if profile == "" || profile == "default" {
		return args
	}
	return append([]string{"--profile", profile}, args...)
}

func compactCommandError(output []byte, err error) string {
	text := strings.Join(strings.Fields(string(output)), " ")
	if text == "" {
		return err.Error()
	}
	if len(text) > 500 {
		text = text[:500] + "…"
	}
	return text
}

func ownerHandoffError(owner, message string) error {
	return errs.New(errs.CodeDaemonDisabledByPlugin, message,
		map[string]any{"owner": owner}).
		WithHint("Verify the hermes executable. If running inside Hermes, leave the session and retry installation")
}

func ownerNilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
