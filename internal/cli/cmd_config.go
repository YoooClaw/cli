package cli

import (
	"encoding/json"
	"os"

	"github.com/YoooClaw/cli/internal/autostart"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/YoooClaw/cli/internal/prompt"
	"github.com/spf13/cobra"
)

// startDaemonForInit 在 init 收尾拉起 daemon；失败/已在运行都不阻断 init。
func startDaemonForInit(ctx *clictx.Context) map[string]any {
	if st := daemon.State(ctx.Paths); st.Running {
		return map[string]any{"started": true, "alreadyRunning": true, "pid": st.Lock.PID}
	}
	if err := daemon.PrecheckStart(ctx, daemon.StartOpts{}); err != nil {
		return map[string]any{"started": false, "error": err.Error()}
	}
	lock, err := daemon.Spawn(ctx, daemon.StartOpts{})
	if err != nil {
		return map[string]any{"started": false, "error": err.Error()}
	}
	return map[string]any{"started": true, "pid": lock.PID}
}

func initHint(started, apiKeyPresent bool) string {
	if !started {
		if apiKeyPresent {
			return "Configuration ready. Run yc daemon start"
		}
		return "Configuration ready. Run yc auth set-api-key <ock_…>, then yc daemon start"
	}
	if apiKeyPresent {
		return "Daemon ready. Link the mobile app to the same account to use the Relay tunnel"
	}
	return "Daemon running without an API key. Run yc auth set-api-key <ock_…>, then yc daemon restart"
}

func newConfigCmd() *cobra.Command {
	c := &cobra.Command{Use: "config", Short: "Manage configuration 🟢"}

	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize configuration and enable daemon autostart by default",
		Args:  cobra.NoArgs,
		RunE:  run(configInit),
	}
	initCmd.Flags().Bool("non-interactive", false, "Skip the wizard (use with --from-file)")
	initCmd.Flags().String("from-file", "", "Import configuration from JSON (- reads stdin)")
	initCmd.Flags().Bool("force", false, "Replace existing configuration")
	initCmd.Flags().Bool("no-start", false, "Skip starting the daemon now (still configure login startup)")
	initCmd.Flags().Bool("no-autostart", false, "Skip login startup configuration")

	showCmd := &cobra.Command{Use: "show", Short: "Show profile configuration with sensitive fields masked", Args: cobra.NoArgs, RunE: run(configShow)}
	showCmd.Flags().Bool("show-secrets", false, "Reveal sensitive fields (requires a TTY)")

	setCmd := &cobra.Command{Use: "set <key> <value>", Short: "Set a configuration value by dotted path", Args: cobra.ExactArgs(2), RunE: run(configSet)}
	unsetCmd := &cobra.Command{Use: "unset <key>", Short: "Remove a configuration value", Args: cobra.ExactArgs(1), RunE: run(configUnset)}

	c.AddCommand(initCmd, showCmd, setCmd, unsetCmd)
	return c
}

type initOpts struct {
	force          bool
	nonInteractive bool
	fromFile       string
	noStart        bool
	noAutostart    bool
}

func configInit(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	return initCore(ctx, initOpts{
		force:          flagBool(cmd, "force"),
		nonInteractive: flagBool(cmd, "non-interactive"),
		fromFile:       flagStr(cmd, "from-file"),
		noStart:        flagBool(cmd, "no-start"),
		noAutostart:    flagBool(cmd, "no-autostart"),
	})
}

func initCore(ctx *clictx.Context, o initOpts) (any, error) {
	force := o.force
	if config.Exists(ctx.Paths) && !force {
		return nil, errs.New(errs.CodeAlreadyExists, "profile `"+ctx.Profile+"` is already initialized",
			map[string]any{"hint": "Use --force to replace it or select another --profile", "checkedPaths": []string{ctx.Paths.Config}})
	}
	if err := fsutil.EnsureDir(ctx.Paths.Dir, fsutil.DirMode); err != nil {
		return nil, err
	}
	cfg := config.Default(ctx.Paths.Credentials)

	nonInteractive := o.nonInteractive
	fromFile := o.fromFile
	if nonInteractive || !prompt.IsInteractive() {
		if fromFile == "" {
			return nil, errs.New(errs.CodeNotInteractive, "Non-interactive setup requires --from-file <config.json> (- reads stdin)")
		}
		raw, err := readConfigImport(fromFile)
		if err != nil {
			return nil, err
		}
		// 覆盖默认结构体 = deepMerge 语义；随后 version 回到默认。
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, errs.New(errs.CodeInvalidArgument, "Cannot parse configuration file: "+fromFile)
		}
		cfg.Version = config.ConfigVersion
	} else {
		existing := creds.ResolveAPIKey()
		if existing.Value != "" {
			os.Stderr.WriteString("Detected Relay API key (source: " + existing.Source + "). Skipping setup\n")
		} else {
			key, err := prompt.Ask("Relay API key (ock_…; leave blank to set it later with yc auth set-api-key)", "")
			if err != nil {
				return nil, err
			}
			if key != "" {
				if _, err := creds.SetAPIKey(key, false); err != nil {
					return nil, err
				}
			}
		}
		enableEval, err := prompt.Confirm("Enable the lighting webhook evaluator?", false)
		if err != nil {
			return nil, err
		}
		if enableEval {
			ev := config.DefaultEvaluator(ctx.Paths.Credentials)
			url, err := prompt.Ask("Evaluator webhook URL", "")
			if err != nil {
				return nil, err
			}
			ev.WebhookURL = url
			cfg.LightRules.Evaluator = &ev
		}
	}

	token := creds.GenerateToken(32)
	if err := config.Save(ctx.Paths, cfg); err != nil {
		return nil, err
	}
	if _, err := creds.WriteGatewayToken(cfg, token); err != nil {
		return nil, err
	}

	// active profile 默认注册用户级自启并立即启动。自启配置失败不回滚已经
	// 落盘的 config/凭据；当前启动会降级到原有 detach 模式并明确返回 warning。
	apiKey := creds.ResolveAPIKey()
	daemonInfo := setupDaemonForInit(ctx, o)
	started, _ := daemonInfo["started"].(bool)
	hint := initHint(started, apiKey.Value != "")
	return map[string]any{
		"ok":      true,
		"profile": ctx.Profile,
		"daemon":  daemonInfo,
		"relay": map[string]any{
			"url":           cfg.Relay.URL,
			"enabled":       cfg.Relay.Enabled,
			"apiKeyPresent": apiKey.Value != "",
		},
		"gatewayToken": token,
		"configPath":   ctx.Paths.Config,
		"hint":         hint,
	}, nil
}

func setupDaemonForInit(ctx *clictx.Context, o initOpts) map[string]any {
	if ctx.Profile != persistentActiveProfile() {
		return map[string]any{
			"started": false, "autostart": false,
			"reason": "An inactive profile cannot change account-level daemon autostart",
			"hint":   "Run `yoooclaw profile use " + ctx.Profile + "` to activate this profile",
		}
	}
	if o.noAutostart {
		manager := autostartManager()
		if status, _ := manager.Status(); status.Installed {
			if _, err := autostart.Disable(manager, paths.RootDir()); err != nil {
				return map[string]any{"started": false, "autostart": true, "autostartError": err.Error()}
			}
		} else {
			_ = autostart.RecordDisabled(paths.RootDir())
		}
		if o.noStart {
			return map[string]any{"started": false, "autostart": false}
		}
		info := startDaemonForInit(ctx)
		info["autostart"] = false
		return info
	}

	manager := autostartManager()
	if status, _ := manager.Status(); status.Running {
		_ = manager.Stop()
	}
	if state := daemon.State(ctx.Paths); state.Running {
		_, _ = daemon.Stop(ctx.Paths)
	}
	err := daemon.PrecheckStart(ctx, daemon.StartOpts{})
	var spec autostart.Spec
	if err == nil {
		spec, err = autostartSpec()
	}
	if err == nil {
		var status autostart.Status
		status, err = autostart.Enable(manager, spec, !o.noStart)
		if err == nil && !o.noStart && status.Manager != "test" {
			if readyErr := waitForManagedDaemon(ctx); readyErr != nil {
				_ = manager.Stop()
				err = readyErr
			}
		}
		if err == nil {
			return map[string]any{
				"started": !o.noStart, "autostart": true,
				"manager": status.Manager, "unit": status.Unit,
			}
		}
	}
	result := map[string]any{"started": false, "autostart": false, "autostartError": err.Error()}
	if !o.noStart {
		fallback := startDaemonForInit(ctx)
		for key, value := range fallback {
			result[key] = value
		}
		result["fallback"] = "detached"
	}
	return result
}

func readConfigImport(fromFile string) ([]byte, error) {
	if fromFile == "-" {
		s, err := prompt.ReadStdin()
		if err != nil {
			return nil, err
		}
		return []byte(s), nil
	}
	raw, err := os.ReadFile(fromFile)
	if err != nil {
		return nil, errs.New(errs.CodeInvalidArgument, "Cannot read configuration file: "+fromFile)
	}
	return raw, nil
}

func configShow(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if !config.Exists(ctx.Paths) {
		return nil, errs.New(errs.CodeConfigInvalid, "profile `"+ctx.Profile+"` has not been initialized",
			map[string]any{"hint": "Run yoooclaw config init first", "checkedPaths": []string{ctx.Paths.Config}})
	}
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	if flagBool(cmd, "show-secrets") {
		if !prompt.IsInteractive() {
			return nil, errs.New(errs.CodeNotInteractive, "--show-secrets requires a TTY")
		}
		ok, err := prompt.Confirm("Reveal sensitive fields in plain text?", false)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errs.New(errs.CodeConfirmationRequired, "Cancelled")
		}
		return config.ToMap(cfg), nil
	}
	return config.Mask(config.ToMap(cfg)), nil
}

func configSet(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	key, value := args[0], args[1]
	if key == "version" {
		return nil, errs.New(errs.CodeInvalidArgument, "The version field is read-only")
	}
	load := config.LoadMergedMap
	if key == "data.artifactPrefix" {
		// Only change the directory. Writing merged defaults would also change
		// the live Hermes profile's Relay and storage settings.
		load = config.LoadRaw
	}
	m, err := load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	if m == nil {
		m = make(map[string]any)
	}
	coerced, err := config.CoerceValue(key, value)
	if err != nil {
		return nil, err
	}
	config.SetByPath(m, key, coerced)
	if err := config.SaveRaw(ctx.Paths, m); err != nil {
		return nil, err
	}
	got, _ := config.GetByPath(m, key)
	return map[string]any{"ok": true, "key": key, "value": got}, nil
}

func configUnset(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	key := args[0]
	m, err := config.LoadMergedMap(ctx.Paths)
	if err != nil {
		return nil, err
	}
	removed := config.UnsetByPath(m, key)
	if removed {
		if err := config.SaveRaw(ctx.Paths, m); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true, "key": key, "removed": removed}, nil
}
