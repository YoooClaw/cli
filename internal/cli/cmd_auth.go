package cli

import (
	"strconv"
	"strings"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/prompt"
	"github.com/spf13/cobra"
)

func newAuthCmd() *cobra.Command {
	c := &cobra.Command{Use: "auth", Short: "Credentials and authentication 🟢/🟡"}

	setKey := &cobra.Command{Use: "set-api-key <key>", Short: "Set or rotate the default account API key (- reads stdin)", Args: cobra.ExactArgs(1), RunE: run(authSetAPIKey)}
	setKey.Flags().Bool("keychain", false, "Store credentials in the OS keychain")

	addKey := &cobra.Command{Use: "add-api-key <key>", Short: "Add a named API key (- reads stdin)", Args: cobra.ExactArgs(1), RunE: run(authAddAPIKey)}
	addKey.Flags().String("label", "", "api-key label（[a-z0-9-]{1,32}）")
	addKey.Flags().Bool("default", false, "Make this the default key")
	addKey.Flags().Bool("force", false, "Replace an existing label")

	listKeys := &cobra.Command{Use: "list-api-keys", Short: "List masked API keys", Args: cobra.NoArgs, RunE: run(authListAPIKeys)}
	rmKey := &cobra.Command{Use: "remove-api-key <label>", Short: "Remove the API key with the specified label 🟢", Args: cobra.ExactArgs(1), RunE: run(authRemoveAPIKey)}
	setDefault := &cobra.Command{Use: "set-default-api-key <label>", Short: "Switch the default API key 🟢", Args: cobra.ExactArgs(1), RunE: run(authSetDefaultAPIKey)}

	rotate := &cobra.Command{Use: "token-rotate", Short: "Generate a gateway token. Restart a running daemon to apply it 🟢", Args: cobra.NoArgs, RunE: run(authTokenRotate)}
	rotate.Flags().String("length", "32", "Token length in bytes")

	status := &cobra.Command{Use: "status", Short: "Inspect local authentication status", Args: cobra.NoArgs, RunE: run(authStatus)}
	check := &cobra.Command{Use: "check", Short: "Check authentication through the daemon status endpoint", Args: cobra.NoArgs, RunE: run(authCheck)}

	c.AddCommand(setKey, addKey, listKeys, rmKey, setDefault, rotate, status, check)
	return c
}

func readKeyArg(arg string) (string, error) {
	if arg == "-" {
		s, err := prompt.ReadStdin()
		if err != nil {
			return "", err
		}
		arg = strings.TrimSpace(s)
	}
	if arg == "" {
		return "", errs.New(errs.CodeInvalidArgument, "API key cannot be empty")
	}
	return arg, nil
}

func authSetAPIKey(_ *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	key, err := readKeyArg(args[0])
	if err != nil {
		return nil, err
	}
	result, err := creds.SetAPIKey(key, flagBool(cmd, "keychain"))
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok": true, "source": result.Source, "location": result.Location, "label": result.Label,
		"masked": creds.MaskSecret(result.Value),
		"hint":   "The plugin, CLI, and daemon share this key. A running daemon watches for changes",
	}
	if warning := creds.APIKeyShapeWarning(key); warning != "" {
		out["warning"] = warning
	}
	return out, nil
}

func authAddAPIKey(_ *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	key, err := readKeyArg(args[0])
	if err != nil {
		return nil, err
	}
	label := flagStr(cmd, "label")
	if label == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--label is required")
	}
	before := creds.ResolveAPIKeyEntries()
	result, err := creds.AddAPIKey(key, label, flagBool(cmd, "default"), flagBool(cmd, "force"))
	if err != nil {
		return nil, err
	}
	after := creds.ResolveAPIKeyEntries()
	isDefault := after.DefaultEntry != nil && after.DefaultEntry.Label == label
	out := map[string]any{
		"ok": true, "mode": after.Mode, "label": label, "default": isDefault,
		"source": result.Source, "location": result.Location, "masked": creds.MaskSecret(key),
		"shadowedKeychainPresent": after.ShadowedKeychainPresent,
		"migratedLegacyApiKey":    before.Mode == "legacy-file-single",
		"hint":                    "The daemon watches for changes. Run yc daemon reload if it misses an update",
	}
	if warning := creds.APIKeyShapeWarning(key); warning != "" {
		out["warning"] = warning
	}
	return out, nil
}

func entryToItem(e creds.ApiKeyEntry) map[string]any {
	return map[string]any{"label": e.Label, "default": e.Default, "source": e.Source, "masked": creds.MaskSecret(e.Key)}
}

func entriesToItems(entries []creds.ApiKeyEntry) []any {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, entryToItem(e))
	}
	return out
}

func defaultLabelOrNil(set creds.CredentialSet) any {
	if set.DefaultEntry != nil {
		return set.DefaultEntry.Label
	}
	return nil
}

func authListAPIKeys(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	set := creds.ResolveAPIKeyEntries()
	return map[string]any{
		"ok": true, "mode": set.Mode, "defaultLabel": defaultLabelOrNil(set), "location": set.Location,
		"legacyApiKeyPresent": set.LegacyAPIKeyPresent, "shadowedKeychainPresent": set.ShadowedKeychainPresent,
		"warnings": set.Warnings, "items": entriesToItems(set.Entries),
	}, nil
}

func authRemoveAPIKey(_ *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	label := args[0]
	_, removed, newDefault, err := creds.RemoveAPIKey(label)
	if err != nil {
		return nil, err
	}
	set := creds.ResolveAPIKeyEntries()
	var nd any
	if newDefault != "" {
		nd = newDefault
	}
	return map[string]any{
		"ok": true, "removed": removed, "mode": set.Mode, "defaultLabel": defaultLabelOrNil(set),
		"newDefault": nd, "remaining": len(set.Entries),
	}, nil
}

func authSetDefaultAPIKey(_ *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	result, err := creds.SetDefaultAPIKey(args[0])
	if err != nil {
		return nil, err
	}
	set := creds.ResolveAPIKeyEntries()
	return map[string]any{
		"ok": true, "mode": set.Mode, "defaultLabel": defaultLabelOrNil(set),
		"source": result.Source, "location": result.Location,
	}, nil
}

func authStatus(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	apiKey := creds.ResolveAPIKey()
	apiKeys := creds.ResolveAPIKeyEntries()
	var tokenInfo map[string]any
	if config.Exists(ctx.Paths) {
		cfg, err := config.Load(ctx.Paths)
		if err == nil {
			token, _ := creds.ResolveGatewayToken(cfg)
			tokenInfo = map[string]any{"present": token.Value != "", "source": token.Source, "location": token.Location, "masked": creds.MaskSecret(token.Value)}
		}
	}
	if tokenInfo == nil {
		tokenInfo = map[string]any{"present": false}
	}
	state := daemon.State(ctx.Paths)
	daemonInfo := map[string]any{"running": state.Running, "stale": state.Stale}
	if state.Lock != nil {
		daemonInfo["pid"] = state.Lock.PID
	}
	// key 形态可疑（如 CLI 签发的 ock-cli-*）时在这里就说破：它只在灯效 / ASR 这类
	// 插件侧接口上炸，Relay 隧道照连，等到 401 才发现太晚。
	warnings := apiKeys.Warnings
	for _, e := range apiKeys.Entries {
		if w := creds.APIKeyShapeWarning(e.Key); w != "" {
			warnings = append(warnings, "api-key["+e.Label+"]："+w)
		}
	}
	return map[string]any{
		"ok": true, "profile": ctx.Profile, "mode": apiKeys.Mode, "defaultLabel": defaultLabelOrNil(apiKeys),
		"apiKeys": entriesToItems(apiKeys.Entries), "legacyApiKeyPresent": apiKeys.LegacyAPIKeyPresent,
		"shadowedKeychainPresent": apiKeys.ShadowedKeychainPresent, "warnings": warnings,
		"apiKey": map[string]any{
			"present": apiKey.Value != "", "source": apiKey.Source, "location": apiKey.Location,
			"label": apiKey.Label, "masked": creds.MaskSecret(apiKey.Value),
		},
		"gatewayToken": tokenInfo,
		"daemon":       daemonInfo,
	}, nil
}

func authTokenRotate(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if !config.Exists(ctx.Paths) {
		return nil, errs.New(errs.CodeConfigInvalid, "profile `"+ctx.Profile+"` has not been initialized",
			map[string]any{"hint": "Run yoooclaw config init first"})
	}
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	numBytes := 32
	if s := flagStr(cmd, "length"); s != "" {
		n, convErr := strconv.Atoi(s)
		if convErr != nil || n < 16 {
			return nil, errs.New(errs.CodeInvalidArgument, "--length must be at least 16 bytes")
		}
		numBytes = n
	}
	token := creds.GenerateToken(numBytes)
	written, err := creds.WriteGatewayToken(cfg, token)
	if err != nil {
		return nil, err
	}
	state := daemon.State(ctx.Paths)
	hot := "Daemon stopped. The new token takes effect at startup"
	if state.Running {
		hot = "Run yoooclaw daemon restart to apply the new token"
	}
	return map[string]any{"ok": true, "token": token, "source": written.Source, "location": written.Location, "hint": hot}, nil
}

func authCheck(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	if err := daemon.AssertRunning(ctx.Paths); err != nil {
		return nil, err
	}
	status, body, err := daemon.NewClient(ctx.Paths).Request("GET", "/daemon/status", nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": status >= 200 && status < 300, "profile": ctx.Profile,
		"daemonReachable": true, "status": status, "daemon": body,
	}, nil
}
