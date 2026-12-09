package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/YoooClaw/cli/internal/skills"
	updater "github.com/YoooClaw/cli/internal/update"
	"github.com/spf13/cobra"
)

func addRolloutCommands(c *cobra.Command) {
	check := &cobra.Command{Use: "check", Short: "Check for updates and schedule idle installation after at least 10 minutes", Args: cobra.NoArgs, RunE: run(updateCheck)}
	check.Flags().Bool("check-only", false, "Check only, without scheduling a background install")
	check.Flags().String("version", "", "Recheck a specific version under normal rollout rules")
	install := &cobra.Command{Use: "install", Short: "Install a rollout-eligible version in the background", Args: cobra.NoArgs, RunE: run(updateInstall)}
	install.Flags().String("version", "", "Install this eligible version")
	register := &cobra.Command{Use: "_register", Hidden: true, Args: cobra.NoArgs, RunE: run(func(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
		exe, err := os.Executable()
		if err == nil {
			err = updater.Register(paths.RootDir(), exe)
		}
		return map[string]any{"ok": err == nil}, err
	})}
	apply := &cobra.Command{Use: "_apply <context-file>", Hidden: true, Args: cobra.ExactArgs(1), RunE: run(updateApply)}
	begin := &cobra.Command{Use: "_report-begin <version>", Hidden: true, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		id, err := updater.NewIdentity(paths.For(clictx.ResolveActiveProfile(flagStr(cmd, "profile"))))
		if err != nil {
			return err
		}
		a, err := updater.BeginOfficial(id, args[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), updater.JobPath(a))
		return nil
	}}
	report := &cobra.Command{Use: "_report <context> <stage> <result>", Hidden: true, Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		a, err := updater.ReadAttempt(args[0])
		if err != nil {
			return err
		}
		err = updater.OfficialEvent(a, args[1], args[2])
		if args[1] == "restart" || args[2] == "failed" {
			reportCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			updater.Flush(reportCtx, updater.NewClient(a.Identity), a.Identity)
		}
		return err
	}}
	c.AddCommand(check, install, register, apply, begin, report)
}
func updateCheck(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	id, err := updater.NewIdentity(ctx.Paths)
	if err != nil {
		return nil, err
	}
	client := updater.NewClient(id)
	offer, err := client.Check(context.Background(), id, flagStr(cmd, "version"))
	if err != nil {
		return nil, err
	}
	result := map[string]any{"ok": true, "component": "CLI", "currentVersion": id.CurrentVersion, "platform": id.Platform, "arch": id.Arch, "updateAvailable": offer != nil, "artifact": offer, "scheduled": false}
	if offer == nil || flagBool(cmd, "check-only") || cmd.Name() == "self" {
		return result, nil
	}
	runtime, err := inspectUpdateRuntime(ctx)
	if err != nil {
		return nil, err
	}
	if !runtime.Running {
		result["message"] = "Update available. Start the daemon to schedule installation"
		return result, nil
	}
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	if !cfg.AutoUpdate.Enabled {
		result["message"] = "Update available. Automatic updates are disabled"
		return result, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	target, err := updater.OwnedTarget(paths.RootDir(), exe)
	if err != nil {
		return nil, err
	}
	if runtime.Version != id.CurrentVersion || runtime.Executable != target || runtime.Profile != id.Profile || "https://"+runtime.Host != id.BaseURL {
		return nil, fmt.Errorf("Running daemon version, path, or environment differs from the CLI. Restart the daemon first")
	}
	due, err := updater.ScheduleCheck(id, *offer, time.Now())
	if err != nil {
		return nil, err
	}
	result["scheduled"], result["notBefore"] = true, due
	result["message"] = "Idle installation scheduled after at least 10 minutes. Failure cooldown cleared. Rechecking preserves the timer; active recordings defer installation"
	return result, nil
}
func updateInstall(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if _, err := updater.OwnedTarget(paths.RootDir(), exe); err != nil {
		return nil, err
	}
	if _, err := inspectUpdateRuntime(ctx); err != nil {
		return nil, err
	}
	id, err := updater.NewIdentity(ctx.Paths)
	if err != nil {
		return nil, err
	}
	client := updater.NewClient(id)
	offer, err := client.Check(context.Background(), id, flagStr(cmd, "version"))
	if err != nil {
		return nil, err
	}
	if offer == nil {
		return map[string]any{"ok": true, "updateAvailable": false}, nil
	}
	updateID, err := updater.Launch(id, *offer, "cli", exe)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "updateId": updateID, "targetVersion": offer.TargetVersion, "status": "started", "message": "Update dispatched to a separate process. Check installation status for the outcome"}, nil
}
func inspectUpdateRuntime(ctx *clictx.Context) (updater.Runtime, error) {
	owner, err := environmentOwner(ctx)
	if err != nil {
		return updater.Runtime{}, err
	}
	if owner != "none" && owner != "standalone-daemon" {
		return updater.Runtime{}, errs.New(errs.CodeDaemonDisabledByPlugin, "Hermes or another host currently owns the runtime")
	}
	for _, name := range paths.ListProfileNames() {
		if name != ctx.Profile && daemon.State(paths.For(name)).Running {
			return updater.Runtime{}, fmt.Errorf("Profile %s is running. Shared binary replacement deferred", name)
		}
	}
	state := daemon.State(ctx.Paths)
	if !state.Running {
		return updater.Runtime{}, nil
	}
	code, raw, err := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
	if err != nil {
		return updater.Runtime{}, err
	}
	body, ok := raw.(map[string]any)
	if !ok || code != 200 {
		return updater.Runtime{}, fmt.Errorf("Cannot verify daemon status")
	}
	activity, _ := body["activity"].(map[string]any)
	busy, known := activity["busy"].(bool)
	if !known {
		return updater.Runtime{}, fmt.Errorf("Daemon does not support busy checks. Stop it before updating")
	}
	relay, _ := body["relay"].(map[string]any)
	cloud, _ := body["cloud"].(map[string]any)
	connected, _ := relay["connected"].(bool)
	ver, _ := body["version"].(string)
	exe, _ := body["executable"].(string)
	profile, _ := body["profile"].(string)
	host, _ := cloud["host"].(string)
	if resolved, e := filepath.EvalSymlinks(exe); e == nil {
		exe = resolved
		if canonical, e := updater.OwnedTarget(paths.RootDir(), exe); e == nil {
			exe = canonical
		}
	}
	return updater.Runtime{Running: true, Busy: busy, Connected: connected, Version: ver, Executable: exe, Profile: profile, Host: host}, nil
}
func updateApply(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	a, err := updater.ReadAttempt(args[0])
	if err != nil {
		return nil, err
	}
	if a.Identity.Root != paths.RootDir() || a.Identity.Profile != ctx.Profile {
		return nil, fmt.Errorf("Update context does not match the current data directory")
	}
	release, err := daemon.AcquireControlLock()
	if err != nil {
		return nil, err
	}
	defer release()
	invoke := func(args ...string) error {
		callCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		command := exec.CommandContext(callCtx, a.Target, append([]string{"--profile", ctx.Profile}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			if callCtx.Err() != nil {
				return &updater.Error{Code: "CLI_COMMAND_TIMEOUT", Message: "CLI command timed out"}
			}
			return updater.CommandFailure("CLI "+args[0]+" failed", output)
		}
		return nil
	}
	err = updater.Run(context.Background(), updater.NewClient(a.Identity), a, updater.Hooks{
		Inspect: func() (updater.Runtime, error) { return inspectUpdateRuntime(ctx) },
		Stop:    func() error { return invoke("daemon", "stop") },
		Start:   func() error { return invoke("daemon", "start") },
		Skills: func() error {
			for _, target := range skills.Targets() {
				if target.Agent == "claude" && target.Detected {
					return invoke("skills", "install", "--agent", "claude", "--force")
				}
			}
			return nil
		},
	})
	return map[string]any{"ok": err == nil, "updateId": a.UpdateID}, err
}
