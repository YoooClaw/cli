package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWuyingInstallerConfiguresCredentialSkillAndDaemon(t *testing.T) {
	t.Parallel()
	testWuyingCredentials(t, true, false)
}

func TestWuyingInstallerBetaUpgradePreservesCredentials(t *testing.T) {
	t.Parallel()
	testWuyingCredentials(t, false, false)
}

func testWuyingCredentials(t *testing.T, supplyKey, brokenCLI bool) {
	t.Helper()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	commandLog := filepath.Join(root, "commands.log")
	keyLog := filepath.Join(root, "key.log")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	mustMkdirAll(t, mockBin)

	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
destination=''
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then
    destination=$2
    shift 2
  else
    shift
  fi
done
[ -n "$destination" ] || exit 2
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	writeExecutable(t, baseInstaller, `#!/bin/sh
printf '%s\n' "$*" > "$BASE_ARGS_LOG"
install_dir=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dir) install_dir=$2; shift 2 ;;
    *) shift ;;
  esac
done
[ -n "$install_dir" ] || exit 3
mkdir -p "$install_dir"
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
printf '%s\n' "$*" >> "$COMMAND_LOG"
case "$*" in
  *'auth set-api-key -'*)
    IFS= read -r api_key
    printf '%s' "$api_key" > "$KEY_LOG"
    ;;
  *'config show'*) exit 1 ;;
  *'daemon status'*) exit 0 ;;
esac
exit 0
`)

	if brokenCLI {
		mustMkdirAll(t, installDir)
		writeExecutable(t, filepath.Join(installDir, "yoooclaw"), "#!/bin/sh\nexit 126\n")
		writeExecutable(t, filepath.Join(mockBin, "uname"), "#!/bin/sh\necho Linux\n")
		writeExecutable(t, filepath.Join(mockBin, "systemctl"), "#!/bin/sh\nexit 0\n")
		writeExecutable(t, filepath.Join(mockBin, "flock"), "#!/bin/sh\nexit 0\n")
		unitDir := filepath.Join(root, ".config/systemd/user")
		mustMkdirAll(t, unitDir)
		if err := os.WriteFile(filepath.Join(unitDir, "yoooclaw-daemon.service"), []byte("ExecStart=\""+filepath.Join(installDir, "yoooclaw")+"\" daemon run-service\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	secret := "ock-secret-for-wuying"
	baseArgsLog := filepath.Join(root, "base-args.log")
	if err := os.WriteFile(keyLog, []byte("existing-key"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{mustAbs(t, "install-wuying.sh"),
		"--skill", "claude",
		"--profile", "cloud",
		"--env", "development",
		"--version", "1.2.3-beta.1",
		"--dir", installDir,
		"--force",
		"--modify-path",
	}
	if supplyKey {
		args = append(args, "--api-key", secret, "--edition", "enterprise")
	}
	cmd := exec.Command("sh", args...)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
		"BASE_ARGS_LOG="+baseArgsLog,
		"COMMAND_LOG="+commandLog,
		"KEY_LOG="+keyLog,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install-wuying.sh failed: %v\n%s", err, output)
	}
	if strings.Contains(string(output), secret) {
		t.Fatalf("installer leaked API key to output:\n%s", output)
	}

	storedKey, err := os.ReadFile(keyLog)
	if err != nil {
		t.Fatal(err)
	}
	expectedKey := "existing-key"
	if supplyKey {
		expectedKey = secret
	}
	if string(storedKey) != expectedKey {
		t.Fatalf("stored key = %q, want supplied key", storedKey)
	}

	baseArgs, err := os.ReadFile(baseArgsLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--version 1.2.3-beta.1", "--dir " + installDir, "--force", "--modify-path"} {
		if !strings.Contains(string(baseArgs), want) {
			t.Fatalf("base installer did not receive %q:\n%s", want, baseArgs)
		}
	}

	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(commands)
	if strings.Contains(logText, "auth set-api-key") != supplyKey {
		t.Fatalf("unexpected credential write (supplyKey=%v):\n%s", supplyKey, logText)
	}
	skillCommand := "--profile cloud skills install --agent claude --force"
	if supplyKey {
		skillCommand += " --edition enterprise"
	}
	for _, want := range []string{
		skillCommand + "\n",
		"--profile cloud config init --non-interactive --from-file",
		"--profile cloud config set cloud.host openclaw-service-dev.yoooclaw.com",
		"--profile cloud config set relay.url wss://openclaw-service-dev.yoooclaw.com/message/messages/ws/plugin",
		"--profile cloud daemon autostart disable",
		"--profile cloud owner activate cli --no-start",
		"--profile cloud daemon autostart enable",
		"--profile cloud daemon status",
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("provisioning command %q missing:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, secret) {
		t.Fatalf("API key leaked into child command arguments:\n%s", logText)
	}
}

func TestWuyingInstallerFallsBackToDetachedDaemon(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	commandLog := filepath.Join(root, "commands.log")
	statusMarker := filepath.Join(root, "status.checked")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	mustMkdirAll(t, mockBin)

	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then destination=$2; shift 2; else shift; fi
done
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	writeExecutable(t, filepath.Join(mockBin, "sleep"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, baseInstaller, `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '--dir' ]; then install_dir=$2; shift 2; else shift; fi
done
mkdir -p "$install_dir"
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
printf '%s\n' "$*" >> "$COMMAND_LOG"
case "$*" in
  *'auth set-api-key -'*) IFS= read -r _ ;;
  *'config show'*) exit 0 ;;
  *'daemon autostart enable'*) exit 1 ;;
  *'daemon start'*) : > "$STATUS_MARKER" ;;
  *'daemon status'*) [ -e "$STATUS_MARKER" ] || exit 1 ;;
esac
exit 0
`)

	cmd := exec.Command(
		"sh", mustAbs(t, "install-wuying.sh"),
		"--api-key", "ock-fallback",
		"--skill", "codex",
		"--dir", installDir,
	)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
		"COMMAND_LOG="+commandLog,
		"STATUS_MARKER="+statusMarker,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install-wuying.sh fallback failed: %v\n%s", err, output)
	}
	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(commands), "--profile default daemon start") {
		t.Fatalf("detached fallback did not start daemon:\n%s", commands)
	}
	if !strings.Contains(string(output), "detached") {
		t.Fatalf("fallback was not reported:\n%s", output)
	}
}

func TestWuyingInstallerStopsOldDaemonBeforeReplacingCLI(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	orderLog := filepath.Join(root, "order.log")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	mustMkdirAll(t, mockBin)
	mustMkdirAll(t, installDir)

	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then destination=$2; shift 2; else shift; fi
done
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	writeExecutable(t, filepath.Join(installDir, "yoooclaw"), `#!/bin/sh
printf '%s\n' "old:$*" >> "$ORDER_LOG"
case "$*" in
  *'daemon autostart disable'*) exit 0 ;;
esac
exit 2
`)
	writeExecutable(t, baseInstaller, `#!/bin/sh
case " $* " in
  *' --force '*) printf '%s\n' 'replace --force' >> "$ORDER_LOG" ;;
  *) printf '%s\n' 'replace' >> "$ORDER_LOG" ;;
esac
while [ "$#" -gt 0 ]; do
  if [ "$1" = '--dir' ]; then install_dir=$2; shift 2; else shift; fi
done
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
case "$*" in
  *'auth set-api-key -'*) IFS= read -r _ ;;
  *'config show'*) exit 0 ;;
  *'daemon status'*) exit 0 ;;
  *'lightrule list'*) printf '%s\n' '{"error":{"code":"401","message":"Invalid plugin API Key"},"ok":false}'; exit 1 ;;
esac
exit 0
`)

	cmd := exec.Command(
		"sh", mustAbs(t, "install-wuying.sh"),
		"--api-key", "ock-upgrade",
		"--skill", "claude",
		"--dir", installDir,
	)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
		"ORDER_LOG="+orderLog,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("upgrade install failed: %v\n%s", err, output)
	}
	order, err := os.ReadFile(orderLog)
	if err != nil {
		t.Fatal(err)
	}
	want := "old:--profile default daemon autostart disable\nreplace --force\n"
	if string(order) != want {
		t.Fatalf("upgrade order = %q, want %q", order, want)
	}
	if !strings.Contains(string(output), "API key failed validation for production") {
		t.Fatalf("environment/key mismatch was not reported:\n%s", output)
	}
}

func TestWuyingInstallerRemovesOldUnitWhenUserBusDenied(t *testing.T) {
	t.Parallel()
	testWuyingOldUnitRepair(t, true)
}

func TestWuyingInstallerReloadsOldUnitWhoseFileWasRemoved(t *testing.T) {
	t.Parallel()
	testWuyingOldUnitRepair(t, false)
}

func testWuyingOldUnitRepair(t *testing.T, busDenied bool) {
	t.Helper()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	orderLog := filepath.Join(root, "order.log")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	unitDir := filepath.Join(root, ".config", "systemd", "user")
	unitFile := filepath.Join(unitDir, "yoooclaw-daemon.service")
	wantsLink := filepath.Join(unitDir, "default.target.wants", "yoooclaw-daemon.service")
	mustMkdirAll(t, mockBin)
	mustMkdirAll(t, installDir)
	mustMkdirAll(t, filepath.Dir(wantsLink))
	if err := os.WriteFile(unitFile, []byte("unit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unitFile, wantsLink); err != nil {
		t.Fatal(err)
	}
	loadedMarker := filepath.Join(root, "unit-loaded")
	if !busDenied {
		// The file is already gone but systemd still has the unit loaded.
		if err := os.Remove(wantsLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(unitFile); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(loadedMarker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeExecutable(t, filepath.Join(mockBin, "uname"), "#!/bin/sh\necho Linux\n")
	systemctlMock := "#!/bin/sh\necho 'Failed to connect to bus: Permission denied' >&2\nexit 1\n"
	if !busDenied {
		systemctlMock = "#!/bin/sh\ncase \"$*\" in *daemon-reload*) rm -f \"$LOADED_MARKER\" ;; esac\nexit 0\n"
	}
	writeExecutable(t, filepath.Join(mockBin, "systemctl"), systemctlMock)
	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then destination=$2; shift 2; else shift; fi
done
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	// Mirrors releases <= 0.13.0-beta.0: disable fails while the unit file
	// exists or systemd still has the removed unit loaded.
	writeExecutable(t, filepath.Join(installDir, "yoooclaw"), `#!/bin/sh
case "$*" in
  *'daemon autostart disable'*)
    if [ -e "$UNIT_FILE" ] || [ -e "$LOADED_MARKER" ]; then printf '%s\n' 'old:disable-failed' >> "$ORDER_LOG"; exit 1; fi
    printf '%s\n' 'old:disable' >> "$ORDER_LOG"; exit 0 ;;
esac
exit 2
`)
	writeExecutable(t, baseInstaller, `#!/bin/sh
printf '%s\n' 'replace' >> "$ORDER_LOG"
while [ "$#" -gt 0 ]; do
  if [ "$1" = '--dir' ]; then install_dir=$2; shift 2; else shift; fi
done
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
case "$*" in
  *'auth set-api-key -'*) IFS= read -r _ ;;
esac
exit 0
`)

	cmd := exec.Command("sh", mustAbs(t, "install-wuying.sh"), "--skill", "claude", "--dir", installDir)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"XDG_CONFIG_HOME=",
		"YOOOCLAW_HOME=",
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
		"ORDER_LOG="+orderLog,
		"UNIT_FILE="+unitFile,
		"LOADED_MARKER="+loadedMarker,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install with denied user bus failed: %v\n%s", err, output)
	}
	order, err := os.ReadFile(orderLog)
	if err != nil {
		t.Fatal(err)
	}
	if want := "old:disable-failed\nold:disable\nreplace\n"; string(order) != want {
		t.Fatalf("upgrade order = %q, want %q", order, want)
	}
	for _, path := range []string{unitFile, wantsLink, loadedMarker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists or stat failed unexpectedly: %v", path, err)
		}
	}
}

func TestWuyingInstallerAcceptsDaemonStartedByPartialAutostart(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	commandLog := filepath.Join(root, "commands.log")
	statusCount := filepath.Join(root, "status-count")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	mustMkdirAll(t, mockBin)

	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then destination=$2; shift 2; else shift; fi
done
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	writeExecutable(t, filepath.Join(mockBin, "sleep"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, baseInstaller, `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '--dir' ]; then install_dir=$2; shift 2; else shift; fi
done
mkdir -p "$install_dir"
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
printf '%s\n' "$*" >> "$COMMAND_LOG"
case "$*" in
  *'auth set-api-key -'*) IFS= read -r _ ;;
  *'config show'*) exit 0 ;;
  *'daemon autostart enable'*) exit 1 ;;
  *'daemon status'*)
    count=0
    [ -f "$STATUS_COUNT" ] && count=$(sed -n '1p' "$STATUS_COUNT")
    count=$((count + 1))
    printf '%s\n' "$count" > "$STATUS_COUNT"
    [ "$count" -ge 2 ] || exit 1
    ;;
esac
exit 0
`)

	cmd := exec.Command(
		"sh", mustAbs(t, "install-wuying.sh"),
		"--api-key", "ock-partial-autostart",
		"--skill", "claude",
		"--dir", installDir,
	)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
		"COMMAND_LOG="+commandLog,
		"STATUS_COUNT="+statusCount,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("partial-autostart install failed: %v\n%s", err, output)
	}
	commands, err := os.ReadFile(commandLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(commands), "daemon start") {
		t.Fatalf("installer started a duplicate daemon after autostart converged:\n%s", commands)
	}
	if !strings.Contains(string(output), "Current service retained") {
		t.Fatalf("partial autostart convergence was not reported:\n%s", output)
	}
}

func TestWuyingInstallerSurfacesOwnerActivationError(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mockBin := filepath.Join(root, "mock-bin")
	installDir := filepath.Join(root, "install-bin")
	baseInstaller := filepath.Join(root, "base-install.sh")
	fakeCLI := filepath.Join(root, "fake-yoooclaw")
	mustMkdirAll(t, mockBin)

	writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then destination=$2; shift 2; else shift; fi
done
cp "$BASE_INSTALLER_FIXTURE" "$destination"
`)
	writeExecutable(t, baseInstaller, `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '--dir' ]; then install_dir=$2; shift 2; else shift; fi
done
mkdir -p "$install_dir"
cp "$FAKE_CLI_FIXTURE" "$install_dir/yoooclaw"
chmod +x "$install_dir/yoooclaw"
`)
	writeExecutable(t, fakeCLI, `#!/bin/sh
case "$*" in
  *'auth set-api-key -'*) IFS= read -r _ ;;
  *'config show'*) exit 0 ;;
  *'owner activate cli --no-start'*) printf '%s\n' 'owner-lock-detail'; exit 1 ;;
  *'daemon status'*) exit 1 ;;
esac
exit 0
`)

	cmd := exec.Command(
		"sh", mustAbs(t, "install-wuying.sh"),
		"--api-key", "ock-owner-error",
		"--skill", "claude",
		"--dir", installDir,
	)
	cmd.Env = append(os.Environ(),
		"HOME="+root,
		"PATH="+mockBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASE_INSTALLER_FIXTURE="+baseInstaller,
		"FAKE_CLI_FIXTURE="+fakeCLI,
	)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("owner activation unexpectedly succeeded:\n%s", output)
	}
	if !strings.Contains(string(output), "owner-lock-detail") {
		t.Fatalf("owner activation detail was hidden:\n%s", output)
	}
}

func TestWuyingInstallerValidatesOptions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "blank api key", args: []string{"--skill", "claude", "--api-key", "   "}, want: "--api-key cannot be empty"},
		{name: "missing skill", args: []string{"--api-key", "ock-test"}, want: "--skill requires an agent"},
		{name: "invalid edition", args: []string{"--skill", "claude", "--edition", "invalid"}, want: "--edition must be"},
		{name: "invalid env", args: []string{"--api-key", "ock-test", "--skill", "claude", "--env", "staging"}, want: "--env must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("sh", append([]string{mustAbs(t, "install-wuying.sh")}, tc.args...)...)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("installer unexpectedly accepted incomplete args:\n%s", output)
			}
			if !strings.Contains(string(output), tc.want) {
				t.Fatalf("error does not contain %q:\n%s", tc.want, output)
			}
		})
	}
}

func TestWuyingInstallerHelpContainsOnlyHeader(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sh", mustAbs(t, "install-wuying.sh"), "--help")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--help failed: %v\n%s", err, output)
	}
	text := string(output)
	for _, want := range []string{"--api-key <key>", "--skill <agent>", "--edition <name>", "--profile <name>", "--env <name>"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"set -eu", sentinelBaseURLForScriptTest} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("help leaked script body %q:\n%s", unwanted, text)
		}
	}
}

const sentinelBaseURLForScriptTest = "__YOOOCLAW_CLI_OSS_BASE_URL__"

func TestWuyingSkillCommandWorksWithoutAgentPath(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			mockBin := filepath.Join(root, "mock-bin")
			installDir := filepath.Join(root, "cli bin '$literal")
			skillRoot := filepath.Join(root, ".claude", "skills")
			codexDir := filepath.Join(root, "custom codex")
			if agent == "codex" {
				skillRoot = filepath.Join(codexDir, "skills")
			}
			skillFile := filepath.Join(skillRoot, "yoooclaw-context-query", "SKILL.md")
			mustMkdirAll(t, filepath.Dir(skillFile))
			frontmatter := "---\nname: yoooclaw-context-query\ndescription: Query context\n---\n"
			body := "\n# User content\nRun yoooclaw notification summary.\n"
			if err := os.WriteFile(skillFile, []byte(frontmatter+body), 0o600); err != nil {
				t.Fatal(err)
			}
			mustMkdirAll(t, mockBin)
			fixture := filepath.Join(root, "installer.sh")
			writeExecutable(t, fixture, `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dir) target_dir=$2; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$target_dir"
cat > "$target_dir/yoooclaw" <<'CLI'
#!/bin/sh
case "$*" in
  *--version*) printf '%s\n' "$@" ;;
esac
exit 0
CLI
chmod +x "$target_dir/yoooclaw"
`)
			writeExecutable(t, filepath.Join(mockBin, "curl"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then cp "$INSTALL_FIXTURE" "$2"; exit; fi
  shift
done
exit 2
`)
			env := append(os.Environ(), "HOME="+root, "CODEX_HOME="+codexDir,
				"INSTALL_FIXTURE="+fixture, "PATH="+mockBin+":/usr/bin:/bin", "BASH_ENV=")
			profile := "cloud '$literal"
			var previous string
			for run := 0; run < 3; run++ {
				if run == 2 {
					profile = "updated '$profile"
				}
				cmd := exec.Command("sh", mustAbs(t, "install-wuying.sh"), "--api-key", "ock-test",
					"--skill", agent, "--profile", profile, "--dir", filepath.Base(installDir), "--force")
				cmd.Dir = root
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("installer failed: %v\n%s", err, out)
				}
				data, err := os.ReadFile(skillFile)
				if err != nil {
					t.Fatal(err)
				}
				content := string(data)
				if !strings.HasPrefix(content, frontmatter) || !strings.HasSuffix(content, body) {
					t.Fatalf("skill content was damaged:\n%s", content)
				}
				if strings.Count(content, "<!-- yoooclaw-wuying-command:start -->") != 1 {
					t.Fatalf("expected one command block:\n%s", content)
				}
				if run == 1 && content != previous {
					t.Fatal("repeat installation changed the Skill")
				}
				previous = content
				_, code, ok := strings.Cut(content, "~~~sh\n")
				if !ok {
					t.Fatal("missing command prefix")
				}
				prefix, _, _ := strings.Cut(code, "\n~~~")
				probe := exec.Command("bash", "--noprofile", "--norc", "-c", prefix+" --version")
				probe.Env = env
				out, err := probe.CombinedOutput()
				if err != nil || string(out) != "--profile\n"+profile+"\n--version\n" {
					t.Fatalf("Skill command failed in Agent shell: %v\n%s", err, out)
				}
			}
			probe := exec.Command("bash", "--noprofile", "--norc", "-c", "command -v yoooclaw")
			probe.Env = env
			if out, err := probe.CombinedOutput(); err == nil {
				t.Fatalf("fixture PATH unexpectedly includes CLI: %s", out)
			}
		})
	}
}

func TestWuyingRecoveryWithoutWorkingOldCLI(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint(busy), func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			mustMkdirAll(t, bin)
			cli := filepath.Join(root, "yoooclaw")
			unitDir := filepath.Join(root, ".config/systemd/user")
			mustMkdirAll(t, unitDir)
			if err := os.WriteFile(filepath.Join(unitDir, "yoooclaw-daemon.service"), []byte("ExecStart=\""+cli+"\" daemon run-service\n"), 0600); err != nil {
				t.Fatal(err)
			}
			lockDir := filepath.Join(root, ".yoooclaw/profiles/default")
			mustMkdirAll(t, lockDir)
			if err := os.WriteFile(filepath.Join(lockDir, "daemon.flock"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			writeExecutable(t, filepath.Join(bin, "uname"), "#!/bin/sh\necho Linux\n")
			writeExecutable(t, filepath.Join(bin, "systemctl"), "#!/bin/sh\n[ \"$*\" = '--user stop yoooclaw-daemon.service' ]\n")
			code := "0"
			if busy {
				code = "1"
			}
			writeExecutable(t, filepath.Join(bin, "flock"), "#!/bin/sh\nexit "+code+"\n")
			data, err := os.ReadFile("install-wuying.sh")
			if err != nil {
				t.Fatal(err)
			}
			s := string(data)
			start := strings.Index(s, "stop_broken_cli_service() {")
			if start < 0 {
				t.Fatal("missing installer resolution block")
			}
			end := strings.Index(s[start:], "\n# Stop an older") + start
			cmd := exec.Command("sh", "-c", "warn() { :; }; "+s[start:end]+"\nstop_broken_cli_service")
			cmd.Env = append(os.Environ(), "HOME="+root, "XDG_CONFIG_HOME="+filepath.Join(root, ".config"), "YOOOCLAW_HOME=", "CLI="+cli, "PATH="+bin+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if (err != nil) != busy {
				t.Fatalf("busy=%v err=%v output=%s", busy, err, out)
			}
		})
	}
}

func TestWuyingReinstallBrokenCLI(t *testing.T) {
	testWuyingCredentials(t, false, true)
}

func TestWuyingVersionSelection(t *testing.T) {
	raw, err := os.ReadFile(mustAbs(t, "install-wuying.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	start := strings.Index(s, "if [ \"$OSS_RENDERED\" = \"1\" ]; then")
	if start < 0 {
		t.Fatal("missing installer resolution block")
	}
	end := strings.Index(s[start:], "info \"Downloading YoooClaw CLI base installer")
	if start < 0 || end < 0 {
		t.Fatal("missing installer resolution block")
	}
	fragment := s[start:start+end] + "\nprintf '%s' \"$VERSION\"\n"
	for _, tc := range []struct{ name, release, explicit, want string }{{"public follows latest", "", "", ""}, {"archive pinned", "1.2.3", "", "1.2.3"}, {"explicit wins", "1.2.3", "1.2.4", "1.2.4"}} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", fragment)
			cmd.Env = []string{"OSS_RENDERED=1", "OSS_BASE_URL=https://test.invalid/cli", "RELEASE_VERSION=" + tc.release, "VERSION=" + tc.explicit}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != tc.want {
				t.Fatalf("out=%q error=%v", out, err)
			}
		})
	}
}
