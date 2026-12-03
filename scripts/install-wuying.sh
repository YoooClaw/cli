#!/usr/bin/env sh
# YoooClaw CLI unattended installer for Alibaba Cloud WUYING desktops.
#
# Usage:
#   curl -fsSL https://artifact.yoooclaw.com/cli/install-wuying.sh \
#     | sh -s -- --api-key "$YOOOCLAW_API_KEY" --skill claude --env production
#
# Required options:
#   --skill <agent>  Skill host passed to `yoooclaw skills install --agent`.
#                    Current CLI releases support claude and codex. Future adapters
#                    (for example DeepSeek Harness) work without changing this script.
#
# Optional options:
#   --api-key <key>  Write a new account API key; omitted preserves existing credentials.
#   --version <v>    Install a specific CLI version (default: this script's release,
#                    which is always a stable one). Prereleases are only
#                    installable by naming them here explicitly.
#   --dir <path>     Binary directory (same default as install.sh).
#   --force          Replace an existing binary and refresh installed Skills.
#   --modify-path    Add the binary directory to the shell profile.
#   --no-modify-path Do not edit the shell profile (default).
#   --profile <name> Configure and start this CLI profile (default: default).
#   --env <name>     Cloud environment: development|test|production.
#                    Defaults to PHONE_NOTIFICATIONS_ENV, then production.
#
# This script installs the native CLI, writes the API key, initializes a default
# non-interactive config when needed, installs bundled Skills for the selected
# host, takes standalone ownership, and starts the daemon. It prefers login
# autostart and falls back to a detached daemon when a user service manager is
# unavailable. Installed Skills include the absolute CLI command for Agent shells.

set -eu

OSS_BASE_URL="__YOOOCLAW_CLI_OSS_BASE_URL__"
OSS_RENDERED="__YOOOCLAW_CLI_TEMPLATE_RENDERED__"
RELEASE_VERSION="__YOOOCLAW_CLI_RELEASE_VERSION__"

API_KEY=""
SKILL_AGENT=""
VERSION=""
INSTALL_DIR=""
PROFILE="default"
CLOUD_ENV="${PHONE_NOTIFICATIONS_ENV:-production}"
FORCE=0
MODIFY_PATH=0

err() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
info() { printf '\033[34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mwarn:\033[0m %s\n' "$*" >&2; }

usage() {
  sed -n '2,29p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --api-key)
      API_KEY="${2:?--api-key 需要值}"
      [ -n "$(printf '%s' "$API_KEY" | tr -d '[:space:]')" ] || err "--api-key 不能为空"
      shift 2 ;;
    --skill) SKILL_AGENT="${2:?--skill 需要值}"; shift 2 ;;
    --version) VERSION="${2:?--version 需要值}"; shift 2 ;;
    --beta) err "beta 版必须显式指定版本号，例如 --version 0.10.0-beta.3" ;;
    --dir) INSTALL_DIR="${2:?--dir 需要值}"; shift 2 ;;
    --force) FORCE=1; shift ;;
    --modify-path) MODIFY_PATH=1; shift ;;
    --no-modify-path) MODIFY_PATH=0; shift ;;
    --profile) PROFILE="${2:?--profile 需要值}"; shift 2 ;;
    --env) CLOUD_ENV="${2:?--env 需要值}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) err "未知参数: $1" ;;
  esac
done

[ -n "$(printf '%s' "$SKILL_AGENT" | tr -d '[:space:]')" ] || err "--skill 必填且不能为空（例如 claude 或 codex）"
[ -n "$(printf '%s' "$PROFILE" | tr -d '[:space:]')" ] || err "--profile 不能为空"
case "$CLOUD_ENV" in
  development) CLOUD_HOST="openclaw-service-dev.yoooclaw.com" ;;
  test) CLOUD_HOST="openclaw-service-test.yoooclaw.com" ;;
  production) CLOUD_HOST="openclaw-service.yoooclaw.com" ;;
  *) err "--env 仅支持 development、test 或 production" ;;
esac
PHONE_NOTIFICATIONS_ENV="$CLOUD_ENV"
export PHONE_NOTIFICATIONS_ENV

command -v curl >/dev/null 2>&1 || err "缺少依赖: curl"

configure_user_service_env() {
  [ "$(uname -s)" = "Linux" ] || return 0
  command -v id >/dev/null 2>&1 || return 0
  user_runtime_dir="/run/user/$(id -u)"
  if [ -z "${XDG_RUNTIME_DIR:-}" ] && [ -d "$user_runtime_dir" ]; then
    XDG_RUNTIME_DIR="$user_runtime_dir"
    export XDG_RUNTIME_DIR
  fi
  if [ -z "${DBUS_SESSION_BUS_ADDRESS:-}" ] && [ -S "${XDG_RUNTIME_DIR:-}/bus" ]; then
    DBUS_SESSION_BUS_ADDRESS="unix:path=${XDG_RUNTIME_DIR}/bus"
    export DBUS_SESSION_BUS_ADDRESS
  fi
  # WUYING shells may inherit a bus address this user cannot open. Prefer the
  # user's own runtime bus when the inherited one is unusable.
  command -v systemctl >/dev/null 2>&1 || return 0
  [ -S "$user_runtime_dir/bus" ] || return 0
  ! systemctl --user show-environment >/dev/null 2>&1 || return 0
  XDG_RUNTIME_DIR="$user_runtime_dir"
  DBUS_SESSION_BUS_ADDRESS="unix:path=$user_runtime_dir/bus"
  export XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS
}

if [ -n "$INSTALL_DIR" ]; then
  EFFECTIVE_INSTALL_DIR="$INSTALL_DIR"
else
  case ":${PATH:-}:" in
    *:"$HOME/.local/bin":*) EFFECTIVE_INSTALL_DIR="$HOME/.local/bin" ;;
    *)
      if [ -w "/usr/local/bin" ]; then
        EFFECTIVE_INSTALL_DIR="/usr/local/bin"
      else
        EFFECTIVE_INSTALL_DIR="$HOME/.local/bin"
      fi
      ;;
  esac
fi
mkdir -p "$EFFECTIVE_INSTALL_DIR"
case "$EFFECTIVE_INSTALL_DIR" in
  /*) ;;
  *) EFFECTIVE_INSTALL_DIR=$(cd "$EFFECTIVE_INSTALL_DIR" && pwd) ;;
esac
CLI="$EFFECTIVE_INSTALL_DIR/yoooclaw"

configure_user_service_env

# Releases up to 0.13.0-beta.0 fail to disable their systemd --user unit in
# two WUYING states: the shell is denied the user bus while the unit file
# exists, or the file was removed but systemd still has the unit loaded.
# Repair either state so a retried disable only has to stop the daemon itself.
repair_old_user_unit() {
  [ "$(uname -s)" = "Linux" ] || return 1
  [ -z "${YOOOCLAW_HOME:-}" ] || return 1
  command -v systemctl >/dev/null 2>&1 || return 1
  unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
  unit_file="$unit_dir/yoooclaw-daemon.service"
  if systemctl --user show-environment >/dev/null 2>&1; then
    [ ! -e "$unit_file" ] || return 1
    warn "旧版自启单元文件已不存在，重新加载 systemd 用户配置"
    systemctl --user daemon-reload
    return
  fi
  [ -e "$unit_file" ] || return 1
  warn "systemd 用户总线不可用，直接移除旧版自启单元 $unit_file"
  rm -f "$unit_dir"/*.wants/yoooclaw-daemon.service "$unit_file"
}

# A broken old executable must not be required to repair a stopped installation.
# Only recover the conventional WUYING service; never kill an unknown process.
stop_broken_cli_service() {
  [ "$(uname -s)" = "Linux" ] || return 1
  [ -z "${YOOOCLAW_HOME:-}" ] || return 1
  command -v flock >/dev/null 2>&1 || return 1
  unit_file="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/yoooclaw-daemon.service"
  if [ -e "$unit_file" ]; then
    grep -Fq "ExecStart=\"$CLI\" " "$unit_file" || return 1
    systemctl --user stop yoooclaw-daemon.service || return 1
  fi
  # OS locks are released on crash. Keep lock files and all user data intact.
  for lock_file in "$HOME/.yoooclaw/standalone-relay.flock" "$HOME/.yoooclaw"/profiles/*/daemon.flock; do
    [ -e "$lock_file" ] || continue
    flock -n "$lock_file" true || return 1
  done
  warn "旧 CLI 无法停服务，已确认标准服务停止且运行锁未占用，继续覆盖修复"
}

# Stop an older managed/detached installation before replacing its executable.
# Otherwise the generic installer may restore that runtime mid-upgrade and the
# WUYING owner handoff sees its Relay lock as a foreign owner.
if [ -x "$CLI" ]; then
  info "停止旧版 daemon/autostart…"
  if ! "$CLI" --profile "$PROFILE" daemon autostart disable; then
    if ! repair_old_user_unit || ! "$CLI" --profile "$PROFILE" daemon autostart disable; then
      if ! stop_broken_cli_service; then
        err "无法停止旧版 daemon/autostart；未覆盖正在使用的 CLI"
      fi
    fi
  fi
fi

TMP=$(mktemp -d)
cleanup() {
  cleanup_status=$?
  trap - EXIT
  API_KEY=""
  rm -rf "$TMP"
  exit "$cleanup_status"
}
trap cleanup EXIT

if [ "$OSS_RENDERED" = "1" ]; then
  BASE_INSTALLER_URL="${OSS_BASE_URL}/install.sh"
  if [ -z "$VERSION" ]; then
    VERSION="$RELEASE_VERSION"
  fi
else
  BASE_INSTALLER_URL="https://raw.githubusercontent.com/YoooClaw/cli/master/scripts/install.sh"
fi

info "下载 YoooClaw CLI 基础安装器…"
curl -fsSL -o "$TMP/install.sh" "$BASE_INSTALLER_URL"

set -- "$TMP/install.sh"
[ -n "$VERSION" ] && set -- "$@" --version "$VERSION"
set -- "$@" --dir "$EFFECTIVE_INSTALL_DIR"
# An existing CLI was already stopped above, so replacing it is the upgrade
# this installer exists for; the base installer only overwrites with --force.
if [ "$FORCE" -eq 1 ] || [ -e "$CLI" ]; then
  set -- "$@" --force
fi
if [ "$MODIFY_PATH" -eq 1 ]; then
  set -- "$@" --modify-path
else
  set -- "$@" --no-modify-path
fi
sh "$@"

[ -x "$CLI" ] || err "yoooclaw 不可执行: $CLI"

yc() {
  "$CLI" --profile "$PROFILE" "$@"
}

wait_for_daemon() {
  attempts="$1"
  while [ "$attempts" -gt 0 ]; do
    if yc daemon status >/dev/null 2>&1; then
      return 0
    fi
    attempts=$((attempts - 1))
    [ "$attempts" -gt 0 ] && sleep 1
  done
  return 1
}

if [ -n "$API_KEY" ]; then
  info "写入 account API key…"
  printf '%s\n' "$API_KEY" | yc auth set-api-key -
  API_KEY=""
else
  info "未传入 --api-key，保留现有认证"
fi

if yc --format json config show >/dev/null 2>&1; then
  info "profile ${PROFILE} 已初始化，保留现有配置"
else
  info "初始化 profile ${PROFILE}…"
  printf '{}\n' > "$TMP/config.json"
  yc config init --non-interactive --from-file "$TMP/config.json" \
    --no-start --no-autostart
fi

info "持久化云端环境: ${CLOUD_ENV}…"
yc config set cloud.host "$CLOUD_HOST"
yc config set relay.url "wss://${CLOUD_HOST}/message/messages/ws/plugin"

# A key issued for another environment still installs, but Relay then keeps
# failing with 403. Probe one read-only cloud API so the mismatch is visible.
if ! key_check=$(yc --format json lightrule list 2>&1); then
  case "$key_check" in
    *'"code":"401"'*)
      warn "API key 未通过 ${CLOUD_ENV} 环境校验，Relay 将无法连接；请用 --env 指定 key 所属环境，或用 --api-key 传入 ${CLOUD_ENV} 的 key"
      ;;
  esac
fi

info "安装 ${SKILL_AGENT} 宿主的 Agent Skills…"
skill_args=""
[ "$FORCE" -eq 1 ] && skill_args="--force"
if [ -n "$skill_args" ]; then
  yc skills install --agent "$SKILL_AGENT" --force
else
  yc skills install --agent "$SKILL_AGENT"
fi

# Agent shells may inherit a PATH without ~/.local/bin and do not necessarily
# read shell profiles. Keep the host's installed Skills self-contained instead
# of relying on changes to the installer's environment or a running runner.
configure_skill_command() {
  case "$SKILL_AGENT" in
    claude) skill_root="$HOME/.claude/skills" ;;
    codex) skill_root="${CODEX_HOME:-$HOME/.codex}/skills" ;;
    *)
      warn "未知宿主 $SKILL_AGENT 的 Skill 目录；请在该宿主中配置完整 CLI 路径: $CLI"
      return
      ;;
  esac
  # Quote literal shell arguments, including spaces, quotes and dollar signs.
  quoted_cli=$(printf '%s' "$CLI" | sed "s/'/'\\\\''/g")
  quoted_profile=$(printf '%s' "$PROFILE" | sed "s/'/'\\\\''/g")
  cat > "$TMP/skill-command.md" <<EOF
<!-- yoooclaw-wuying-command:start -->
## 无影环境命令调用

本机 CLI 已安装。执行本 Skill 及 references 中的所有命令时，必须将开头的 yoooclaw 或 yc 替换为以下完整命令前缀（保留后续子命令和参数）：

~~~sh
'$quoted_cli' --profile '$quoted_profile'
~~~

不要直接执行裸命令 yoooclaw / yc，也不要依赖 alias、PATH 或 shell 启动文件。Agent 的非交互式 shell 可能不读取 .profile / .bashrc。
<!-- yoooclaw-wuying-command:end -->
EOF
  skill_count=0
  for skill_file in "$skill_root"/yoooclaw-*/SKILL.md; do
    [ -f "$skill_file" ] || continue
    # Preserve YAML frontmatter and user content; replace only our managed block.
    YOOOCLAW_SKILL_COMMAND_FILE="$TMP/skill-command.md" awk '
      function insert_command( line) {
        while ((getline line < ENVIRON["YOOOCLAW_SKILL_COMMAND_FILE"]) > 0) print line
        close(ENVIRON["YOOOCLAW_SKILL_COMMAND_FILE"])
      }
      /^<!-- yoooclaw-wuying-command:start -->$/ { managed = 1; next }
      /^<!-- yoooclaw-wuying-command:end -->$/ { managed = 0; next }
      managed { next }
      NR == 1 && $0 !~ /^---\r?$/ { insert_command(); inserted = 1 }
      { print }
      !inserted && /^---\r?$/ { if (++delimiters == 2) { insert_command(); inserted = 1 } }
    ' "$skill_file" > "$TMP/configured-skill.md"
    cat "$TMP/configured-skill.md" > "$skill_file"
    skill_count=$((skill_count + 1))
  done
  if [ "$skill_count" -gt 0 ]; then
    info "已为 $skill_count 个 Skill 配置完整 CLI 路径和 profile；Agent 无需依赖 PATH"
  else
    warn "未找到可配置的 YoooClaw Skill: ${skill_root}；请使用完整 CLI 路径: $CLI"
  fi
}

configure_skill_command

info "停止并清理旧 daemon/autostart…"
if ! yc daemon autostart disable; then
  err "无法清理旧 daemon/autostart；为避免双 Relay owner，安装已安全中止"
fi

info "切换到 standalone CLI owner…"
if ! yc owner activate cli --no-start; then
  err "standalone CLI owner 交接失败；请根据上方原始诊断处理"
fi

info "启动 daemon 并配置登录自启…"
if yc daemon autostart enable; then
  info "daemon 已启动，并已启用登录自启"
elif wait_for_daemon 10; then
  warn "autostart 命令返回失败，但 daemon 已确认运行；保留当前托管状态"
else
  warn "当前环境无法可靠配置用户级自启，正在回滚并改用 detached daemon"
  if ! yc daemon autostart disable; then
    err "autostart 失败后无法完成回滚；未继续启动第二个 daemon"
  fi
  if yc daemon start; then
    info "daemon 已以 detached 模式启动"
  elif wait_for_daemon 5; then
    warn "daemon start 返回失败，但已确认 daemon 正在运行"
  else
    err "daemon 启动失败；请运行: $CLI --profile $PROFILE daemon logs"
  fi
fi

if ! wait_for_daemon 5; then
  err "安装完成，但 daemon 状态检查失败；请运行: $CLI --profile $PROFILE daemon logs"
fi
yc daemon status --format json

info "无影云电脑初始化完成"
info "CLI: $CLI"
info "profile: $PROFILE"
info "Skill host: $SKILL_AGENT"
info "Cloud environment: $CLOUD_ENV"
info "已打开的 Agent 会话请重新加载 Skills 或新建会话，以读取本机命令配置"

case ":${PATH:-}:" in
  *:"${CLI%/*}":*) ;;
  *) warn "当前 PATH 不含 ${CLI%/*}；请使用完整路径 ${CLI}，或在 Agent runner 启动环境中配置 PATH 后重启对应进程；--modify-path 仅配置 shell 启动文件" ;;
esac
