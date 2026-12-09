package cli

import (
	"fmt"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/envhost"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/spf13/cobra"
	"time"
)

func newEnvCmd() *cobra.Command {
	c := &cobra.Command{Use: "env", Short: "Inspect or switch shared cloud environments"}
	c.AddCommand(&cobra.Command{Use: "show", Args: cobra.NoArgs, RunE: run(envShow)})
	c.AddCommand(&cobra.Command{Use: "switch <environment>", Short: "Switch production / test / development without taking ownership or modifying credentials", Args: cobra.ExactArgs(1), RunE: run(envSwitch)})
	return c
}

// A live OS lock is authoritative; metadata alone cannot prove ownership.
func environmentOwner(ctx *clictx.Context) (string, error) {
	names := append(paths.ListProfileNames(), ctx.Profile)
	cliRunning := false
	for _, name := range names {
		held, _, err := writerLockStatus(paths.For(name))
		if err != nil {
			return "", err
		}
		if held {
			return "hermes-plugin", nil
		}
		st := daemon.State(paths.For(name))
		if st.ReadError != "" {
			return "", fmt.Errorf("Cannot verify daemon status: %s", st.ReadError)
		}
		if st.Running {
			if st.Lock.Owner != "" && st.Lock.Owner != "standalone-daemon" {
				return st.Lock.Owner, nil
			}
			cliRunning = true
		}
	}
	held, err := relayConsumerLockHeld(ctx.Paths)
	if err != nil {
		return "", err
	}
	if held && !cliRunning {
		return "unknown", nil
	}
	if cliRunning {
		return "standalone-daemon", nil
	}
	return "none", nil
}

func envShow(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	owner, err := environmentOwner(ctx)
	if err != nil {
		return nil, err
	}
	host, source := config.ResolveCloudHostSource(cfg)
	result := map[string]any{"ok": true, "profile": ctx.Profile, "owner": owner, "env": envhost.NameForHost(host), "host": host, "source": source, "relayUrl": config.ResolveRelayURL(cfg), "sharedEnvironment": true, "runtime": nil}
	if daemon.State(ctx.Paths).Running {
		status, body, err := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
		if err != nil {
			return nil, err
		}
		if status != 200 {
			return nil, fmt.Errorf("Daemon status check failed: HTTP %d", status)
		}
		result["runtime"] = body
	}
	return result, nil
}

func envSwitch(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	host, valid := envhost.DefaultHost(args[0])
	if !valid {
		return nil, errs.New(errs.CodeInvalidArgument, "Environment must be production, test, or development")
	}
	release, err := daemon.AcquireControlLock()
	if err != nil {
		return nil, fmt.Errorf("Another environment switch or ownership transfer is in progress: %w", err)
	}
	defer release()
	owner, err := environmentOwner(ctx)
	if err != nil {
		return nil, err
	}
	if owner != "none" && owner != "standalone-daemon" {
		return nil, errs.New(errs.CodeDaemonDisabledByPlugin, "Current owner: "+owner+". Use the Hermes environment command. Environment unchanged")
	}
	if owner == "none" {
		releaseRelay, err := daemon.ReserveRelay(ctx.Paths)
		if err != nil {
			return nil, err
		}
		defer releaseRelay()
	}
	cfg, err := config.Require(ctx.Paths)
	if err != nil {
		return nil, err
	}
	if envhost.Explicit() && envhost.Host() != host {
		return nil, errs.New(errs.CodeInvalidArgument, "Resolve conflicting PHONE_NOTIFICATIONS_ENV / OPENCLAW_HOST_* overrides before switching")
	}
	if cfg.Relay.URL != "" && envhost.NameForHost(cfg.Relay.URL) == "custom" {
		return nil, errs.New(errs.CodeInvalidArgument, "Resolve the custom Relay address before switching environments")
	}
	st := daemon.State(ctx.Paths)
	if st.Running {
		status, body, err := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
		if err != nil {
			return nil, err
		}
		payload, _ := body.(map[string]any)
		cloud, _ := payload["cloud"].(map[string]any)
		if cloud["source"] == "env" && cloud["host"] != host {
			return nil, errs.New(errs.CodeInvalidArgument, "Resolve conflicting environment overrides in the running daemon before switching")
		}
		activity, _ := payload["activity"].(map[string]any)
		busy, known := activity["busy"].(bool)
		if status != 200 || !known {
			return nil, errs.New(errs.CodeInvalidArgument, "Update the CLI and restart the daemon to enable busy checks before switching")
		}
		if busy {
			return nil, errs.New(errs.CodeInvalidArgument, "Sync or request processing in progress. Retry the environment switch later")
		}
		if ctx.Profile != persistentActiveProfile() {
			if managed, _ := serviceManaged(); managed {
				return nil, errs.New(errs.CodeInvalidArgument, "An inactive profile cannot restart the shared service. Environment unchanged")
			}
		}
	}
	raw, err := config.LoadRaw(ctx.Paths)
	if err != nil {
		return nil, err
	}
	config.SetByPath(raw, "cloud.host", host)
	config.SetByPath(raw, "relay.url", "wss://"+host+config.RelayPath)
	if err := config.SaveRaw(ctx.Paths, raw); err != nil {
		return nil, err
	}
	result := map[string]any{"ok": true, "configured": true, "env": args[0], "host": host, "profile": ctx.Profile, "owner": owner, "sharedEnvironment": true, "restarted": false, "connected": false}
	if !st.Running {
		return result, nil
	}
	restart := newDaemonCmd()
	cmd, _, _ := restart.Find([]string{"restart"})
	if _, err := daemonRestart(ctx, cmd, nil); err != nil {
		return nil, errs.New(errs.CodeUnknown, "Environment saved but daemon restart failed", map[string]any{"configured": true, "env": args[0]}).WithHint("Check yc daemon status and logs before retrying")
	}
	result["restarted"] = true
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, body, reqErr := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
		if reqErr == nil {
			payload, _ := body.(map[string]any)
			cloud, _ := payload["cloud"].(map[string]any)
			relay, _ := payload["relay"].(map[string]any)
			if cloud["host"] == host && relay["connected"] == true && relay["currentUrl"] == "wss://"+host+config.RelayPath {
				result["connected"] = true
				return result, nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, errs.New(errs.CodeNetworkError, "Configuration saved and daemon restarted. Target connection is unconfirmed", map[string]any{"configured": true, "restarted": true, "env": args[0]}).WithHint("Check yc env show, the target API key, and connectivity. No automatic rollback was performed")
}
