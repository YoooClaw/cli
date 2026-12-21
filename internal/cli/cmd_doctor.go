package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/YoooClaw/cli/internal/autostart"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/keychain"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/YoooClaw/cli/internal/version"
	"github.com/spf13/cobra"
)

func newDoctorCmd() *cobra.Command {
	c := &cobra.Command{Use: "doctor", Short: "Check the runtime, directories, keychain, configuration, and daemon 🟢", Args: cobra.NoArgs, RunE: run(doctor)}
	c.Flags().Bool("json", false, "Output JSON for scripts")
	c.Flags().Bool("fix", false, "Repair supported issues automatically")
	return c
}

type check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
}

func checkDir(name, dir string, fix bool) check {
	if !fsutil.Exists(dir) {
		if fix {
			if err := fsutil.EnsureDir(dir, fsutil.DirMode); err == nil {
				return check{name, "ok", "Created " + dir}
			}
		}
		return check{name, "warn", "Directory missing: " + dir + " (use --fix to create)"}
	}
	probe := filepath.Join(dir, ".yc-doctor-probe")
	if err := os.WriteFile(probe, []byte("x"), 0o600); err != nil {
		return check{name, "fail", "Directory is not readable and writable: " + dir}
	}
	_ = os.Remove(probe)
	info, err := os.Stat(dir)
	if err != nil {
		return check{name, "fail", "Cannot stat: " + dir}
	}
	mode := info.Mode().Perm()
	tooOpen := mode&0o077 != 0
	detail := dir + " (mode " + strconv.FormatUint(uint64(mode), 8) + ")"
	if tooOpen {
		return check{name, "warn", dir + " (mode " + strconv.FormatUint(uint64(mode), 8) + "; consider mode 700)"}
	}
	return check{name, "ok", detail}
}

func doctor(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	fix := flagBool(cmd, "fix")
	checks := []check{
		{"runtime", "ok", "Native binary " + version.Version + " (" + runtime.GOOS + "/" + runtime.GOARCH + "; no Node dependency)"},
		checkDir("root-dir", paths.RootDir(), fix),
	}

	if config.Exists(ctx.Paths) {
		if _, err := config.Load(ctx.Paths); err != nil {
			checks = append(checks, check{"profile-config", "fail", err.Error()})
		} else {
			checks = append(checks, check{"profile-config", "ok", ctx.Paths.Config + " parses successfully"})
		}
	} else {
		checks = append(checks, check{"profile-config", "warn", "profile `" + ctx.Profile + "` is not initialized (run yoooclaw config init)"})
	}

	checks = append(checks, checkDir("data-dir", ctx.Paths.Data, fix))
	if e := data.New(ctx.Paths.Data, config.DataSection{}).Check(); e != nil {
		checks = append(checks, check{"data-index", "fail", e.Error()})
	} else {
		checks = append(checks, check{"data-index", "ok", "Index valid"})
	}

	apiKey := creds.ResolveAPIKey()
	if apiKey.Value != "" {
		checks = append(checks, check{"api-key", "ok", "Source: " + apiKey.Source})
	} else {
		checks = append(checks, check{"api-key", "warn", "Not configured (run yoooclaw auth set-api-key)"})
	}

	if config.Exists(ctx.Paths) {
		if cfg, err := config.Load(ctx.Paths); err == nil {
			token, _ := creds.ResolveGatewayToken(cfg)
			if token.Value != "" {
				checks = append(checks, check{"gateway-token", "ok", "Source: " + token.Source})
			} else {
				checks = append(checks, check{"gateway-token", "warn", "Not set (run yoooclaw auth token-rotate)"})
			}
		}
	}

	if keychain.Available() {
		checks = append(checks, check{"keychain", "ok", "Available"})
	} else {
		checks = append(checks, check{"keychain", "skip", "No supported keychain. Credentials will be stored in a file"})
	}

	state := daemon.State(ctx.Paths)
	switch {
	case state.Running:
		checks = append(checks, check{"daemon", "ok", "Running (pid " + strconv.Itoa(state.Lock.PID) + ")"})
	case state.Stale:
		checks = append(checks, check{"daemon", "warn", "Lock file exists, but the process is absent or its identity does not match"})
	default:
		checks = append(checks, check{"daemon", "skip", "Stopped"})
	}

	manager := autostartManager()
	desired, desiredErr := autostart.Desired(paths.RootDir())
	serviceStatus, serviceErr := manager.Status()
	storedState, storedExists, _ := autostart.ReadState(paths.RootDir())
	currentSpec, specErr := autostartSpec()
	executableDrift := storedExists && specErr == nil && storedState.Executable != "" && storedState.Executable != currentSpec.Executable
	needsEnableRepair := desired == autostart.DesiredEnabled && (!serviceStatus.Installed || executableDrift || (serviceStatus.UnitEnabled != nil && !*serviceStatus.UnitEnabled))
	switch {
	case desiredErr != nil:
		checks = append(checks, check{"daemon-autostart", "fail", desiredErr.Error()})
	case serviceErr != nil:
		checks = append(checks, check{"daemon-autostart", "warn", serviceErr.Error()})
	case needsEnableRepair && fix:
		if specErr == nil {
			_, specErr = autostart.Enable(manager, currentSpec, false)
		}
		if specErr != nil {
			checks = append(checks, check{"daemon-autostart", "fail", "Repair failed: " + specErr.Error()})
		} else {
			checks = append(checks, check{"daemon-autostart", "ok", "Re-registered user autostart service"})
		}
	case needsEnableRepair:
		detail := "Autostart requested but service missing or disabled (run doctor --fix)"
		if executableDrift {
			detail = "Service still references an older binary (run doctor --fix)"
		}
		checks = append(checks, check{"daemon-autostart", "warn", detail})
	case desired == autostart.DesiredEnabled && serviceStatus.BootWarning != "":
		checks = append(checks, check{"daemon-autostart", "warn", serviceStatus.BootWarning})
	case desired == autostart.DesiredEnabled && serviceStatus.Installed:
		checks = append(checks, check{"daemon-autostart", "ok", serviceStatus.Manager + " enabled"})
	case desired == autostart.DesiredDisabled && serviceStatus.Installed && fix:
		if _, disableErr := autostart.Disable(manager, paths.RootDir()); disableErr != nil {
			checks = append(checks, check{"daemon-autostart", "fail", "Repair failed: " + disableErr.Error()})
		} else {
			checks = append(checks, check{"daemon-autostart", "ok", "Removed user autostart service"})
		}
	case desired == autostart.DesiredDisabled && serviceStatus.Installed:
		checks = append(checks, check{"daemon-autostart", "warn", "Autostart disabled but service still present"})
	case desired == autostart.DesiredDisabled:
		checks = append(checks, check{"daemon-autostart", "skip", "Disabled by user"})
	default:
		checks = append(checks, check{"daemon-autostart", "skip", "Unconfigured (next config init enables by default)"})
	}

	failed, warned := 0, 0
	checksAny := make([]any, 0, len(checks))
	for _, c := range checks {
		if c.Status == "fail" {
			failed++
		}
		if c.Status == "warn" {
			warned++
		}
		checksAny = append(checksAny, map[string]any{"name": c.Name, "status": c.Status, "detail": c.Detail})
	}
	return map[string]any{
		"ok": failed == 0, "profile": ctx.Profile,
		"summary": map[string]any{"total": len(checks), "failed": failed, "warned": warned},
		"checks":  checksAny,
		"note":    "Use yoooclaw gateway test or tunnel +test for Relay and OSS network diagnostics",
	}, nil
}
