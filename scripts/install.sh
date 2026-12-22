#!/usr/bin/env sh
# @yoooclaw/cli install script
#
# Usage:
#   curl -fsSL https://artifact.yoooclaw.com/cli/install.sh | sh
#   curl -fsSL .../install.sh | sh -s -- --version 0.0.5
#   curl -fsSL .../install.sh | sh -s -- --dir ~/bin
#
# Options:
#   --version <v>   Install this version (defaults to latest stable)
#   --dir <path>    Install directory (prefers ~/.local/bin, then writable /usr/local/bin)
#   --force         Replace existing binary
#   --activate      Transfer Relay ownership to the CLI after installation
#   --hermes-profile <name>  Select the Hermes profile for plugin deactivation
#   --skill <agent> Install bundled skills for this host, e.g. claude or codex
#   --edition <name> Skill set: personal or enterprise. Defaults to personal on first install and keeps the current edition on upgrade.
#   --modify-path   Add installation directory to shell configuration
#   --no-modify-path Leave shell configuration unchanged (default)
#
# Installation:
#   - Defaults to the latest stable version
#   - Downloads the artifact for the current OS and architecture
#   - Verifies SHA-256 using checksums.txt when available
#   - Installs yoooclaw and the yc alias
#   - Restores previously running daemon profiles after updates
#   - Only --activate transfers Relay ownership from Hermes
#   - Only --modify-path updates shell PATH configuration

set -eu

# 以下两个占位符由 tools/oss-upload 在发布时渲染。渲染后的脚本从阿里云 OSS
# 解析版本并下载制品；未渲染的源码原版从生产 OSS 解析默认版本，再从 GitHub Release 下载。
OSS_BASE_URL="__YOOOCLAW_CLI_OSS_BASE_URL__"
OSS_RENDERED="__YOOOCLAW_CLI_TEMPLATE_RENDERED__"

REPO="YoooClaw/cli"
VERSION=""
INSTALL_DIR=""
FORCE=0
MODIFY_PATH=0
ACTIVATE_OWNER=0
HERMES_PROFILE=""
SKILL_AGENT=""
SKILL_EDITION=""
STOPPED_PROFILES=""
OLD_CLI=""
HANDOFF_PENDING=0

if [ "${YOOOCLAW_ACTIVATE_OWNER:-}" = "cli" ]; then
  ACTIVATE_OWNER=1
fi

err() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
info() { printf '\033[34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mwarn:\033[0m %s\n' "$*" >&2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION="${2:?--version requires a value}"; shift 2 ;;
    --beta)    err "Specify beta versions explicitly, e.g. --version 0.10.0-beta.3" ;;
    --dir)     INSTALL_DIR="${2:?--dir requires a value}"; shift 2 ;;
    --force)   FORCE=1; shift ;;
    --activate) ACTIVATE_OWNER=1; shift ;;
    --hermes-profile) HERMES_PROFILE="${2:?--hermes-profile requires a value}"; shift 2 ;;
    --edition)
      SKILL_EDITION="${2:?--edition requires a value}"
      case "$SKILL_EDITION" in personal|enterprise) ;; *) err "--edition must be personal or enterprise" ;; esac
      shift 2 ;;
    --skill)   SKILL_AGENT="${2:?--skill requires a value}"; shift 2 ;;
    --modify-path) MODIFY_PATH=1; shift ;;
    --no-modify-path) MODIFY_PATH=0; shift ;;
    -h|--help)
      sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) err "Unknown argument: $1" ;;
  esac
done

if [ -n "$SKILL_AGENT" ] && [ -z "$(printf '%s' "$SKILL_AGENT" | tr -d '[:space:]')" ]; then
  err "--skill requires an agent such as claude or codex"
fi

if [ -n "$SKILL_EDITION" ] && [ -z "$SKILL_AGENT" ]; then
  err "--edition requires --skill <agent>"
fi

# ---------- detect platform ----------
uname_s=$(uname -s)
uname_m=$(uname -m)

case "$uname_s" in
  Darwin) OS="darwin" ;;
  Linux)  OS="linux"  ;;
  MINGW*|MSYS*|CYGWIN*|Windows_NT)
    err "Run in Windows PowerShell: irm https://artifact.yoooclaw.com/cli/install.ps1 | iex" ;;
  *) err "Unsupported OS: ${uname_s} (this script supports macOS and Linux)" ;;
esac

case "$uname_m" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="x64"   ;;
  *) err "Unsupported architecture: $uname_m" ;;
esac

ASSET="yoooclaw-${OS}-${ARCH}"

# ---------- resolve version ----------
need_cmd() { command -v "$1" >/dev/null 2>&1 || err "Missing dependency: $1"; }
need_cmd curl

# Normalize an explicit latest request before resolving the release pointer.
if [ "$VERSION" = "latest" ]; then
  VERSION=""
fi

if [ "$OSS_RENDERED" = "1" ]; then
  # OSS 渲染版：latest 标记文件里存的是纯版本号（测试区也允许预发布版）
  if [ -z "$VERSION" ]; then
    info "Checking latest version…"
    VERSION=$(curl -fsSL "${OSS_BASE_URL}/latest" 2>/dev/null | tr -d '[:space:]' || true)
    [ -z "$VERSION" ] && err "Cannot resolve version from ${OSS_BASE_URL}/latest. Specify --version"
  fi
  BASE="${OSS_BASE_URL}/v${VERSION}"
else
  if [ -z "$VERSION" ]; then
    info "Checking latest production OSS version…"
    VERSION=$(curl -fsSL "https://artifact.yoooclaw.com/cli/latest" 2>/dev/null | tr -d '[:space:]' || true)
    [ -z "$VERSION" ] && err "Cannot resolve latest production OSS version. Specify --version"
  fi
  BASE="https://github.com/${REPO}/releases/download/cli-v${VERSION}"
fi

# 防止 API 响应或显式参数中的异常文本进入下载 URL。接受正式 semver、
# 预发布版本和 build metadata（例如 0.7.2-beta.1 / 0.7.2+build.3）。
if ! printf '%s\n' "$VERSION" \
  | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z][0-9A-Za-z.+-]*)?$'; then
  err "Invalid version: $VERSION"
fi

info "Target ${ASSET}, version ${VERSION}"

# ---------- resolve install dir ----------
if [ -z "$INSTALL_DIR" ]; then
  if printf '%s\n' "${PATH:-}" | tr ':' '\n' | grep -Fqx "$HOME/.local/bin"; then
    INSTALL_DIR="$HOME/.local/bin"
  elif [ -w "/usr/local/bin" ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="$HOME/.local/bin"
  fi
fi
mkdir -p "$INSTALL_DIR"
# Keep symlink targets and the fallback command usable outside the installer's cwd.
case "$INSTALL_DIR" in
  /*) ;;
  *) INSTALL_DIR=$(cd "$INSTALL_DIR" && pwd) ;;
esac

TARGET="$INSTALL_DIR/yoooclaw"
if [ -e "$TARGET" ] && [ "$FORCE" -ne 1 ]; then
  err "$TARGET already exists. Use --force or uninstall the previous version"
fi

# ---------- stop existing standalone daemons ----------
# Stop only daemons that are actually running before replacing the executable.
# Their profile list is restored after a normal update. A Hermes-owned runtime
# has no running standalone daemon, so it is left completely untouched.
# Probe before stopping any running daemon. Agent shells may lack the login
# session environment even though the same user's systemd manager is alive.
preflight_linux_service() {
  [ "$OS" = linux ] || return 0
  if systemctl --user show-environment >/dev/null 2>&1; then
    return 0
  fi
  service_uid=$(id -u)
  service_runtime="/run/user/$service_uid"
  if [ "$(id -ru)" = "$service_uid" ] &&
     [ ! -L "$service_runtime" ] && [ -d "$service_runtime" ] &&
     [ "$(stat -c '%u:%a' "$service_runtime" 2>/dev/null)" = "$service_uid:700" ] &&
     [ ! -L "$service_runtime/bus" ] && [ -S "$service_runtime/bus" ] &&
     [ "$(stat -c '%u' "$service_runtime/bus" 2>/dev/null)" = "$service_uid" ] &&
     env XDG_RUNTIME_DIR="$service_runtime" DBUS_SESSION_BUS_ADDRESS="unix:path=$service_runtime/bus" \
       systemctl --user show-environment >/dev/null 2>&1; then
    export XDG_RUNTIME_DIR="$service_runtime"
    export DBUS_SESSION_BUS_ADDRESS="unix:path=$service_runtime/bus"
    info "Restored user systemd session environment"
    return 0
  fi
  err "User systemd unavailable. Previous daemon and binary retained. Retry from the user's login session"
}

stop_existing_daemons() {
  if [ -x "$TARGET" ]; then
    OLD_CLI="$TARGET"
  else
    OLD_CLI=$(command -v yoooclaw 2>/dev/null || true)
  fi
  [ -n "$OLD_CLI" ] || return 0

  runtime_root=${YOOOCLAW_HOME:-$HOME/.yoooclaw}
  found_profile=0
  running_profiles=""
  for profile_dir in "$runtime_root"/profiles/*; do
    [ -d "$profile_dir" ] || continue
    found_profile=1
    profile_name=${profile_dir##*/}
    if "$OLD_CLI" --profile "$profile_name" daemon status >/dev/null 2>&1; then
      running_profiles="$running_profiles $profile_name"
    fi
  done
  if [ "$found_profile" -eq 0 ]; then
    if "$OLD_CLI" --profile default daemon status >/dev/null 2>&1; then
      running_profiles=" default"
    fi
  fi
  [ -n "$running_profiles" ] || return 0
  preflight_linux_service
  for profile_name in $running_profiles; do
    "$OLD_CLI" --profile "$profile_name" daemon stop >/dev/null 2>&1 \
      || err "Cannot stop previous CLI daemon: $profile_name"
    STOPPED_PROFILES="$STOPPED_PROFILES $profile_name"
    HANDOFF_PENDING=1
    info "Stopped previous CLI daemon: $profile_name"
  done
}

# ---------- download + verify ----------
TMP=$(mktemp -d)
REPORT_CONTEXT=""
REPORT_CLI="$TARGET"
REPORT_STAGE=download
if [ -x "$TARGET" ] && "$TARGET" update _report-begin --help >/dev/null 2>&1; then
  REPORT_CLI="$TMP/report-cli"
  cp "$TARGET" "$REPORT_CLI"
  REPORT_CONTEXT=$("$REPORT_CLI" update _report-begin "$VERSION" 2>/dev/null || true)
fi
report_update() {
  [ -n "$REPORT_CONTEXT" ] || return 0
  "$REPORT_CLI" update _report "$REPORT_CONTEXT" "$1" "$2" >/dev/null 2>&1 || true
}

cleanup() {
  cleanup_status=$?
  trap - EXIT
  if [ "$cleanup_status" -ne 0 ]; then report_update "$REPORT_STAGE" failed; fi
  rm -rf "$TMP"
  if [ "$cleanup_status" -ne 0 ] && [ "$HANDOFF_PENDING" -eq 1 ] && [ -n "$STOPPED_PROFILES" ]; then
    recovery_cli="$OLD_CLI"
    [ -x "$TARGET" ] && recovery_cli="$TARGET"
    warn "Installation incomplete. Restoring previously running CLI daemons…"
    for recovery_profile in $STOPPED_PROFILES; do
      "$recovery_cli" --profile "$recovery_profile" daemon start >/dev/null 2>&1 \
        || warn "Cannot restore profile $recovery_profile. Run yoooclaw --profile $recovery_profile daemon start"
    done
  fi
  exit "$cleanup_status"
}
trap cleanup EXIT

report_update download started
info "Downloading ${BASE}/${ASSET}"
curl -fL --progress-bar -o "$TMP/$ASSET" "${BASE}/${ASSET}"

report_update download succeeded
REPORT_STAGE=verify
REPORT_VERIFY_RESULT=skipped
report_update verify started
info "Downloading checksums.txt"
if curl -fsSL -o "$TMP/checksums.txt" "${BASE}/checksums.txt"; then
  expected=$(grep " $ASSET\$" "$TMP/checksums.txt" | awk '{print $1}')
  [ -z "$expected" ] && err "$ASSET missing from checksums.txt"
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$TMP/$ASSET" | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$TMP/$ASSET" | awk '{print $1}')
  else
    warn "Neither sha256sum nor shasum found. Skipping verification"
    actual="$expected"
  fi
  [ "$actual" = "$expected" ] || err "SHA-256 mismatch: expected $expected, got $actual"
  if command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1; then REPORT_VERIFY_RESULT=succeeded; fi
  info "sha256 ✓ $actual"
else
  warn "checksums.txt unavailable. Skipping verification"
fi

report_update verify "$REPORT_VERIFY_RESULT"
REPORT_STAGE=apply
report_update apply started

# 制品已经下载并校验完成，此时才短暂停掉旧 CLI daemon，避免下载失败影响现有 owner。
stop_existing_daemons
[ -n "$STOPPED_PROFILES" ] && HANDOFF_PENDING=1

# ---------- install ----------
chmod +x "$TMP/$ASSET"
mv "$TMP/$ASSET" "$TARGET"

YC_LINK="$INSTALL_DIR/yc"
if [ -L "$YC_LINK" ] || [ -e "$YC_LINK" ]; then
  [ "$FORCE" -eq 1 ] && rm -f "$YC_LINK"
fi
if [ ! -e "$YC_LINK" ]; then
  ln -s "$TARGET" "$YC_LINK" || cp "$TARGET" "$YC_LINK"
fi

info "Installed: $TARGET"
info "        $YC_LINK -> yoooclaw"

# ---------- persist PATH ----------
escape_double_quoted() {
  printf '%s' "$1" | sed 's/[\\`"$]/\\&/g'
}

configure_path() {
  if [ "$MODIFY_PATH" -ne 1 ]; then
    warn "Shell PATH configuration skipped. Use --modify-path to configure it"
    return
  fi

  login_shell=${SHELL:-}
  if [ -n "$login_shell" ]; then
    shell_name=${login_shell##*/}
  elif [ "$OS" = "darwin" ]; then
    shell_name=zsh
  else
    shell_name=sh
  fi
  case "$shell_name" in
    zsh)
      shell_profile="${ZDOTDIR:-$HOME}/.zshrc"
      ;;
    bash)
      if [ "$OS" = "darwin" ]; then
        if [ -f "$HOME/.bash_profile" ]; then
          shell_profile="$HOME/.bash_profile"
        elif [ -f "$HOME/.bash_login" ]; then
          shell_profile="$HOME/.bash_login"
        elif [ -f "$HOME/.profile" ]; then
          shell_profile="$HOME/.profile"
        else
          shell_profile="$HOME/.bash_profile"
        fi
      else
        shell_profile="$HOME/.bashrc"
      fi
      ;;
    fish)
      shell_profile="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish"
      ;;
    sh|dash|ksh)
      shell_profile="$HOME/.profile"
      ;;
    *)
      warn "Unrecognized shell (${SHELL:-unknown}). PATH was not updated"
      warn "Add $INSTALL_DIR to your shell PATH"
      return
      ;;
  esac

  profile_dir=${shell_profile%/*}
  if ! mkdir -p "$profile_dir"; then
    warn "Cannot create shell configuration directory: $profile_dir"
    warn "Add $INSTALL_DIR to PATH manually"
    return
  fi

  case "$INSTALL_DIR" in
    "$HOME")
      profile_install_dir='$HOME'
      ;;
    "$HOME"/*)
      relative_install_dir=${INSTALL_DIR#"$HOME"/}
      escaped_relative_dir=$(escape_double_quoted "$relative_install_dir")
      profile_install_dir="\$HOME/$escaped_relative_dir"
      ;;
    *)
      profile_install_dir=$(escape_double_quoted "$INSTALL_DIR")
      ;;
  esac

  if [ "$shell_name" = "fish" ]; then
    path_line="fish_add_path \"$profile_install_dir\""
  else
    path_line="export PATH=\"$profile_install_dir:\$PATH\""
  fi
  case "$shell_name" in
    sh|dash|ksh) reload_command=". \"$shell_profile\"" ;;
    *) reload_command="source \"$shell_profile\"" ;;
  esac

  path_config_changed=0
  if [ -f "$shell_profile" ] && grep -Fqx "$path_line" "$shell_profile"; then
    info "PATH configured: $shell_profile"
  elif printf '\n# Added by yoooclaw installer\n%s\n' "$path_line" >> "$shell_profile"; then
    info "Added $INSTALL_DIR to PATH in $shell_profile"
    path_config_changed=1
  else
    warn "Cannot write shell configuration: $shell_profile"
    warn "Add $INSTALL_DIR to PATH manually"
    return
  fi

  if [ "$path_config_changed" -eq 1 ]; then
    info "PATH takes effect in new terminals. Reopen your terminal or run: $reload_command"
  else
    case ":${PATH:-}:" in
      *:"$INSTALL_DIR":*) ;;
      *) warn "Current process has not loaded PATH changes. Reopen your terminal or run: $reload_command" ;;
    esac
  fi
}

configure_path

# ---------- verify ----------
# Verify the artifact directly, then check discovery BEFORE changing our PATH.
installed_version=$("$TARGET" --version 2>/dev/null) || err "Files installed but --version failed"
info "yoooclaw $installed_version ready"
info "Binary verified: $TARGET"
escaped_target=$(escape_double_quoted "$TARGET")
escaped_install_dir=$(escape_double_quoted "$INSTALL_DIR")
info "Run by absolute path: \"$escaped_target\" --version"
resolved_yoooclaw=$(command -v yoooclaw 2>/dev/null || true)
if [ "$resolved_yoooclaw" = "$TARGET" ]; then
  info "Installer PATH resolves this installation: $resolved_yoooclaw"
elif [ -n "$resolved_yoooclaw" ]; then
  warn "Installer PATH resolves another yoooclaw first: $resolved_yoooclaw"
  warn "Use the absolute path above or put $INSTALL_DIR first in PATH"
else
  warn "Installer PATH cannot resolve yoooclaw. Use the absolute path until PATH is configured"
fi
if [ "$resolved_yoooclaw" != "$TARGET" ]; then
  info "For this sh/bash/zsh session: export PATH=\"$escaped_install_dir:\$PATH\""
fi
info "Non-interactive agent/service shells may skip .profile/.bashrc and --modify-path changes"
info "Configure PATH in the agent runner or service environment and restart it, or use the absolute path"

# Only subsequent installer operations use this PATH; the caller is unchanged.
PATH="$INSTALL_DIR:${PATH:-}"
export PATH

# Record this official standalone install for the updater. Older binaries lack
# this command; their installation behavior is unchanged.
if "$TARGET" update _register --help >/dev/null 2>&1; then
  "$TARGET" update _register >/dev/null || err "Cannot register standalone CLI installation"
fi

report_update apply succeeded
REPORT_STAGE=restart
report_update restart started

# ---------- restore or explicitly activate owner ----------
if [ "$ACTIVATE_OWNER" -eq 1 ]; then
  info "Switching Relay ownership to standalone CLI…"
  if [ -n "$HERMES_PROFILE" ]; then
    yoooclaw owner activate cli --hermes-profile "$HERMES_PROFILE" \
      || err "CLI installed but Relay handoff failed. Resolve the issue above, then run yoooclaw owner activate cli --hermes-profile $HERMES_PROFILE"
  else
    yoooclaw owner activate cli \
      || err "CLI installed but Relay handoff failed. Resolve the issue above, then run yoooclaw owner activate cli"
  fi
else
  for profile_name in $STOPPED_PROFILES; do
    if yoooclaw --profile "$profile_name" daemon autostart enable >/dev/null; then
      info "CLI daemon restored and login startup enabled: $profile_name"
    else
      warn "User autostart unavailable. Restoring detached daemon: $profile_name"
      yoooclaw --profile "$profile_name" daemon start >/dev/null \
        || err "CLI updated but daemon restore failed for $profile_name. Run yoooclaw --profile $profile_name daemon start"
    fi
  done
  info "Current Relay owner retained. Use --activate to switch to CLI"
fi

# Older releases had no persisted autostart preference. Register the active
# profile on first upgrade even when its daemon happened to be stopped. The
# migration command preserves an explicit opt-out and skips Hermes-owned data.
if yoooclaw daemon autostart migrate --format json >/dev/null; then
  info "Verified daemon login startup state"
else
  warn "Cannot migrate daemon login startup. Run yoooclaw daemon autostart enable later"
fi
HANDOFF_PENDING=0

if [ -n "$STOPPED_PROFILES" ] || [ "$ACTIVATE_OWNER" -eq 1 ]; then report_update restart succeeded; else report_update restart skipped; fi

# ---------- agent skills ----------
# Runs after the daemon handoff so a Skill failure never rolls back the binary.
# The update itself is complete; stop reporting so a Skill failure isn't counted as a failed update.
REPORT_CONTEXT=""
if [ -n "$SKILL_AGENT" ]; then
  info "Installing skills for ${SKILL_AGENT}…"
  set -- skills install --agent "$SKILL_AGENT"
  [ "$FORCE" -eq 0 ] || set -- "$@" --force
  [ -z "$SKILL_EDITION" ] || set -- "$@" --edition "$SKILL_EDITION"
  "$TARGET" "$@" || err "CLI installed but skill installation failed. Run yoooclaw $*"
fi
